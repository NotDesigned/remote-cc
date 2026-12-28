# 架构

> 读者：改 remote-cc 代码的开发者

remote-cc 让运行在服务器容器里的 Claude Code 把命令和文件操作都落在电脑上。本文只描述当前版本的设计；版本历史见 [CHANGELOG.md](../CHANGELOG.md)，带日期的实测和复盘见 [README](../README.md#文档) 的「文档」表。

## 两条通道

Claude Code 的工具分两类，所以只替换 shell 不够：

| 工具 | 实际做什么 | 怎样落到电脑上 |
| --- | --- | --- |
| Bash | 起一个 shell 进程执行命令 | 命令通道：经 `CLAUDE_CODE_SHELL_PREFIX` 转发到电脑 |
| Read、Write、Edit | 在 Claude Code 进程里直接读写文件 | 文件通道：电脑上的项目目录挂载到容器里 |
| Glob、Grep | 起一个 ripgrep（`rg`）进程遍历、搜索文件 | 命令通道：搜索项目目录的 `rg` 在电脑上执行（见下文 **rg**） |

文件通道把项目目录挂载到容器里**相同的绝对路径**：容器里的 `/home/me/proj/src/a.go` 和电脑上的是同一个文件，Claude 写在命令里的路径和 cwd 在两边都成立，不需要任何路径翻译（Windows 上 Git Bash 形式的 `/c/…` 除外，见下文）。

```
 电脑（remote-cc）                    一条 ssh 通道              容器
 ┌──────────────────────────┐                          ┌──────────────────────────────────────┐
 │ remote-cc                │                          │ 会话守护进程（rcc-shim __rcc-daemon） │
 │  可续接字节流 + yamux ═══╪══ ssh … __rcc-dial ══════╪═ 可续接字节流 + yamux                │
 │  ├─ 终端 ◄───────────────┼── 流 T ─────────────────┼─► 伪终端 ─► claude                   │
 │  ├─ SFTP 服务（$P）◄─────┼── 流 F ─────────────────┼── sshfs -o slave :$P $P（FUSE）       │
 │  └─ 命令服务 ◄───────────┼── 每条命令一个流 ───────┼── 命令 socket ◄── rcc-shim ◄── Bash、git │
 └──────────────────────────┘                          └──────────────────────────────────────┘
          $P = 电脑上项目的绝对路径，容器里也挂在 $P
```

- **会话守护进程**：每个会话一个，脱离 ssh 会话运行（`setsid`），claude 和 sshfs 都挂在它下面，所以断线不会结束它们。它监听运行目录里的两个 socket：`session.sock` 供 remote-cc 连接（经 `rcc-shim __rcc-dial`，它只把 ssh 的 stdin/stdout 接到这个 socket 上），`s` 供 rcc-shim 发命令。
- **一条通道上的几种流**：remote-cc 和守护进程之间是一条可续接字节流（`internal/resume`），上面用 yamux 分出多条流：终端（claude 的伪终端，带窗口尺寸和退出码；电脑上的 stdin 或 stdout 不是终端时改为 claude 的 stdin、stdout、stderr 三条管道，见下文「一次会话」）、文件（sshfs 的 SFTP；`--add-dir` 的每个目录再一条），每条命令一条流，以及转发端口上的每个连接一条流（见下文「代替 claude」）。
- **慢线路上按键不等输出**：所有流排在同一条字节流里，命令输出很多、上行又慢时，后面的按键要等前面的数据全部送走，而光是 ssh 就能先收下 2 MiB。所以 `internal/resume` 按实测的往返时间和确认速度，只让线路大约 0.2 秒能送完的数据在途中（`pace.go`）；快的或往返长的线路不受限制。
- **文件**：`sshfs -o slave` 用 stdin/stdout 跑 SFTP 协议，remote-cc 用自己进程内的 SFTP 服务回答，所以电脑上不需要 sshd，也不需要 sftp-server（「反向 sshfs」）。SFTP 服务只暴露项目目录（按路径校验，拒绝 `..` 越界），这是防误操作，不是安全边界。
- **命令**：rcc-shim 连到守护进程的命令 socket，守护进程为它开一条流，电脑上的命令服务执行。连接要带这个会话的一次性 token。
- **ssh 连接复用**：Linux 和 macOS 上，同一个目标的 ssh 调用经 ControlMaster 复用一条连接；这条连接在最后一次使用后保留 10 分钟（`internal/remote` 的 `MasterPersist`），下一次启动或命令不用重新握手。这条连接可能已经失效却还在（电脑睡眠或换了网络），ssh 要等约 50 秒才放弃它：所以经它的探测 4 秒内没有回答，就让它不再接受新的 ssh 调用（`ssh -O stop`，它上面已有的会话照常进行），重新连接。探测用的 ssh 会话在输出事实之后不退出，接着运行会话的启动脚本（经 stdin 送过去），会话不用再开一个 ssh 通道；Windows 自带的 OpenSSH 不支持复用，因此一次会话只建立一条连接。

## 在哪里执行

| 什么 | 在哪里 | 怎样做到 |
| --- | --- | --- |
| Claude Code 本身、MCP 服务器（http、sse）、插件安装和插件市场的 git、WebFetch | 容器 | claude 和它启动的进程都在会话的挂载命名空间里 |
| 用户级配置（`settings.json`、`CLAUDE.md`、skills、agents、commands） | 容器里账号的配置目录 | `CLAUDE_CONFIG_DIR`；会话里容器的 `~/.claude` 也是它（见下文「Claude 账号和历史档案」） |
| Bash 工具、hooks、statusLine 命令、`!` 命令、MCP 服务器（stdio） | 电脑 | Claude Code 都经 `CLAUDE_CODE_SHELL_PREFIX` 执行，即命令通道（MCP 服务器的命令和参数合成一个命令串） |
| Claude Code 自己的 git、Glob/Grep 的 `rg`（作用在项目内） | 电脑 | PATH 最前面的 `git`、`rg` 链接（见下文「命令通道」） |
| 文件工具，项目目录内 / 外 | 电脑上的文件 / 容器里的文件 | 文件通道的同路径挂载 |

所以 hooks 和 statusLine 命令里的路径必须在电脑上存在。`remote-cc doctor` 在命令里找容器的路径，电脑上没有这个文件时给出警告，拿不准就不报（`internal/client/doctor.go`）。

## 一次会话

1. **探测**：一次 ssh 调用，收集容器的系统、架构、uid、HOME、所需程序和 claude 的路径，以及已安装 shim 的 sha256。缺什么就给出明确的报错；连到宿主机而不是容器时，报错会指出这一点。同时在电脑上并行进行：在电脑的 shell 里试跑一条命令（失败就停下），以及 `--rcb` 时向 RCB 取会话授权。
2. **上传 shim**：只在容器里还没有这个版本时上传，有 gzip 就压缩，容器里校验 sha256。
3. **启动会话**：一次 ssh 调用运行 `internal/scripts/client/session.sh`：清理以前留下的运行目录，在 umask 077 下创建 `~/.cache/rcc/run/<id>/`，写入启动脚本，启动守护进程，然后在同一个 ssh 通道上连到它。remote-cc 先发 token（守护进程写进运行目录，不出现在命令行里），再同时开文件流和终端流。
4. **守护进程**：收到文件流就在私有挂载命名空间里启动 sshfs；挂载点（和 `--add-dir` 的目录）就绪后，在伪终端里运行启动脚本（`launch.sh`），它设置 `CLAUDE_CODE_SHELL_PREFIX` 等变量，进入 Claude Code 的工作目录（默认是项目目录）后 `exec claude`。`--` 之后的参数交给 claude，其中写着电脑上的文件的，先由 remote-cc 读出来，守护进程写进运行目录，参数改为指向这份（`internal/client/args.go`）。电脑的终端切到 raw 模式，按键和窗口尺寸经终端流传过去，`TERM` 和 locale 变量也一起带过去。
5. **没有终端时**：电脑上的 stdin 或 stdout 不是终端时，守护进程不开伪终端，claude 的 stdin、stdout、stderr 是三条管道，分别对应终端流上不同的帧：字节原样传递，stdout 和 stderr 分开，电脑上 stdin 的结束会关闭 claude 的 stdin；电脑上的 stdin 是终端时，claude 的 stdin 是 `/dev/null`（不然它会一直等 stdin 结束）。SIGINT、SIGTERM、SIGHUP 原样发给 claude 的进程组，断线期间收到时放弃重连。电脑上的 stdout 写不进去时（读者已退出），守护进程关闭 claude 的 stdout，claude 收到和本地一样的错误。claude 退出后，守护进程把管道里剩下的输出发完再发退出码（后台子进程占着管道却不写时，最多等 1 秒）。
6. **结束**：claude 退出后，守护进程把退出码发给 remote-cc，等它确认后结束 sshfs，删除运行目录；挂载点是容器里的空目录，留着不删，因为在这里删除会卸掉同一项目另一个会话的挂载；remote-cc 收到退出码就不再另外执行清理脚本。有终端时，remote-cc 收到 SIGTERM、SIGHUP 时让守护进程给 claude 发 SIGHUP，再走同一条路径；70 秒后 claude 还没退出（它的 SessionEnd hooks 最多可以运行 60 秒），就强制结束它。

容器里的脚本统一以 base64 交给 `sh -c` 执行，不依赖登录 shell 是 bash、zsh 还是 fish。shim 按内容寻址存放在 `~/.cache/rcc/shims/<sha256>/`，不同版本的 remote-cc 不会互相覆盖，30 天没用过的版本会被清理（`internal/scripts/client/session.sh`）。

## 断线和续接

remote-cc 和守护进程之间的字节流可以换底下的 ssh 连接（`internal/resume`）：

- 两边都保留已经发出、对方还没确认收到的数据。接上新连接时，两边先说自己总共收到了多少字节，各自丢掉对方已有的部分，再补发其余的。每个字节恰好送达一次，顺序不变。所以断线时正在执行的命令、正在进行的文件读写和终端输出，重连后都接着进行；断线期间新发起的命令和按键排队，重连后送达。
- 两边每 5 秒发一次心跳。收不到对方任何数据 15 秒后（`session.DefaultQuietAfter`），remote-cc 先让共享的 ssh 主连接不再接受新调用（`ssh -O stop`，不结束它），再另建一条新连接；守护进程在新连接上回答之后，新连接接替旧连接，屏幕上什么都不显示；再过 5 秒仍然没有接上，才显示一行状态（同下）。旧连接在此之前照常使用：丢包严重的线路上（丢包 5%、往返偶尔 1 秒），TCP 重传的等待一次比一次长，常常停顿 15 秒以上之后又恢复，以前这时就断开重连，重连在同一条线路上还要再握手好几秒。45 秒收不到任何数据才判定断线（`resume.DefaultDeadAfter`），能发现对方被冻结、连接却没断的情况。ssh 本身用 `ServerAliveInterval=10`、`ServerAliveCountMax=4`（约 50 秒），不比这更早放弃。电脑的网络地址变了（换 Wi-Fi、开关 VPN）、电脑睡眠醒来、或者本进程卡住超过 1 秒（电脑负载太高，对方的心跳可能还没读）时，不直接判定，而是发一个要求对方立即回答的探测，5 秒没有回答才判定断线；本进程读得慢、对方的数据排队等着时也不算沉默。
- 判定断线后，remote-cc 立即重连第一次，之后按 1、2、4、8、10 秒的间隔重试，网络地址变化时不再等待（每次连接最多等 15 秒、握手最多 20 秒），连上后经 `dial.sh` 接回同一个守护进程。因为没有收到任何数据而断线时，共享的 ssh 主连接多半也断了，先结束它，免得新连接在它上面再等约 50 秒。一次重连连上了却收不到回答时（网络又断了），它建的主连接同样不再承载下一次重连。按 Ctrl-C 放弃重连（Claude Code 打开扩展按键后，终端把它发成 `CSI 99;5u` 或 `CSI 27;5;99~`，同样认得）。
- 终端：字节流原样续上，所以屏幕和断线前一样，重连本身不需要重画。断线超过 1 秒时 remote-cc 在光标所在的行显示一行状态（不换行、比终端窄），之后有任何输出或重连成功时先擦掉它，再请守护进程把伪终端的高度临时减一行再改回来，让 claude 重画界面。宽度不能变：Claude Code 的界面（Ink）按上次输出的行数擦除旧画面，宽度一变折行就变，或者多出一个换行，旧画面就会留在屏幕上。
- 没有连接时守护进程保留会话 10 分钟（`internal/session` 的 `DefaultGrace`），超时后结束 claude 和 sshfs 并清理。会话已经结束时，`dial.sh` 回答「the session on the server has ended」，remote-cc 不再重试。
- 会话结束而 claude 没能自己复原终端时（放弃重连、会话已在服务器上结束、claude 被强制结束），remote-cc 代它关掉它可能打开过的终端模式（`internal/session/status.go` 的 `resetTerminal`），再打印最后一行。

## 命令通道

Claude Code 支持环境变量 `CLAUDE_CODE_SHELL_PREFIX`：设置后，它把整串命令作为一个参数交给这个前缀程序。前缀是 `rcc-shim`，它：

1. 把命令串、cwd 和 Claude 为命令设置的变量（`CLAUDE*`、`TERM` 等）发给电脑，还有 shim 的环境比它的父进程启动时多出或改动的变量：Claude Code 经前缀直接启动 stdio MCP 服务器时，父进程就是 Claude Code，这就是服务器配置里的 `env`；在 shell 下（Bash、hooks）几乎没有。容器的 PATH、HOME 不带过去；登录凭据（`CLAUDE_CODE_OAUTH_TOKEN`、`ANTHROPIC_API_KEY` 等，`internal/shim/shim.go` 的 `secretEnv`）任何会话都不带过去。
2. 改写命令：去掉加载容器 shell 快照的那一句（电脑上用自己的环境）；Claude 用来追踪 cwd 的 `pwd -P >| <文件>` 改为在电脑上记录，执行完由 shim 写回容器里的原路径。因为是同路径挂载，电脑上的 cwd 在容器里同样有效。
3. 实时转发 stdout、stderr 和 stdin，用相同的退出码退出；SIGINT、SIGTERM、SIGHUP 原样转发（Windows 上没有信号，任何一个都结束整个进程树），命令还在运行时 shim 断开，电脑上就结束整个进程组；输出全部送到之后才发退出码，线路再慢也不截断。命令正常结束后，它留在后台的进程（`&`）保留到会话结束（Windows 除外）；它之后的输出由电脑读走并丢弃，不会让它因为没有读者而退出。命令失败、又写了只在容器里才有的配置目录路径时，shim 在 stderr 末尾加一行，说明这个文件在服务器上、要用 Read 打开。

4. 让 Claude Code 自带的 rm 检查（拒绝删除主目录、系统目录等）在电脑上起作用：它是容器里的一个脚本，随会话的第一条命令发到电脑，存在这个会话的临时目录里，保护的主目录换成电脑上的。Windows 上没有这一项。

电脑上用 `bash -c` 执行（不加 `-l`），直接继承启动 remote-cc 时的环境。Windows 上用 Git for Windows 的 bash，避开 `System32\bash.exe`（那是 WSL 的启动器）；命令有自己的隐藏控制台，并先切换到 UTF-8 代码页。

**git**：Claude Code 自己调用 git 时不经过 `CLAUDE_CODE_SHELL_PREFIX`。会话的 PATH 最前面放一个 `git`，它是 `rcc-shim` 的链接：调用作用在项目目录内（考虑 `-C`、`--git-dir`、`--work-tree`）时，经命令通道把参数数组直接交给电脑上的 git，不经过 shell；作用在项目目录外时执行容器自己的 git。Windows 上双向转换 `/c/x` 和 `C:/x` 形式的路径。`--remote-git` 关闭这一层。

**rg**：Claude Code 的 Glob、Grep 工具和 `@` 文件补全（不在 git 仓库里时）起 ripgrep 遍历目录；经 sshfs，每个目录、每个文件都要一个网络往返，中等大小的仓库要几十秒。启动脚本设置 `USE_BUILTIN_RIPGREP=0`，让 Claude Code 从 PATH 取 `rg`，并在 PATH 最前面放一个 `rg`，它也是 `rcc-shim` 的链接（`internal/shim/rg.go`）：

- 它解析 rg 的选项，找出要搜索的路径。所有路径都在项目目录内、cwd 也在项目目录内（或者路径全是绝对路径）时，经命令通道把参数数组原样交给电脑上的 `rg`，在同一个 cwd 里执行，stdout、stderr 和退出码原样传回。两边路径相同，所以输出和在容器里搜索一字不差。电脑上的 rg 加 `--no-config`，不受电脑上 `RIPGREP_CONFIG_PATH` 的影响（Claude Code 自带的 rg 也这样运行）。Windows 上路径参数转换成 `C:/x` 形式，并加 `--path-separator=/`，输出里的路径再转回 `/c/x`。
- Claude Code 在 Linux 上先打开要搜索的目录，以 `/proc/self/fd/<n>` 为 cwd、`.` 为目标启动 rg；shim 看到的 cwd 是这个目录的真实路径。搜索单个文件时，Claude Code 把文件作为文件描述符 3 交给 rg（目标 `/proc/self/fd/3`），这种搜索和其余情况都在容器里执行：路径在项目目录外、读 stdin（`-`）、`-f`/`--file`、`--pre`、`--ignore-file`、没有路径参数（如 `--version`）。容器里用 Claude Code 原生版自带的 rg（以 `rg` 为 argv0 运行 claude 本身，和 Claude Code 自己的做法相同），没有时用启动时 PATH 里的 `rg`（`RCC_REAL_RG`）。
- 电脑上没有 `rg`，或者连不上电脑、命令服务回答错误（在输出任何内容之前）时，同一个搜索改在容器里执行；没有 `rg` 这一点记在运行目录里，这个会话里之后的搜索不再先问电脑。
- Claude Code 原生版默认不提供 Glob、Grep 工具，用 Bash 里的 `grep`、`find` 搜索；这些命令本来就在电脑上执行。用 `--allowedTools` 或 `--tools` 写明 Glob、Grep 时才有这两个工具。

**进程清理**：会话结束时，电脑上由 remote-cc 启动的所有进程都要结束，即使 remote-cc 被 `kill -9`。Windows 上 remote-cc 启动时把自己放进一个带 `KILL_ON_JOB_CLOSE` 的 Job，之后启动的进程都继承它；Unix 上 remote-cc 派生一个看门狗进程，经一条只有 remote-cc 持有写端的管道登记每个进程组，管道一关闭就先 TERM、1 秒后 KILL，再删除临时目录。命令进程与用户的终端隔离（Unix 上 `setsid`，Windows 上 `CREATE_NO_WINDOW`）。

**告诉 Claude 工具在哪里执行**：Claude 系统提示词里的环境信息描述的是容器。remote-cc 用 `--append-system-prompt` 追加一段固定的说明（`internal/client/prompt.go`）：Bash、hooks、statusLine、`!` 命令和 stdio MCP 服务器在哪台电脑、什么系统和 shell 上执行，项目目录内外的文件分别在哪里，用户级配置在容器里的哪个目录（电脑上的 `~/.claude` 不读取），hooks 和 statusLine 的脚本路径必须是电脑上的路径，以及 Windows 上 Git Bash 的路径写法。同一台电脑、同一个项目、同一个账号的文本不变，不破坏提示缓存。Claude Code 只认最后一个 `--append-system-prompt`，所以用户自己传的会合并进同一个参数；第一个参数是 claude 的子命令时加不进参数，例如 `remote-control` 自己启动各个会话；这时挂载脚本把同一段说明接在 `/etc/claude-code/CLAUDE.md` 后面，只在这个会话的挂载命名空间里可见，其中启动的每个 Claude Code 都会读它。`--no-prompt`、`RCC_PROMPT=0` 关闭。

## 文件通道

- sshfs 跑在 `unshare -m` 创建的私有挂载命名空间里，claude 经 `nsenter` 进入同一个命名空间。容器的全局文件系统视图不受影响，同一路径即使已经存在也不会被覆盖。这要求容器里是 root，并有 `unshare`、`nsenter`。
- 挂载参数见 `internal/session/mount_linux.go`：用 `uid`、`gid` 把文件显示为容器当前用户所有；属性缓存 1 秒，「不存在」不缓存（Claude 经 git 在电脑上建好的目录要马上可见），目录缓存 5 秒（一次 READDIR 带回所有条目的属性，关掉会让大目录慢很多）。
- SFTP 服务支持 posix-rename、statvfs（Linux、macOS）、hardlink，相对链接的目标原样保存，忽略 chown。

## Claude 账号和历史档案

- **Claude 账号**：一个 Claude 账号除了凭据，还有 `.claude.json` 里的账号信息和组织策略文件，只换凭据会身份不一致。所以每个账号在容器里有自己的目录 `~/.local/share/rcc/accounts/<账号>`，claude 经 `CLAUDE_CONFIG_DIR` 使用它；个人设置通过链接共用（清单在 `internal/scripts/lib/account.sh`）。链接指向 `~/.local/share/rcc/shared/claude/<项>`，`shared/claude` 是指向默认配置目录的链接；直接指向 `~/.claude/<项>` 的旧链接在会话开始时改过来。长期令牌存在账号目录的 `.rcc-oauth-token`（0600），会话里导出为 `CLAUDE_CODE_OAUTH_TOKEN`。不指定账号时用这台电脑自己的账号，名字和它的历史档案相同。
- **历史档案**：同路径挂载让两台电脑上路径相同的项目在容器里重合。挂载脚本在私有命名空间里把 `~/.local/share/rcc/profiles/<历史档案>/projects` 和 `history.jsonl` bind mount 到账号配置目录的同名位置，只有这个会话里的 claude 看得到。命名账号下历史档案名加 `@<账号>` 后缀。
- **容器的 `~/.claude`**：Claude（或它照着做的说明）常把全局规则、skills 写进 `~/.claude`，但有 `CLAUDE_CONFIG_DIR` 时 Claude Code 不读那里。所以挂载脚本（`internal/session/mount.sh`）在绑定历史档案之后，把账号配置目录 `mount --rbind` 到 `~/.claude`（带上里面的历史档案绑定）；`~/.claude` 不存在时先建一个空目录。容器的全局视图里 `~/.claude` 原样保留。共用项的链接本来指向 `~/.claude`，遮住后会指回自己，所以先在 `shared` 上挂一个 tmpfs，把真正的默认配置目录 bind mount 到 `shared/claude`。默认账号、配置目录在 `~/.claude` 里面或外面包着它、`~/.claude` 是符号链接或不是目录、claude 装在 `~/.claude` 里（`internal/client/homecfg.go`），或者账号目录顶层有指向 `~/.claude` 的链接时，不遮；任何一步失败只记日志，会话照常开始。
- RCB 浏览器配置的 Claude 账号（`rcb-*`，见 [docs/usage.md](usage.md#rcb)）只能在该配置的节点里使用，容器里的脚本会拒绝在节点之外使用它。

## 代替 claude

remote-cc 以 `claude` 为程序名运行时（`remote-cc claude install` 放的符号链接，Windows 上是复制的程序），它代替 Claude Code，供原本调用 `claude` 的程序使用（`internal/cli/claude.go`）：

- **在哪里运行**：`RCC_HOST`，否则当前目录或最近的上级目录用 `host use`、`rcb use` 记住的服务器（`host use` 不带浏览器配置，可带 Claude 账号和历史档案）。都没有时执行电脑上原有的 `claude`：PATH 里第一个不是 remote-cc 的（按符号链接的目标或程序里的标记判断）。电脑上的命令服务给每条命令设置 `RCC_NESTED`，会话里的命令再调用 `claude` 时同样执行原有的那个，不会递归开会话。
- **参数和输入输出**：参数全部交给 claude，remote-cc 自己的选项只来自环境变量。电脑上的 stdin、stdout 通常不是终端，于是走管道（见上文「一次会话」），SDK 的 stream-json 协议、权限回调和进程内 MCP 都在这条字节流上。`--version` 不开会话，用一次 ssh 调用问容器里的 claude，结果在电脑上保留 10 分钟（`internal/client/mirror.go` 的 `versionKeep`）。
- **挂载**：挂载当前目录所在的 git 仓库顶层（走到 home 目录为止），Claude Code 的工作目录是当前目录，所以上级目录里的 `CLAUDE.md` 和 `.claude/` 都在。`--add-dir`、`--plugin-dir` 的目录各开一条文件流，在同一个挂载命名空间里各起一个 sshfs；互相包含的只挂外层，包含项目目录的取代它。任何挂载都不能盖住容器的系统目录、home、remote-cc 的缓存目录和 claude 所在的目录。
- **环境变量**：除了终端的变量，再带上配置 Claude Code 的变量（`CLAUDE_CODE_*`、`CLAUDE_AGENT_SDK_*`、`DISABLE_*` 和模型、超时等几个，`internal/session/wire.go` 的 `ClaudeVar`），但不带 remote-cc 自己设置的、另一种服务提供方的开关和电脑上的路径。`ANTHROPIC_API_KEY`、`ANTHROPIC_BASE_URL` 等凭据和接口地址只在 `RCC_FORWARD_AUTH=1` 时带，`--rcb` 时启动脚本还会再清掉。守护进程只接受这些名字。
- **端口转发**：Claude Code 要连电脑 localhost 上的端口时（带过去的 `ANTHROPIC_BASE_URL`、`--mcp-config` 里 http 类服务器的地址、电脑上 `~/.claude/ide` 里编辑器的锁文件），守护进程在容器的回环地址上监听同一端口，每个连接开一条流，remote-cc 连到电脑上的这个端口（只连会话声明过的端口）。同一容器里别的会话占着这个端口时换一个，再把环境变量、写进运行目录的文件和锁文件名里的端口改掉。编辑器的锁文件去掉 pid（Claude Code 于是只检查端口能不能连上），写进会话自己的 `ide` 目录，挂载脚本把它挂在账号配置目录的 `ide` 上，别的会话看不到。
- **对话记录**：`RCC_HISTORY_MIRROR=1` 时，结束后用一次 ssh 调用把历史档案里这个工作目录的对话记录打包传回，逐个文件写进电脑上 Claude Code 的 `projects/<目录名>`。

## 服务器布局

- **一个镜像**：网关和用户容器用同一个镜像（`deploy/Dockerfile`，debian-slim 加 openssh-server、sshfs、fuse3、git 和固定版本的 Claude Code），靠 `RCC_ROLE=gateway` 区分角色。Claude Code 的自动更新经 managed settings 关闭。
- **网关**：标准 OpenSSH，独占唯一的对外端口。`rcc-gateway-sync` 按服务器用户名单维护网关上的 Linux 账号，每个账号只有 `PermitOpen rcc-<用户名>:22`，不能分配 TTY，也不能做其他转发。账号唯一能执行的程序是 `rcc-gateway-cmd`，它只能读网关的主机公钥，以及为调用者自己登记设备邀请码（经 sudo 调用 `rcc-self-invite`，sudoers 只放行这一个程序；只有用已登记设备的密钥登录才行，邀请码里的一次性密钥不能再要一条邀请码）。
- **用户容器**：每个服务器用户一个容器 `rcc-<用户名>`，挂在私有网络上，没有发布的端口。它只挂载自己的数据目录、公钥文件和出口主机 socket 目录。sshd 只允许密钥登录。会话不用任何转发，终端、文件和命令都走那一条 ssh 通道（见上文「两条通道」）。
- **反向转发**：用户容器的 sshd 仍然只放行 unix socket 的反向转发，供 0.7.0 以前的 remote-cc 和手动调试 `remote-cc serve` 使用（见 [CHANGELOG.md](../CHANGELOG.md)）。设置是 `AllowTcpForwarding remote` 加 `PermitListen none`，因为 `AllowTcpForwarding no` 会连 unix socket 的反向转发一起拒绝。
- **公钥**：每个服务器用户的公钥在宿主机上只有一份。网关只读地挂载它用于认证；用户容器也用它认证，所以即使绕过网关的路由，别人的容器也不接受这把密钥。
- **邀请码**：内含一把一次性密钥，分成两半，都带 `expiry-time`。网关这一半在用户容器看不到的 `<数据目录>/invites/<用户名>`，只能跳转到 `rcc-<用户名>:22`；容器这一半只能执行 `rcc-enroll`，没有任何转发。`rcc-enroll` 只接受一行不带选项的公钥，登记后删除这把一次性密钥；它在读到公钥之后才加锁核对邀请码，所以提前连上、一直不断开的连接也不能多登记一把。
- **compose 项目名**：每个容器显式使用项目名 `rcc-<用户名>`，网关使用实例的网络名；所有操作前检查同名容器是否属于本实例，从不使用 `--remove-orphans`。
- **最低版本**（`server require-version`，操作见 [deploy/README.md](../deploy/README.md#要求电脑上的-remote-cc-更新)）：会话的脚本都来自电脑，服务器上能拦住旧 remote-cc 的只有它要启动的 claude。镜像在 PATH 里 Claude Code 的前面放了 `deploy/rcc-claude`：启动会话时比较容器的 `RCC_REQUIRE_VERSION`（等待重建时用 `/run/rcc-require-version`）和 remote-cc 报告的 `RCC_CLIENT_VERSION`，太旧就打印原因并退出，任何版本的 remote-cc 都会原样显示这一行；其他情况直接 `exec` 真正的 claude。
- **更新不断会话**（操作见 [deploy/README.md](../deploy/README.md#更新)）：
  - 网关不保存会话状态，主机密钥在数据目录里，重建后指纹不变；经过它的会话像普通断线一样自动连上新网关，所以 `server update` 有会话时也照样重建网关。
  - 每次重建前先在宿主机上写待更新标记，再写新的 compose 文件，新容器起来后才删掉标记。所以重建失败或脚本中途断开都不会被忘记。
  - 用户容器里有会话时不重建，标记留着，新会话启动时提示一行。出口主机同理，只在有 `--rcb` 会话时推迟。
  - 宿主机上的后台进程（`pending-worker.sh`，有 systemd 时是临时单元 `rcc-pending-<实例名>`）每 5 秒看一次，容器里没有会话了就重建它，失败的过一分钟再试，全部完成后退出。管理命令先给所有要重建的容器写好标记、启动后台进程，再开始重建；后台进程等管理命令的锁（`<安装目录>/.lock`），所以管理员的连接中途断开时，剩下的由它接着做完。电脑上的 remote-cc 碰不到宿主机，所以这件事不能靠会话本身。
  - 部署者的设置（`require-exit`、`require-version`）改变时，用同一套办法重建容器。它们写在 `compose.override.yml` 里，compose 自动把它和 `compose.yml` 合并；0.12 及更早的 `server update` 只改写 `compose.yml`，所以不会悄悄取消设置。
  - 竞争：会话启动（`client/session.sh`）从检查到守护进程起来之间持有容器里的 `/run/rcc-start.lock`；重建前在同一把锁下数会话，为零才写 `/run/rcc-updating`，之后启动的会话被挡回，电脑上的 remote-cc 提示一行，等新容器起来后在新容器上启动。`/run` 不随容器保留，标记随重建消失。

<a id="egress"></a>

## 出网

`--rcb` 会话的全部网络流量经 RCB 浏览器配置的节点出去。出口主机 `rcc-egress` 是宿主机上的一个容器（部署见 [deploy/README.md](../deploy/README.md#egress-host)）。

```
RCB 工作台：浏览器配置（Claude 账号、节点、出口、时区），签发会话授权
  ▲ 主机令牌：兑换会话授权、复查节点          ▲ 客户端令牌：读配置、要会话授权、一键登录
  │                                            │
rcc-egress ◄── 每个服务器用户自己的 socket ── rcc-<用户名> ◄──ssh── 电脑
  每个（服务器用户, RCB 用户, 节点）            claude 进入命名空间后启动      remote-cc --rcb <配置>
  一个网络命名空间
```

- **会话授权**：出口主机手里没有节点列表。每次启动会话，remote-cc 用客户端令牌向 RCB 要一份会话授权，经用户容器交给 `rcc-egress`；`rcc-egress` 用主机令牌向 RCB 兑换，得到这个节点的完整配置。授权的内容、有效期和兑换规则由 RCB 定义，见 [RCB：会话授权](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#grants) 和 [RCB：接口](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#api)。
- **命名空间**：每个（服务器用户, RCB 用户, 节点）一个网络命名空间，各有自己的 Mihomo，不同服务器用户即使用同一个节点也不共用连接和 DNS 缓存。命名空间里唯一的默认路由是连到节点的 Mihomo TUN；只有 Mihomo 自己的连接（带路由标记）能用通往外网的 veth，防火墙拒绝其他一切，所以 Mihomo 停止时命名空间没有任何出口，不会退回直连。DNS 由 TUN 接管，经节点解析；IPv6 只允许 Mihomo 自己使用（`internal/egress/netns.go`）。数量上限见 [deploy/README.md](../deploy/README.md#egress-host)。
- **进入命名空间**：会话开始时，`rcc-shim` 从该服务器用户自己的 socket 取得命名空间的文件描述符，进入后做启动检查（见 [docs/usage.md](usage.md#rcb-checks)），再启动 claude。所以不依赖 `HTTPS_PROXY`：claude、WebFetch、http 类 MCP 服务器和遥测都只能经节点出网。Bash 命令、hooks、stdio MCP 服务器和文件照常在电脑上，用电脑的网络，登录凭据不带过去（见上文[命令通道](#命令通道)）。`--rcb` 会话不转发电脑上的端口（见下文「代替 claude」）：claude 所在的命名空间里只有通往节点的路。
- **socket**：每个用户容器只挂载自己的 `<数据目录>/egress/users/<用户名>`。socket 先在只有 `rcc-egress` 能写的目录里建好，再移进去，用户放进去的符号链接不会被跟随。每个用户同时只处理有限个请求（`internal/egress/sockets.go` 的 `maxRequests`），多的排队。
- **复查**：运行中的会话不依赖 RCB。`rcc-egress` 每 5 分钟（`internal/egress/daemon.go` 的 `RefreshEvery`）只为正在运行的节点、按 RCB 用户逐个复查：用户被停用、配置不再绑定这个节点、节点被删除或配置变了时，停止这个用户的这个节点，正在用它的会话断网；RCB 连不上或回答不明确（包括它前面的反向代理自己返回的 403、404 页面）时保持运行。主机令牌连续两轮被拒绝（`deniedLimit`）后，停止所有节点。
- **必须经出口**（`server require-exit`，操作见 [deploy/README.md](../deploy/README.md#必须经出口)）：这样的用户容器不在普通的私有网络上，而在另一个网络 `<实例名>-exit-only` 上，那里只有网关和其他同样受限的容器，没有默认路由，也不转发外部的 DNS 查询。会话进入节点的命名空间只靠自己的 socket，和容器在哪个网络无关，所以 `--rcb` 照常可用。容器里的 `RCC_EXIT_REQUIRED` 和 `/run/rcc-exit-required`（等待重建时）只供 remote-cc 给出提示。
- **何时停止**：会话在运行期间一直不关闭向 `rcc-egress` 要命名空间的那个连接，所以 `rcc-egress` 知道哪些命名空间有会话在用（0.11 及更早的 remote-cc 要到后就关闭，它的会话按运行 24 小时算）。会话结束后命名空间和 Mihomo 继续运行，直到复查让它停止、到达数量上限时为别人腾位置、这个服务器用户被移除，或出口主机重启。

## 安全模型

- **服务器必须可信**：容器里的 Claude（以及容器里的 root）对电脑拥有完整的执行和读写权限，这本来就是这个工具的目的。
- **服务器用户之间**：每个服务器用户有自己的容器，也就有自己的 root、Claude 账号和历史档案。网关只放行用户自己的容器，用户容器只接受这个用户的公钥。同一个服务器用户的几台电脑共用一个容器，Claude 账号分开只是为了不混用，不是安全边界。
- **容器权限**：sshfs（项目目录）、`unshare`/`nsenter`（私有挂载命名空间）和进入 `--rcb` 会话的网络命名空间，都需要 `/dev/fuse`、`CAP_SYS_ADMIN`，并且要关掉 Docker 默认的 AppArmor 限制（默认规则禁止 mount）。不需要的 `NET_RAW`（伪造同一网络上别的容器的报文）和 `MKNOD`（创建设备文件）被去掉；不用 `--privileged`，不挂载宿主机的其他目录。
- **容器边界因此变弱**：用户是容器里的 root，又有 `CAP_SYS_ADMIN`、没有 AppArmor，容器和宿主机之间只剩 Docker 默认的 seccomp 规则和命名空间。内核漏洞或配置不当（例如宿主机用 cgroup v1）时，用户有可能逃出容器、成为宿主机的 root。所以服务器用户之间的隔离只适合彼此大致可信的人（同一个团队），不能当作抵御恶意用户的安全边界。要更强的隔离，部署者可以给 Docker 开启 `userns-remap`（容器里的 root 映射成宿主机上的普通用户；数据目录的属主要随之改成映射后的用户，remote-cc 不自动处理），或者给不可信的人一台单独的宿主机。
- **宿主机上的脚本不信任容器**（`internal/scripts/lib/docker.sh`）：管理命令以宿主机 root 执行，而用户的公钥目录、`/root`、`/etc/ssh/keys` 和网关的目录是容器里的 root 能写的宿主机目录。这些目录里的文件只在对应容器里经 `docker exec` 读写，所以容器里放的符号链接、FIFO 或设备文件只能指向容器自己的文件；只有网关的用户名单由宿主机读写，逐行检查，整个文件换掉。容器里的命令输出什么都只当数据，按格式检查；它不返回时 60 秒后放弃，不拖住别的用户。
- **管理命令之间**：每台服务器一把锁，两个管理员或后台进程同时操作时排队。
- **邀请码**：一次性、有时限；网关一半和容器一半分开存放，未使用的邀请码不能打开任何转发。用户自己发的邀请码由 `rcc-self-invite` 写入，只接受调用者自己的账号和一把 ed25519 公钥，有效期和未用邀请码的数量都有上限（见 [docs/usage.md](usage.md#设备)）。
- **转发的端口**：容器回环地址上转发的端口，容器里的任何进程都能连，例如经它使用电脑上带凭据的 API 代理。容器只属于这个服务器用户，和容器里的 root 能在电脑上执行命令是同一个前提。
- **必须经出口**：容器里的 root 没有 `NET_ADMIN` 和 `NET_RAW`，不能加网卡、路由或伪造报文，也连不到宿主机上的服务。它保证的是流量不从服务器的地址直接出去：用户仍然可以让流量经他自己的电脑（会话的命令本来就在那里执行），能逃出容器的人（见这一节的「容器边界因此变弱」）也不受它限制。
- **出口主机**：能拿到在这里运行过会话的 RCB 用户的节点配置和凭据；`rcb-*` 账号的 Claude 凭据保存在用户容器里。两种令牌各自能做什么、怎样撤销，见 [RCB：令牌种类和权限](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#tokens) 和 [RCB：撤销](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#revocation)。

## 已知限制

- 项目目录里指向目录外的链接，在容器里解析到容器自己的文件系统。
- 电脑上没有 `rg` 时，Glob、Grep 在容器里经 sshfs 遍历，大仓库里会很慢。电脑上的 rg 版本太旧、不认识 Claude Code 用的选项时，搜索报错而不是改在容器里执行。
- 断线超过 10 分钟，会话结束。电脑上的 remote-cc 自己退出后（比如关掉了终端），不能再接回服务器上仍在运行的会话。
- claude 在容器里用的是非登录 ssh 会话的环境，只写在 `.bashrc` 里的变量读不到。
- 每次启动 Claude Code 都要等它经挂载读一百多次项目里的文件（「不存在」不缓存，每次一个往返）：往返 56 毫秒时约 12 秒，remote-cc 自己的启动约半秒。代替 claude 时每次调用都是一个新会话，所以每次都要等这么久。
- `--rcb` 会话不转发电脑上的端口：本地 API 代理、localhost 上的 http 类 MCP 服务器和编辑器集成都用不了。

## 决策

- **同路径挂载**：项目挂到容器里相同的绝对路径，Claude 原生的文件工具不用改就能用，命令里的路径和 cwd 两边都成立。代价是容器里要能创建任意路径，所以 claude 跑在私有挂载命名空间里。
- **`CLAUDE_CODE_SHELL_PREFIX` 而不是 hook**：PreToolUse hook 只拦得住 Bash 工具；前缀还覆盖 `!` 命令和其他起 shell 的地方，也不依赖 hook 的 JSON 协议。
- **不用 MCP 代理全部工具**：那样容器里不需要 FUSE，但会丢掉内置 Edit、Read 的语义和 diff 界面。
- **调用系统 ssh**：`~/.ssh/config`、ssh-agent、ProxyJump 都能直接用，几乎所有电脑都自带 ssh。
- **服务端是容器**：Claude 在项目外的读写、WebFetch、MCP 只作用于容器，不作用于宿主机；容器里是 root，私有挂载命名空间不需要额外的提权程序。
- **一个网关、每个服务器用户一个容器**：共用一个容器做不到隔离；每个容器一个端口又要逐个去云防火墙放行。网关用标准 OpenSSH，只依赖它自带的 `authorized_keys` 选项。
- **邀请码分两半**：一次性密钥的转发权限如果写在网关和容器共用的文件里，在容器里也会生效。分开存放后，容器那一半没有任何转发。
- **默认每台电脑一个 Claude 账号和历史档案**：同一个人换电脑的效果和在新电脑上直接装 Claude Code 一样；需要共用时显式用 `--account`、`--profile`。
- **镜像由 CI 构建**：本地构建镜像会临时占用大量构建缓存（见 [CONTRIBUTING.md](../CONTRIBUTING.md#镜像)），服务器只拉取镜像。
- **出网用网络命名空间而不是代理变量**：`HTTPS_PROXY` 拦不住不读它的程序；命名空间里没有别的出口，Mihomo 停止时就是断网。
- **没有外网的网络用 macvlan，不用 bridge**：在 bridge 上（`internal` 的也一样），宿主机总有一个 IPv6 链路本地地址，容器里的 root 打开 IPv6 就能连到宿主机上监听的服务，例如没有认证的代理。没有父网卡的 macvlan 上只有容器，也不用改宿主机的防火墙。
- **自己做续接，不用 tmux 或 mosh**：tmux 只能保住终端，命令和文件通道照样断；mosh 要求开放 UDP 端口，也不承载文件和命令。在 ssh 之上加一层可续接字节流，三种流一起保住，也不用多开端口。
- **会话守护进程放在 rcc-shim 里**：rcc-shim 本来就按版本上传到容器，守护进程跟着它走，不需要改服务端镜像，不同版本的 remote-cc 可以同时连同一个容器。
- **更新推迟到容器空闲，而不是拒绝或强制**：拒绝会让一个一直开着会话的用户挡住整台服务器的更新，强制会打断别人的工作。逐个容器推迟后，空闲的立即更新，忙的在会话结束后几秒内更新。
- **会话授权而不是节点列表**：出口主机只拿到正在启动的会话要用的节点，被撤销的用户和节点在下一轮复查时停止。
- **代替 claude 靠程序名，不靠子命令**：调用 `claude` 的程序多半只让人填一个可执行文件的路径，不能加参数；也不能占用 claude 自己的选项（如 `-p`）。
- **转发同一个端口号，被占用才换**：地址原样有效，不必改写任何东西；只有同一容器里的并行会话撞上时，才改写已知的几处地址。
- **不做电脑上的常驻进程**：它能省掉的只是 ssh 握手和探测，实测 remote-cc 自己的启动约半秒，其余是 Claude Code 经挂载读文件的时间。
- **不改写 stdio MCP 服务器的配置**：Claude Code 本来就经 `CLAUDE_CODE_SHELL_PREFIX` 启动它们，在电脑上运行，缺的只是配置里的 `env`，由 shim 补上。

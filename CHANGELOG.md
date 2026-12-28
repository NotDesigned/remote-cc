# 更新日志

> 读者：升级 remote-cc 的使用者和部署者

0.6.0 及更早的条目是 2026-11-25 根据 git 标签和提交说明补写的；那时的命令名是旧名字，按原样写出。

## 未发布

### 新增

无

### 变更

无

### 移除

无

### 升级步骤

无

## 0.13.1（2026-12-29）

### 新增

无

### 变更

- 修复：`account login --rcb` 登录成功后的几行提示不再一行比一行靠右。

### 移除

无

### 升级步骤

无

## 0.13.0（2026-12-28）

### 新增

- 部署者可以要求所有会话都经出口（`--rcb`）：`remote-cc server require-exit root@<服务器> on`，`remote-cc server user require-exit root@<服务器> <用户名> on|off|default` 给单个用户另外设置。受限用户的容器没有通往外网的路，只剩出口主机的节点，旧版本的 remote-cc 也绕不过去。默认不要求，见 [deploy/README.md](deploy/README.md#必须经出口)。
- 部署者可以规定能启动会话的最低 remote-cc 版本：`remote-cc server require-version root@<服务器> 0.13.0`（`off` 取消，默认不限制）。更旧的 remote-cc 启动会话时显示要执行 `remote-cc update`；正在进行的会话不受影响。见 [deploy/README.md](deploy/README.md#要求电脑上的-remote-cc-更新)。
- remote-cc 启动会话时向服务器报告自己的版本。
- `server user list` 多一列 EXIT REQUIRED，并显示最低版本。
- 服务器要求经出口时，不带 `--rcb` 的会话和登录直接说明要用什么命令，`doctor` 也会提示。

### 变更

无

### 移除

无

### 升级步骤

- 不需要做什么：没有设置 `require-exit` 和 `require-version` 的服务器和以前一样。`require-version` 要先用 `server update` 换上这个版本的镜像才能设置。
- 打开 `require-exit` 之前，先让所有管理员更新 remote-cc：0.12 及更早的版本用 `server user add` 新建的用户不受限制，直到新版本执行一次 `server update`。

## 0.12.0（2026-12-26）

### 新增

无

### 变更

- 修复：Claude 用 `&` 留在后台的程序（例如没有重定向输出的 `npm run dev &`）不再在命令结束约 1 秒后一输出就退出；它一直运行到会话结束。
- 修复：线路慢或停顿时，命令的最后一段输出不再丢失。以前退出码仍是 0，Claude 会把不完整的构建日志或文件列表当成完整的。
- 修复：放弃重连、会话已在服务器上结束或 Claude Code 被强制结束时，remote-cc 会复原终端：光标、按键、鼠标、粘贴模式和主屏幕恢复正常，不用再运行 `reset`。
- 修复：在 kitty、Ghostty、iTerm2、WezTerm 等终端里，断线时按 Ctrl-C 能结束会话；以前没有反应，重连后这些按键还会送给 Claude Code。
- 修复：有大量命令输出等待发送时又断线，或会话刚开始、正在传送较大的文件时断线，remote-cc 会重新连接，不再一直卡住。
- 修复：重连途中网络又断一次时，约 20 秒后就能接上，不再等约 50 秒。
- 修复：关闭终端窗口后，卡住的 Claude Code 最多 70 秒后被强制结束；以前会话会一直留着，还会推迟容器更新。
- 上行较慢时，命令大量输出期间按键不再等好几秒：8 Mbit/s 的线路上，按键回显从约 4 秒降到约 0.5 秒。
- 修复：转发到容器的端口也能连到电脑上只监听 `::1` 的服务（例如 Node 的 `listen(port, "localhost")`），这类 MCP 服务器和编辑器集成恢复可用。
- 修复：连续两次断线后，Claude Code 的界面不再比终端少一行。
- 修复：宿主机断电、网关被强制结束后，网关反复重启、所有用户都连不上。现在它会正常启动；`server update` 也会重建反复退出的网关，不再报告「已是最新」。
- 修复：把服务器用户命名为 `staff`、`users`、`video`、`sudo` 等系统组名时，整个网关失效。现在这些名字可以正常使用；`root` 不能再用作用户名。
- 修复：有容器缺失时 `server update` 没有任何提示就退出，什么也不更新。现在它会把缺失的容器建好。
- 修复：`server update` 等命令执行到一半时你的连接断开，可能留下没有容器的用户，或者没有网关的服务器。现在宿主机上的后台进程会接着做完。宿主机需要有 `flock`（常见的发行版都自带）。
- 修复：用户多的服务器上，出口主机的节点上限被早已没人用的节点占满，新的 `--rcb` 会话一直被拒绝。现在到达上限时停止最久没有会话在用的节点，都在用时才拒绝；移除服务器用户时，他的节点也随之停止。
- 修复：RCB 前面的反向代理返回 403 或 404 页面时，正在运行的 `--rcb` 会话被断网。现在只有 RCB 自己明确回答不再授权时才停止。
- 修复：先执行 `server user remove` 或 `server remove` 保留数据，之后就无法再用 `--purge` 删除。现在可以随时补上 `--purge`；`server remove` 保留数据时，重新执行 `server setup` 会接着用原来的数据目录和设置。数据已经归另一台服务器使用时，`--purge` 会拒绝删除。
- 修复：在已有服务器的宿主机上执行 `server setup --name 新名字`、又没有写 `--install-dir` 时，原来的服务器会被改成新的，用户随后全部断开。现在会拒绝执行，并说明第二个实例需要哪些选项；两个实例也不能再共用同一个数据目录。
- 安全：邀请码里的一次性密钥不能再给自己申请新的邀请码；以前拿到一条用过的邀请码的人可以无限延长对容器 ssh 端口的访问。
- 修复：用过或已撤回的邀请码仍占用「最多 5 条」的名额，一天里装到第六台电脑时发不出邀请码。
- 服务器会记住 `--public-host`，之后的邀请码都用这个地址；`server init` 也可以写这个选项。重复执行 `server setup` 时，没有写出的 `--user` 和 `--image` 保持原来的设置，不会再把你的 `HOST` 换成一个空的 `owner` 用户。
- 修复：`--data` 或 `--install-dir` 末尾带斜杠时，每次更新都重建所有用户的容器，或者拒绝操作自己的容器。已经这样安装的服务器不需要任何操作。不是完整路径的目录、不是主机名的 `--public-host` 现在会被拒绝。
- 修复：宿主机使用 busybox 时，`server update` 显示不出 Claude Code 的版本。

### 移除

无

### 升级步骤

无

## 0.11.0（2026-12-25）

### 新增

无

### 变更

- 修复：同一个项目同时开两个会话时，先开的会话结束后，另一个会话里的项目目录（和 `--add-dir` 的目录）不再消失。以前 Claude 之后写的文件会留在容器里，到不了电脑。容器里的挂载点空目录现在保留。
- 修复：`RCC_HISTORY_MIRROR=1` 只复制对话记录，不再用容器里的项目记忆（`memory/`）覆盖电脑上的；在电脑上接着写过的对话保持原样。
- 修复：项目路径含中文等非 ASCII 字符或很长时，`RCC_HISTORY_MIRROR=1` 不再什么都不复制。
- 修复：几个运行同时结束时，`RCC_HISTORY_MIRROR=1` 的复制不再互相影响，也不再因为另一个会话正在写对话而报失败；每次只传有变化的文件。
- 修复：在终端里运行的会话中，Claude 执行的命令、hooks 和 stdio MCP 服务器不再忽略 SIGINT（bash 的 `trap … INT`、Python 的 `KeyboardInterrupt` 恢复正常）。
- 修复：电脑休眠或换网络后，`account`、`device`、`doctor`、`server` 命令和 `claude --version` 不再因为失效的共用 ssh 连接无声等待约 50 秒，4 秒内改用新连接。
- 安全：`--rcb` 的 `account status`、`login`、`logout`、`setup-token` 不再把会话授权写在 ssh 的命令行里；以前电脑上的其他用户可以用 `ps` 看到它。
- 修复：`--append-system-prompt-file` 的文件可以超过 128 KiB；`--system-prompt-file`、`--settings`、`--agents`、`--mcp-config` 的文件合计可以超过约 768 KiB。
- Windows 上项目目录在网络路径（`\\wsl.localhost\…`、`\\nas\…`）时，启动时直接说明不支持和该怎么做，不再只报 `No such file`。
- 修复：Windows 上在 VS Code 自带终端之外启动时，也能找到打开了这个项目的 VS Code；已经崩溃的编辑器留下的锁文件不再被当成正在运行的编辑器。
- 修复：用 `--add-dir` 加的目录，现在会告诉 Claude 它们是电脑上的目录，可以直接用文件工具读写。
- 修复：名字里有中文时，`rcb profiles`、`account list` 等列表的列不再错位。

### 移除

无

### 升级步骤

无

## 0.10.0（2026-12-23）

### 新增

- Claude 的 Bash 命令因为用到容器配置目录里的文件（skills、插件等）而失败时，多输出一行，说明命令在电脑上执行、文件在服务器上、要用 Read 打开。
- `remote-cc help <命令>` 列出每个选项、参数和环境变量的含义。

### 变更

安全：

- 容器里的输出不再可能在宿主机上被当作命令执行。宿主机的 `sh` 是 bash 时，服务器用户原来可以借此取得宿主机的 root。
- 一次性邀请码只能登记一台设备。以前提前连上并保持连接，可以在它用过、撤销或过期之后再登记一把公钥。
- Claude Code 2.1.355 自带的 rm 检查（拒绝删除主目录、系统目录等）在远程会话里没有起作用，现在在电脑上同样生效（Windows 除外）。
- 会话日志隐去更多密码和令牌。

会话：

- 用 `-- remote-control` 启动的会话现在也会告诉 Claude 命令和文件各在哪台机器上。以前这些会话没有这段说明，Claude 会用 Bash 去读容器里的 skill 和插件文件，得到 `Permission denied`。
- Bash 命令里放到后台的进程（`&`）不再随这条命令结束（Linux、macOS），会话结束时才结束。
- `--rcb` 会话因出口变化重新启动时，不再丢失标准输入（`claude -p` 收不到提示）。
- 服务器更新替换容器期间按 Ctrl-C 有反应；命令不读标准输入时，中断信号也能送到；会话结束的瞬间有命令到达时，remote-cc 不再崩溃；`RCC_HISTORY_MIRROR` 写不进本地时不再卡住。

命令：

- 各个列表的格式统一，错误提示里的命令可以直接复制执行。
- `device invite --ttl` 超过 168h 时报错，不再悄悄缩短；`version --check` 查不到最新版本时报错；server 命令拒绝对它不起作用的选项（例如 `server update --data`），以前是忽略。

服务器：

- 同一台服务器上的管理命令会排队。以前两个管理员同时加用户，可能丢掉其中一个。
- `server update` 重建失败或中途断开后，再执行一次会接着做，以前可能误报已是最新。取不到 `--image` 指定的镜像时什么都不改。一个没有响应的容器不再卡住整台服务器的更新。
- 对已有用户执行 `server user add`、重复执行 `server setup`，不再断开正在进行的会话；`server setup` 没有写出的端口、监听地址、名字和数据目录保持原样。
- `server remove`（包括 `--purge`）只删除 remote-cc 创建的内容，目录里的其他文件保留。
- `server migrate` 在连接断开时也能自动回滚，备份文件不会被宿主机上的其他账号读到。
- 出口主机：第一次启动失败的节点会自动重试；RCB 响应慢时，新用户仍能连上出口主机。
- 安装脚本没有下载完整时不再执行。

### 移除

无

### 升级步骤

1. 电脑上执行 `remote-cc update`，再重新启动正在运行的会话（包括 `remote-control`）。
2. 部署者用更新后的 remote-cc 执行 `remote-cc server update`，邀请码的修复在新镜像里。

## 0.9.2（2026-12-22）

### 新增

无

### 变更

- 服务端镜像里的 Claude Code 固定为 2.1.355（以前是构建镜像时的 stable）。它带来 Claude Opus 5.6 和 Sonnet 5.6，在多数套餐上是新的默认模型，effort 默认从 medium 开始；要继续用 Opus 5.5，执行 `/model claude-opus-5-5`。它还修复了 sshfs 上保存失败时文件被清空或损坏的问题。

### 移除

无

### 升级步骤

部署者执行 `remote-cc server update`。电脑上的客户端不用更新。

## 0.9.1（2026-12-18）

### 新增

无

### 变更

- `account login --rcb` 又能在 remote-claude-browser 里自动打开登录页了。Claude Code 2.1.352 起默认打印不带 state 的短登录链接，remote-cc 认不出，提示「could not find the sign-in link」，只能手动打开链接、粘贴授权码。现在登录时让 Claude Code 打印完整链接（`CLAUDE_CODE_FULL_SIGN_IN_LINK=1`），并直接读取它给链接加的终端超链接（OSC 8）里的地址，所以链接下一行紧跟着「Paste code here」时，也不会被当成链接折行的一部分接上。如果仍然只看到短链接，提示会说明原因。

### 移除

无

### 升级步骤

更新电脑上的 remote-cc 客户端即可，服务器和 remote-claude-browser 不用改。

## 0.9.0（2026-12-16）

### 新增

- remote-cc 可以当作 `claude` 命令，给原本调用 `claude` 的程序用（Python 的 `claude-agent-sdk`、TypeScript 的 `@anthropic-ai/claude-agent-sdk`、编辑器插件、脚本）：`remote-cc claude install` 放一个 `claude`，在用 `remote-cc host use <服务器>-cc`（或 `rcb use`）记住了服务器的目录里，它在那个容器里运行 Claude Code，参数、stdin、stdout、stderr、退出码和信号原样传递；其他目录里运行电脑上原有的 `claude`。见 [docs/usage.md](docs/usage.md#claude)。
- `remote-cc host use [--account NAME] [--profile NAME] <服务器>-cc`：把服务器（以及 Claude 账号和历史档案）记在当前目录上，之后在这个目录和子目录里直接运行 `remote-cc`；`host use --clear` 忘掉当前目录记住的服务器或浏览器配置。
- 当作 `claude` 时的环境变量：`RCC_HOST`、`RCC_RCB`、`RCC_PROFILE`（和已有的 `RCC_ACCOUNT`、`RCC_PROMPT`）、`RCC_FORWARD_AUTH=1`（带上 `ANTHROPIC_API_KEY`、`ANTHROPIC_BASE_URL` 这类凭据和接口地址，`--rcb` 时不带）、`RCC_HISTORY_MIRROR=1`（结束后把对话记录复制到电脑上 Claude Code 的 `projects` 目录）、`RCC_REAL_CLAUDE`、`RCC_VERBOSE=1`。
- 端口转发：Claude Code 要连电脑 localhost 上的端口时（带过去的 `ANTHROPIC_BASE_URL`、`--mcp-config` 里 http 类 MCP 服务器的地址、电脑上 `~/.claude/ide` 里编辑器的锁文件），会话把它转到容器里，编辑器集成因此也能用。`--rcb` 会话不转发。
- `--` 后的参数里写的电脑上的文件和目录能用了：`--settings`、`--agents`、`--mcp-config`、`--system-prompt-file`、`--append-system-prompt-file` 的文件由 remote-cc 读出来交过去，`--add-dir`、`--plugin-dir` 的目录挂载到容器里相同的路径。以前项目目录以外的这些路径在容器里找不到。

### 变更

- 电脑上的 stdin 或 stdout 不是终端时（管道、重定向、别的程序调用），Claude Code 不再在伪终端里运行：stdout 和 stderr 分开、字节不变（以前合在一起，换行变成 CRLF），stdin 的结束传过去，Ctrl-C 和 `kill` 的信号转给它，stdout 的读者提前退出时 Claude Code 的 stdout 也关闭。在终端里使用不受影响。
- stdio MCP 服务器配置里的 `env` 现在带到电脑上。当前的 Claude Code 经 `CLAUDE_CODE_SHELL_PREFIX` 启动这些服务器，它们本来就在电脑上运行，但以前这些变量带不过去。文档里「MCP 服务器（stdio）在容器里」改为在电脑上，追加给 Claude 的说明和 `remote-cc doctor` 也这样写。
- 会话正常结束后不再多执行一次清理用的 ssh 调用，结束得更快。
- 每个会话的 `ide` 目录（账号配置目录下）是这个会话自己的，看不到别的会话的编辑器锁文件。
- 项目目录不能盖住容器的系统目录、home、remote-cc 的缓存目录或 claude 所在的目录（例如在 `/` 或容器的 home 里启动会话），以前会让会话坏掉，现在直接报错。
- `remote-cc host list` 的标注也认 `host use`。

### 移除

无

### 升级步骤

- 电脑上 `remote-cc update`：服务器一侧的会话守护进程由电脑上传，之后开始的会话就用新版本，服务器不用更新。
- 要给别的程序用：在项目目录执行 `remote-cc host use <服务器>-cc`（或已有的 `rcb use`），再执行 `remote-cc claude install`，把它打印的路径交给程序，见 [docs/usage.md](docs/usage.md#claude)。

## 0.8.6（2026-12-05）

### 新增

无

### 变更

- 修复提示文字：`server update --all` 有服务器失败时，结尾一行不再说「有会话的服务器被跳过」（从 0.8.4 起有会话也照常更新），只报失败的数量，每台的原因见上面的汇总。`server list` 和 `server update --all` 在还没有记住服务器时，提示里补上了 `server init`。
- `server setup --key` 和 `server user add --key` 读公钥文件的规则统一：只取公钥行，跳过以 `#` 开头的注释行（以前 `server setup` 不跳过注释行）。
- 修复：一台新电脑上第一次同时开始两个会话（或者一个会话和一条 `account` 命令）时，可能各自生成一个不同的历史档案名，其中一个会话的历史和默认账号之后就找不到了。现在第一次生成时加锁，`<用户配置目录>/rcc/` 里因此多一个 `profile.lock` 文件，和 remote-cc 其他文件的锁一样。已有的历史档案名不变。
- 性能：会话读写大文件、命令输出很多时，电脑和服务器上占用的 CPU 和内存更少。会话连接的发送和接收缓冲区以前每次追加放不下时都复制全部排队的数据，现在平均每个字节只搬动一次，收发的每一块也不再各自分配内存。本地基准测试（`internal/session` 的 `BenchmarkStreamThroughput`）中，单个流的吞吐量从约 750 MB/s 提高到约 1550 MB/s，每写 32 KiB 分配的内存从约 390 KB 降到约 80 KB；单程延迟 25 ms 时吞吐量受流量窗口限制、基本不变，分配的内存从约 450 KB 降到约 110 KB。
- 修复：用户容器每次启动都在容器日志里写一行 `remote-cc: no authorized keys`，其实这个用户的公钥在宿主机挂进容器的公钥文件里，登录一切正常。现在只有单容器部署才检查这一点。
- 内部整理：电脑一侧、会话连接、服务器管理和出口主机的代码按主题拆分，去掉重复和没有用到的代码。除了本节列出的修复和性能改进，命令、参数、默认值和与旧版本的兼容都不变。

### 移除

- 出口主机 `rcc-egress` 的参数 `--nodes-file`（以及对应的环境变量）：这是没有写进文档、只供测试的静态节点列表。出口主机的节点只来自 RCB 兑换的会话授权，`server egress` 部署的出口主机本来就是这样。
- 服务器上等用户容器没有会话后再重建它的后台任务的环境变量 `EVERY`（轮询间隔）：没有写进文档，remote-cc 从不设置它。间隔固定为 5 秒，和原来的默认值相同。
- `deploy/.env.example`：它描述的是不再支持的单容器部署，`server setup` 会自己写好所有 `.env`。

### 升级步骤

- 电脑上 `remote-cc update`：服务器一侧的会话守护进程由电脑上传，之后开始的会话就用新版本。
- 容器日志的修复随新的服务器镜像生效：新版本发布后执行 `remote-cc server update`。其余改动服务器不用更新。

## 0.8.5（2026-12-02）

### 新增

- `remote-cc doctor`：显示 Claude Code、用户级配置、命令、hooks、statusLine 分别在哪里，并检查账号的 `settings.json` 和项目的 `.claude/settings*.json`，statusLine 或 hooks 的命令写了容器里的路径（电脑上没有）或 `$CLAUDE_CONFIG_DIR` 时给出警告。见 [docs/usage.md](docs/usage.md#在哪里执行)。
- 环境变量 `RCC_PROMPT=0`，和 `--no-prompt` 一样不追加说明。

### 变更

- 追加给 Claude 的说明多了几点：hooks、statusLine 和 `!` 命令也在电脑上执行，脚本路径必须是电脑上的路径；用户级配置（`settings.json`、`CLAUDE.md`、skills 等）在容器里账号的配置目录，电脑上的 `~/.claude` 不读取。以前 Claude 会把全局规则写到电脑上的 `~/.claude` 或容器的 `~/.claude`，都不生效，statusLine 也会配成容器里的脚本。
- 用命名账号或这台电脑自己的账号时，会话里容器的 `~/.claude` 就是账号的配置目录（只在这个会话的挂载命名空间里；容器里真正的 `~/.claude` 原样保留）。在会话里写进 `~/.claude` 的设置、skills 因此会生效。
- 账号目录里共用项的链接改为经过 `~/.local/share/rcc/shared/claude`，会话开始时自动改过来。
- `--` 后第一个参数是提示词而不是 claude 的子命令时（例如 `-- "修一下构建"`），以前不追加说明，现在追加。

### 移除

无

### 升级步骤

- 使用者的电脑 `remote-cc update` 即可，服务器不用更新。

## 0.8.4（2026-11-27）

### 新增

- `server user list` 新增 UPDATE 列，显示哪个用户的容器在等待更新；出口主机在等待时多一行说明。

### 变更

- `server update` 不再因为有会话而拒绝执行（以前退出码 5），也不断开会话。网关照常重建，经过它的会话几秒内自动连上新网关。有会话的用户容器先写好新的配置、标为待更新，命令照常成功并列出这些用户；这个用户的会话全部结束后几秒内，宿主机上的后台进程自动重建容器。出口主机只在有 `--rcb` 会话时推迟。`--force` 仍然立即重建全部容器并断开会话。详见 [deploy/README.md](deploy/README.md#更新)。
- 容器在等待更新时，开始会话会提示一行；恰好在容器更换的那几秒里开始的会话，等新容器起来后自动在上面启动，不再报错。
- `server egress` 给有会话的容器补挂 socket 时，也改为等会话结束后自动完成，不用再手动 `server update`。
- `server user rebuild` 不加 `--force` 时，和会话启动之间加了锁，不会在会话刚开始的那一刻重建容器；它也完成等待中的更新。
- 修复：`server update --image` 没有效果，网关和用户容器仍用原来的镜像。

### 移除

无

### 升级步骤

- 在部署者的电脑上 `remote-cc update`，再执行一次 `remote-cc server update`。服务器镜像不用换。
- 使用者的电脑也建议 `remote-cc update`：旧版本恰好在容器更换的那几秒里开始会话时会启动失败，重试即可。

## 0.8.3（2026-11-27）

### 新增

无

### 变更

- 修复：每次断线重连后，屏幕上都会多留一份 Claude Code 界面的旧画面（例如 `remote-control` 的状态框重复十几遍）。以前重连提示带换行、守护进程又把终端宽度改一下再改回来逼界面重画，而界面按上次输出的行数擦除旧画面，行数对不上就留下旧画面。现在字节流原样续上，短暂断线什么都不显示、不重画；断线超过 1 秒才在光标所在的行显示一行状态（不换行），恢复后擦掉它，再只临时改一下高度让界面重画。
- 断线后立即重连第一次（以前先等 1 秒）；电脑的网络地址变化（换 Wi-Fi、开关 VPN）或者睡眠醒来时，立即探测连接，5 秒没有回应就重连，不再等 15 秒；重连时先结束已经失效的共享 ssh 连接，第一次重连不再在它上面白等约 20 秒。
- 电脑负载很高、remote-cc 一时没跑上时，不再把这段时间误判为对方沉默而断开重连。
- 丢包严重的线路上不再频繁断线重连：15 秒收不到数据时不再断开，而是另建一条新连接，守护进程在新连接上回答后无声地接替旧连接；旧连接在此之前照常使用，TCP 重传恢复后直接接着用。45 秒没有任何数据才判定断线（以前 15 秒），ssh 自己的保活也放宽到约 50 秒（以前约 15 秒）。启动时复用的 ssh 连接没有及时回应，也只让它不再接受新调用，不再结束它，同一台服务器上的其他会话不受影响。
- 启动更快：会话直接在探测用的 ssh 会话上启动，不再另开 ssh 通道（Windows 上少建一条 ssh 连接）。经网关、往返 50 ms 时，到出现界面的时间从 1.71 秒降到 1.63 秒（复用已有 ssh 连接时从 0.64 秒降到 0.54 秒）。
- 复用的 ssh 连接已经失效（电脑睡眠或换了网络之后）时，启动不再卡约 20 秒：4 秒内没有回应就重新连接，实测从 20.8 秒降到约 6 秒。
- Glob、Grep 搜索项目目录时改用电脑上的 ripgrep，在电脑上搜索：以前容器里的 rg 经 sshfs 逐个目录、逐个文件读，每次都要一个网络往返。2000 个文件的项目，网络往返 100 ms 时，一次 Grep 从 63 秒降到 0.11 秒，一次 Glob 从 24 秒降到 0.11 秒（往返 30 ms 时从 15 秒、5 秒降到 0.04 秒）。项目目录以外的搜索、单个文件的搜索仍在容器里执行；电脑上没有 `rg` 时整个会话都在容器里搜索，结果不变，只是慢。不在 git 仓库里时的 `@` 文件补全也一样变快。Claude Code 原生版默认不提供这两个工具（用 Bash 里的 `grep`、`find`，本来就在电脑上执行），需要时在 `--` 后加 `--allowedTools Glob,Grep`。详见 [docs/architecture.md](docs/architecture.md#命令通道)。

### 移除

无

### 升级步骤

- 在每台电脑上 `remote-cc update`，并建议装上 ripgrep（`brew install ripgrep`、`apt install ripgrep`、`winget install BurntSushi.ripgrep.MSVC`）。
- 服务器不用更新：会话守护进程由电脑上的 remote-cc 每次连接时带过去，电脑更新后新开的会话就用上重连的修复。

## 0.8.2（2026-11-27）

### 新增

无

### 变更

- 按键回显和文件读写快了一倍多：网络往返 50 ms 时，一次按键从按下到显示从 144 ms 降到 51 ms。以前每收到一段数据就立刻单独回一个确认小包，回复要排在它后面再等一个往返（ssh 对非终端会话没有关闭 Nagle）；现在确认搭在回复里一起发，最多 200 ms 后单独发。每条消息（终端、文件、命令）也改为一次写出，不再拆成几个小包。
- 大量数据传输快了约 6 倍：网络往返 50 ms 时，16 MiB 的命令输出从 4.8 秒降到 0.8 秒（以前每传 512 KiB 就要停下来等对方确认）。传输期间按键回显仍然只需一个往返。

### 移除

无

### 升级步骤

- 在每台电脑上 `remote-cc update`。服务器不用更新：容器里的程序由电脑上的 remote-cc 按版本自动上传。

## 0.8.1（2026-11-26）

### 新增

无

### 变更

- 安全修复：服务器用户在自己的容器里是 root，能在挂进容器的宿主机目录（公钥目录、`/root`、`/etc/ssh/keys`）里放符号链接，让以宿主机 root 运行的 `server user add`、`server user invite`、`server user config`、`server user list` 写入、改权限或读出宿主机上的任意文件。现在这些目录里的文件只在对应的容器里经 `docker exec` 读写，宿主机只创建挂载点本身；网关的用户名单改为整体替换，只接受合法的用户名。`server user invite` 和 `server user config` 遇到停止的容器会先启动它。邀请码的过期时间改用容器里的时钟（sshd 按它判断）。
- 安全修复：`device join` 以前只检查邀请码里的用户名。伪造的邀请码能经主机名里的换行往 ssh 配置里写入 `ProxyCommand`（加入时就会执行，并留在 `~/.ssh/remote-cc/config` 里），经主机公钥里的换行往 `known_hosts` 写入 `@cert-authority`，或经 id 指定临时文件的路径。现在邀请码的每一项都要通过检查：主机名或 IP、端口范围、能解析的单行主机公钥、16 位十六进制 id、一把能解析的私钥、别名和过期时间；`server setup` 写 ssh 配置前也同样检查服务器的回答。加入时只在一个单独的 `known_hosts` 里信任邀请码的主机公钥，成功后才写进 `~/.ssh/known_hosts`。
- 安全修复：`rcb login` 和 `server egress` 不再接受 `http://` 的 RCB 地址（令牌会明文传输），`localhost` 和回环地址除外；以前存下的 `http://` 地址要用 `https://` 重新 `rcb login`。也不再跟随转到 `http://` 的重定向。
- 安全加固：用户容器去掉了用不到的 `NET_RAW` 和 `MKNOD` 权限。为什么还需要 `CAP_SYS_ADMIN`、`/dev/fuse` 和关闭 AppArmor，以及这对隔离意味着什么，见 [docs/architecture.md](docs/architecture.md#安全模型)。
- 修复：宿主机的 sudo 需要密码而密码输错时，sudo 会把 `server egress` 的主机令牌当成下一次密码读走。现在密码经 `SUDO_ASKPASS` 交给 sudo，输错时什么都不执行，并提示「wrong sudo password」。
- 修复：会话的第一次连接在恢复数据流之前断开时，之后的重连永远等不到会话；在重连成功的一瞬间按 Ctrl-C，键盘输入会再也到不了 Claude Code。
- 修复：重新 `device join` 或 `server setup` 写入某个主机的指纹时，替换它以前的指纹（以前旧指纹继续被信任）；`server remove` 同时删除电脑上指向这台服务器的 `HOST` 条目和主机指纹；重新配置 `HOST`、或用 `device remove --force` 删除这台电脑的密钥后，结束仍在复用的 ssh 连接。
- 修复：`~/.ssh/config`、`~/.ssh/remote-cc/config`、`known_hosts`、`rcb.json`、`rcb-dirs.json` 和 `servers.json` 改为加锁、写完整的临时文件再改名替换，几个 remote-cc 同时运行时不再互相覆盖；`rcb-dirs.json` 损坏时不再被当成空文件覆盖，`rcb use` 会报错并留一份副本。
- 会话日志 `last.log` 只有自己能读（权限 0600），命令里 `token=`、`password=` 之类后面的值和常见的密钥被略去；Windows 上同时运行两个会话时，后开的那个写自己的日志，不再清空前一个的。
- `server user invite --ttl` 最长 30 天；`server user rebuild` 检查用户名。
- 会话开始时清理残留运行目录、管理命令统计活动会话时，进程号要属于这个会话的守护进程才算数（重启后进程号会被复用）。
- 管理命令的脚本改为经 stdin 发给服务器，不再受 Windows 命令行长度的限制。

### 移除

无

### 升级步骤

- `remote-cc server update <服务器>`：用户容器按新的 compose 文件重建（去掉 `NET_RAW`、`MKNOD`），有会话时会拒绝，等会话结束或加 `--force`。
- 用 `http://` 地址连接过 RCB 的电脑：用 `https://` 地址重新 `remote-cc rcb login`。

## 0.8.0（2026-11-25）

### 新增

- `remote-cc server user rebuild SERVER NAME`：重建一个服务器用户的容器，数据、Claude 登录、密钥和设置都保留；有会话时拒绝，除非 `--force`。
- 选配置更省事：`--rcb` 和 `rcb use` 接受 `rcb profiles` 里的序号（这个列表多了「#」一列），以及配置 id、名称或 Claude 邮箱中任意一段，只要只有一个配置含有它；`rcb use` 不写配置时列出全部配置让你选；在用 `rcb use` 记过的目录里，`account login` 等账号命令不写 `--rcb` 和服务器也会用这个目录的配置。
- `remote-cc host list`：列出这台电脑上的容器别名（`HOST`），以及各自的服务器地址和服务器用户；标出当前目录用 `rcb use` 记住的那一个。

### 变更

- 修复：Windows 上 `server update`、`server setup`、`server migrate`、`server egress` 等管理命令报「The filename or extension is too long」。发给服务器的长脚本改为压缩后传送，服务器需要有 `gzip`。

### 移除

无

### 升级步骤

无

## 0.7.0（2026-11-25）

### 新增

- `remote-cc help <命令>`（或任何命令后加 `-h`）显示这条命令的全部选项；`remote-cc help` 是按用途分组的总览。
- 只输入一组命令的名词（`remote-cc server`、`server user`、`account`、`device`、`rcb`）时，列出这一组的子命令。
- 断线不再结束会话：网络中断后 remote-cc 自动重连（Ctrl-C 放弃），容器里的 Claude Code 不受影响，断线时正在执行的命令和文件读写在重连后接着完成。服务器保留断线的会话 10 分钟。见 [docs/usage.md](docs/usage.md#断线)。
- 断线在 15 秒内发现（以前约 45 秒），也能发现服务器被冻结、连接却没断开的情况。
- 文档按读者重新整理（`docs/usage.md`、`deploy/README.md`、`docs/architecture.md`、`CONTRIBUTING.md`），`docs/DESIGN.md` 拆分进 `docs/architecture.md` 和 `docs/records/`；新增文档检查 `go test ./internal/docs`。

### 变更

- 帮助里区分两种主机：`HOST` 是你的容器（`server setup` 或 `device join` 写好的 ssh 别名），`SERVER` 是 Docker 宿主机（root 或 sudo 账号）。
- 启动更快：到同一台服务器的 ssh 连接在最后一次使用后保留 10 分钟，之后的会话和 `account`、`device` 命令不用重新握手；会话只用两次 ssh 调用（以前四次，Windows 上每次都要重新连接）；电脑上的检查、`--rcb` 的会话授权和探测同时进行；rcc-shim 压缩后上传。
- 会话在服务器上由一个守护进程运行（随 rcc-shim 上传，不需要更新服务端镜像）；Claude Code 的终端、文件和命令走同一条 ssh 通道，不再用 `ssh -t` 和 `-R` 反向转发。
- 每条命令只接受自己的选项。以前被悄悄忽略的选项现在会报错，例如 `server remove --install-docker`、`device list -p 2222`、`version --bogus`。命令行写错时退出码为 2，并打印这条命令的用法。

### 移除

- 旧命令名不再可用，统一为「名词 动词」。用旧名字时报错并给出新名字（退出码 2）：

  | 旧名字 | 新名字 |
  | --- | --- |
  | `setup-server` | `server setup` |
  | `update-server` | `server update` |
  | `remove-server` | `server remove` |
  | `servers` | `server list` |
  | `login` / `logout` / `status` / `setup-token` / `token` | `account login` / `account logout` / `account status` / `account setup-token` / `account token` |
  | `accounts` | `account list` |
  | `join` | `device join` |
  | `user add` / `user invite` / `user list` / `user config` / `user remove` | `server user add` / `server user invite` / `server user list` / `server user config` / `server user remove` |

- `account list` 不再接受 `--account` 和 `--rcb`（它列出所有账号，这两个选项本来就不起作用）。

### 升级步骤

- 把脚本、别名和文档里的旧命令名按上表换成新名字。服务器不需要操作。
- 本版本和旧版本的 remote-cc 可以同时连同一个容器；旧版本的会话不受影响。
- 和 RCB 一起升级：RCB 配置卡片上的首次登录提示从下一个 RCB 版本起才是 `account login --rcb`，旧版 RCB 提示的 `login --rcb` 在本版本会报错（报错里会给出新名字）。

## 0.6.0（2026-11-25）

### 新增

- `--rcb <配置>`：以 RCB 浏览器配置的身份运行 Claude Code，用它的 Claude 账号，全部流量经它的节点出去。新增 `rcb login`、`rcb profiles`、`rcb use`、`rcb logout`。
- `server egress`：在服务器上部署出口主机（新镜像 `remote-cc-egress`），由 RCB 管理员批准。
- `login --rcb`：在该配置的浏览器里一键登录 Claude Code，手动粘贴仍然可用。

### 变更

- `update-server` 同时更新出口主机，并检查、修正每个容器到出口主机的挂载。

### 移除

无

### 升级步骤

- 对每台服务器执行一次 `update-server`，给容器加上出口主机的挂载；之后才能部署出口主机、使用 `--rcb`。
- 需要支持 remote-cc 接口的 RCB 版本，见 [RCB：兼容版本](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#compatibility)。

## 0.5.4 及更早

- [0.5.0 至 0.5.4 的更新日志](docs/records/2026-12-22-0.5.0-至-0.5.4-的更新日志.md)
- [0.1.0 至 0.4.1 的更新日志](docs/records/2026-11-27-0.1.0-至-0.4.1-的更新日志.md)。

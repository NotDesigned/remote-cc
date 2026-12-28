# 使用

> 读者：在自己电脑上用 remote-cc 的使用者

本文假设你的电脑已经装好 remote-cc（见 [README](../README.md#安装)），并且已经是某台服务器的服务器用户：自己部署了服务器，或者用部署者发来的邀请码执行过 `remote-cc device join`。

每条命令的全部选项以 `remote-cc help <命令>` 为准（例如 `remote-cc help account login`），任何命令后加 `-h` 也可以；`remote-cc help` 列出所有命令。本文只给常用的例子。

## 两种主机

命令里出现两种主机，不要混用：

- **容器**（命令里写作 `HOST`）：`server setup` 或 `device join` 在你电脑上写好的 ssh 别名，经服务器的网关进入你自己的容器。别名默认是服务器主机名的第一段加 `-cc`，下文写作 `<服务器>-cc`。会话、`account …`、`device …` 都用它。
- **宿主机**（命令里写作 `SERVER`）：服务器本身，以 root 或有 sudo 的账号连接，例如 `root@<服务器>`。只有 `server …` 管理命令用它，见 [deploy/README.md](../deploy/README.md)。

`remote-cc host list` 列出这台电脑上的所有容器别名，以及各自的服务器地址和服务器用户；当前目录用 `host use` 或 `rcb use` 记住了哪一个，也会标出来。

## 会话

```sh
cd ~/proj && remote-cc <服务器>-cc               # 在当前目录启动 Claude Code
remote-cc <服务器>-cc ~/proj                     # 指定项目目录
remote-cc <服务器>-cc -- --continue              # 继续这个目录上次的对话（--resume 选择历史对话）
remote-cc <服务器>-cc -- remote-control          # -- 后面的参数原样交给 claude
remote-cc <服务器>-cc -- -w feature-x            # 在新的 git worktree 里工作
remote-cc <服务器>-cc -- --dangerously-skip-permissions
remote-cc -p 2222 -i ~/.ssh/key root@<服务器> .  # 不用 ssh 别名，直接写 ssh 参数
remote-cc -v <服务器>-cc                         # 显示过程；-vv、-vvv、-vvvv 同时让 ssh 输出调试信息
```

- Claude Code 的 Bash 命令在你的电脑上执行，用的是电脑上的 shell 和环境；Read、Edit、Glob、Grep 等文件工具读写的是电脑上的项目目录。项目目录以外的路径指向容器里的文件。
- Glob、Grep 搜索项目目录时，用电脑上的 ripgrep（`rg`）在电脑上搜索，和本地一样快；电脑上没有 `rg` 时改在容器里经网络逐个读文件，大仓库要几十秒。所以建议在电脑上装 ripgrep（`brew install ripgrep`、`apt install ripgrep`、`winget install BurntSushi.ripgrep.MSVC`）。Claude Code 原生版默认不提供这两个工具（它用 Bash 里的 `grep`、`find`，同样在电脑上执行），需要时在 `--` 后加 `--allowedTools Glob,Grep`。
- remote-cc 会给 Claude 追加一段说明（`--append-system-prompt`，加不加 `-p` 都一样），告诉它下文「在哪里执行」里的要点：命令、hooks 和 statusLine 在哪台电脑、什么系统和 shell 上执行，项目目录内外的文件分别在哪里，用户级配置在容器里的哪个目录。`--no-prompt` 或环境变量 `RCC_PROMPT=0` 关闭这段说明。你自己传的 `--append-system-prompt` 接在它后面（Claude Code 只认最后一个，所以合成一个）；`--` 后第一个参数是 `remote-control` 这类子命令时，说明改放在这个会话看到的 `/etc/claude-code/CLAUDE.md` 里，`remote-control` 启动的每个会话都能读到。
- 容器里是 root。remote-cc 默认给 claude 设置 `IS_SANDBOX=1`，所以 `--dangerously-skip-permissions` 可用；`--no-is-sandbox` 关闭。
- Windows 上命令在 Git for Windows 的 bash 里执行。remote-cc 启动前会先在电脑的 shell 里试跑一条命令，失败就停下并显示原因；可以用环境变量 `RCC_SHELL` 指定 bash 的路径。项目目录要在一个盘符下：网络共享（`\\nas\share`）先映射成盘符，WSL 里的项目在 WSL 里运行 remote-cc。
- 会话结束时，remote-cc 在电脑上启动的命令（包括后台命令）都会被结束，容器里的挂载也会卸载。关闭终端窗口时同样如此。remote-cc 被 `kill -9` 时，电脑上的命令立即结束，容器里的 Claude Code 在 10 分钟后结束。
- 同一台服务器 10 分钟内再次启动（会话或 `account`、`device` 命令）会复用上一次的 ssh 连接，不用重新握手。Windows 上没有这一项。
- 电脑上的 stdin 或 stdout 不是终端时（例如 `remote-cc <服务器>-cc -- -p "总结" < notes.txt | jq`），Claude Code 不在伪终端里运行：stdin、stdout、stderr 原样传过去，stdin 的结束也传过去，退出码相同，Ctrl-C 和 `kill` 发出的信号转给它。stdout 的读者提前退出时（如 `| head -1`），Claude Code 的 stdout 也随之关闭，和在本地一样。
- `--` 后的参数里写的文件和目录是电脑上的：`--settings`、`--agents`、`--mcp-config`、`--system-prompt-file`、`--append-system-prompt-file` 的文件由 remote-cc 读出来交给容器里的 Claude Code；`--add-dir`、`--plugin-dir` 的目录像项目目录一样挂载到容器里相同的路径。电脑上没有的路径原样交过去。

### 在哪里执行

Claude Code 本身跑在容器里，但它的命令和项目文件在你的电脑上：

| 什么 | 在哪里 |
| --- | --- |
| Claude Code 本身 | 容器 |
| 用户级配置：`settings.json`、`CLAUDE.md`、skills、agents、commands、output-styles | 容器里账号的配置目录（`CLAUDE_CONFIG_DIR`，见下文「Claude 账号」）；会话里容器的 `~/.claude` 就是这个目录 |
| 电脑上的 `~/.claude` | 会话不读取 |
| Bash 工具、hooks、statusLine 命令、`!` 命令 | 电脑，在同一个项目路径里 |
| Claude Code 自己调用的 git（作用在项目内） | 电脑；`--remote-git` 时在容器 |
| Glob、Grep 搜索项目目录用的 `rg` | 电脑；电脑上没有 `rg` 时在容器 |
| MCP 服务器（stdio，Claude Code 经命令通道启动它们；配置里的 `env` 一起带过去） | 电脑 |
| MCP 服务器（http、sse）、插件的安装和插件市场的 git、WebFetch | 容器（地址在电脑的 localhost 上时见下文「当作 claude 命令使用」） |
| Read、Edit、Write 等文件工具，项目目录内 | 电脑上的文件（经挂载） |
| 文件工具，项目目录外 | 容器里的文件 |

- 要改 Claude 的全局规则、skills 或设置，改容器里账号的配置目录，不要改电脑上的 `~/.claude`。会话里容器的 `~/.claude` 就是这个目录，所以也可以让 Claude 直接写进 `~/.claude`；少数情况例外，见 [docs/architecture.md](architecture.md#claude-账号和历史档案)。
- hooks 和 statusLine 的命令在电脑上执行，命令里写的脚本路径必须是电脑上的路径（例如放在项目目录里，用 `$CLAUDE_PROJECT_DIR/.claude/hooks/x.sh`），不能是容器里的路径；命令里的 `$CLAUDE_CONFIG_DIR` 在电脑上也是容器的路径，用不了。
- `remote-cc doctor <服务器>-cc [项目目录]` 显示上面这些在你的账号下的实际位置，并检查账号的 `settings.json` 和项目的 `.claude/settings.json`、`.claude/settings.local.json`：statusLine 或 hooks 的命令写了容器里的路径（例如 `/root/…`、账号配置目录下的脚本），而电脑上没有这个文件时给出警告。电脑上存在的路径不报。

### 断线

网络中断（换网络、电脑休眠、信号不好）时会话不会结束。15 秒收不到服务器的任何数据时，remote-cc 另建一条连接，接上后无声地换过去；原来的连接如果先恢复（丢包严重的线路上常有这种停顿），就接着用。20 秒仍然没有接上，或者连接确实断了（换网络、休眠醒来时 5 秒内就能发现）、1 秒内没有重连上，就在光标所在的行显示一行状态，例如 `rcc: connection lost; reconnecting … (typing is kept; Ctrl-C ends the session)`，并自动重新连接：

- 重连后一切接着进行：容器里的 Claude Code 没有被打断，断线时正在执行的命令照常完成，断线期间输入的内容也会送到。显示过上面这行时，界面会重画一次。
- 按 Ctrl-C 放弃重连，remote-cc 退出。
- 10 分钟内没有重连上，容器里的会话结束。这之后可以重新启动，用 `-- --continue` 接着这个目录上次的对话。

### git

Claude Code 自己调用的 git（判断仓库、读状态、`-w`/`--worktree` 建 worktree 等）也在你的电脑上执行，用的是电脑上的 git、配置、凭据和 hooks，速度和本地一样。worktree 建在电脑上的 `<项目>/.claude/worktrees/<名字>`。作用在项目目录以外的 git 调用（例如插件市场）在容器里执行。加 `--remote-git` 可以让 Claude Code 自己的 git 调用全部改回在容器里执行。

<a id="claude"></a>

## 当作 claude 命令使用

原本调用 `claude` 的程序（Python 的 `claude-agent-sdk`、TypeScript 的 `@anthropic-ai/claude-agent-sdk`、编辑器插件、脚本、自动化工具）也可以改为经 remote-cc 在容器里运行 Claude Code。先在项目目录记住服务器，再装一个 `claude` 命令，让程序调用它：

```sh
cd ~/proj && remote-cc host use <服务器>-cc   # 这个目录和子目录用这台服务器（--account、--profile 同会话；也可以用 rcb use）
remote-cc claude install                      # 在 remote-cc 的数据目录放一个 claude，打印它的路径和接法
```

- **接上程序**：把 `claude install` 打印的路径交给程序，例如 Python SDK 的 `ClaudeAgentOptions(cli_path=…)`、TypeScript SDK 的 `pathToClaudeCodeExecutable`、编辑器插件里 Claude 命令的设置；也可以把那个目录放到 PATH 最前面，所有调用 `claude` 的程序都用它。它不替换电脑上已经装好的 Claude Code。
- **在哪里运行**：在用 `host use` 或 `rcb use` 记住了服务器的目录（含子目录）里，Claude Code 在那个容器里运行，和 `remote-cc <服务器>-cc` 的会话一样（Bash、hooks、stdio MCP 服务器在电脑上）；其他目录里运行电脑上原有的 `claude`，找不到时报错。环境变量 `RCC_HOST=<服务器>-cc` 不看目录直接用这台服务器，`RCC_HOST=local` 总是用电脑上的；`RCC_RCB`、`RCC_ACCOUNT`、`RCC_PROFILE` 对应 `--rcb`、`--account`、`--profile`；`RCC_REAL_CLAUDE` 指定电脑上原有的 `claude`。会话里 Claude 在电脑上执行的命令再调用 `claude` 时，用的是电脑上原有的那个，不会再开一个会话。
- **传过去什么**：全部参数、stdin、stdout、stderr、退出码和信号都原样传过去（见上文「会话」），所以 `-p`、`--output-format stream-json`、`--input-format stream-json` 和 SDK 的权限回调、hooks、SDK 自己进程里的 MCP 工具都照常可用。程序为 Claude Code 设置的环境变量（如模型、思考预算、超时，`CLAUDE_CODE_*` 等）也带过去；容器的 Claude 账号就是身份，所以 `ANTHROPIC_API_KEY`、`ANTHROPIC_BASE_URL` 这类凭据和接口地址默认不带，设置 `RCC_FORWARD_AUTH=1` 才带（`--rcb` 时从不带）。挂载的是当前目录所在的 git 仓库顶层（不会是 home 目录），没有仓库时就是当前目录，Claude Code 在当前目录里启动。
- **电脑上的 localhost**：Claude Code 要连的地址在电脑的 localhost 上时，会话把这个端口转到容器里：`RCC_FORWARD_AUTH=1` 带过去的 `ANTHROPIC_BASE_URL`（例如本地的 API 代理）、`--mcp-config` 里 http 类 MCP 服务器的地址、电脑上 `~/.claude/ide` 里编辑器的锁文件（工作区包含当前目录的，或者运行它的编辑器终端那一个），这样编辑器集成也能用。地址里要写明端口。同一容器里另一个会话已经转发了同一端口时，这个会话换一个端口，并改写上面这些地址。`--rcb` 会话不转发。
- **只答版本**：`claude --version` 直接问容器，不开会话，结果保留几分钟；`claude update`、`claude install` 这类安装和更新 Claude Code 的命令被拒绝，容器里的 Claude Code 由部署者升级。
- **对话历史**：对话记录在容器的历史档案里，`--continue`、`--resume` 照常可用。读电脑上 `~/.claude/projects` 的程序（会话列表、用量统计）看不到它们；设置 `RCC_HISTORY_MIRROR=1` 时，每次结束后把这个目录的对话记录复制到电脑上 Claude Code 的 `projects` 目录；只复制对话，在电脑上接着写过的对话保持原样。
- **启动时间**：每次调用都是一个新会话。remote-cc 自己约半秒，之后 Claude Code 启动时要经挂载读一百多次项目里的文件，每次一个往返，所以离服务器越远越慢（往返 56 毫秒时约 12 秒）。`-v` 显示过程，对应的环境变量是 `RCC_VERBOSE=1`。

## Claude 账号

默认情况下，每台电脑在容器里用自己的 Claude 账号，所以几台电脑不会共用 Claude 凭据；新电脑执行一次 `account login` 即可。

```sh
remote-cc account login <服务器>-cc                     # 登录这台电脑的账号：在电脑的浏览器里打开链接，把授权码粘贴回终端
remote-cc account login --account work <服务器>-cc      # 登录一个命名账号，几台电脑可以共用
remote-cc --account work <服务器>-cc                    # 用命名账号启动会话（也可以设置环境变量 RCC_ACCOUNT=work）
remote-cc account status <服务器>-cc
remote-cc account list <服务器>-cc                      # 所有账号的登录状态
remote-cc account setup-token --account ci <服务器>-cc  # 生成长期令牌，然后：
remote-cc account token --account ci <服务器>-cc        # 把令牌存进 ci 账号（隐藏输入）；--clear 删除
remote-cc account logout <服务器>-cc
```

- `--account default` 使用容器里共用的 `~/.claude`。
- 每个 Claude 账号在容器里有自己的目录 `~/.local/share/rcc/accounts/<账号>`，里面是凭据、组织策略和对话历史。`settings.json`、`CLAUDE.md`、`keybindings.json`、`skills`、`agents`、`commands`、`plugins`、`output-styles` 链接到 `~/.claude` 里的同名项，几个账号共用（来自 `internal/scripts/lib/account.sh`）。把某个链接换成真实文件，这个账号就单独使用这一项。用户级的 MCP 服务器不共用，每个账号要单独添加。
- 账号分开是为了不混用，不是安全边界：能进这个容器的人都是容器里的 root。不信任的人请部署者给他单独建一个服务器用户。

## 历史档案

Claude Code 按项目路径保存对话历史。项目在容器里挂载在和电脑上相同的路径，所以两台电脑上路径相同的项目会被当成同一个项目。为此每台电脑有自己的历史档案，两台电脑互相看不到对方的对话。

- 默认的历史档案名是 `<主机名>-<随机 8 位十六进制>`，第一次运行时生成，保存在电脑上（位置见下文「电脑上的文件」）。
- `--profile <名字>` 指定历史档案，几台电脑可以共用一份；`--profile none` 使用 Claude 账号自己目录里的历史。
- 用命名账号（`--account`）时，历史档案按账号分开，同一台电脑在不同账号下的历史互不可见。
- 还没有分开的：Claude Code 在 `.claude.json` 里按项目路径记录的状态（是否信任该目录、项目级允许的工具等）仍然按账号共用。

## 设备

你的每台电脑都是这个服务器用户的一台设备，进入的是同一个容器。在已经能用的电脑上就能给自己的另一台电脑发邀请码，不用找部署者：

```sh
remote-cc device invite <服务器>-cc         # 在能用的电脑上：输出一条一次性邀请码，默认 24 小时有效（--ttl，最长 168h）
remote-cc device join <邀请码>              # 在新电脑上：生成密钥、登记、写好 ssh 配置、固定主机指纹
remote-cc device list <服务器>-cc           # 这个服务器用户的所有设备和还没用的邀请码
remote-cc device remove <服务器>-cc <设备>  # 按 list 显示的名字或指纹移除，丢了的电脑就这样撤销
```

- 邀请码只能用一次，到期自动失效；每个服务器用户同时最多 5 条没用的邀请码（来自 `deploy/rcc-self-invite`）。
- 不能移除最后一台设备；移除正在用的这台电脑要加 `--force`。
- 新设备默认用自己的 Claude 账号和历史档案，效果和在新电脑上直接装 Claude Code 一样；想共用就用 `--account` 和 `--profile`。

## 更新客户端

```sh
remote-cc update                   # 换成最新 release（按 SHA256SUMS 校验；Windows 上也能替换正在运行的程序）
remote-cc version --check          # 当前版本和最新版本
remote-cc update --version vX.Y.Z  # 换成指定版本
```

Claude Code 本身装在服务器的镜像里，由部署者执行 `remote-cc server update` 升级。升级时要注意的变化见 [CHANGELOG.md](../CHANGELOG.md)。升级不会打断正在进行的会话：你的容器要等你在上面的会话全部结束后才换成新版本，这之前开始会话时会提示 `a server update for your container is waiting`；恰好在容器更换的那几秒里开始的会话，会提示一行，等新容器起来后自动在上面启动。

## 电脑上的文件

| 内容 | 位置 |
| --- | --- |
| ssh 配置、每台服务器专用的密钥 | `~/.ssh/remote-cc/`，`~/.ssh/config` 开头有一行 `Include remote-cc/config` |
| 这台电脑的历史档案名 | `<用户配置目录>/rcc/profile` |
| 和 RCB 的连接 | `<用户配置目录>/rcc/rcb.json`（权限 0600） |
| 各目录用哪个服务器（`host use`）或配置和服务器（`rcb use`） | `<用户配置目录>/rcc/rcb-dirs.json` |
| `claude install` 放的 `claude` | Linux 上 `~/.local/share/rcc/bin/`，macOS 上 `<用户配置目录>/rcc/bin/`，Windows 上 `%LOCALAPPDATA%\rcc\bin\`（Windows 上是复制的程序，`remote-cc update` 时一起更新，清单在 `<用户配置目录>/rcc/claude-copies`） |
| `claude --version` 的结果（保留几分钟） | `<用户缓存目录>/rcc/claude-version-<HOST>` |
| 会话日志 | `<用户缓存目录>/rcc/last.log`（权限 0600），上一次会话的在同一目录的 `prev.log`；Windows 上同时有两个会话时，后开的那个写 `session-<进程号>.log` |

`<用户配置目录>` 在 Linux 上是 `~/.config`，macOS 上是 `~/Library/Application Support`，Windows 上是 `%APPDATA%`；`<用户缓存目录>` 在 Linux 上是 `~/.cache`，macOS 上是 `~/Library/Caches`，Windows 上是 `%LOCALAPPDATA%`（Go 的 `os.UserConfigDir`、`os.UserCacheDir`）。会话日志记录了 Claude 在电脑上执行的命令（`token=`、`password=` 之类后面的值和常见的密钥会被略去）和用到的 shell。

<a id="rcb"></a>

## 连接 RCB

连接 [Remote Claude Browser（RCB）](https://github.com/NotDesigned/remote-claude-browser)后，`remote-cc --rcb <配置>` 以该浏览器配置的身份运行 Claude Code：用这个配置的 Claude 账号，全部网络流量经这个配置的节点出去，和网页版是同一个出口和时区。前提是服务器上已经部署了出口主机（部署者执行 `server egress`，见 [deploy/README.md](../deploy/README.md#egress-host)）。

```sh
remote-cc rcb login https://browser.example.com    # 终端显示连接码和链接，你本人在 RCB 里批准这台电脑（地址必须是 https://，只有 localhost 可以用 http://）
remote-cc rcb profiles                             # 你的浏览器配置：Claude 账号、节点、出口、时区
cd ~/proj && remote-cc rcb use                     # 列出你的配置，选一个；这个目录及子目录默认用它和服务器
remote-cc account login                            # 第一次：在该配置的浏览器里一键登录 Claude
remote-cc                                          # 之后在这个目录里直接运行；也可以写 remote-cc --rcb <配置> <服务器>-cc
```

- **批准这台电脑**：`rcb login` 显示连接码和链接，并尝试在电脑的浏览器里打开链接。在 RCB 里核对连接码和终端一致、请求是你自己刚发起的，再批准。只批准自己发起的请求：批准别人发来的链接，等于把你的配置和节点交给对方。批准流程和连接码的有效期见 [RCB：批准流程](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#approval)，工作台里的操作见 [RCB：在工作台里批准电脑](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/usage.md#remote-cc)。已经有一个客户端令牌时，可以放进环境变量 `RCC_RCB_TOKEN` 再执行 `rcb login`，跳过批准。
- **选配置**：`--rcb` 和 `rcb use` 接受 `rcb profiles` 里的序号（如 `--rcb 2`）、配置的 id、Claude 邮箱或名称，也接受其中任意一段，只要只有一个配置含有它（如 `--rcb sola`）；有几个配置都含有时让你选。`rcb use` 不写配置时列出全部配置让你选。
- **记在目录上**：`rcb use [<配置> [<服务器>-cc]]` 把配置和服务器记在当前目录上；之后在这个目录和子目录里，直接运行 `remote-cc`（或 `remote-cc -- --continue` 等）就以这个配置启动会话，`account login`、`account status` 等也不用写 `--rcb` 和服务器。没有用 `rcb use` 时，只有电脑只加入了一台服务器才能省略服务器。
- **Claude 账号**：每个配置在容器里有固定的 Claude 账号 `rcb-<配置 id>`，凭据跟着配置走，几台电脑共用同一份登录。这些账号只能通过 `--rcb` 使用：`--account rcb-…` 和 `RCC_ACCOUNT` 都选不中它们，`--rcb` 和不同的 `--account` 同时给出时报错。`account status`、`account logout`、`account setup-token` 加 `--rcb` 时同样经节点运行，`account token --rcb <配置>` 保存长期令牌。
- **服务器要求经出口时**：部署者可以要求所有会话都经出口。这时必须带 `--rcb`（或者先用 `rcb use` 记在目录上），否则 remote-cc 提示 `this server requires an exit`，不启动会话，也不登录；容器没有别的路通往外网。
- **启动时要能连上 RCB**：每次启动会话，remote-cc 都向 RCB 要一份会话授权（见 [RCB：会话授权](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#grants)）。连不上 RCB 时新会话启动失败，已经在运行的会话不受影响。
- **断开**：在 RCB 的工作台里断开这台电脑（见 [RCB：撤销](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#revocation)）。`remote-cc rcb logout` 只删除电脑上保存的连接，不会让它失效。
- 这台电脑能从 RCB 读到什么、不能读到什么，见 [RCB：令牌种类和权限](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#tokens)；电脑和 RCB 账号的对应关系见 [RCB：对应关系](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#identity)。

### 一键登录 Claude Code

`remote-cc account login --rcb <配置>` 在容器里经该配置的节点运行 Claude Code 的登录。remote-cc 认出登录链接后交给 RCB：

1. RCB 在该配置的浏览器里打开登录链接（浏览器没开时，你在 RCB 里打开这个配置后再打开；见 [RCB：登录横幅](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#login)）。
2. 在那个浏览器里点「授权」。授权码经 RCB 交回 remote-cc，由 remote-cc 输入 Claude Code；你已经在终端里打过字时，改为打印授权码让你粘贴。
3. 登录后核对 Claude Code 的账号邮箱和配置的 Claude 邮箱，不一致时提示重新登录。

手动粘贴始终可用：认不出链接、连不上 RCB、在 RCB 里取消了登录，或者 15 分钟内没有完成（`internal/client/login.go`）时，remote-cc 提示你自己打开链接（最好在该配置的浏览器里），把授权码粘贴回终端。在别的浏览器里授权时只能手动粘贴。

<a id="rcb-checks"></a>

### 连接 RCB 后启动时的检查

会话进入该节点的网络之后、启动 claude 之前，remote-cc 依次检查：

1. 经节点查询出口 IP，必须等于 RCB 记录的出口。RCB 还没有这个配置的出口记录时，先请 RCB 经该节点检查一次，检查失败就拒绝启动。出口和记录不同时请 RCB 重新检查：出口确实变了，就用新的记录和新的会话授权重试一次；RCB 看到的仍是旧出口，说明出口主机到节点的路径和 RCB 不同，拒绝启动。
2. `TZ` 设为 RCB 记录的出口时区；没有记录时用查询到的时区。
3. 配置的浏览器已经登录 Claude 时，Claude Code 的登录邮箱必须相同，否则拒绝启动；用长期令牌登录、没有邮箱时只提示，不比较。

出口 IP 由节点服务器决定，例如节点服务器优先用 IPv6 时，出口就是它的 IPv6 地址，和 RCB 浏览器一致。只核对出口 IP 和时区，不比较浏览器指纹等其他信号。出网的原理见 [docs/architecture.md](architecture.md#egress)。

## 排查

| 现象 | 原因和处理 |
| --- | --- |
| `claude was not found on …` | 连到了宿主机而不是你的容器。用 `server setup` 或 `device join` 写好的别名 `<服务器>-cc`。 |
| `claude is missing inside the remote-cc container` | 容器里的 Claude Code 缺失，请部署者执行 `remote-cc server update`。 |
| `The server's gateway could not reach your container` | 你的容器停了或不存在，请部署者执行 `remote-cc server update`，它会启动停止的容器。 |
| `Claude's commands cannot run on this computer` | 电脑上的 shell 不能用。Windows 上安装 Git for Windows，或用 `RCC_SHELL` 指定 `bash.exe` 的路径。 |
| `… is now: remote-cc …` | 用了旧的命令名，按提示换成新名字，见 [CHANGELOG.md](../CHANGELOG.md)。 |
| `this server needs remote-cc … or newer` | 部署者要求更新的 remote-cc：执行 `remote-cc update` 后重新启动会话。 |
| `this server requires an exit` | 部署者要求所有会话都经出口：按提示用 `--rcb <配置>`，见上文「连接 RCB」。0.12 及更早的 remote-cc 不会提示，Claude Code 一直连不上网络；先执行 `remote-cc update`。 |
| `this computer is not linked to remote-claude-browser` | 先执行 `remote-cc rcb login`。 |
| `could not check profile …'s exit` 或 `still sees exit …` | 见上文「连接 RCB 后启动时的检查」。 |
| 刚在电脑上改的文件，Claude 读到的还是旧内容 | 容器里对目录列表有几秒的缓存（见 [docs/architecture.md](architecture.md#文件通道)），稍等再试。 |
| `no remote-cc HOST is set for this directory …, and there is no other claude on this computer` | `claude install` 装的 `claude` 在没有记住服务器的目录里运行，而电脑上没有原有的 Claude Code。在项目目录执行 `remote-cc host use <服务器>-cc`，或者设置 `RCC_HOST`。 |
| `no port on the server for port …` 或编辑器集成连不上 | 见上文「当作 claude 命令使用」里的 localhost 一条；`--rcb` 会话不转发端口。 |
| 其他问题 | 加 `-v`（或 `-vv` 等）重新运行，并查看会话日志 `last.log`。 |

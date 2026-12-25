# 文档规则

> 读者：改代码或改文档的人（维护者、贡献者、写文档的 agent）

`go test ./internal/docs` 检查这里能机器检查的规则，不通过时说明是哪一条。下面标「（人工）」的要自己判断。「对外锚点」和「术语」与 [RCB 的文档规则](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/documentation.md) 共用，改动时两个仓库一起改。

## 规则

1. **一事一处**。每个主题只在「归属表」里的那个文件完整写一次；别处最多一句概括加一个链接，不复述数值、默认值、参数和文件清单（部分人工）。
2. **一个文件只给一类读者**。标题下一行写 `> 读者：…`，正文只写这类读者要做的事。每个文件都列在 `README.md` 的「文档」表里。`README.md` 不超过 150 行，其他文件不超过 400 行，`CHANGELOG.md` 是日志，不限。少于约 80 行的主题写成某个文件的一节（人工）。
3. **只写当前版本能走通的路径**。直接改原文，不按版本追加；移除了什么、怎样迁移，只写进 `CHANGELOG.md`。文中的命令、环境变量、文件、常量和引用的章节都必须存在，「上手」里的命令必须是端到端测试执行的。
4. **记录和说明分开**。带日期的评测、复盘和计划放在 `docs/records/YYYY-MM-DD-主题.md`，发布后不再修改，只有 README 的「文档」表链接它们。设计取舍写在 `docs/architecture.md` 的「决策」，每条不超过 3 句。函数、协议帧和调参经过写在代码注释里（人工）。
5. **数值注明出处**：旁边写上它来自哪个常量或文件（人工）。命令的参数以 `remote-cc help` 为准，不手抄参数表。
6. **跨仓库各写各的一侧**。接口契约、令牌、有效期、撤销和工作台里的操作由 RCB 写；命令行流程、出口主机和出网机制由本仓库写。提到对方时只写一句话，再链接到「对外锚点」里的绝对 URL。接口有变化时，两边的 CHANGELOG 都写明需要对方的哪个版本（人工）。
7. **正文用中文，一个概念只用一个词**，见「术语」。命令、参数、路径和代码标识符保持英文，写在反引号里。界面标签照抄原文，写在「」里。占位符写成 `<服务器>`、`<用户名>`、`<数据目录>`、`<安装目录>`，示例域名只用 `browser.example.com`。
8. **改了行为的 PR 同时改文档**，并在 PR 里写明改了哪个归属文件（人工）。

`CHANGELOG.md` 里每个版本固定有「新增」「变更」「移除」「升级步骤」四节，没有内容的写「无」；发布说明就是这一段（空的节略去）。

例外：`LICENSE` 等法律文件、代码里的文字（命令的帮助、注释、安装脚本的提示）用英文；`.github/` 下的模板不列入「文档」表。

## 归属表

| 主题                                                                | 归属                                                                                                                          |
| ------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------- |
| 安装（`RCC_VERSION`、`RCC_INSTALL_DIR`、`RCC_NAME`、`RCC_REPO`）    | `README.md`「安装」                                                                                                           |
| 命令、参数、环境变量                                                | `remote-cc help`（命令表）                                                                                                    |
| 会话用法、Claude 账号、历史档案、设备、更新客户端、电脑上的文件位置 | `docs/usage.md`                                                                                                               |
| 连接 RCB（客户端一侧）                                              | `docs/usage.md`「连接 RCB」                                                                                                   |
| `server setup`、用户、更新服务器、迁移、换服务器、备份              | `deploy/README.md`                                                                                                            |
| 用户名规则                                                          | `deploy/README.md`「用户名」                                                                                                  |
| 服务器的数据目录和安装目录布局                                      | `deploy/README.md`「目录」                                                                                                    |
| 出口主机的部署和节点上限                                            | `deploy/README.md`「出口主机」                                                                                                |
| 出网机制和复查                                                      | `docs/architecture.md`「出网」                                                                                                |
| 安全模型                                                            | `docs/architecture.md`「安全模型」                                                                                            |
| 版本历史和升级步骤                                                  | `CHANGELOG.md`                                                                                                                |
| 构建、CI、镜像、发布                                                | `CONTRIBUTING.md`                                                                                                             |
| 文档规则、术语                                                      | `docs/documentation.md`                                                                                                       |
| RCB 接口、令牌、有效期、电脑和 RCB 账号的对应关系                   | 只放链接，指向 RCB 的 [`docs/remote-cc.md`](https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md) |

## 对外锚点

RCB 链接本仓库的这些锚点；改名或删除等于改接口，要写进 `CHANGELOG.md`：

| 文件                   | 锚点          | 所在的节                |
| ---------------------- | ------------- | ----------------------- |
| `docs/usage.md`        | `rcb`         | 连接 RCB                |
| `docs/usage.md`        | `rcb-checks`  | 连接 RCB 后启动时的检查 |
| `deploy/README.md`     | `egress-host` | 出口主机                |
| `deploy/README.md`     | `user-names`  | 用户名                  |
| `docs/architecture.md` | `egress`      | 出网                    |

本仓库只用这些 URL 链接 RCB（`scripts/release.sh` 在发布前检查它们仍然有效）：

- 电脑和 RCB 账号的对应关系：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#identity>
- 批准流程：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#approval>
- 令牌种类和权限：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#tokens>
- 会话授权：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#grants>
- 登录横幅：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#login>
- 撤销：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#revocation>
- 接口：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#api>
- 存储：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#storage>
- 兼容版本：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/remote-cc.md#compatibility>
- 在工作台里批准电脑、登录横幅：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/usage.md#remote-cc>
- 批准出口主机：<https://github.com/NotDesigned/remote-claude-browser/blob/main/docs/admin.md#egress-hosts>

## 术语

| 概念                 | 用词                                                                                                                                              | 英文 / 代码                         | 不要写                                                                         |
| -------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------- | ----------------------------------- | ------------------------------------------------------------------------------ |
| 本项目               | Remote Claude Browser（RCB）                                                                                                                      | `remote-claude-browser`             | Remote Browser（上游名，只出现在 UPSTREAM/NOTICE/THIRD_PARTY）、remote-browser |
| remote-cc 程序       | remote-cc                                                                                                                                         | `remote-cc`                         | 把程序名写成 rcc（`rcc-*` 二进制名和目录名照写）                               |
| 浏览器配置           | 浏览器配置（上下文清楚时可简称「配置」）                                                                                                          | browser profile；代码里叫 `account` | 正文里的 profile、浏览器账号、browser account                                  |
| 工作台               | 工作台                                                                                                                                            | workbench                           | workspace（代码名除外）、前端                                                  |
| 工作台用户           | 用户                                                                                                                                              | user                                | 前端用户、service users                                                        |
| 管理界面             | 「管理后台」，下设「用户」「会话」「资源」                                                                                                        | admin                               | 用户管理、admin panel                                                          |
| 网络面板             | 「网络与接入」面板，页签「代理来源」「CPA 授权与 Key」「remote-cc」；菜单项「网络与接入」                                                      | network panel                       | 「工作台 → 代理」「工作台 → API」「代理与 API」|
| 菜单 | 「⋯」菜单（页面入口、设置、当前用户和「退出登录」） | `#shell-menu`、`WorkspaceMenu` | 「工作台菜单」「工作台」菜单、「更多」 |
| 节点来源             | 代理来源                                                                                                                                          | proxy source                        | 代理池                                                                         |
| 节点                 | 节点                                                                                                                                              | node                                | 代理节点、出口节点                                                             |
| 出口                 | 出口：配置实际出网的 IP。配置（或 CPA 凭据）绑定的节点在界面上叫「网络出口」，绑定的操作叫「设置出口」 | exit | 部署默认出口、deployment default exit、绑定出口 |
| 两种查看方式         | 页面模式、画面模式                                                                                                                                | page mode、pixel mode               | 图像模式、picture mode                                                         |
| 会话                 | 会话                                                                                                                                              | session                             | 远程窗口                                                                       |
| CPA 实例             | CPA 实例（私有 / 共享）                                                                                                                           | CPA instance                        | 专用实例、共享账号池                                                           |
| 调用 Key             | 调用 Key（`rcpa_`）                                                                                                                               | calling key                         | 外部 API Key、个人 Key、inference key                                          |
| 部署的机器           | 入口机、服务端                                                                                                                                    | entry host、server                  | A/B、浏览器宿主机                                                              |
| 网关                 | 网关                                                                                                                                              | gateway                             | Agent                                                                          |
| 系统身份             | 系统身份；操作是「设置系统」                                                                                                                      | persona                             | 指纹身份                                                                       |
| 浏览器内核           | 内核（AliasMode）                                                                                                                                 | engine                              | 指纹浏览器                                                                     |
| 通行密钥             | 通行密钥（Windows、Apple 和 Google 的界面都这样叫）                                                                                                       | passkey                             | passkey（正文里）、密钥（单独使用时）、无密码登录                              |
| Claude 扩展 | Claude 扩展；它显示的侧边栏叫「Claude 面板」 | Claude in Chrome、side panel | 插件、Claude 插件、侧边栏（指工作台里的标签页时） |
| 标签页组 | 标签页组 | tab group | 标签组、分组 |
| 部署者               | 部署者：有服务器和数据卷权限的人                                                                                                                  | deployer                            | 运维者、operator                                                               |
| remote-cc 的两端     | 电脑（运行 remote-cc 的那台）、服务器（运行网关和容器）                                                                                           | this computer、server               | A、B、本机（用于泛指时）                                                       |
| remote-cc 的两种主机 | 容器（命令里写作 `HOST`：`server setup` 或 `device join` 写好的 ssh 别名）、宿主机（命令里写作 `SERVER`：以 root 或 sudo 账号连接的 Docker 主机） | HOST、SERVER                        | 混用 host、主机、服务器指代这两者                                              |
| remote-cc 服务器用户 | 服务器用户，对应容器 `rcc-<用户名>`                                                                                                               | user                                | 账号                                                                           |
| Claude 登录身份      | Claude 账号（`--account`）                                                                                                                        | account                             | 用户                                                                           |
| 对话历史             | 历史档案（`--profile`）                                                                                                                           | history profile                     | profile、配置                                                                  |
| 出口主机             | 出口主机（`rcc-egress` 容器）                                                                                                                     | egress host                         | 出口（指主机时）                                                               |
| 三种码               | 邀请码（remote-cc）、连接码（RCB 批准）、授权码（Claude 登录）                                                                                    | invite / user code / auth code      | 混用                                                                           |
| RCB 令牌             | 客户端令牌（`rcck_`，界面「已连接的电脑」）、主机令牌（`rcch_`，界面「出口主机」）                                                                | client token、host token            | —                                                                              |
| 会话授权             | 会话授权                                                                                                                                          | grant                               | 会话许可、授权（单独使用时）                                                   |

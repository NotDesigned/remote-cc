# 参与开发

> 读者：改代码的开发者和发布版本的维护者

设计见 [docs/architecture.md](docs/architecture.md)，文档规则见 [docs/documentation.md](docs/documentation.md)。

## 构建

需要 `go.mod` 里写的 Go 版本。

```sh
./scripts/build.sh                      # 输出 dist/rcc-{linux,darwin,windows}-{amd64,arm64}，内嵌容器里用的 rcc-shim
TARGETS=linux/amd64 ./scripts/build.sh  # 只构建一个平台
go build -o remote-cc ./cmd/rcc         # 不带内嵌的 rcc-shim
```

直接 `go build` 出来的程序会把自身上传为 `rcc-shim`，所以只有电脑和服务器同为 Linux、架构相同时才能用。

每个包做什么写在它开头的注释里：`go list -f '{{.ImportPath}}: {{.Doc}}' ./...`。包之外有 `deploy/`（服务端镜像、出口主机镜像和 compose 文件）、`internal/scripts`（在容器和宿主机上执行的 shell 脚本，编译时嵌入）和 `scripts/`（构建、检查和发布）。

## 检查

```sh
./scripts/check.sh  # 格式、静态检查、shell 脚本、工作流、文档和单元测试；CI 执行的就是它
go test ./...       # 只跑单元测试；真实 sshfs 挂载的测试需要 root、sshfs 和 /dev/fuse，否则跳过
```

CI（`.github/workflows/ci.yml`）还在真实的 Windows 和 macOS 上测试电脑一侧，并在 Linux 上运行端到端测试 `test/integration.sh`：同一台机器既是 Docker 宿主机，也是几台使用者的电脑，用 `test/mockapi.py` 这个假的 Messages API 驱动真实的 Claude Code。它会改动机器上的 Docker 和用户，只在一次性的机器上运行：

```sh
docker build -t rcc-test:ci deploy
TARGETS=linux/amd64 ./scripts/build.sh
RCC=dist/rcc-linux-amd64 IMAGE=rcc-test:ci sh test/integration.sh
```

改动宿主机上的脚本（`internal/scripts/server`）时记住三件事：容器里的 root 是用户，它的输出和它能写的目录都不可信；脚本随时可能中断；另一个管理员可能同时在操作。`internal/scripts/host_test.go` 里有这几类测试的写法。

## 镜像

推送 `v*` 标签时，`.github/workflows/image.yml` 构建服务端镜像和出口主机镜像。不要在正在提供服务的服务器上构建：构建缓存会临时占用约 2GB。

镜像里的 Claude Code 版本只写在 `deploy/Dockerfile` 的 `CLAUDE_VERSION`。Claude Code 的 stable 比它新时，`.github/workflows/claude-code.yml` 每天自动推一个升级分支，让 CI 用新版本跑端到端测试，并开一个 issue 链接到它；合并后随下一次发布到达用户。它只升不降。

要试用别的版本，在 Actions 页面手动运行 `image.yml` 并填写 `claude_version`：CI 没有测过它，所以只发布成 `claude-<版本>`，部署者用 `server update --image` 选用。

## 发布

在 `main` 上，CHANGELOG 的「未发布」写好以后：

```sh
./scripts/release.sh X.Y.Z  # 写上版本号和日期，检查文档和指向 RCB 的链接，在本地提交并打标签
```

它最后打印发布说明、要人工核对的事项和推送命令。推送后，工作流等这个提交的 CI 通过，再发布程序和镜像；CI 没有通过时什么都不发布。

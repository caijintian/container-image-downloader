# Container Image Downloader (容器镜像站点下载系统 v2.0)

基于 Go + SQLite (WAL) + `crane` 零落盘流式管道的私有容器镜像离线打包与多源中转下载站。

前端静态资源通过 `//go:embed` 直接内嵌至单个 Go 可执行文件，零外部 CDN 依赖、零 CGO 依赖，适用于 1GB~2GB 轻量海外 VPS 长期稳定托管。

## 核心能力

- **全网多源 OCI 镜像通吃**：支持 Docker Hub 关键字检索，以及 `ghcr.io`、`registry.k8s.io`、`quay.io`、`gcr.io`、`mcr.microsoft.com` 等任意公开仓库的标签查询与下载。
- **下载前体积与多架构预检**：通过 `crane manifest` 实时解析并展示镜像压缩体积、层数、Digest 及全部可用 CPU 架构（一键切换 `linux/amd64` / `linux/arm64` 等）。
- **零落盘流式管道 + 断连秒级回收**：纯参数数组直调 `crane pull` 绑定 HTTP `Context`，彻底杜绝命令注入与断连孤儿进程，不占用宿主机磁盘。
- **三合一服务器直导命令**：支持直接复制 `curl | docker load`、`curl | ctr -n k8s.io images import -` 及 `curl -o` 命令，免去本地下载再上传服务器的中转步骤。
- **企业级卡密计费与 HMAC 限时签名直链**：
  - 支持批量生成提货卡密、设置有效期与备注、查看已下载镜像明细、随时调整额度或作废（全量持久化至 SQLite WAL 数据库，重启零回滚）；
  - 管理员免密分发链接采用 HMAC-SHA256 签名并绑定镜像名、架构与有效期，防篡改、防未授权盗刷；
  - 访客可直接凭 `?code=<卡密>` 在内网服务器终端通过 `curl | docker load` 拉取。
- **下载审计与 VPS 并发护栏**：实时展示活跃下载流（支持管理员一键强杀中止）、历史拉取审计流水与累计下行流量统计，支持配置全局最大并发流数与单次超时上限。

## 快速编译与运行

依赖环境：宿主机安装 `crane`（`/usr/local/bin/crane`）与 Go 1.21+。

```bash
go test ./...
CGO_ENABLED=0 go build -ldflags="-s -w" -o enterprise-fetcher .
./enterprise-fetcher
```

支持通过环境变量自定义：

- `LISTEN_ADDR`：监听地址（默认 `:8989`）
- `DB_PATH`：SQLite 数据库路径（默认 `fetcher.db`）

## Docker 部署

`Dockerfile` 已内置官方 `crane` 二进制与根证书，开箱即用：

```bash
docker build -t container-image-downloader:latest .
docker run -d --name image-downloader -p 8989:8989 -v $(pwd)/data:/app/data container-image-downloader:latest
```

## 目录结构

```text
.
├── main.go                    # 启动入口与优雅停机
├── internal/
│   ├── auth/                  # 密码哈希、HMAC 签名直链、登录限频
│   ├── store/                 # SQLite WAL 持久化、卡密/会话/审计/自动迁移
│   ├── registry/              # 严格白名单校验、多源检索、Manifest 体积/架构解析
│   └── server/                # HTTP 路由、并发流控、Context 联动流式传输
├── web/                       # go:embed 内嵌零外链前端模板与静态资源
├── Dockerfile
└── go.mod
```

## 协议

MIT License

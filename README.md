<div align="center">

# container-image-downloader

![Go](https://img.shields.io/badge/Go-1.21-00ADD8?style=flat-square&logo=go&logoColor=white)
![SQLite](https://img.shields.io/badge/SQLite-WAL-003B57?style=flat-square&logo=sqlite&logoColor=white)
![crane](https://img.shields.io/badge/crane-streaming-2496ED?style=flat-square&logo=docker&logoColor=white)
![License](https://img.shields.io/badge/License-MIT-green?style=flat-square)
![GitHub Release](https://img.shields.io/github/v/release/caijintian/container-image-downloader?style=flat-square&color=1f6feb)
![GitHub Last Commit](https://img.shields.io/github/last-commit/caijintian/container-image-downloader?style=flat-square)
![GitHub Stars](https://img.shields.io/github/stars/caijintian/container-image-downloader?style=flat-square)

</div>

平时内网服务器拉不动海外镜像时用的中转下载站。底层是 Go + SQLite（WAL）直接调 `crane`，前端静态文件用 `go:embed` 打进单个可执行文件，不占宿主机磁盘，直接把镜像 tar 流转给客户端，适合挂在小内存 VPS 上用。

## 做了什么

- 支持 Docker Hub 搜索，也支持 `ghcr.io`、`registry.k8s.io`、`quay.io`、`gcr.io`、`mcr.microsoft.com` 等公开仓库拉标签和下载。
- 下载前调 `crane manifest` 看压缩体积、层数、Digest 和可用架构（`linux/amd64`、`linux/arm64` 等），也支持查看镜像层与运行配置。
- 直接用参数数组调 `crane pull`，绑定 HTTP `Context`，客户端断开就杀掉子进程，不落盘，不拼 shell 命令。
- 页面上直接复制 `curl | docker load`、`curl | ctr -n k8s.io images import -` 或 `curl -o` 命令。
- 支持多用户登录与角色权限、个人 API Token、提货卡密额度（可设有效期和备注）、HMAC 签名直链（带镜像名、架构、过期时间）。
- 带下载记录、活跃下载流管理、并发限制、上游仓库凭据配置、SQLite 在线备份和审计 CSV 导出。
- 上游清单和查询结果有内存 TTL 缓存，减小小机器反复查上游的开销。

## 本地编译和运行

需要 Go 和 `crane`（默认路径 `/usr/local/bin/crane`）：

```bash
go test ./...
CGO_ENABLED=0 go build -ldflags="-s -w" -o enterprise-fetcher .
./enterprise-fetcher
```

常用环境变量：

- `LISTEN_ADDR`：监听地址，默认 `:8989`
- `DB_PATH`：SQLite 文件路径，默认 `fetcher.db`
- `TRUST_PROXY`：反代后面部署时设成 `true` / `1`，用来解析真实客户端 IP

## Docker 运行

`Dockerfile` 里已经装好了 `crane`：

```bash
docker build -t container-image-downloader:latest .
docker run -d --name image-downloader -p 8989:8989 -v $(pwd)/data:/app/data container-image-downloader:latest
```

## 目录

```text
.
├── main.go                 # 入口与优雅退出
├── internal/
│   ├── auth/               # 密码校验、HMAC 签名、登录限频
│   ├── store/              # SQLite WAL、用户、卡密、审计与上游凭据
│   ├── registry/           # 仓库地址校验、搜索、Manifest 解析与缓存
│   └── server/             # HTTP 路由、用户/运维接口、流式下载控制
├── web/                    # embed 进去的模板和静态文件
├── Dockerfile
└── go.mod
```

## License

MIT

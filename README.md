# flux-panel-lite

端口转发和隧道转发的管理面板，适合多人分摊流量。这是 [bqlpfy/flux-panel](https://github.com/bqlpfy/flux-panel) 1.4.3 的非官方分支，上游作者已经宣布暂停更新。转发由 [go-gost](https://github.com/go-gost/gost) 完成。

后端用 Go 重新写过，前端打包在同一个程序里，数据是一个 SQLite 文件，不再需要 Java、MySQL 和单独的前端容器。60 多个用户、140 条转发时，面板占用约 25 MB 内存。

> A lightweight, unofficial fork of flux-panel: single Go binary + SQLite instead of Spring Boot + MySQL. Documentation is in Chinese.

## 和上游的区别

**计费**
- 每份流量上报带编号。面板回复超时后节点原样重发，面板按编号去重，不会重复计费，也不会漏。
- 节点只能替自己名下的转发报流量，且必须加密。

**节点**
- 节点启动、重连后以及每 10 分钟，面板以数据库为准核对一次，把转发、限速、暂停状态补齐改对。
- 已暂停的转发在节点重启后保持关闭。
- 只改落地地址时不重建 TCP 端口，已有连接不断；UDP 立即切到新落地。
- 到期或超额时，该用户的转发一起关闭，已有连接也会断开。
- 每条转发可以限制同时连接数。
- 节点不在线时也能暂停和删除转发，上线后自动执行。
- 屏蔽 SOCKS 时不再误伤 SS2022 和 VMess。

**面板**
- 批量恢复、暂停、删除、换隧道；暂停中的转发可以编辑。
- 顶部公告条；普通用户不能改自己的用户名。

**安全**
- 编辑转发不会丢限速，不能改归属，到期或超额后不能靠编辑恢复。
- 普通用户的转发目标不能是节点本机或内网。域名只在保存时检查一次，挡不住事后改解析。
- 登录令牌 7 天有效，改密码后立即失效。密码用 PBKDF2 存储，上游的 md5 在登录时自动升级。
- 节点状态和面板地址只给管理员看。

去掉了验证码、手机 App 和 Sub-Store 流量接口。

## 安装面板

```bash
git clone https://github.com/dalahoo111/flux-panel-lite && cd flux-panel-lite
docker compose up -d --build
docker compose logs          # 第一次启动会打印管理员 admin 的密码
```

不用 Docker 也可以：从 [Releases](https://github.com/dalahoo111/flux-panel-lite/releases) 下载 `flux-linux-amd64` 或 `flux-linux-arm64`，建好 `data` 目录直接运行。环境变量见 `flux --help`。

**公网使用前请做两件事：**

1. **网页放到 HTTPS 反向代理后面。** 面板自己不限登录次数，要靠代理限速，示例见 [docs/nginx.conf.example](docs/nginx.conf.example)。
2. **6365 端口用防火墙只放行节点 IP。** 节点和面板之间的消息内容有加密，但节点密钥写在请求地址里，走的是普通 HTTP。介意的话可以在节点上用 stunnel 把它套进 TLS，连到面板的 443。注意 Docker 发布的端口会绕过 ufw，规则要加在 `DOCKER-USER` 链。

备份用 `sqlite3 flux.db ".backup 目标文件"`，不要直接复制正在用的文件。

## 安装节点

1. 在「网站配置」里填面板地址，格式是 `域名或IP:6365`。
2. 在「节点监控」里新增节点，点「安装」，把命令拿到节点上用 root 运行。需要 systemd，支持 amd64 和 arm64。

升级节点时再运行一次 `bash install.sh`，不带参数，配置和转发都会保留。

## 从上游 1.4.3 迁移

密码、节点密钥、端口、已用流量和编号都原样保留，所有人要重新登录一次。先备份 MySQL。

```bash
mkdir -p data && FLUX_DB=data/flux.db ./flux-linux-amd64 init   # 建空库
docker stop springboot-backend                                 # 停掉上游后端，转发不受影响
python3 tools/migrate.py to-sqlite gost-mysql data/flux.db      # 搬数据，逐行核对
FLUX_DB=data/flux.db ./flux-linux-amd64                        # 启动，用原来的地址和端口
```

节点会自己重连，上游的节点程序也能用，但流量去重、重启后保持暂停、连接数上限、到期断开已有连接（上游要另装 tcpkill）这些，要换成本项目的节点程序才有；上游节点重连后也不会立刻核对，最多要等 10 分钟。在节点上运行 `bash install.sh` 就能换，配置不变。

要退回，停掉本面板，用 `tools/migrate.py to-mysql` 把数据搬回去，再启动上游。登录过的账号密码已经换成新格式，上游不认，要重置。

## 公告

环境变量 `FLUX_NOTICE_FILE` 指向一个 JSON 文件，改了立即生效，不用重启：

```json
{
  "pin":   {"title": "使用说明", "text": "常驻公告", "rev": 1},
  "temps": [{"id": "a", "title": "维护通知", "text": "临时公告", "start": 1767225600, "end": 0, "rev": 1}]
}
```

`start`、`end` 是秒级时间戳，没到 `start` 的不会下发，`end` 为 0 表示一直显示。改了内容就把 `rev` 加 1，收起过的人会重新看到。

## 开发

| 目录 | 内容 |
|---|---|
| `backend` | 面板后端 |
| `vite-frontend` | 前端 |
| `go-gost` | 节点程序，`x/` 是改过的 go-gost/x |
| `tests/e2e` | 端到端测试，断网环境里起真实的面板和节点 |
| `tools/migrate.py` | 和上游之间搬数据 |

```bash
run() { docker run --rm -v "$PWD":/src -v ~/.cache/flux-build/mod:/go/pkg/mod -v ~/.cache/flux-build/go:/root/.cache/go-build "$@"; }
run -w /src/vite-frontend node:20.19.0 ./build.sh      # 前端 → backend/web
run -w /src/backend golang:1.27.5 go test -race ./...
run -w /src/backend -e CGO_ENABLED=0 golang:1.27.5 go build -buildvcs=false -trimpath -ldflags '-s -w' -o ../bin/flux-linux-amd64 .
run -w /src/go-gost golang:1.27.5 ./test.sh
run -w /src/go-gost golang:1.27.5 ./build.sh           # 节点程序 → bin/gost-linux-amd64
python3 tests/e2e/run.py bin/flux-linux-amd64 bin/gost-linux-amd64
```

第一个提交是上游源码原样导入（标签 `upstream-1.4.3`），`git diff upstream-1.4.3` 可以看到全部改动。

## 说明

- 个人自用项目，按自己的需要维护，不保证及时回复和长期更新。
- 请遵守所在地法律，只转发你有权访问的服务。

## 致谢和许可

感谢 [bqlpfy/flux-panel](https://github.com/bqlpfy/flux-panel) 和 [go-gost](https://github.com/go-gost)。部分思路参考了 [0xNetuser/flux-panel](https://github.com/0xNetuser/flux-panel) 和 [Sagit-chu/flvx](https://github.com/Sagit-chu/flvx)，没有使用它们的代码。

许可证 [Apache-2.0](LICENSE)，第三方组件见 [NOTICE](NOTICE)。

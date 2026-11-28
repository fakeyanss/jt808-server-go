# jt808-server-go

[![Go Version](https://img.shields.io/github/go-mod/go-version/fakeyanss/jt808-server-go)](https://github.com/fakeyanss/jt808-server-go/blob/main/go.mod)
[![CI](https://img.shields.io/github/actions/workflow/status/fakeyanss/jt808-server-go/ci.yml?branch=main&label=CI)](https://github.com/fakeyanss/jt808-server-go/actions/workflows/ci.yml)
[![License](https://img.shields.io/github/license/fakeyanss/jt808-server-go)](https://github.com/fakeyanss/jt808-server-go/blob/main/LICENSE)
[![Stars](https://img.shields.io/github/stars/fakeyanss/jt808-server-go?style=social)](https://github.com/fakeyanss/jt808-server-go/stargazers)

> JT/T 808 / JT/T 1078 / 苏标主动安全的终端接入服务。

## 项目定位

jt808-server-go 是一个用 Go 写的车载终端接入服务，用于自建车辆监管平台、设备接入网关和协议联调。

服务处理终端的注册鉴权、位置与报警、主动安全附件、音视频信令与媒体数据，业务数据可以放在内存、SQLite 或 MySQL。接入简单便捷，一个 `jt-server-standalone` 进程就够；接入量增长后，可以按角色拆成 808 网关、管控、1078 媒体和附件节点，协议处理部分不变。

管控层提供 JSON API，不带前端控制台；界面、账号体系和租户模型可以由使用者自己对接实现。

## 项目特点

- **协议内核与部署形态解耦**：同一套编解码、分包、应答配对与业务处理，既能在 Standalone 单进程运行，也能按角色拆分。
- **三版本 808 接入**：兼容 JT/T 808-2011/2013/2019 的消息头与消息体差异，支持 TCP/UDP 协议接入。
- **1078 信令与媒体**：覆盖实时传输、终端回放、资源查询与 FTP 上传信令；独立 UDP/TCP 端口接收 RTP，还原 H.264 与 G.711A/U、ADTS AAC；支持 HTTP-FLV 播放、RTMP 转推、平台录像切片与覆盖查询。
- **可选部署模式**：单机模式用 `jt-server-standalone`；集群模式把服务分为数据面和控制面，按角色细分为 `jt-signal`、`jt-media`、`jt-attachment`、`jt-control`。
- **可选的可靠性语义**：上行消息支持选择 `best_effort` 或 `at_least_once`；下行指令支持幂等、租约、退避、过期与重投，语义为 at-least-once。
- **可验证的接入链路**：项目自带终端模拟器，支持 E2E 测试、分包乱序、丢片、异常帧注入；`make smoke` 用真实二进制跑端到端场景。

## 功能清单

| 能力域 | 状态 | 说明 |
|---|---|---|
| JT/T 808 接入 | 已实现 | 注册鉴权、心跳、位置/报警、参数与属性、文本/事件/提问、电话本、车辆控制、区域与路线、记录仪、司机身份/CAN/运单、多媒体、透传与压缩上报；注册表共 82 个 MsgID，逐条状态见[协议覆盖](docs/protocol-coverage.md) |
| 协议版本 | 已实现 | 消息头区分 2019 与非 2019；2011 仅在 `0x0100` 注册时按消息体长度识别，其余消息按 2013 处理 |
| 苏标主动安全 | 已实现 | `0x1210/0x1211/0x1212` 信令与 `0x30/0x31/0x63/0x64` 码流帧；TCP/UDP 附件服务器、补传、保留期清理、元数据与文件下载 |
| 1078 信令 | 已实现 | `0x9101/0x9102/0x9105/0x9201/0x9202/0x9205/0x9206/0x9207/0x1205/0x1206`，含实时传输、终端回放、资源查询、FTP 上传控制 |
| 1078 媒体 | 已实现 | RTP over UDP/TCP、PS 解复用、H.264 Annex B、G.711A/U、ADTS AAC；HTTP-FLV 播放、RTMP 转推、MPEG-TS 切片录制；视频仅支持 H.264 |
| 集群模式 | 已实现 | 四角色拆分、会话目录、`fixed`/`directory` 下行路由、媒体节点注册与负载分配、附件节点调度、共享对象存储、时钟偏差观测；control 使用共享 MySQL，数据面不连业务库，各角色需能访问同一套共享存储 |
| 存储后端 | 已实现 | `memory` 开箱即用，重启丢数据且不保存定位历史；SQLite 单机持久化；MySQL 多实例共享；SQL 迁移由独立工具 `jt808-migrate` 执行 |
| 下行 outbox（下行指令） | 已实现 | 平台下发的指令先记录再投递，避免进程重启后丢命令；`off`/`memory`/`durable` 三档可选，支持幂等键、命令状态、租约、退避、过期与重投，语义为 at-least-once，可能重复执行 |
| 上行可靠性 | 已实现 | 按定位、批量定位、报警等分类选择 `best_effort` 或 `at_least_once`：前者先应答、可能丢一条，后者先落库再应答、依赖终端重传 |
| 业务 API | 已实现 | `:8008/api` 下的 JSON 接口：查询设备、定位、参数、报警、媒体与附件，下发终端控制、参数设置、区域路线、记录仪等指令，管理播放会话与 FTP 上传；鉴权默认关闭，接入、API 与管理面均未内建 TLS |
| 管理面与可观测性 | 已实现 | `/healthz`、`/readyz`、Prometheus 指标（`/metrics`，四角色均可用，带 `role`/`scope` 标签）、会话运维、历史分页、审计日志、保留期清理；会话/历史只在 control 注册；镜像内置配置默认关闭管理面，`conf/default.yaml` 样例已开启且 token 为空（免鉴权） |
| 终端模拟器 | 已实现 | 注册鉴权、心跳、定位、全量上行、分包乱序/丢片、异常帧注入、UDP 接入 |
| 前端控制台 | 暂未提供 | 只提供 JSON API，界面与账号体系由使用者自建 |
| 媒体转码 / 内置分发 | 暂未提供 | 不做转码；分发依赖 HTTP-FLV 客户端或外部 RTMP 服务器（SRS/lal 等） |

## 架构概览

两种形态共享同一套协议内核：Standalone 把全部角色放在一个进程里；Cluster 拆成四个角色，元数据面集中到 control，数据面只持有连接、媒体流与附件暂存，不连业务库。

```mermaid
---
config:
  theme: redux-color
---
flowchart TB
    TERM["车载终端<br/>JT/T 808 · 苏标 · JT/T 1078"]

    subgraph SA["Standalone：单进程"]
        direction LR
        S["jt-server-standalone<br/>接入 + 协议 + 业务 + API + 媒体 + 附件"]
        SDB[("memory / SQLite / MySQL")]
        S --> SDB
    end

    subgraph CL["Cluster：按角色拆分"]
        direction TB
        subgraph DATA["数据面：不连业务库"]
            GW["jt-signal<br/>808 接入 / 指令编解码 / 分包 / 会话"]@{ shape: procs }
            MED["jt-media<br/>1078 RTP / 帧环 / FLV / 录像切片"]@{ shape: procs }
            ATT["jt-attachment<br/>苏标附件 / 1078 FTP / 转存"]@{ shape: procs }
        end
        subgraph META["元数据面：control 独占"]
            CTL["jt-control<br/>业务 API / outbox / 会话目录 / 节点调度"]@{ shape: procs }
            DB[("MySQL<br/>档案 / 历史 / 报警 / 会话目录 / outbox / 节点注册")]
            CTL --> DB
        end
        OBJ[("共享存储<br/>sharedVolume / S3 兼容 objectStore")]
        GW -- "上行 HTTP · 下行契约" --> CTL
        MED -- "注册 / 心跳 / 会话 / 切片索引" --> CTL
        ATT -- "注册 / 进度 / 恢复点" --> CTL
        MED --> OBJ
        ATT --> OBJ
        CTL --> OBJ
    end

    TERM --> S
    TERM --> GW
    TERM --> MED
    TERM --> ATT
```

| 角色 | 二进制 | 职责 | 是否连业务库 |
|---|---|---|---|
| 808 网关 | `jt-signal` | 808 接入、编解码、分包、应答配对、上行投递与下行契约入口 | 否 |
| 管控 | `jt-control` | 业务处理、API、outbox、会话目录、媒体/附件节点调度、保留期清理 | 是（MySQL） |
| 1078 媒体 | `jt-media` | RTP 接入、播放会话、录像切片与对象存储写入 | 否 |
| 苏标附件 | `jt-attachment` | 附件 TCP/UDP 接入、暂存、切片上传、进度上报、1078 FTP | 否 |
| 单机 | `jt-server-standalone` | 上述全部角色同进程 | 可选 SQLite/MySQL |

上行 pipeline、下行命令链路、1078 播放时序与状态归属见[架构与集群模式](docs/architecture.md)；目录职责、依赖方向与新增仓储/后端/业务模块/协议消息的步骤见[代码结构与扩展指南](docs/codebase.md)。

## 安装与运行

### 快速开始

从 [Releases](https://github.com/fakeyanss/jt808-server-go/releases) 下载对应平台的压缩包，包内有各角色服务端二进制、迁移工具和模拟终端：

```sh
# 包名形如 jt808-server-go_v1.2.3_linux_amd64.tar.gz
tar -xzf jt808-server-go_v1.2.3_linux_amd64.tar.gz
cd jt808-server-go_v1.2.3_linux_amd64

# 启动单机服务：使用内嵌默认配置和 memory 后端，不需要数据库
./jt-server-standalone
```

另开一个终端，启动自带的模拟终端并查询设备列表：

```sh
./jt808-client-go
curl -s http://localhost:8008/api/device
```

设备列表中出现模拟终端的手机号，说明接入、协议处理与查询链路已经打通。

也可以直接用 Docker 镜像跑单机模式：

```sh
docker run -d --name jt808 \
  -p 8080:8080 -p 8081:8081/udp -p 8008:8008 \
  -p 7200:7200 -p 7201:7201/udp \
  -v jt808-data:/app/data -v jt808-logs:/app/logs \
  fakeyanss/jt808-server-go:latest

curl -s http://localhost:8008/api/device
```

镜像默认以 standalone 角色、memory 后端启动，健康检查使用容器内 `/readyz`。SQLite/MySQL、单镜像切换角色与挂载说明见[安装部署](docs/installation.md#5-容器部署docker--compose)。

### 本地编译与运行

前置条件：Go 1.26+、`make`、`bash`。默认配置使用 `memory` 后端，不需要数据库。

```sh
make compile            # 全部入口编译到 target/debug/
make release            # 交叉编译 6 个平台并打包到 target/dist/
make release OS=linux ARCH=arm64   # 只构建单个平台
```

`make compile` 与 `make release` 的二进制清单都来自 [build/targets.tsv](build/targets.tsv)，镜像构建复用同一份清单；增删入口只改这一个文件。

```sh
# 单机运行（单进程承担全部角色）
./target/debug/jt-server-standalone -c conf/default.yaml

# 配置里的 database 段改成 sqlite 或 mysql 后，首次部署或升级时执行迁移
./target/debug/jt808-migrate -c conf/default.yaml
```

默认端口：

| 入口 | 默认值 | 说明 |
|---|---|---|
| 终端接入 TCP/UDP | `:8080` / `:8081` | 808/1078 信令主连接 |
| 业务 API | `:8008` | `/api`，鉴权默认关闭 |
| 苏标附件 | `:7200` / `:7201/udp` | 默认开启 |
| 1078 RTP | 未启用 | 配置 `mediaServer.port`/`tcpPort` 后开启 |
| 管理面 | `conf/default.yaml` 开启；镜像内置配置未启用 | `admin.enable: true` 后监听 `127.0.0.1:9000`；四角色都提供 `/metrics`，会话/历史仅 control；token 留空即免鉴权 |

### 本地调试

```sh
make run            # go run cmd/jt-server-standalone/main.go -c conf/default.yaml
make run-client     # 模拟终端，读 client/configs/default.yaml
```

仓库自带 VS Code 调试配置 [.vscode/launch.json](.vscode/launch.json)，其中 `Launch Server` 与 `Launch Client` 会以 debug 模式分别启动服务端和模拟终端，可以直接下断点。日志默认写到 `logs/` 目录，级别由 `log.logLevel` 控制。

### Docker 运行

```sh
# 本机构建单架构镜像；多架构构建见安装部署
make dockerbuild IMAGE_TAG=local

docker run -d --name jt808 \
  -p 8080:8080 -p 8081:8081/udp -p 8008:8008 \
  -v jt808-data:/app/data -v jt808-logs:/app/logs \
  fakeyanss/jt808-server-go:local
```

镜像内置 standalone 默认配置；需要改端口、数据库或日志时，把自己的 YAML 挂到 `/etc/jt808/standalone.yaml`，或设置 `JT808_CONFIG` 指向其他路径。

镜像为多架构构建（`linux/amd64`、`linux/arm64`），默认以 standalone 角色启动；首个参数或 `JT808_ROLE` 可以切换 `signal`、`control`、`media`、`attachment`、`migrate`，不需要为每个角色单独构建镜像：

```sh
docker run --rm -e JT808_ROLE=signal \
  -v "$PWD/conf/cluster/jt-signal.yaml:/etc/jt808/signal.yaml:ro" \
  fakeyanss/jt808-server-go:latest
```

模拟终端镜像是独立镜像，只包含 `jt808-client-go`：

```sh
make dockerbuild-client IMAGE_TAG=local
```

挂载点、配置覆盖、环境变量与角色端口见[安装部署](docs/installation.md)。

### Docker Compose

```sh
# memory 后端：一键启动
deploy/standalone-memory/run.sh

# SQLite 后端：先迁移再启动
docker compose -f deploy/standalone-sqlite/docker-compose.yml up -d

# 集群：gateway/control/media/attachment + MySQL
docker compose -f deploy/cluster/docker-compose.yml up -d
```

compose 文件只声明 `image`，`up` 时直接从远程仓库拉取；需要本地镜像时先执行 `make dockerbuild`。集群样例配置在 `conf/cluster/`，四个角色共用同一套共享存储与 MySQL。启动顺序、端口规划、扩容、迁移、备份恢复与故障排查见[安装部署](docs/installation.md)和[运维手册](docs/operations.md)。

### E2E 测试

```sh
make smoke          # 构建真实 server/client 二进制，跑端到端冒烟
make smoke-cluster  # 真实 compose 集群 + 模拟终端，覆盖多网关会话转移与下行路由
```

`make smoke` 会启动真实服务进程，依次验证注册/鉴权/注销、全量上行、常驻心跳与定位、分包乱序/丢片/重发、异常帧拒绝。默认占用 8080/8081/8008，可用 `SMOKE_TCP_PORT`、`SMOKE_UDP_PORT`、`SMOKE_HTTP_PORT` 换端口；需要保留日志时执行 `bash scripts/smoke.sh --keep-logs`。集群冒烟依赖 Docker Compose v2、`go` 和 `curl`。

其他常用检查：

```sh
make test                  # 单元测试
make vet                   # go vet
make test-outbox           # outbox 回归用例
make check-registry-doc    # 协议注册表与覆盖文档一致性
make loadtest              # 本地压测基线，默认 60 秒，可用 LOAD_DURATION 覆盖
```

## 文档

| 文档 | 内容 |
|---|---|
| [安装部署](docs/installation.md) | 前置条件、编译、单机与集群部署、Docker、数据库迁移、端口规划 |
| [配置说明](docs/configuration.md) | 存储、接入、可靠性、附件、媒体、集群、探针与日志配置项 |
| [架构与集群模式](docs/architecture.md) | 消息流转、模块职责、状态归属、角色拆分、会话目录、节点调度与故障语义 |
| [代码结构与扩展](docs/codebase.md) | 目录职责、分层与接口实现对应、依赖方向、新增仓储/后端/业务模块/协议消息步骤 |
| [协议覆盖](docs/protocol-coverage.md) | 808 逐消息状态、1078/苏标信令清单、注册表自动生成段 |
| [业务 API](docs/api.md) | 设备、位置、参数、报警、媒体、附件、播放与 FTP 接口 |
| [运维手册](docs/operations.md) | 探针、指标、保留期、备份恢复、回滚、压测基线与常见问题 |
| [贡献指南](CONTRIBUTING.md) | 分支、提交、检查命令、代码风格、PR 与 review 流程 |
| [安全策略](SECURITY.md) | 漏洞报告渠道与部署安全边界 |
| [历史文档](docs/archive/) | 早期设计、路线图与生态调研，仅作归档，不再维护 |

## 贡献者

感谢所有提交 Issue、Pull Request 和协议实测反馈的贡献者。

<p align="center">
  <a href="https://github.com/fakeyanss" title="fakeyanss"><img src="https://avatars.githubusercontent.com/u/30440198?v=4" width="72" height="72" alt="fakeyanss" /></a>
  &nbsp;&nbsp;
  <a href="https://github.com/ChengDaqi2023" title="ChengDaqi2023"><img src="https://avatars.githubusercontent.com/u/131479795?v=4" width="72" height="72" alt="ChengDaqi2023" /></a>
  &nbsp;&nbsp;
  <a href="https://github.com/agideo-code" title="agideo-code"><img src="https://avatars.githubusercontent.com/u/37390606?v=4" width="72" height="72" alt="agideo-code" /></a>
  &nbsp;&nbsp;
  <a href="https://github.com/deferclose" title="deferclose"><img src="https://avatars.githubusercontent.com/u/109125344?v=4" width="72" height="72" alt="deferclose" /></a>
  &nbsp;&nbsp;
  <a href="https://github.com/k2biru" title="k2biru"><img src="https://avatars.githubusercontent.com/u/23555970?v=4" width="72" height="72" alt="k2biru" /></a>
  &nbsp;&nbsp;
  <a href="https://github.com/ryan961" title="ryan961"><img src="https://avatars.githubusercontent.com/u/32825698?v=4" width="72" height="72" alt="ryan961" /></a>
</p>

欢迎通过 Issue 反馈协议联调结果；如果这个项目对你有帮助，欢迎 Star 和 Fork。

## 赞助

如果这个项目对你的工作有帮助，欢迎通过[赞助页](docs/sponsor.md)了解支付宝或微信支持方式。

## 许可证

[MIT](LICENSE)

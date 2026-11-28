# 安装与部署

本文覆盖从源码构建、单机运行、数据库初始化到集群角色部署的完整路径。默认配置使用 `memory` 后端，不需要任何外部依赖。

## 1. 前置条件

| 依赖 | 版本 / 说明 |
|---|---|
| Go | 1.26+ |
| make / bash | 构建脚本依赖 |
| SQLite | 可选；`database.type=sqlite` 时需要可写的库文件路径，驱动为纯 Go，无需 cgo |
| MySQL | 可选；集群模式必须提供共享 MySQL |
| Docker | 可选；验证镜像与 compose |
| NTP/chrony | 集群模式必须；节点判死、会话路由与租约都依赖进程时钟 |

## 2. 获取代码与构建

```sh
git clone https://github.com/fakeyanss/jt808-server-go.git
cd jt808-server-go

make compile            # 全部入口 -> target/debug/
make release            # linux/darwin/windows × amd64/arm64 打包 -> target/dist/
make release OS=linux ARCH=arm64   # 只构建单个平台
```

`make compile`、`make release`、`build/Dockerfile` 与 release workflow 共用 [build/targets.tsv](../build/targets.tsv) 这一份入口清单（二进制名、包路径、是否进镜像、是否进 release 包）。新增或下线入口时只改该文件，不要再在脚本里另抄一份列表。

release 产物形态：每个平台一个压缩包（linux/darwin 为 `tar.gz`，windows 为 `zip`），包内含 `jt-server-standalone`、`jt-signal`、`jt-control`、`jt-media`、`jt-attachment`、`jt808-migrate`、`jt808-client-go` 七个二进制，加 `LICENSE`、`README.md`、`VERSION`；全平台的 `sha256` 校验和由 release workflow 生成。

单机入口是 `jt-server-standalone`：一个进程承担全部角色。它按固定 standalone 形态运行，配置里出现 `server.mode=cluster` 或 cluster 角色时会拒绝启动；需要拆分角色时使用对应的固定角色二进制，避免配置与二进制职责错配。

## 3. 单机运行

```sh
# 使用编译进二进制的内嵌默认配置
./target/debug/jt-server-standalone

# 或读取 YAML
./target/debug/jt-server-standalone -c conf/default.yaml
```

默认监听：

| 入口 | 默认 | 配置 |
|---|---|---|
| 终端接入 TCP | `:8080` | `server.port.tcpPort` |
| 终端接入 UDP | `:8081` | `server.port.udpPort` |
| 业务 API | `:8008` | `server.port.httpPort` |
| 苏标附件 TCP/UDP | `:7200` / `:7201/udp` | `alarmServer.port` / `udpPort` |
| 1078 RTP | 未启用 | `mediaServer.port` / `tcpPort` |
| 管理面（含 `/metrics`） | `conf/default.yaml` 已开启（token 为空，免鉴权）；镜像内置配置未启用 | `admin.enable` + `admin.addr`；四个角色都能开启。生产必须配置 token，留空即整个管理面免鉴权 |
| 探针 | 未启用 | `probes.addr` |

启动横幅由 `server.banner.bannerPath` 指定，默认 `conf/banner.txt`；`server.banner.enable: false` 可关闭。

### 3.1 验证接入链路

```sh
# 终端 2：启动自带模拟终端
make run-client

# 查询已注册设备
curl -s http://localhost:8008/api/device
```

设备列表出现模拟终端手机号，说明接入、协议处理与查询链路已打通。业务 API 鉴权默认关闭；生产环境必须配置 `api.auth.token`。

## 4. 数据库初始化与迁移

SQLite 与 MySQL 都**不会**在服务启动时自动执行 DDL。首次部署或升级后先运行独立迁移工具：

```sh
# 在配置文件中设置 database.type 与连接参数
./target/debug/jt808-migrate -c conf/default.yaml
```

迁移 SQL 分两套目录：

- `internal/repository/sqlite/migrations/`
- `internal/repository/mysql/migrations/`

两套目录版本号必须同步推进。`jt808-migrate` 按 `database.type` 只执行对应目录。主服务启动只校验 `schema_migrations` 版本：版本落后会提示先迁移，版本超前会拒绝启动；检测到旧的 8 位数字版本时会提示重建 dev 库。

MySQL 场景也可以由 DBA 按文件名顺序直接执行 `internal/repository/mysql/migrations/` 下的 SQL，但必须保证 `schema_migrations` 记录与二进制预期一致。

## 5. 容器部署（Docker / Compose）

### 5.1 镜像与标签

镜像名为 `fakeyanss/jt808-server-go`，同时发布 `linux/amd64` 与 `linux/arm64`。版本标签取 Git tag（去掉前缀 `v`），并附带 `latest`；分支与 PR 构建只验证、不推送。

```sh
# 本机构建单架构镜像
make dockerbuild IMAGE_TAG=local

# 本机使用 buildx 构建多架构（需要 buildx 与 QEMU）
docker buildx build --platform linux/amd64,linux/arm64 \
  -f build/Dockerfile -t fakeyanss/jt808-server-go:local .
```

构建阶段的 Go 模块代理默认是官方源 `https://proxy.golang.org,direct`，由 `GOPROXY` 构建参数控制。国内网络构建时显式传入代理即可，只对本次构建生效，不会写进运行镜像：

```sh
docker build -f build/Dockerfile \
  --build-arg GOPROXY=https://goproxy.cn,direct \
  -t fakeyanss/jt808-server-go:local .
```

`make dockerbuild` 不传该参数，等价于使用官方源；需要镜像源时用上面的 `docker build` 命令，或自行追加 `--build-arg`。

镜像内包含 `jt-server-standalone`、`jt-signal`、`jt-control`、`jt-media`、`jt-attachment`、`jt808-migrate` 六个静态二进制，以非 root 用户 `10001:10001` 运行，并带有 CA 证书与时区数据。运行阶段不会写入业务数据；配置、数据与日志都从挂载点读取或写入。

### 5.2 最短运行

默认启动 standalone + `memory` 后端，无需挂载配置：

```sh
docker run -d --name jt808 \
  -p 8080:8080 -p 8081:8081/udp -p 8008:8008 \
  -p 7200:7200 -p 7201:7201/udp \
  -v jt808-data:/app/data -v jt808-logs:/app/logs \
  fakeyanss/jt808-server-go:latest

curl -s http://localhost:8008/api/device
```

默认监听端口：

| 端口 | 用途 |
|---|---|
| `8080/tcp`、`8081/udp` | 808 终端接入 |
| `8008/tcp` | 业务 API |
| `7200/tcp`、`7201/udp` | 苏标附件 |
| `9105/tcp` | 探针（容器内 `127.0.0.1`，默认不发布） |

镜像自带 `HEALTHCHECK`，通过容器内 `http://127.0.0.1:9105/readyz` 判断就绪。手工检查：

```sh
docker inspect --format '{{.State.Health.Status}}' jt808
docker exec jt808 wget -qO- http://127.0.0.1:9105/healthz
docker exec jt808 wget -qO- http://127.0.0.1:9105/readyz
```

### 5.3 单镜像切换角色

默认角色为 `standalone`。首个参数或 `JT808_ROLE` 可切换角色，不需要为每个角色单独构建镜像：

```sh
# 首个参数
docker run --rm fakeyanss/jt808-server-go:latest signal -c /etc/jt808/signal.yaml

# 环境变量
docker run --rm -e JT808_ROLE=signal \
  -v "$PWD/conf/cluster/jt-signal.yaml:/etc/jt808/signal.yaml:ro" \
  fakeyanss/jt808-server-go:latest
```

支持的角色：`standalone`（默认）、`signal`（别名 `gateway`）、`control`、`media`、`attachment`、`migrate`。角色容器会自动读取 `/etc/jt808/<role>.yaml`；也可以显式传 `-c` 或设置 `JT808_CONFIG`。角色与配置中的 `server.mode`、`cluster.roles` 必须匹配，否则启动失败。

集群角色不是开箱即用：需要共享 MySQL、共享存储（`sharedVolume` 或对象存储）以及一致的内部 token，详见[集群角色部署](#6-集群角色部署)与 `conf/cluster/` 下的样例配置。

| 角色 | 主要端口 | 探针示例 | 管理面 / metrics |
|---|---|---|---|
| `signal` | 8080/8081、8008、9101 | 9106 | 9000（同机用 9006） |
| `control` | 8008、9102 | 9108 | 9000 |
| `media` | 7300、7301 | 9107 | 9000（同机用 9007） |
| `attachment` | 7400/7401、7402、7500、7501-7510 | 9109 | 9000（同机用 9009） |

角色容器如果修改了 `probes.addr`，需要同步设置 `JT808_PROBE_ADDR`，否则镜像内置健康检查仍会请求 `127.0.0.1:9105`：

```sh
docker run -e JT808_ROLE=media \
  -e JT808_PROBE_ADDR=127.0.0.1:9107 \
  -v "$PWD/conf/cluster/jt-media.yaml:/etc/jt808/media.yaml:ro" \
  fakeyanss/jt808-server-go:latest
```

### 5.4 挂载点

| 容器路径 | 内容 | 是否必须挂载 |
|---|---|---|
| `/etc/jt808/standalone.yaml` | 镜像内置 standalone 默认配置 | 覆盖配置时挂载 |
| `/etc/jt808/<role>.yaml` | 角色配置 | 角色容器必须提供 |
| `/app/data` | SQLite 库、附件、媒体、上传文件、对象存储本地目录 | 建议 |
| `/app/logs` | 滚动日志 | 建议 |

容器工作目录为 `/app`，配置中的相对路径按该目录解析。进程以 UID/GID `10001` 运行；Linux 上使用 bind mount 时需保证目录可写：

```sh
mkdir -p ./jt808-data ./jt808-logs
sudo chown -R 10001:10001 ./jt808-data ./jt808-logs
```

### 5.5 配置覆盖与环境变量

配置优先级从高到低：

1. 命令行 `-c <path>` / `--config <path>`；
2. 环境变量 `JT808_CONFIG`；
3. 默认路径 `/etc/jt808/<role>.yaml`（standalone 为 `/etc/jt808/standalone.yaml`）。

因此覆盖配置最直接的方式是把宿主机 YAML 挂载到默认路径：

```sh
docker run -d --name jt808 \
  -v "$PWD/my-standalone.yaml:/etc/jt808/standalone.yaml:ro" \
  -p 8080:8080 -p 8008:8008 \
  -v jt808-data:/app/data -v jt808-logs:/app/logs \
  fakeyanss/jt808-server-go:latest
```

镜像读取的环境变量：

| 变量 | 默认值 | 说明 |
|---|---|---|
| `JT808_ROLE` | `standalone` | 运行角色；首个参数优先于该变量 |
| `JT808_CONFIG` | 空 | 配置文件路径；显式 `-c` 优先 |
| `JT808_PROBE_ADDR` | `127.0.0.1:9105` | 健康检查请求的探针地址 |
| `TZ` | `Asia/Shanghai` | 进程时区 |

配置项本身仍以 YAML 为准，环境变量不逐项覆盖 YAML 字段；需要改端口、数据库或集群地址时请挂载完整配置文件。

### 5.6 Compose 示例

```sh
# memory 后端：开箱即跑（docker run 脚本，参数可用环境变量覆盖）
deploy/standalone-memory/run.sh

# SQLite 后端：先执行 migrate，再启动主服务
docker compose -f deploy/standalone-sqlite/docker-compose.yml up -d
```

memory 脚本映射 standalone 默认端口并挂载 `jt808-standalone-data`、`jt808-standalone-logs`；`IMAGE`、`NAME`、`*_PORT`、`DATA_VOLUME`、`LOG_VOLUME`、`TZ` 均可覆盖，停止与清理见脚本头部注释。SQLite 示例使用 `deploy/standalone-sqlite/sqlite.yaml`，迁移服务以 `migrate` 角色运行，成功后主服务才启动。

使用 MySQL 时，复制 `deploy/standalone-sqlite/sqlite.yaml`，把 `database` 段改为：

```yaml
database:
  type: "mysql"
  mysql:
    dsn: "jt808:jt808@tcp(mysql:3306)/jt808?parseTime=true&charset=utf8mb4"
```

先执行迁移，再以同一份配置启动：

```sh
docker run --rm \
  -v "$PWD/mysql.yaml:/etc/jt808/migrate.yaml:ro" \
  fakeyanss/jt808-server-go:latest migrate

docker run -d --name jt808-mysql \
  -e JT808_CONFIG=/etc/jt808/mysql.yaml \
  -v "$PWD/mysql.yaml:/etc/jt808/mysql.yaml:ro" \
  -p 8080:8080 -p 8008:8008 \
  -v jt808-data:/app/data -v jt808-logs:/app/logs \
  fakeyanss/jt808-server-go:latest
```

Compose 文件只声明 `image`，`up` 时直接从远程仓库拉取（缺镜像不会本地构建）。需要本地镜像时用 `make dockerbuild` / `make dockerbuild-client`，或在 `scripts/smoke-cluster.sh` 中由脚本显式构建。

### 5.7 集群 Compose 示例

`deploy/cluster/docker-compose.yml` 编排 gateway、control、media、attachment 四个角色，加 MySQL 与共享卷：

```sh
docker compose -f deploy/cluster/docker-compose.yml up -d
docker compose -f deploy/cluster/docker-compose.yml ps
```

启动顺序由 compose 依赖保证：

1. `mysql` 健康检查通过；
2. `shared-volume-init` 在 `jt808-blobs` 卷写入 `.jt808-shared-volume` 标记；
3. `migrate` 使用 `deploy/cluster/control.yaml` 执行迁移，成功退出；
4. `jt-control` 在迁移完成后启动；
5. `jt-signal`、`jt-media`、`jt-attachment` 在 control 启动后启动，并向 control 注册。

只有 `jt-control` 的配置包含 `database`；`jt-signal`、`jt-media`、`jt-attachment` 不配置数据库。迁移使用 control 配置，修改 MySQL DSN 时只需改 `deploy/cluster/control.yaml`。

挂载点：

| 容器路径 | 卷 | 说明 |
|---|---|---|
| `/app/data/blobs` | `jt808-blobs` | 四角色共享的 `sharedVolume` 根目录与标记文件 |
| `/app/data` | `jt808-<角色>-data` | 各角色本地数据、附件暂存、媒体目录 |
| `/app/logs` | `jt808-logs` | 各角色滚动日志 |
| `/etc/jt808/*.yaml` | `deploy/cluster/*.yaml` | 只读角色配置 |
| `/var/lib/mysql` | `jt808-mysql` | MySQL 数据目录 |

角色端口与探针：

| 服务 | 宿主机端口 | 容器内端口 | 探针 | 管理面 / metrics | 业务库 |
|---|---|---|---|---|---|
| `jt-signal` | `8080/tcp`、`8081/udp`、`9006/tcp` | `8080/8081`、内部下行 `9101`、`9000` | `9106` | `9006` | 否 |
| `jt-control` | `8008/tcp`、`9000/tcp` | `8008`、内部上行 `9102`、`9000` | `9108` | `9000` | MySQL |
| `jt-media` | `7300/tcp`、`7300/udp`、`7301/tcp`、`9007/tcp` | `7300/7301`、`9000` | `9107` | `9007` | 否 |
| `jt-attachment` | `7400/tcp`、`7401/udp`、`7500/tcp`、`7501-7510/tcp`、`9009/tcp` | `7400/7401/7402`、FTP `7500/7501-7510`、`9000` | `9109` | `9009` | 否 |
| `mysql` | 不发布 | `3306` | `mysqladmin ping` | - |

验证节点注册与迁移：

```sh
docker compose -f deploy/cluster/docker-compose.yml logs migrate | tail -5
docker compose -f deploy/cluster/docker-compose.yml exec mysql \
  mysql -ujt808 -pjt808 jt808 -e \
  "select gateway_id,status from gateway_nodes; select node_id,status from media_nodes; select node_id,status from attachment_nodes;"
```

预期看到 `gateway-1`、`media-1`、`attachment-1` 均为 `online`，迁移日志包含 `applied=1`。示例中的 MySQL 密码、`cluster.gateway.token`、`cluster.control.token`、`uplink.http.token` 仅用于本地联调，部署前必须替换。

容器内 `mediaServer.advertiseIp`、`alarmServer.uploadIp`、`cluster.attachment.ftp1078.advertiseIp` 目前是 `127.0.0.1`，只验证容器间启动与注册；终端级冒烟需要改成宿主机可达地址并发布对应端口。

扩容角色时不要直接对同一服务执行 `--scale`：同一份 YAML 会复用 `nodeId` 与 `advertiseUrl`，副本会互相覆盖注册。正确做法是为副本准备独立配置与端口：

- **gateway**：复制 `signal.yaml`，改 `cluster.gateway.nodeId` 和 `advertiseUrl`，新增一个 compose 服务并映射不同宿主机端口。control 使用 `directory` 路由，会按 `gateway_nodes` 自动发现新网关。
- **media**：复制 `media.yaml`，改 `cluster.media.nodeId` 和 `advertiseUrl`，共享 `jt808-blobs`，新增独立媒体数据卷与端口；可在 control 的 `cluster.media.nodes` 增加静态兜底节点。
- **attachment**：复制 `attachment.yaml`，改 `cluster.attachment.nodeId`、`advertiseUrl` 和 FTP 端口，共享 `jt808-blobs`，使用独立暂存卷；同时把新节点加入 control 的 `cluster.attachment.nodes`。
- **control**：control 的上行邮箱是进程内结构，日志明确提示单副本推荐；不要直接水平扩容，需单独评估 outbox、节点注册与下行路由的一致性。

### 5.8 模拟终端镜像

模拟终端使用独立镜像 `fakeyanss/jt808-client-go`，只包含 `jt808-client-go`，不改变服务端镜像：

```sh
make dockerbuild-client IMAGE_TAG=local
# 等价于
docker build -f build/Dockerfile.client -t fakeyanss/jt808-client-go:local .
```

镜像以 UID/GID `10001` 运行，内置默认配置 `/etc/jt808/client.yaml`：`client.conn.remoteAddr` 指向集群网关服务名 `jt-signal:8080`，日志写入 `/app/logs`。配置优先级从高到低：

1. 命令行 `-c <path>` / `--config <path>`；
2. 环境变量 `JT808_CONFIG`；
3. 默认路径 `/etc/jt808/client.yaml`；
4. 二进制内嵌默认配置（`remoteAddr` 为 `localhost:8080`）。

#### 连接集群网关

与 `deploy/cluster/docker-compose.yml` 在同一网络时，用服务名与容器端口即可，镜像默认配置已经指向它：

```sh
docker run --rm --network jt808-cluster_default \
  fakeyanss/jt808-client-go:local -industry-reports
```

`jt808-cluster_default` 由集群 compose 顶层 `name: jt808-cluster` 创建；集群换了项目名时替换成对应网络。终端模拟器已并入集群冒烟覆盖文件 `deploy/smoketest/cluster/docker-compose.yml`，随集群一起启动（由 `make smoke-cluster` / `scripts/smoke-cluster.sh` 使用）；单独试跑可继续用上面的 `docker run`，默认常驻发心跳与位置，加 `-logout` 可注册后注销退出。

#### 外挂配置与参数透传

把宿主机 YAML 挂载到默认路径即可覆盖，命令行开关原样传给 `jt808-client-go`：

```sh
docker run --rm --network jt808-cluster_default \
  -v "$PWD/my-client.yaml:/etc/jt808/client.yaml:ro" \
  fakeyanss/jt808-client-go:local \
  -industry-reports -logout
```

`my-client.yaml` 可直接从 `build/image/client/client.yaml` 复制后修改；故障注入与分包开关同样透传，例如 `-fault-frame bad-checksum`、`-fragment-size 200 -reverse-fragments`。也可以用 `-c /path/in/container` 或 `JT808_CONFIG=/path` 指定其他挂载路径。

#### 连接宿主机服务端

容器内 `localhost` 指向容器自身，连接宿主机 8080 时需要把 `remoteAddr` 改为 `host.docker.internal:8080`：

```sh
docker run --rm --add-host=host.docker.internal:host-gateway \
  -v "$PWD/my-client.yaml:/etc/jt808/client.yaml:ro" \
  fakeyanss/jt808-client-go:local
```

Docker Desktop（macOS/Windows）默认解析 `host.docker.internal`；Linux 需要上面的 `--add-host`，或改用 `--network host` 后直接写 `localhost:8080`。

模拟终端镜像只供测试环境使用，不参与 `make release`、镜像发布流水线与 Docker Hub 推送。

## 6. 集群角色部署

### 6.1 角色与二进制

| 二进制 | 固定角色 | 样例配置 | 探针示例端口 | 是否连业务库 |
|---|---|---|---|---|
| `jt-server-standalone` | `mode=standalone` | `conf/cluster/jt-server-standalone.yaml` | 9105 | 可选 |
| `jt-signal` | `cluster.roles=[gateway]` | `conf/cluster/jt-signal.yaml` | 9106 | 否 |
| `jt-media` | `cluster.roles=[media]` | `conf/cluster/jt-media.yaml` | 9107 | 否 |
| `jt-control` | `cluster.roles=[control]` | `conf/cluster/jt-control.yaml` | 9108 | 是 |
| `jt-attachment` | `cluster.roles=[attachment]` | `conf/cluster/jt-attachment.yaml` | 9109 | 否 |

配置中的角色与二进制不匹配时启动失败，错误信息会提示应使用的二进制。

### 6.2 前置准备

1. **共享 MySQL**：只有 `jt-control` 连库。生产禁止用 SQLite 冒充共享库；`cluster.allowEmbeddedStorage` 仅限本地联调，开启后 `/readyz` 返回 `degraded`。
2. **共享存储**：媒体切片、`0x0801` 图片、苏标附件、1078 FTP 录像共用一套存储。
   - `sharedVolume`：所有角色指向同一 `root`，并创建标记文件 `data/blobs/.jt808-shared-volume`；
   - `objectStore`：S3 兼容对象存储，配置 endpoint、bucket、accessKey、secretKey；`pathStyle` 默认 `true`，兼容 MinIO。
3. **时间同步**：所有主机启用 NTP/chrony，`chronyc tracking` 的 `System time` 偏差应在 100ms 内。节点判死、会话路由、outbox 与任务租约都使用进程时钟。
4. **共享密钥**：`cluster.gateway.token`（control → gateway）、`cluster.control.token`（gateway/media/attachment → control）、`uplink.http.token` 必须一致且使用独立强随机值。
5. **端口规划**：按[配置说明](configuration.md#10-集群配置)核对，避免同机部署撞车。

### 6.3 启动顺序

```sh
# 1) 初始化共享库（使用 control 配置）
./bin/jt808-migrate -c conf/cluster/jt-control.yaml

# 2) 启动 control
./bin/jt-control -c conf/cluster/jt-control.yaml

# 3) 启动媒体与附件节点
./bin/jt-media      -c conf/cluster/jt-media.yaml
./bin/jt-attachment -c conf/cluster/jt-attachment.yaml

# 4) 启动 808 网关
./bin/jt-signal -c conf/cluster/jt-signal.yaml
```

网关可以在 control 之前启动，但设备鉴权会因查不到档案而拒绝；建议先 control，再数据面节点，最后网关。

### 6.4 集群端口

| 用途 | 默认 | 角色 / 配置项 |
|---|---|---|
| 808 主连接 TCP/UDP | 8080 / 8081 | signal，`server.port.*` |
| 业务 HTTP API | 8008 | control，`server.port.httpPort` |
| 管理面 / metrics | 9000 | 四个角色都可开启，`admin.addr`；同机部署错开端口，compose 映射宿主机 9000/9006/9007/9009 |
| gateway 下行契约 | 9101 | signal，`cluster.gateway.addr` |
| control 上行入口 | 9102 | control，`cluster.control.addr` |
| 1078 媒体 TCP/UDP | 7300 | media，`mediaServer.port` |
| 1078 媒体 HTTP / FLV | 7301 | media，`mediaServer.httpPort` |
| 附件 TCP/UDP | 7400 / 7401 | attachment，`alarmServer.port/udpPort` |
| 附件内部 HTTP | 7402 | attachment，`alarmServer.httpPort` |
| 1078 FTP 控制 | 7500 | attachment，`cluster.attachment.ftp1078.port` |
| 1078 FTP 被动端口 | 7501-7510 | attachment，`passivePorts` |
| 探针 | 9105–9109 | 每角色独立，`probes.addr` |

防火墙需要放行终端可达的接入端口、FTP 被动端口段，以及 control 与数据面节点之间的内部 HTTP。

### 6.5 集群验证

```sh
# 每角色探针
curl -s http://<node>:9106/healthz
curl -s http://<node>:9106/readyz

# 管理面 /metrics：四个角色各抓一份；compose 映射的宿主机端口为 9000/9006/9007/9009
# admin.token 非空时带 Authorization；token 为空时直接 curl，不需要该请求头
curl -s -H "Authorization: Bearer $ADMIN_TOKEN" http://<signal>:9006/metrics
curl -s -H "Authorization: Bearer $ADMIN_TOKEN" http://<control>:9000/metrics
curl -s -H "Authorization: Bearer $ADMIN_TOKEN" http://<media>:9007/metrics
curl -s -H "Authorization: Bearer $ADMIN_TOKEN" http://<attachment>:9009/metrics

# token 为空（管理面免鉴权）时：
curl -s http://<control>:9000/metrics

# 容器网络内直接用容器 9000 端口（不经过宿主机映射）
docker compose -f deploy/cluster/docker-compose.yml exec jt-signal \
  curl -fsS -H "Authorization: Bearer admin-token" http://127.0.0.1:9000/metrics | head

# 发起实时播放（control）
curl -s -X POST http://<control>:8008/api/device/<phone>/playback \
  -H 'Content-Type: application/json' \
  -H "Authorization: Bearer $API_TOKEN" \
  -d '{"channel":1,"kind":"live"}'
```

`/readyz` 会按角色检查 `database`、`outbox_backlog`、`control_endpoint`、`media_nodes`、`attachment_nodes`、`attachment_object_store`、磁盘目录等项；未启用的组件不参与判定。

## 7. 升级与回滚

1. 备份数据库与 `data/` 目录；
2. 替换二进制或镜像；
3. 执行 `jt808-migrate` 升级 schema；
4. 启动并检查 `/readyz`；
5. 如需回滚，恢复到升级前的数据库备份；数据库迁移默认只向前，不能只回退二进制。

配置级回滚与保留期调整见[运维手册](operations.md)。

## 8. 相关文档

- [配置说明](configuration.md)
- [架构与集群模式](architecture.md)
- [运维手册](operations.md)
- [业务 API](api.md)

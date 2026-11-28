# syntax=docker/dockerfile:1

# Build stage：静态编译全部角色二进制与迁移工具。
# SQLite 使用纯 Go 驱动（modernc.org/sqlite），可以关闭 cgo，产物可直接放进最小运行镜像。
FROM golang:1.26.10-alpine AS build

# Go 模块代理默认走官方源；国内网络构建时用
# --build-arg GOPROXY=https://goproxy.cn,direct 覆盖，只影响本次构建，不写入运行镜像。
ARG GOPROXY=https://proxy.golang.org,direct
# buildx 会自动注入目标平台；本机 docker build 时为空，脚本回退到 go env。
ARG TARGETOS
ARG TARGETARCH

ENV CGO_ENABLED=0 \
    GOPROXY=${GOPROXY} \
    GOTOOLCHAIN=local

WORKDIR /src

# 统一构建脚本是 bash 写的，构建镜像里补一个 bash；运行时镜像不装。
RUN apk add --no-cache bash

COPY go.mod go.sum ./
RUN go mod download

COPY . .

# 镜像内的二进制清单由 build/targets.tsv 决定（image 列为 1 的目标）。
RUN mkdir -p /out && bash scripts/build.sh image /out

# Runtime stage：Alpine 提供 busybox wget 用于健康检查，额外补 CA 证书与时区数据。
FROM alpine:3.22

ARG VERSION=dev
ARG COMMIT=unknown
ARG BUILD_TIME=unknown

LABEL org.opencontainers.image.title="jt808-server-go" \
      org.opencontainers.image.description="JT/T 808 / JT/T 1078 / 苏标主动安全终端接入服务" \
      org.opencontainers.image.source="https://github.com/fakeyanss/jt808-server-go" \
      org.opencontainers.image.version="${VERSION}" \
      org.opencontainers.image.revision="${COMMIT}" \
      org.opencontainers.image.created="${BUILD_TIME}"

RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -S -g 10001 jt808 && \
    adduser -S -D -H -u 10001 -G jt808 jt808 && \
    mkdir -p /app/data/alarms /app/data/attachments /app/data/blobs /app/data/media /app/data/media-uploads /app/logs /etc/jt808 && \
    chown -R jt808:jt808 /app /etc/jt808

WORKDIR /app

COPY --from=build /out/ /usr/local/bin/
COPY --chown=jt808:jt808 build/image/server/standalone.yaml /etc/jt808/standalone.yaml
COPY --chown=jt808:jt808 build/image/server/entrypoint.sh /usr/local/bin/jt808-entrypoint
COPY --chown=jt808:jt808 build/image/server/healthcheck.sh /usr/local/bin/jt808-healthcheck
RUN chmod 0755 /usr/local/bin/jt808-entrypoint /usr/local/bin/jt808-healthcheck

# 运行时配置与业务数据全部通过 volume 挂载；镜像内只带 standalone 默认配置。
VOLUME ["/app/data", "/app/logs"]

ENV TZ=Asia/Shanghai \
    JT808_ROLE=standalone \
    JT808_PROBE_ADDR=127.0.0.1:9105

# standalone 默认监听端口；角色容器的端口见 docs/installation.md。
EXPOSE 8080/tcp 8081/udp 8008/tcp 7200/tcp 7201/udp 9000/tcp 9105/tcp

HEALTHCHECK --interval=15s --timeout=3s --start-period=10s --retries=3 \
  CMD ["/usr/local/bin/jt808-healthcheck"]

USER jt808:jt808

ENTRYPOINT ["/usr/local/bin/jt808-entrypoint"]
CMD []

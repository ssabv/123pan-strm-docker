# 多阶段构建：golang 编译静态二进制 + 精简 runtime
FROM golang:1.25.6-alpine AS builder

WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/123pan-strm .

FROM alpine:3.20

ENV TZ=Asia/Shanghai \
    DATA_DIR=/data \
    SETTINGS_PATH=/data/settings.yaml \
    CACHE_PATH=/data/cache.json \
    STRM_OUTPUT_DIR=/strm \
    HOST=0.0.0.0 \
    PORT=8000

WORKDIR /app

COPY --from=builder /out/123pan-strm /app/123pan-strm
COPY entrypoint.sh /entrypoint.sh

# 主程序以非 root（uid/gid 10001）运行（L3）；容器以 root 启动，
# entrypoint 先把旧版 root 属主的 /data /strm 修正为 app 属主，
# 再用 su-exec 降权，避免升级后写不了已有数据卷
RUN apk add --no-cache su-exec \
    && addgroup -S -g 10001 app && adduser -S -u 10001 -G app app \
    && mkdir -p /data /strm && chown -R app:app /data /strm /app \
    && chmod +x /entrypoint.sh

EXPOSE 8000

VOLUME ["/data", "/strm"]

ENTRYPOINT ["/entrypoint.sh"]

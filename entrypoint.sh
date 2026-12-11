#!/bin/sh
# 以 root 运行主程序；启动前确保数据目录存在。
set -e

mkdir -p "${DATA_DIR:-/data}" "${STRM_OUTPUT_DIR:-/strm}"
exec /app/123pan-strm "$@"

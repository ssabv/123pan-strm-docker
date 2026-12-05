#!/bin/sh
# 以 root 启动时先修正数据目录属主（旧版以 root 运行，./data ./strm
# 绑定挂载多为 root 属主），再降到非 root 的 app 用户运行主程序。
# 若用户用 --user 指定了非 root 身份启动，则直接以该身份运行。
set -e

if [ "$(id -u)" = "0" ]; then
    data_dir="${DATA_DIR:-/data}"
    strm_dir="${STRM_OUTPUT_DIR:-/strm}"
    mkdir -p "$data_dir" "$strm_dir"
    # /data 体积小，整目录修正，保证旧 root 属主的配置文件可写
    chown -R app:app "$data_dir"
    # /strm 可能有大量文件：仅当顶层目录还不是 app 属主（旧版升级）
    # 时才递归修正，避免每次重启都全量 chown
    if [ "$(stat -c %u "$strm_dir")" != "$(id -u app)" ]; then
        chown -R app:app "$strm_dir"
    fi
    exec su-exec app /app/123pan-strm "$@"
fi

exec /app/123pan-strm "$@"

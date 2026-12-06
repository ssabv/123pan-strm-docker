# 123云盘秒传JSON转STRM无限制挂载工具

[![Docker Image](https://img.shields.io/badge/docker-ready-blue)]()
[![Platform](https://img.shields.io/badge/platform-amd64%20%7C%20arm64-green)]()
[![License](https://img.shields.io/badge/license-GPL--3.0-orange)]()

一个面向 NAS / Docker 的 123 云盘媒体库 STRM 工具。

本项目可以将 123 云盘秒传 JSON 转换为 STRM 文件，并在播放时自动秒传到 123 云盘缓存目录，获取真实下载直链后 302 跳转，适合 Emby / Jellyfin / Plex  等媒体库使用。

## 项目特点

- 秒传 JSON 转 STRM
- 不受 123 云盘容量限制
- Docker 一键部署
- 支持 NAS 长期运行
- 支持 302 直链播放
- 支持 Base62 ETag
- 支持字幕下载
- 支持账号密码 Web UI 配置
- 避免 WebDAV 大目录卡顿

## 多用户版新增能力（本分支）

在原项目上补了三块，实现「一份媒体库，多人各用各的 123 网盘」：

- **Emby 反代**（默认 8097）：改写 `PlaybackInfo`，`Path` / `DirectStreamUrl` 指向带用户签名的播放地址，STRM 直接 302 到 123 CDN。
- **邀请码**：主页 SPA 的「邀请码」页由管理员直接创建用户（开 Emby 账号并绑定其 123 网盘账号），公开注册默认关闭（`INVITE_PUBLIC_REGISTER=true` 才开放 `/invite` 自助开户）；旧 `/admin` 地址直接跳转到 `/#/invites`（管理页不做鉴权，不要开放公网）。管理员创建用户不生成邀请码；仅开启公开注册时才有邀请码流程，邀请码只存 SHA-256。
- **按用户播放**：播放请求 → Emby token 换用户 ID → 邀请码绑定 → 用**该用户自己的 123 账号**秒传取直链；到期/撤销立即停播。本地文件和别的软件生成的 STRM 只有管理员（未绑定邀请码的账号）能播，反代透传给 Emby 正常处理；邀请用户播放/转码/下载一律拒绝。

客户端只填反代地址（如 `http://NAS:8097`），不要直连 Emby 8096，否则会绕过按用户播放。

完整设计、配置项、部署 compose、排障见：[docs/反代与邀请码.md](./docs/反代与邀请码.md)。

## 工作原理

```text
秒传 JSON
  ↓
生成 STRM
  ↓
媒体库读取 STRM
  ↓
请求 /play/{id}/{etag}/{size}/{filename}
  ↓
自动秒传到 123 云盘缓存目录
  ↓
获取真实下载链接
  ↓
302 跳转播放
```

## 镜像

Docker Hub：

```text
ssabc/123pan-strm-docker:latest
```

GHCR：

```text
ghcr.io/ssabv/123pan-strm-docker:latest
```

## 部署

### Docker Run

```bash
docker run -d \
  --name 123pan-strm \
  --restart unless-stopped \
  -p 8000:8000 \
  -e SERVER_BASE=http://你的NAS_IP:8000 \
  -v /你的路径/data:/data \
  -v /你的路径/strm:/strm \
  ssabc/123pan-strm-docker:latest
```

### Docker Compose

```yaml
services:
  123pan-strm:
    image: ssabc/123pan-strm-docker:latest
    container_name: 123pan-strm
    restart: unless-stopped
    ports:
      - "8000:8000"
    environment:
      - TZ=Asia/Shanghai
      - SERVER_BASE=http://你的NAS_IP:8000
    volumes:
      - ./data:/data
      - ./strm:/strm
```

```bash
docker compose up -d
```

## 配置说明

| 配置 | 说明 |
|---|---|
| `SERVER_BASE` | 写入 STRM 的服务地址 |
| `/data` | 持久化配置和 JSON 库 |
| `/strm` | STRM 输出目录 |
| 管理页 | 不做鉴权（不开放公网使用），不要把管理端口暴露到公网 |
| `TRUSTED_PROXIES` | 可信反代 IP/CIDR（逗号分隔）；只有直连对端在名单内才信任 `X-Forwarded-For`，默认不信任 |
| `CORS_ALLOWED_ORIGINS` | 允许跨域的完整 Origin（逗号分隔）；默认仅同源，跨站写请求会被拒绝 |
| `PLAY_EXTRA_HOSTS` | 旧 `server_base` 生成的本项目 STRM 主机（逗号分隔 `host` 或 `host:port`，无端口按管理端口）；主机对不上的 `/play` 格式 STRM 按外部 STRM 处理，邀请用户拒绝 |
| STRM 播放链接 | 无签名、永不过期：新生成 STRM 为旧无签名格式，直连 `/play` 可播（不开反代也行）；已有带签名 STRM 继续兼容播放；旧 `PLAY_LINK_TTL_HOURS` / `PROXY_LINK_TTL_HOURS` 配置忽略、不再生效 |
| 123 直链 | 不做域名白名单，任意 CDN 域名/http/公网 IP 直链均可播（内网地址仍拒绝） |

安全说明：邀请码到期/撤销后立即停播且不会回退项目账号；`PROXY_FALLBACK_GLOBAL` 默认开启（管理员等未绑定用户走项目账号；到期/撤销永不回退）。容器以非 root（uid 10001）运行，已有 root 属主数据卷升级前需 `chown -R 10001:10001` 数据目录。

## Web UI 使用

访问：

```text
http://你的NAS_IP:8000
```

通过左侧菜单（手机端为底部栏）进入「概览」「媒体库」「归档」「邀请码」「反代设置」五个页面（地址分别为 `/#/overview`、`/#/library`、`/#/archive`、`/#/invites`、`/#/proxy`，可收藏直达）。旧入口 `/archive` 和 `/admin` 会分别重定向到 `/#/archive` 与 `/#/invites`；公开注册默认关闭，管理端口无需开放公网；用户由管理员在「邀请码」页创建。

首次配置建议：

1. 设置 123 账号密码
2. 设置服务地址
3. 设置 STRM 输出目录
4. 上传秒传 JSON
5. 保存到库
6. 生成 STRM

Emby 反代、API Key、屏蔽客户端 UA 与播放/预提取 TTL 在「反代设置」页面配置；邀请码管理和归档任务分别位于「邀请码」与「归档」页面。

## 秒传 JSON 来源

秒传 JSON 可以使用：

```text
https://github.com/Bao-qing/123FastLink
```

生成。

测试 JSON：

```text
https://123pan.cn/s/c42ZVv-4Zep3
```

## 媒体库配置

将生成的 STRM 目录添加到：

- Emby
- Jellyfin
- Plex

示例：

```text
/strm/电影
/strm/动漫
/strm/剧集
```

## 常见问题

### 播放时必须运行容器吗？

必须。STRM 文件指向本服务的 `/play` 接口。

### 可以用 127.0.0.1 吗？

如果播放器和服务不在同一台机器，不可以。  
NAS 部署建议使用 NAS 局域网 IP。

### 为什么不使用 WebDAV？

WebDAV 在大目录下容易卡顿，STRM 更适合媒体库扫描。

## 鸣谢

本项目基于以下项目改造：

```text
https://github.com/realcwj/123Pan-Unlimited-WebDAV
```

秒传 JSON 可由以下项目生成：

```text
https://github.com/Bao-qing/123FastLink
```

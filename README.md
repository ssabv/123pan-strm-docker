# 123云盘秒传 JSON → STRM 挂载工具

[![Docker Pulls](https://img.shields.io/docker/pulls/ssabc/123pan-strm-docker?logo=docker)](https://hub.docker.com/r/ssabc/123pan-strm-docker)
[![Platform](https://img.shields.io/badge/platform-amd64%20%7C%20arm64-green)]()
[![Go](https://img.shields.io/badge/Go-1.25-00ADD8?logo=go)](https://go.dev)
[![License](https://img.shields.io/badge/license-GPL--3.0-orange)](./LICENSE)

面向 NAS / Docker 的 123 云盘媒体库工具：把秒传 JSON 转成 STRM，播放时自动秒传到 123 云盘缓存目录、取真实直链并 **302 跳转**，Emby / Jellyfin / Plex 直接当本地盘用，不占云盘容量。

> 支持多用户：一份媒体库，多人各用各的 123 网盘（Emby 反代 + 邀请码 + 按用户播放）。

---

## 目录

- [特性](#特性)
- [工作原理](#工作原理)
- [快速开始](#快速开始)
- [多用户：Emby 反代 + 邀请码](#多用户emby-反代--邀请码)
- [配置项](#配置项)
- [Web UI 使用](#web-ui-使用)
- [秒传 JSON 来源](#秒传-json-来源)
- [媒体库配置](#媒体库配置)
- [常见问题](#常见问题)
- [安全提示](#安全提示)
- [项目结构](#项目结构)
- [鸣谢与许可](#鸣谢与许可)

---

## 特性

| 能力 | 说明 |
|---|---|
| 秒传 JSON → STRM | 一键生成整库 STRM，媒体库直接扫描 |
| 不受容量限制 | 文件留在云端，播放时才秒传到缓存目录 |
| 302 直链播放 | 客户端拿到的是 123 CDN 真实直链，不额外转码转发 |
| Base62 ETag | 支持 123 云盘新的 Base62 ETag 格式 |
| 字幕支持 | 自动下载同名外挂字幕 |
| Web 配置 | 账号密码、服务地址、缓存目录全在网页里设置 |
| 避开 WebDAV 卡顿 | 大目录下 STRM 比 WebDAV 更适合媒体库扫描 |
| 多用户 | 可选 Emby 反代 + 邀请码，按用户走各自的 123 账号 |

---

## 工作原理

```text
秒传 JSON
   ↓ 生成
STRM 文件（内容是一行播放地址）
   ↓ 媒体库扫描
请求 /play/{id}/{etag}/{size}/{filename}
   ↓
自动秒传到 123 云盘缓存目录
   ↓
获取真实下载链接
   ↓
302 跳转到 123 CDN 播放
```

播放请求由本容器处理，所以**播放时容器必须在运行**。

---

## 快速开始

镜像地址：

```text
Docker Hub: ssabc/123pan-strm-docker:latest
GHCR:       ghcr.io/ssabv/123pan-strm-docker:latest
```

### 方式一：docker run

```bash
docker run -d \
  --name 123pan-strm \
  --restart unless-stopped \
  -p 8000:8000 \
  -e TZ=Asia/Shanghai \
  -e SERVER_BASE=http://你的NAS_IP:8000 \
  -v /你的路径/data:/data \
  -v /你的路径/strm:/strm \
  ssabc/123pan-strm-docker:latest
```

### 方式二：docker compose

先在 Emby 后台生成 API Key，并将下例中的 `EMBY_API_KEY` 占位值替换为真实密钥；不要将真实密钥提交到仓库。

```yaml
services:
  emby:
    image: lovechen/embyserver:latest
    container_name: emby
    restart: unless-stopped
    ports:
      - "8096:8096"   # 仅供局域网调试；正式使用请勿公开此端口
    volumes:
      - ./emby/config:/config
      - ./strm:/media/strm
    environment:
      - TZ=Asia/Shanghai

  123pan-strm:
    image: ssabc/123pan-strm-docker:latest
    container_name: 123pan-strm
    restart: unless-stopped
    depends_on:
      - emby
    ports:
      - "8000:8000"   # 管理页 / STRM 生成
      - "8097:8097"   # Emby 反代（客户端连这个，不要直连 8096）
    environment:
      - TZ=Asia/Shanghai
      - SERVER_BASE=http://你的NAS_IP:8000
      - PROXY_ENABLE=true
      - PROXY_PORT=8097
      - EMBY_ADDR=http://emby:8096
      - EMBY_API_KEY=请替换为Emby后台生成的API_KEY
      - PROXY_PUBLIC_BASE=http://你的NAS_IP:8097  # 客户端可访问的反代地址；HTTPS 入口请填写 https:// 域名
      - STRM_PATH_MAP=/media/strm:/strm
    volumes:
      - ./data:/data
      - ./strm:/strm
```

```bash
docker compose up -d
```

> 完整的 Emby + 本服务联合部署示例见 [deploy/docker-compose.example.yml](./deploy/docker-compose.example.yml)。

### 三步跑起来

1. 浏览器打开 `http://你的NAS_IP:8000`，填 123 账号密码、服务地址、STRM 输出目录；
2. 上传秒传 JSON → 保存到库 → 生成 STRM；
3. 把 `/strm` 下的目录加进 Emby / Jellyfin / Plex 媒体库。

---

## 多用户：Emby 反代 + 邀请码

三块拼起来，实现「一份媒体库，多人各用各的 123 网盘」。

| 模块 | 作用 |
|---|---|
| **Emby 反代**（默认 8097） | 改写 `PlaybackInfo`，`Path` / `DirectStreamUrl` 指向带用户签名的播放地址，STRM 直接 302 到 123 CDN |
| **用户管理** | 管理员在「邀请码」页直接建用户（开 Emby 账号 + 绑定其 123 网盘）。**没有公开注册页**，用户只能由管理员创建 |
| **按用户播放** | 播放请求 → Emby token 换用户 ID → 邀请码绑定 → 用**该用户自己的 123 账号**取直链；到期/撤销立即停播 |

关键约束：

- 客户端只填反代地址（如 `http://NAS:8097`），**不要直连 Emby 8096**，否则会绕过按用户播放。
- 邀请用户可正常播放本项目生成的 STRM，并使用自己绑定的 123 账号；仅本地文件和外部 STRM 会被拒绝（仅管理员可播放）。Emby 转码不可用，下载/同步禁用。
- 旧 `/admin` 会跳转到 `/#/invites`；管理员建用户不生成邀请码，邀请码库里只保留历史记录（仅存 SHA-256），列表只露尾号。

> 完整设计、配置项、部署 compose、排障见 [docs/反代与邀请码.md](./docs/反代与邀请码.md)。

---

## 配置项

| 配置 | 说明 |
|---|---|
| `SERVER_BASE` | 写入 STRM 的服务地址，如 `http://192.168.1.10:8000` |
| `/data` | 持久化目录：账号配置、JSON 库、token 缓存 |
| `/strm` | STRM 输出目录，映射到媒体库路径 |
| `TRUSTED_PROXIES` | 可信反代的 IP/CIDR（逗号分隔）；仅控制是否信任其转发的 `X-Forwarded-Proto` |
| `CORS_ALLOWED_ORIGINS` | 允许跨域的完整 Origin（逗号分隔），默认仅同源；跨站写请求直接拒绝 |
| `PLAY_EXTRA_HOSTS` | 旧 `server_base` 生成的本项目 STRM 主机（`host` 或 `host:port`，无端口按管理端口）。主机对不上的 `/play` STRM 按外部 STRM 处理 |
| `PROXY_ENABLE` / `PROXY_PORT` | 是否开启 Emby 反代及其端口（默认 `false` / `8097`） |
| `EMBY_ADDR` / `EMBY_API_KEY` | 上游 Emby 地址与 API Key（Emby 后台 → 高级 → API 密钥） |
| `PROXY_PUBLIC_BASE` | 客户端访问反代用的公网地址，留空按请求 Host 推断 |
| `STRM_PATH_MAP` | Emby 里看到的路径前缀 : 容器内实际路径，多组逗号分隔 |
| `PROXY_BLOCK_UA` | 屏蔽的客户端 UA 关键字（逗号分隔，不区分大小写） |
| `PROXY_FALLBACK_GLOBAL` | 未绑定邀请码的用户（如管理员）是否回退项目账号，默认开；到期/撤销永不回退 |
| `PROXY_PREFETCH_ENABLE` / `PROXY_PREFETCH_TTL_HOURS` | 预提取直链开关与缓存时长（默认 `true` / `2` 小时） |
| `CACHE_FOLDER_ID` | 缓存目录 FileId；`0` 表示播放时自动在根目录建缓存夹并 24h 清理 |
| `SPLIT_FOLDER` | 旧版 `settings.yaml` 兼容字段；当前版本的 STRM 目录按 JSON 内路径生成，不会按条目数量自动拆分 |

STRM 播放链接说明：

- 新生成 STRM 为**无签名、永不过期**格式，直连 `/play` 可播（不开反代也行）。
- 已有带签名 STRM 继续兼容播放。
- 旧 `PLAY_LINK_TTL_HOURS` / `PROXY_LINK_TTL_HOURS` 已忽略，不再生效。
- 123 直链不做域名白名单：任意 CDN 域名 / http / 公网 IP 均可播（内网地址仍拒绝）。

---

## Web UI 使用

访问 `http://你的NAS_IP:8000`，左侧菜单（手机端为底部栏）五个页面：

| 页面 | 地址 |
|---|---|
| 概览 | `/#/overview` |
| 媒体库 | `/#/library` |
| 归档 | `/#/archive` |
| 邀请码 | `/#/invites` |
| 反代设置 | `/#/proxy` |

旧入口 `/archive`、`/admin` 分别重定向到 `/#/archive`、`/#/invites`。

首次配置建议：

1. 设置 123 账号密码
2. 设置服务地址
3. 设置 STRM 输出目录
4. 上传秒传 JSON
5. 保存到库
6. 生成 STRM

Emby 反代、API Key、屏蔽 UA、播放/预提取 TTL 在「反代设置」配置；定时归档见 [docs/定时归档方案.md](./docs/定时归档方案.md)。

---

## 秒传 JSON 来源

用 [123FastLink](https://github.com/Bao-qing/123FastLink) 生成秒传 JSON。

测试 JSON：<https://123pan.cn/s/c42ZVv-4Zep3>

---

## 媒体库配置

把生成的 STRM 目录加进 Emby / Jellyfin / Plex，例如：

```text
/strm/电影
/strm/动漫
/strm/剧集
```

---

## 常见问题

| 问题 | 回答 |
|---|---|
| 播放时必须运行容器吗？ | 项目生成的 STRM 指向本服务的 `/play` 接口，因此播放时容器必须运行；直接播放上游 CDN 链接不经过本服务。 |
| 可以用 `127.0.0.1` 吗？ | 播放器和服务不同机时不行，NAS 部署请用局域网 IP 或域名。 |
| 为什么不直接用 WebDAV？ | 大目录下 WebDAV 容易卡顿，STRM 更适合媒体库扫描。 |
| 改 IP 后旧 STRM 还能播吗？ | 能，把旧主机填进 `PLAY_EXTRA_HOSTS` 即可。 |
| Emby 直连 8096 为什么没按用户计费？ | 8096 绕过了反代，必须连 8097。 |
| 生成 STRM 后媒体库不刷新？ | 在媒体库里手动「扫描媒体库」。当前版本不按条目数量自动拆分目录，目录层级取自秒传 JSON 的文件路径。 |

---

## 安全提示

> [!WARNING]
> - **管理页不做鉴权**，请只在内网使用，不要暴露到公网。
> - 容器以 root 运行（避免数据卷属主/权限问题），数据目录无需改权限即可写入。
> - `settings.yaml` 里的密码 / API Key 均为占位示例，部署前必须换成自己的真实值，不要提交进仓库；密码文件权限应为 `0600`。
> - STRM 内含无签名播放链接与 etag，请把 `/strm` 当敏感目录管理，不要公开分享。
> - 邀请码到期 / 撤销后立即停播，且不会回退到项目账号。

---

## 项目结构

```text
.
├── main.go                     # 入口
├── internal/                   # 业务逻辑（秒传、STRM、反代、邀请码、归档）
├── index.html                  # 内置 SPA 管理页
├── settings.yaml               # 配置模板（含全部配置项注释）
├── docker-compose.yml          # 单服务示例
├── deploy/
│   └── docker-compose.example.yml  # Emby + 本服务联合部署
├── docs/
│   ├── 反代与邀请码.md          # 多用户设计与接口
│   └── 定时归档方案.md          # 扫描 → STRM → 删除
├── FIXES.md                    # 安全审计与修复记录
├── Dockerfile                  # 多阶段构建
└── entrypoint.sh
```

---

## 鸣谢与许可

本项目基于 [realcwj/123Pan-Unlimited-WebDAV](https://github.com/realcwj/123Pan-Unlimited-WebDAV) 改造；秒传 JSON 由 [Bao-qing/123FastLink](https://github.com/Bao-qing/123FastLink) 生成。

以 [GPL-3.0](./LICENSE) 协议开源。

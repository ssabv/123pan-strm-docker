# 123pan-strm-ttd 审计修复说明

对应审计报告 Critical 2 / High 5 / Medium 7 / Low 4，全部处置如下。
（原计划由 Junie(GPT-6) 修复，Junie 授权失败 `Authorization failed`，改由监督方直接修复并补回归测试。）

## Critical

- **C1 已修复**：主管理接口统一鉴权。`/`、`/admin`、`/archive` 页面与 `/api/config`、`/api/libraries*`、`/api/generate`、`/api/sync/all`、`/api/dedup/*`、`/api/orphan/*`、`/api/pan/*`、`/api/task/*`、`/api/mode`、`/api/backup`、`/api/restore/upload`、`/api/archive/jobs*` 全部挂现有 `adminAuth`（Basic，用户名 `admin`，密码来自 `ADMIN_PASSWORD` 或 `data/admin_password.txt`）。管理页面使用根路径 SPA；旧 `/admin`、`/archive` 在鉴权后分别重定向到 `/#/invites`、`/#/archive`，SPA 同源 fetch 自动带凭据。`GET /api/config` 不再回明文密码，只回 `pan_password_set` 是否已设置；前端密码框留空保存表示不修改。`config.json` 落盘时也剥离 `pan_password`（旧密码先迁移到 `settings.yaml` 再剥离，不丢失）。邀请页 `/invite` 与 verify/claim 保持公开（设计如此，另有限流）。
- **C2 已按用户决定回退**：STRM 去掉签名，新生成为旧无签名格式、永不过期，`/play` 无签名直连可播（老用户不开反代也行）；已有带签名 STRM 忽略 `e/s` 参数继续兼容播放。带 `u` 的邀请用户链接与反代 uid 签名不变（邀请逻辑、到期拒绝、本地/外部仅管理员均不变）。UI「播放链接有效期」已移除，旧 `PLAY_LINK_TTL_HOURS`/`PROXY_LINK_TTL_HOURS` 配置忽略、不再生效。

## High

- **H1 已修复**：`ActiveByEmbyUser` 区分「从未绑定」（`errInviteNotClaimed`）与「绑定过但已到期/撤销」（`errInviteNotActive`）；反代对后者直接 403，绝不回退项目账号。`PROXY_FALLBACK_GLOBAL` 默认改为关（代码默认值、`settings.yaml`、compose 示例均为 false），只有显式开启时从未绑定的用户（如管理员）才走项目账号。
- **H2 已修复**：归档 job ID 一律 `sanitizeJobID`（去分隔符与 `..` 点段），且校验最终路径就在 jobs 目录内；保存/删除/历史记录/历史查询都走同一净化，删除与保存的写失败会报错。
- **H3 已修复**：去掉 CORS `*`。同源或 `CORS_ALLOWED_ORIGINS` 白名单才回 `Access-Control-Allow-Origin`（回显 Origin + credentials）；跨站写操作（POST/PUT/DELETE/PATCH）直接 403，含 Origin 校验与无 Origin 时 Referer/Sec-Fetch-Site 兜底；跨站读不回 ACAO 头。
- **H4 已修复**：敏感文件统一 0600 + 临时文件 rename 原子写（`atomicWriteFile`）：`config.json`、`cache.json`、`settings.yaml`、库 JSON（含 etag）、归档任务/历史、邀请库、master key、用户 token、管理员密码、去重备份。已有 `settings.yaml`/`cache.json`/`config.json` 启动时也会收紧到 0600，数据目录新建为 0700。`WriteJSONFile`/`WriteYAMLFile`/`writeLibraryFile`/`SaveConfig` 等改为返回 error，接口层对保存失败返回 500 并记日志，不再吞掉。
- **H5 已修复**：默认不信任 `X-Forwarded-For`，限流键取真实对端；仅当直连对端在 `TRUSTED_PROXIES`（IP/CIDR 逗号分隔）内才认 XFF（`X-Forwarded-Proto` 同理）。限流补齐：claim 10 次/10 分钟、verify 20 次/10 分钟、admin 带凭据失败 20 次/10 分钟后 429（无凭据首访不计数，避免把自己锁死；注意共享 NAT 出口会共享额度）。

## Medium

- **M1 已修复**：管理员密码为空时 fail-closed（503 拒绝所有管理请求，空密码 Basic 不再能过）；密码文件只在真正首次生成时打一次日志，之后启动不再把密码写进日志。
- **M2 已修复**：`mapPath` 先 `path.Clean` 再前缀匹配，校验结果在映射目录内（含符号链接逃逸检查），且只允许 `.strm` 文件；无映射时的同路径回退也只限 `.strm` 且仅在未配置任何映射时。
- **M3 已修复**：主服务改 `http.Server` 并设 ReadHeader/Read/Write/Idle 超时与 MaxHeaderBytes；中间件按路径设请求体上限（库/恢复上传 64MB，其余 8MB，邀请/管理/配置 64KB，`MaxBytesReader`）；恢复上传文件读取限 64MB。反代不设 Write/Read 超时（要透传长连接流），只限请求头/空闲/头大小。
- **M4 已修复**：`getTask` 返回副本；`Config` 加 `settingsMu sync.RWMutex`，`Settings()` 返回副本，配置保存串行化；库摘要缓存返回副本。`go test -race` 通过。
- **M5 已修复**：邀请码 hint 只留末 4 位；旧数据里存的 9 位 hint 在管理列表输出时同样截断到末 4 位。
- **M6 已修复**：播放 302 与取直链日志不再打直链；PlaybackInfo 改写不再把 Emby `api_key` 拼进 DirectStreamUrl/Path（签名已足够鉴权）。
- **M7 已修复**：上游返回 URL 请求前校验 https + host 白名单（默认 `123pan.com`/`123pan.cn` 及子域，IP host 拒绝；CDN 域名不同用 `UPSTREAM_HOST_ALLOWLIST` 追加后缀），跳转 Location 与 `redirect_url` 同样校验，两处取直链实现（项目账号/邀请用户）都覆盖；字幕下载先校验直链且限 64MB，超限拒绝落盘。

## Low

- **L1 已修复**：邀请码/邀请 ID/reservation token 的 `crypto/rand` 失败直接报错，不再退化为时间种子。
- **L2 已修复（保留领域错误）**：接口对外错误统一模糊化（请求格式错误/保存失败/直链解析失败等），细节只记服务端日志。保留用户可理解的领域提示（邀请码无效/到期/已使用、用户名格式等）；任务结果里的路径类错误只对已鉴权的管理员可见。
- **L3 已修复（Emby 镜像除外）**：Dockerfile 改非 root 运行（uid/gid 10001，构建镜像固定 `golang:1.25.6-alpine`）；compose 主镜像改为本地构建固定 tag `123pan-strm-ttd:fixed-1`，不再用 `latest`。`deploy/docker-compose.example.yml` 里的 Emby 镜像仍为 `latest`——上游可用 tag 未核实，不敢臆造固定版本，部署时请自行固定。**升级注意**：已有 root 属主的数据卷需先 `chown -R 10001:10001` 数据/STRM 目录，否则非 root 进程写不进去。
- **L4 已修复**：`settings.yaml` 顶部与相关字段加注释，强调占位密码/API Key 必须修改、不要把真实密钥进仓库、密码文件权限 0600。

## 残留/注意事项

- STRM 文件仍为 0644（Emby 等其它用户需要读），里面含无签名播放链接与 etag，请把 STRM 目录当敏感目录管理，不要公开分享；管理端口不要开放公网。
- 上游直链白名单默认只认 123pan 域名；若实际 CDN 域名不同，播放会报直链校验失败，按日志提示把域名后缀加到 `UPSTREAM_HOST_ALLOWLIST`。
- 未连接真实账号验证播放/归档全流程（按任务要求）；功能可用性由单元/回归测试与代码路径核查保证。

## 测试

新增 `internal/app/security_test.go` 回归测试，覆盖：管理接口未授权 401 清单、config 不回明文、`/play` 无签名/伪造拒绝与生成链接签名有效、job ID 穿越写/删、邀请到期/撤销不回退与默认关回退、CORS/CSRF 跨站写拒绝、XFF 换值绕不过限流与可信反代才认 XFF、admin 空密码 fail-closed 与失败限流、敏感文件 0600、mapPath 穿越、hint 末 4 位、上游 URL 白名单、SaveConfig 剥离密码。

`go test ./...`、`go test -race ./...`、`go vet ./...` 全部通过（Go 1.25.6）。

## 新增功能（预提取直链 + 屏蔽客户端）

- **预提取直链**：浏览剧集列表/详情时后台预提取对应条目直链（单次最多 30 条、全局并发 4），邀请用户用自己账号、管理员走项目账号；邀请用户播放某集时，后台用该用户自己的网盘账号提前解析下一集（同季下一集、没有则下一季第一集，经 Emby `/Shows/{id}/Episodes` 确定）直链并缓存；缓存按「用户+条目+STRM 内容」隔离，不串账号；播放命中缓存直接 302。解析失败不写缓存；到期/撤销用户不预提取、绝不回退项目账号。确定不了下一集（电影等）只缓存当前集，重播/续播命中。配置：`PROXY_PREFETCH_ENABLE`（默认 true）、`PROXY_PREFETCH_TTL_HOURS`（默认 2），settings.yaml 或环境变量均可。
- **屏蔽特定客户端**：已有 `PROXY_BLOCK_UA`（逗号分隔 UA 子串、不区分大小写）在反代全部路径（含播放）生效，命中 403；本次补上环境变量覆盖（此前只能写 settings.yaml），如 `PROXY_BLOCK_UA=Infuse,SenPlayer`。

测试新增 `prefetch_test.go`：缓存按用户隔离、失败不缓存、下一集预提取后播放命中、到期不预提取、屏蔽 UA 在播放路径 403 与环境变量配置。`go test ./...`（45 个测试）、`go vet ./...` 通过。

## 新增功能（UI 配置反代设置）

- SPA「反代设置」页面保留「Emby 反代设置」卡片，可在 UI 配置：启用反代、反代端口、Emby 地址、Emby API Key（不回明文，留空=不修改）、反代公网地址、STRM 路径映射、屏蔽客户端 UA、未绑定用户回退项目账号、预提取开关/缓存有效期，并显示反代运行状态/端口。
- 走现有鉴权管理 API（`GET/POST /api/config`，管理员 Basic 鉴权），保存写入 settings.yaml（0600 原子写）。
- **全部热生效，不用重启**：启停、换端口、换 Emby 地址/Key、屏蔽 UA、预提取等保存后立即应用（同端口原子换反代实例，换端口先绑新端口成功再停旧的）。
- 界面保存过的设置优先于同名环境变量（settings.yaml 里以 `_UI_OVERRIDES` 记录），避免 Docker env 配了之后 UI 改了不生效；没在 UI 保存过的仍以环境变量为准。
- 顺带修复：settings.yaml 里 `PROXY_PORT: 8097` 这类数字写法此前读不出来（靠默认值 8097 掩盖），现在正常读取。

测试新增 `proxy_ui_test.go`：GET 不回 API Key 明文、保存后热启动转发+屏蔽 UA、热更新屏蔽列表、热停止、UI 设置覆盖环境变量、坏端口/地址/路径映射 400。`go test ./...`（46 个测试）、`go test -race ./internal/app/`、`go vet ./...` 通过。

- **管理员首次设置**：全新安装无管理员凭据时打开管理页引导设置账号密码（哈希存 `data/admin_credentials.json`，0600），设置接口仅未设置时可用、设置后关闭；管理页概览可校验旧密码后改新密码。老版本兼容：`ADMIN_PASSWORD` 环境变量、settings.yaml/config.json 老明文、`data/admin_password.txt` 旧随机密码均继续用原密码登录不强制重设，明文来源首次校验时迁移为哈希并剥离/删除明文，其余配置不动；env 设置的密码改密码需改环境变量。

## 后续按用户决定调整（beta 实机反馈）

- **管理页去掉鉴权**：管理页面不开放公网，首次设置/登录/改密码全部移除，管理接口（含选网盘目录）无凭据直接可用；不要把管理端口暴露到公网。`GET /api/config` 仍不回网盘明文密码。
- **直链去掉域名白名单**：123 真实 CDN 域名/IP 不固定，任意 http/https 公网直链放行，仅拒绝本机/内网地址。
- **管理员默认可播**：`PROXY_FALLBACK_GLOBAL` 默认开，管理员等从未绑定用户经反代走项目账号；邀请到期/撤销仍直接拒绝、绝不回退。
- **空密码不冲刷**：老 config.json 带空 `pan_password` 时回退 settings.yaml，保存配置时空账号/空密码不覆盖已存网盘凭据。

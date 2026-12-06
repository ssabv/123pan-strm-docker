package app

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 反代设置（settings.yaml 中以 PROXY_ 前缀）：
//
//	PROXY_ENABLE: true
//	PROXY_PORT: 8097
//	EMBY_ADDR: http://127.0.0.1:8096
//	EMBY_API_KEY: xxx
//	PROXY_PUBLIC_BASE: https://emby.example.com   # 客户端访问反代的地址
//	STRM_PATH_MAP: "/media/strm:/strm"            # Emby 看到的路径前缀:本机路径前缀，可逗号分隔多组
//	PROXY_BLOCK_UA: "Infuse,SenPlayer"            # 命中即拒绝
//	PROXY_FALLBACK_GLOBAL: true                   # 从未绑定邀请码的用户（如管理员）是否走项目账号，默认开；到期/撤销永不回退
//	PROXY_PREFETCH_ENABLE: true                   # 预提取下一集直链（按用户隔离缓存）
//	PROXY_PREFETCH_TTL_HOURS: 2                   # 预提取直链缓存有效期（小时）
//	PLAY_EXTRA_HOSTS: "192.168.1.50:8000,old.example.com"  # 旧 server_base 生成的本项目 STRM 主机（逗号分隔，host 或 host:port，无端口按管理端口）
type ProxyOptions struct {
	Enable         bool
	Port           string
	EmbyAddr       string
	EmbyAPIKey     string
	PublicBase     string
	PathMaps       [][2]string
	BlockUA        []string
	FallbackGlobal bool
	LinkTTL        time.Duration
	PrefetchEnable bool
	PrefetchTTL    time.Duration
	PlayExtraHosts []string
}

func (c *Config) ProxyOptions() ProxyOptions {
	s := c.Settings()
	opt := ProxyOptions{
		Port:           "8097",
		EmbyAddr:       "http://127.0.0.1:8096",
		PublicBase:     "",
		FallbackGlobal: true,
		LinkTTL:        12 * time.Hour,
		PrefetchEnable: true,
		PrefetchTTL:    2 * time.Hour,
	}
	opt.Enable = boolSetting(s, "PROXY_ENABLE", false)
	opt.EmbyAddr = strSetting(s, "EMBY_ADDR", opt.EmbyAddr)
	opt.EmbyAPIKey = strSetting(s, "EMBY_API_KEY", "")
	opt.PublicBase = strings.TrimRight(strSetting(s, "PROXY_PUBLIC_BASE", ""), "/")
	if p := strSetting(s, "PROXY_PORT", ""); p != "" {
		opt.Port = p
	}
	opt.FallbackGlobal = boolSetting(s, "PROXY_FALLBACK_GLOBAL", true)
	// LinkTTL 固定 12 小时：这是反代每次 PlaybackInfo 现生成的 uid 签名链接有效期，
	// 与 STRM 文件无关（STRM 无签名永不过期）；旧 PROXY_LINK_TTL_HOURS 配置忽略。
	opt.PrefetchEnable = boolSetting(s, "PROXY_PREFETCH_ENABLE", true)
	if h := intSetting(s, "PROXY_PREFETCH_TTL_HOURS", 2); h > 0 {
		opt.PrefetchTTL = time.Duration(h) * time.Hour
	}
	for _, pair := range strings.Split(strSetting(s, "STRM_PATH_MAP", ""), ",") {
		pair = strings.TrimSpace(pair)
		if pair == "" {
			continue
		}
		kv := strings.SplitN(pair, ":", 2)
		if len(kv) != 2 {
			continue
		}
		opt.PathMaps = append(opt.PathMaps, [2]string{
			strings.TrimRight(strings.TrimSpace(kv[0]), "/"),
			strings.TrimRight(strings.TrimSpace(kv[1]), "/"),
		})
	}
	for _, ua := range strings.Split(strSetting(s, "PROXY_BLOCK_UA", ""), ",") {
		if ua = strings.TrimSpace(ua); ua != "" {
			opt.BlockUA = append(opt.BlockUA, strings.ToLower(ua))
		}
	}
	for _, h := range strings.Split(strSetting(s, "PLAY_EXTRA_HOSTS", ""), ",") {
		if h = strings.TrimSpace(h); h != "" {
			opt.PlayExtraHosts = append(opt.PlayExtraHosts, h)
		}
	}

	// 环境变量覆盖（Docker 部署时改 env 即可，不必改 settings.yaml）；
	// 但已在管理 UI 保存过的键以 settings.yaml 为准，不再被 env 覆盖。
	uiManaged := map[string]bool{}
	for _, k := range strings.Split(asString(s[uiOverridesKey]), ",") {
		if k = strings.TrimSpace(k); k != "" {
			uiManaged[k] = true
		}
	}
	envVal := func(key string) string {
		if uiManaged[key] {
			return ""
		}
		return os.Getenv(key)
	}
	if v := envVal("PROXY_ENABLE"); v != "" {
		opt.Enable = boolSetting(map[string]any{"v": v}, "v", opt.Enable)
	}
	if v := strings.TrimSpace(envVal("PROXY_PORT")); v != "" {
		opt.Port = v
	}
	if v := strings.TrimSpace(envVal("EMBY_ADDR")); v != "" {
		opt.EmbyAddr = v
	}
	if v := strings.TrimSpace(envVal("EMBY_API_KEY")); v != "" {
		opt.EmbyAPIKey = v
	}
	if v := envVal("PROXY_FALLBACK_GLOBAL"); v != "" {
		opt.FallbackGlobal = boolSetting(map[string]any{"v": v}, "v", opt.FallbackGlobal)
	}
	if v := envVal("PROXY_BLOCK_UA"); v != "" {
		opt.BlockUA = nil
		for _, ua := range strings.Split(v, ",") {
			if ua = strings.TrimSpace(ua); ua != "" {
				opt.BlockUA = append(opt.BlockUA, strings.ToLower(ua))
			}
		}
	}
	if v := envVal("PLAY_EXTRA_HOSTS"); v != "" {
		opt.PlayExtraHosts = nil
		for _, h := range strings.Split(v, ",") {
			if h = strings.TrimSpace(h); h != "" {
				opt.PlayExtraHosts = append(opt.PlayExtraHosts, h)
			}
		}
	}
	if v := envVal("PROXY_PREFETCH_ENABLE"); v != "" {
		opt.PrefetchEnable = boolSetting(map[string]any{"v": v}, "v", opt.PrefetchEnable)
	}
	if v := strings.TrimSpace(envVal("PROXY_PREFETCH_TTL_HOURS")); v != "" {
		if h, err := strconv.Atoi(v); err == nil && h > 0 {
			opt.PrefetchTTL = time.Duration(h) * time.Hour
		}
	}
	if v := strings.TrimSpace(envVal("PROXY_PUBLIC_BASE")); v != "" {
		opt.PublicBase = strings.TrimRight(v, "/")
	}
	if v := strings.TrimSpace(envVal("STRM_PATH_MAP")); v != "" {
		opt.PathMaps = nil
		for _, pair := range strings.Split(v, ",") {
			kv := strings.SplitN(strings.TrimSpace(pair), ":", 2)
			if len(kv) != 2 {
				continue
			}
			opt.PathMaps = append(opt.PathMaps, [2]string{
				strings.TrimRight(strings.TrimSpace(kv[0]), "/"),
				strings.TrimRight(strings.TrimSpace(kv[1]), "/"),
			})
		}
	}
	return opt
}

func strSetting(m map[string]any, key, def string) string {
	switch v := m[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.Itoa(int(v))
	}
	return def
}

func boolSetting(m map[string]any, key string, def bool) bool {
	switch v := m[key].(type) {
	case bool:
		return v
	case string:
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "yes", "on":
			return true
		case "0", "false", "no", "off":
			return false
		}
	case int:
		return v != 0
	case float64:
		return v != 0
	}
	return def
}

func intSetting(m map[string]any, key string, def int) int {
	switch v := m[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n
		}
	}
	return def
}

// PlaybackResolver 抽象“strm 内容 -> 播放直链”，便于单测替换真实网盘
type PlaybackResolver interface {
	ResolveFor(embyUserID string, content string) (string, error)
}

type EmbyProxy struct {
	app    *App
	opt    ProxyOptions
	client *EmbyClient
	rp     *httputil.ReverseProxy
	up     *url.URL

	// resolver 仅用于测试注入；生产走 app.cloud
	resolver PlaybackResolver

	cache        *directLinkCache
	prefetchSem  chan struct{} // 详情预提取全局并发上限
	inflightMu   sync.Mutex
	inflight     map[string]bool
	prefetchDone chan struct{} // 仅测试同步用

	adminMu     sync.Mutex
	adminCache  map[string]adminCacheEntry
	adminRoster map[string]bool // API Key 拉到的管理员名单（归一化 Guid）
	rosterExp   time.Time

	// token→uid 短缓存（60 秒）：PlaybackInfo/stream/详情连续请求
	// 不再每次向 Emby 查 Sessions/Users。key 只存 token 哈希。
	identCache *identityCache
}

// identityCache 锁和 map 同一个对象：热更新新旧实例共享时不会两把锁操作同一 map。
type identityCache struct {
	mu      sync.Mutex
	entries map[string]identCacheEntry
}

type identCacheEntry struct {
	uid    string
	strong bool
	exp    time.Time
}

const identityCacheTTL = 60 * time.Second

func identityCacheKey(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func (p *EmbyProxy) cachedIdentity(tok string) (uid string, strong, ok bool) {
	if p.identCache == nil {
		return "", false, false
	}
	p.identCache.mu.Lock()
	defer p.identCache.mu.Unlock()
	e, hit := p.identCache.entries[identityCacheKey(tok)]
	if !hit || time.Now().After(e.exp) {
		return "", false, false
	}
	return e.uid, e.strong, true
}

// storeIdentity 只缓存成功结果；失败不缓存，Emby 恢复后立即能认。
func (p *EmbyProxy) storeIdentity(tok, uid string, strong bool) {
	if tok == "" || uid == "" {
		return
	}
	if p.identCache == nil {
		p.identCache = &identityCache{entries: map[string]identCacheEntry{}}
	}
	p.identCache.mu.Lock()
	defer p.identCache.mu.Unlock()
	now := time.Now()
	for k, e := range p.identCache.entries {
		if now.After(e.exp) {
			delete(p.identCache.entries, k)
		}
	}
	p.identCache.entries[identityCacheKey(tok)] = identCacheEntry{uid: uid, strong: strong, exp: now.Add(identityCacheTTL)}
}

type adminCacheEntry struct {
	isAdmin bool
	expires time.Time
}

func newEmbyProxy(app *App, opt ProxyOptions) (*EmbyProxy, error) {
	target, err := url.Parse(strings.TrimRight(opt.EmbyAddr, "/"))
	if err != nil {
		return nil, fmt.Errorf("EMBY_ADDR 解析失败: %w", err)
	}
	p := &EmbyProxy{app: app, opt: opt, client: newEmbyClient(opt.EmbyAddr, opt.EmbyAPIKey), up: target, cache: newDirectLinkCache(), prefetchSem: make(chan struct{}, 4), inflight: map[string]bool{}, identCache: &identityCache{entries: map[string]identCacheEntry{}}}
	p.rp = httputil.NewSingleHostReverseProxy(target)
	p.rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("[反代] 上游请求失败 %s %s: %s", r.Method, r.URL.Path, redactLogErr(err))
		w.WriteHeader(http.StatusBadGateway)
		w.Write([]byte("上游 Emby 不可达"))
	}
	// 保留客户端 Host 不被改写，避免 Emby 生成的绝对地址变成内网地址
	director := p.rp.Director
	p.rp.Director = func(r *http.Request) {
		director(r)
		r.Host = target.Host
	}
	p.rp.ModifyResponse = func(resp *http.Response) error {
		// 上游如果返回绝对地址指向内网，替换成对外地址
		if p.opt.PublicBase != "" {
			loc := resp.Header.Get("Location")
			if loc != "" && strings.HasPrefix(loc, p.opt.EmbyAddr) {
				resp.Header.Set("Location", p.opt.PublicBase+strings.TrimPrefix(loc, p.opt.EmbyAddr))
			}
		}
		return nil
	}
	return p, nil
}

func (p *EmbyProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ua := strings.ToLower(r.UserAgent())
	for _, block := range p.opt.BlockUA {
		if block != "" && strings.Contains(ua, block) {
			log.Printf("[反代] 拒绝客户端 UA=%s", r.UserAgent())
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte("当前客户端不允许访问"))
			return
		}
	}

	lp := strings.ToLower(r.URL.Path)
	// /emby 前缀与无前缀是同一组 Emby 接口，拦截规则必须一致，
	// 否则邀请用户加个前缀就能绕过本地/外部媒体的管理员限制。
	mp := lp
	if strings.HasPrefix(mp, "/emby/") {
		mp = strings.TrimPrefix(mp, "/emby")
	}
	switch {
	case strings.HasSuffix(mp, "/playbackinfo") && (r.Method == http.MethodPost || r.Method == http.MethodGet):
		p.handlePlaybackInfo(w, r)
	case strings.HasPrefix(mp, "/videos/") && (strings.Contains(mp, "/stream") || strings.Contains(mp, "/original")):
		p.handleStream(w, r)
	case gatedPlaybackKind(mp) != "":
		p.handleGatedPlayback(w, r, mp)
	case p.opt.PrefetchEnable && isDetailPath(mp, r.Method):
		p.handleDetail(w, r)
	default:
		p.rp.ServeHTTP(w, r)
	}
}

// ---------- 身份识别 ----------

// extractEmbyTokens 按可信度收集请求里的全部 token 候选：请求头
// （当前会话）优先，URL 里的 api_key 最后。旧实现 api_key 排在
// Authorization 之前：同设备切换账号后，缓存的播放 URL 里残留的
// 邀请用户 api_key 会盖掉管理员当前会话的 Authorization Token，
// 管理员被认成邀请用户、外部 STRM 被拒。
func extractEmbyTokens(r *http.Request) []string {
	var out []string
	seen := map[string]bool{}
	add := func(t string) {
		t = strings.TrimSpace(t)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, h := range []string{"X-Emby-Token", "X-MediaBrowser-Token"} {
		add(r.Header.Get(h))
	}
	for _, auth := range []string{r.Header.Get("X-Emby-Authorization"), r.Header.Get("Authorization")} {
		add(authParam(auth, "Token"))
		if v, ok := strings.CutPrefix(auth, "Bearer "); ok {
			add(v)
		}
	}
	for _, q := range []string{"api_key", "X-Emby-Token", "X-MediaBrowser-Token"} {
		add(r.URL.Query().Get(q))
	}
	return out
}

func extractEmbyToken(r *http.Request) string {
	if toks := extractEmbyTokens(r); len(toks) > 0 {
		return toks[0]
	}
	return ""
}

// authParam 从 MediaBrowser Client="..", Token="..", UserId=".." 形式里取参数。
// 必须按参数边界匹配：旧实现用子串查找，Token= 会命中 AccessToken= 之类
// 的同后缀参数，取到别人的值。
func authParam(auth, key string) string {
	if auth == "" {
		return ""
	}
	re := regexp.MustCompile(`(?i)(?:^|[,;]\s*)` + regexp.QuoteMeta(key) + `\s*=\s*(?:"([^"]*)"|([^,;]+))`)
	m := re.FindStringSubmatch(auth)
	if m == nil {
		return ""
	}
	v := m[1]
	if v == "" {
		v = m[2]
	}
	return strings.TrimSpace(v)
}

func isGuidLike(s string) bool {
	s = strings.ReplaceAll(strings.TrimSpace(s), "-", "")
	if len(s) != 32 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// userIDHint 从请求里找客户端自报的 UserId（Authorization 参数 / 查询 / PlaybackInfo body）。
// 只是提示，必须再用 token 向 Emby 核验，不能直接信任。
func userIDHint(r *http.Request, body []byte) string {
	for _, auth := range []string{r.Header.Get("X-Emby-Authorization"), r.Header.Get("Authorization")} {
		if v := authParam(auth, "UserId"); isGuidLike(v) {
			return v
		}
	}
	segs := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	for i, seg := range segs {
		if strings.EqualFold(seg, "users") && i+1 < len(segs) && isGuidLike(segs[i+1]) {
			return segs[i+1]
		}
	}
	for _, q := range []string{"UserId", "userId", "userid"} {
		if v := r.URL.Query().Get(q); isGuidLike(v) {
			return v
		}
	}
	if len(body) > 0 {
		var payload struct {
			UserID string `json:"UserId"`
		}
		if json.Unmarshal(body, &payload) == nil && isGuidLike(payload.UserID) {
			return payload.UserID
		}
	}
	return ""
}

// identity 返回 (embyUserID, token)。token 为空说明请求没带身份。
// Emby 没有 /Users/Me（会把 "Me" 当 Guid 报 500），识别顺序：
//  1. API Key 查 /Sessions，按 AccessToken 精确匹配 token 主人；
//  2. 请求里的 UserId 提示 + 用 token 调 /Users/{Id} 核验；
//  3. /Users/Me（Jellyfin 兼容）；
//  4. 客户端 token 查 /Sessions，同样只认 AccessToken 精确匹配。
//
// 绝不能按 DeviceId 猜：同一台设备登录过管理员和邀请用户两个账号时，
// /Sessions 里两个会话 DeviceId 相同，按设备取第一个会把两人认反——
// 管理员被当邀请用户拒绝外部 STRM、邀请用户被当管理员放行。
func (p *EmbyProxy) identity(r *http.Request) (string, string) {
	return p.identityWithBody(r, nil)
}

func sessionUserByToken(sessions []EmbySession, tok string) string {
	for _, sess := range sessions {
		if sess.UserID != "" && sess.AccessToken != "" && sess.AccessToken == tok {
			return sess.UserID
		}
	}
	return ""
}

// tokenOwnedBy 核验候选 token 确实属于 uid：服务端 API Key 直接认，
// 否则用 API Key 查 /Sessions 按 AccessToken 精确匹配主人。返回命中的
// token（供身份缓存按该 token 存），匹配不到返回空串，不认管理员捷径，
// 交回 resolveTokenIdentity 逐 token 解析。
func (p *EmbyProxy) tokenOwnedBy(toks []string, uid string) string {
	if p.client == nil {
		return ""
	}
	for _, t := range toks {
		if p.client.APIKey != "" && t == p.client.APIKey {
			return t
		}
	}
	sessions, err := p.client.SessionsByAPIKey()
	if err != nil {
		return ""
	}
	for _, t := range toks {
		if sameEmbyUserID(sessionUserByToken(sessions, t), uid) {
			return t
		}
	}
	return ""
}

func (p *EmbyProxy) identityWithBody(r *http.Request, body []byte) (string, string) {
	uid, tok, _ := p.identityDetailed(r, body)
	return uid, tok
}

// identityDetailed 逐个候选 token 解析身份，强证据（会话 AccessToken
// 精确匹配 / 非管理员级 token 自证 UserId）优先；弱证据（管理员级
// 凭据推断的唯一管理员）只作兜底。返回 strong 供 stream 判断能否
// 覆盖签名链接里的 uid。
func (p *EmbyProxy) identityDetailed(r *http.Request, body []byte) (uid, tok string, strong bool) {
	toks := extractEmbyTokens(r)
	if len(toks) == 0 {
		log.Printf("[反代] 身份识别失败: 请求未带 Emby token path=%s", r.URL.Path)
		return "", "", false
	}
	hint := userIDHint(r, body)
	if p.inAdminRoster(hint) {
		// 60 秒内已核验过某候选 token 属于该管理员：免查 Sessions。
		// 只认缓存 uid 与 hint 一致的，不让旧邀请 token 的缓存盖掉捷径。
		for _, t := range toks {
			if u, _, ok := p.cachedIdentity(t); ok && sameEmbyUserID(u, hint) {
				log.Printf("[播放] 身份识别成功 path=%s user=%s 方式=管理员名单缓存 strong=true", r.URL.Path, hint)
				return hint, toks[0], true
			}
		}
		if matched := p.tokenOwnedBy(toks, hint); matched != "" {
			p.storeIdentity(matched, hint, true)
			log.Printf("[播放] 身份识别成功 path=%s user=%s 方式=管理员名单 strong=true", r.URL.Path, hint)
			return hint, toks[0], true
		}
	}
	// 候选按可信度排序，第一个能解析的即当前会话：不能让后面
	// 缓存 URL 里的邀请 api_key（强证据）盖掉前面管理员会话
	// token 的弱证据解析结果，否则又认反。缓存同样按此顺序逐个查。
	var reasons []string
	for _, t := range toks {
		if u, st, ok := p.cachedIdentity(t); ok {
			log.Printf("[播放] 身份识别成功 path=%s user=%s strong=%v hint=%s 方式=缓存", r.URL.Path, u, st, hint)
			return u, t, st
		}
		if u, st, reason := p.resolveTokenIdentity(t, hint); u != "" {
			p.storeIdentity(t, u, st)
			log.Printf("[播放] 身份识别成功 path=%s user=%s strong=%v hint=%s", r.URL.Path, u, st, hint)
			return u, t, st
		} else if reason != "" {
			reasons = append(reasons, reason)
		}
	}
	// 只打原因不打 token：删光邀请用户还被拒时，靠这行定位是
	// API Key 错、Sessions 无 AccessToken 还是提示核验失败。
	log.Printf("[反代] 身份识别失败 path=%s hint=%s 原因: %s", r.URL.Path, hint, strings.Join(reasons, "; "))
	return "", toks[0], false
}

// resolveTokenIdentity 解析单个 token 的主人。
//
// 关键陷阱：UserByID 核验 UserId 提示对管理员 token 不成立——管理员
// token 能查任意用户，提示是邀请用户（客户端缓存的旧 UserId、
// PlaybackInfo body、/Users/{id}/ 路径）时核验照样成功，管理员就被
// 认成邀请用户。服务端 API Key 同理（api_key 参数可能就是它）。
// 所以：先按会话 AccessToken 精确匹配；匹配不到时，若 token 是
// 管理员级凭据（等于服务端 API Key，或能看到别人会话的
// AccessToken），绝不接受非管理员的 UserId 提示，改认唯一管理员。
func (p *EmbyProxy) resolveTokenIdentity(tok, hint string) (string, bool, string) {
	if p.client == nil {
		return "", false, "Emby 客户端未初始化"
	}
	var reasons []string
	adminLevel := p.client.APIKey != "" && tok == p.client.APIKey
	// Sessions(tok) 成功时会话所属用户集合：非管理员 token 只能看到
	// 自己会话，唯一用户即主人；管理员 token 能看到全部。
	var sessionUsers []string
	if !adminLevel {
		if sessions, err := p.client.SessionsByAPIKey(); err == nil {
			if uid := sessionUserByToken(sessions, tok); uid != "" {
				return uid, true, ""
			}
			reasons = append(reasons, "API Key 会话列表无此 token 的 AccessToken（Emby 可能不返回该字段）")
		} else {
			reasons = append(reasons, fmt.Sprintf("API Key 查 Sessions 失败: %v", err))
		}
		if sessions, err := p.client.Sessions(tok); err == nil {
			if uid := sessionUserByToken(sessions, tok); uid != "" {
				return uid, true, ""
			}
			seen := map[string]bool{}
			for _, sess := range sessions {
				if sess.AccessToken != "" && sess.AccessToken != tok {
					adminLevel = true // 能看到别人会话的 token，必是管理员级
				}
				if sess.UserID != "" && !seen[normalizeEmbyUserID(sess.UserID)] {
					seen[normalizeEmbyUserID(sess.UserID)] = true
					sessionUsers = append(sessionUsers, sess.UserID)
				}
			}
			if len(sessions) == 0 {
				reasons = append(reasons, "Sessions 返回空列表")
			}
		} else {
			reasons = append(reasons, fmt.Sprintf("token 查 Sessions 失败: %v", err))
		}
	}
	if hint != "" {
		if u, err := p.client.UserByID(tok, hint); err == nil {
			if !adminLevel {
				// 非管理员 token 只能查自己，核验成功即本人
				return u.ID, true, ""
			}
			if u.Policy.IsAdministrator {
				return u.ID, false, ""
			}
			log.Printf("[反代] 管理员级凭据带非管理员 UserId 提示，忽略提示 user=%s", hint)
		} else {
			reasons = append(reasons, fmt.Sprintf("UserId 提示核验失败: %v", err))
		}
	} else {
		reasons = append(reasons, "请求无 UserId 提示")
	}
	if !adminLevel {
		// Emby 不返回 AccessToken、客户端不带 UserId 提示时上面的
		// 路径全断（删光邀请用户仍显示“仅管理员”就是这条）。
		// 兜底判定 token 等级：能列全部用户的是管理员级凭据；
		// 列不了的是普通用户，其 Sessions 唯一用户即主人。
		if users, err := p.client.ListUsers(tok); err == nil && hasAdministrator(users) {
			adminLevel = true
			if uid := soleAdministratorFrom(users); uid != "" {
				return uid, false, ""
			}
			reasons = append(reasons, "管理员级凭据但管理员不唯一，无法确定主人")
		} else if err == nil {
			// 列得到用户但里面没有管理员：是非管理员的受限列表，
			// 唯一用户即主人，否则靠 Sessions 唯一用户判定。
			if len(users) == 1 {
				return users[0].ID, true, ""
			}
			if len(sessionUsers) == 1 {
				return sessionUsers[0], true, ""
			}
			reasons = append(reasons, "非管理员级凭据且会话用户不唯一，无法确定主人")
		} else {
			reasons = append(reasons, fmt.Sprintf("token 列用户失败（非管理员级）: %v", err))
			if len(sessionUsers) == 1 {
				return sessionUsers[0], true, ""
			}
			if len(sessionUsers) > 1 {
				reasons = append(reasons, "Sessions 含多个用户且无 AccessToken，无法确定主人")
			}
		}
		if u, err := p.client.UserByToken(tok); err == nil {
			return u.ID, true, ""
		} else {
			reasons = append(reasons, fmt.Sprintf("/Users/Me 失败: %v", err))
		}
		return "", false, strings.Join(reasons, "; ")
	}
	// 管理员级凭据但认不出具体管理员：只有一个管理员时认他，
	// 多个则宁可认不出（拦截），也不能认成邀请用户。
	if uid := p.soleAdministratorID(tok); uid != "" {
		return uid, false, ""
	}
	reasons = append(reasons, "管理员级凭据但列用户失败或管理员不唯一")
	return "", false, strings.Join(reasons, "; ")
}

func hasAdministrator(users []EmbyUser) bool {
	for _, u := range users {
		if u.Policy.IsAdministrator {
			return true
		}
	}
	return false
}

func soleAdministratorFrom(users []EmbyUser) string {
	found := ""
	for _, u := range users {
		if u.Policy.IsAdministrator {
			if found != "" && !sameEmbyUserID(found, u.ID) {
				return ""
			}
			found = u.ID
		}
	}
	return found
}

func (p *EmbyProxy) soleAdministratorID(tok string) string {
	users, err := p.client.ListUsers(tok)
	if err != nil {
		return ""
	}
	found := ""
	for _, u := range users {
		if u.Policy.IsAdministrator {
			if found != "" && !sameEmbyUserID(found, u.ID) {
				return ""
			}
			found = u.ID
		}
	}
	return found
}

// ---------- PlaybackInfo 改写 ----------

func (p *EmbyProxy) handlePlaybackInfo(w http.ResponseWriter, r *http.Request) {
	if !p.app.communityAvailable() {
		http.Error(w, "邀请码服务暂不可用，请联系管理员", http.StatusServiceUnavailable)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	r.Body.Close()

	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, p.opt.EmbyAddr+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		log.Printf("[反代] PlaybackInfo 构造上游请求失败: %s", redactLogErr(err))
		http.Error(w, "上游 Emby 不可达", http.StatusBadGateway)
		return
	}
	copyHeaders(upReq.Header, r.Header)
	upReq.Header.Del("Accept-Encoding") // 要改写 JSON，不能让 Emby 返回 gzip
	upReq.Host = p.up.Host

	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(upReq)
	if err != nil {
		log.Printf("[反代] PlaybackInfo 上游失败: %s", redactLogErr(err))
		http.Error(w, "上游 Emby 不可达", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if strings.Contains(resp.Header.Get("Content-Encoding"), "gzip") {
		if zr, zerr := gzip.NewReader(bytes.NewReader(raw)); zerr == nil {
			if plain, rerr := io.ReadAll(io.LimitReader(zr, 8<<20)); rerr == nil {
				raw = plain
			}
			zr.Close()
		}
		resp.Header.Del("Content-Encoding")
	}

	if resp.StatusCode == http.StatusOK {
		rewritten, blocked, err := p.rewritePlaybackInfo(raw, r, body)
		if blocked != "" {
			// 不回 MediaSources，避免把本地路径/外部直链泄露给无权
			// 播放的人。文案按真实原因分：身份识别失败不能再显示
			// “仅管理员”（删光邀请用户还被拒就是被这句误导）。
			status := http.StatusForbidden
			if strings.HasPrefix(blocked, "无法识别播放用户") {
				status = http.StatusUnauthorized
			}
			http.Error(w, blocked, status)
			return
		}
		if err == nil {
			raw = rewritten
		} else {
			log.Printf("[反代] PlaybackInfo 改写失败，原样返回: %v", err)
		}
	}

	copyHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Length")
	w.WriteHeader(resp.StatusCode)
	w.Write(raw)
}

func copyHeaders(dst, src http.Header) {
	for k, vs := range src {
		if isHopHeader(k) {
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

func isHopHeader(k string) bool {
	switch strings.ToLower(k) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailer", "transfer-encoding", "upgrade", "content-length":
		return true
	}
	return false
}

// rewritePlaybackInfo 按媒体来源分流：
//   - 本项目 STRM：强制直链直连，DirectStreamUrl 指向反代带 uid+签名的地址；
//   - 外部 HTTP STRM（别的软件生成、内容是 http/https 直链）：只有管理员能播，
//     像 MediaWarp 一样强制 DirectPlay 改写，stream 再 302 到内容 URL，
//     不走 Emby 中转；邀请用户拦截，不泄露外部直链；
//   - 本地文件：只有管理员能播，原样返回让 Emby 正常处理；邀请用户拦截；
//   - 到期/撤销用户一律拦截。
//
// 返回 blocked 非空时调用方按文案拦截且不透传上游响应。
func (p *EmbyProxy) rewritePlaybackInfo(raw []byte, r *http.Request, reqBody []byte) ([]byte, string, error) {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, "", err
	}
	sources, ok := payload["MediaSources"].([]any)
	if !ok || len(sources) == 0 {
		return nil, "", fmt.Errorf("响应中没有 MediaSources")
	}
	uid, tok := p.identityWithBody(r, reqBody)
	if uid == "" {
		// 身份识别失败时绝不能原样返回外部/本地来源：原样返回等于让
		// Emby 中转播放并泄露外部直链，邀请用户反而能播。直接拦截；
		// 本项目 STRM 保持原样返回的旧兜底。
		for _, s := range sources {
			ms, ok := s.(map[string]any)
			if !ok {
				continue
			}
			itemID, _ := ms["ItemId"].(string)
			if itemID == "" {
				itemID = pathBaseItemID(r.URL.Path)
			}
			msPath, _ := ms["Path"].(string)
			msID0, _ := ms["Id"].(string)
			msProtocol, _ := ms["Protocol"].(string)
			if p.classifySource(itemID, msID0, msPath, msProtocol) != mediaProject {
				log.Printf("[反代] PlaybackInfo 身份识别失败，拦截外部/本地媒体 item=%s", itemID)
				return nil, "无法识别播放用户，请重新登录 Emby 后再试", nil
			}
		}
		return nil, "", fmt.Errorf("未能识别请求用户")
	}
	inv, inactive := p.lookupPlayUserWithToken(uid, tok)
	log.Printf("[播放] PlaybackInfo 开始 user=%s 角色=%s 来源数=%d", uid, playRole(inv, inactive), len(sources))
	if inactive {
		log.Printf("[反代] PlaybackInfo 拒绝 user=%s 原因=到期/撤销", uid)
		return nil, errInviteNotActive.Error(), nil
	}
	exp := time.Now().Add(p.opt.LinkTTL).Unix()

	kept := make([]any, 0, len(sources))
	changed := false
	// 改写成功的本项目来源：改写完成后后台预解析当前集，stream 命中缓存
	type currentTarget struct{ itemID, content string }
	var currents []currentTarget
	var externals []currentTarget
	for _, s := range sources {
		ms, ok := s.(map[string]any)
		if !ok {
			continue
		}
		itemID, _ := ms["ItemId"].(string)
		if itemID == "" {
			itemID = pathBaseItemID(r.URL.Path)
		}
		msPath, _ := ms["Path"].(string)
		msID0, _ := ms["Id"].(string)
		msProtocol, _ := ms["Protocol"].(string)
		kind, content := p.classifySourceContent(itemID, msID0, msPath, msProtocol)
		log.Printf("[播放] PlaybackInfo 分类 item=%s 分类=%s 角色=%s 协议=%s 来源主机=%s", itemID, kind, playRole(inv, inactive), msProtocol, urlHostOnly(msPath))
		if kind != mediaProject && kind != mediaExternalHTTP {
			if inv != nil {
				// 邀请用户：本地来源直接剔除，全部剔除则拦截
				log.Printf("[播放] PlaybackInfo 剔除来源 item=%s 分类=%s 原因=邀请用户不能播本地/未知媒体", itemID, kind)
				changed = true
				continue
			}
			// 管理员：本地来源原样保留，Emby 正常播（含转码）
			log.Printf("[播放] PlaybackInfo 保留来源 item=%s 分类=%s 原因=管理员本地透传", itemID, kind)
			kept = append(kept, ms)
			continue
		}
		if kind == mediaExternalHTTP && inv != nil {
			// 外部 STRM 只有管理员能播：邀请用户剔除，不泄露外部直链
			log.Printf("[播放] PlaybackInfo 剔除来源 item=%s 分类=%s 原因=邀请用户不能播外部STRM", itemID, kind)
			changed = true
			continue
		}
		msID, _ := ms["Id"].(string)
		ms["SupportsDirectPlay"] = true
		ms["SupportsDirectStream"] = false
		ms["SupportsTranscoding"] = false
		delete(ms, "TranscodingUrl")
		delete(ms, "TranscodingSubProtocol")
		delete(ms, "TranscodingContainer")
		// 客户端行为不一致：Web 读 DirectStreamUrl，Infuse/Fileball 等会用 Path 直连，
		// 所以两处都换成带 uid + 签名的反代地址
		// 管理员标记签进链接：stream 请求常不带 token，API Key 又可能
		// 没配/配错、管理员缓存也可能过期，此时靠签名里的 adm 判定，
		// 否则挂着邀请绑定的管理员会被当邀请用户拒绝外部 STRM。
		adm := "0"
		if inv == nil {
			adm = "1"
		}
		sig := p.app.invites.Sign(uid, itemID, fmt.Sprintf("%d", exp), "adm="+adm)
		// 签名已足够鉴权，Emby token 不进 URL，避免进客户端/中间层日志（M6）
		dsu := fmt.Sprintf("/videos/%s/stream?MediaSourceId=%s&Static=true&u=%s&e=%d&a=%s&s=%s",
			url.PathEscape(itemID), url.QueryEscape(msID), url.QueryEscape(uid), exp, adm, sig)
		ms["DirectStreamUrl"] = dsu
		ms["Path"] = p.publicBaseForRequest(r) + dsu
		ms["Protocol"] = "Http"
		kept = append(kept, ms)
		changed = true
		if kind == mediaProject && content != "" {
			currents = append(currents, currentTarget{itemID, content})
		}
		if kind == mediaExternalHTTP && content != "" {
			externals = append(externals, currentTarget{itemID, content})
		}
		log.Printf("[播放] PlaybackInfo 改写直链 item=%s 分类=%s 角色=%s adm=%s", itemID, kind, playRole(inv, inactive), adm)
	}
	log.Printf("[播放] PlaybackInfo 完成 user=%s 角色=%s 保留来源=%d/%d 改写=%v", uid, playRole(inv, inactive), len(kept), len(sources), changed)
	if len(kept) == 0 {
		log.Printf("[反代] PlaybackInfo 拒绝 user=%s 原因=邀请用户播放外部/本地媒体", uid)
		return nil, "该媒体仅管理员可播放", nil
	}
	if !changed {
		// 管理员播本地媒体：原样返回
		return raw, "", nil
	}
	payload["MediaSources"] = kept
	out, err := json.Marshal(payload)
	if err != nil {
		return out, "", err
	}
	// 改写成功：后台预解析当前集（不阻塞 PlaybackInfo 响应）。
	// 管理员回退关闭时本项目 STRM 本就播不了，不拿项目账号预解析。
	// 外部 STRM（仅管理员到这里）：后台预解析最终直链缓存，stream 命中 302
	{
		seen := map[string]bool{}
		for _, c := range externals {
			if seen[c.itemID+"\x00"+c.content] {
				continue
			}
			seen[c.itemID+"\x00"+c.content] = true
			p.prefetchExternal(uid, c.itemID, c.content, r.UserAgent())
		}
	}
	if inv != nil || p.opt.FallbackGlobal {
		seen := map[string]bool{}
		for _, c := range currents {
			if seen[c.itemID+"\x00"+c.content] {
				continue
			}
			seen[c.itemID+"\x00"+c.content] = true
			p.prefetchCurrent(uid, inv, c.itemID, c.content)
		}
	}
	return out, "", nil
}

// ---------- 媒体来源分类与播放权限 ----------

type mediaKind int

const (
	mediaUnknown      mediaKind = iota
	mediaProject                // 本项目 STRM（无签名/带签名旧链接均可）
	mediaExternalHTTP           // 外部 HTTP STRM：别的软件生成，内容是 http/https 直链
	mediaAdminOnly              // 本地文件
)

// 详细播放日志辅助：只打分类/角色/目标域名，绝不打 token/key/完整直链。
func (k mediaKind) String() string {
	switch k {
	case mediaProject:
		return "本项目STRM"
	case mediaExternalHTTP:
		return "外部STRM"
	case mediaAdminOnly:
		return "本地文件"
	default:
		return "未知媒体"
	}
}

func playRole(inv *Invite, inactive bool) string {
	if inactive {
		return "到期/撤销用户"
	}
	if inv != nil {
		return "邀请用户"
	}
	return "管理员"
}

var logURLRe = regexp.MustCompile(`https?://[^\s"']+`)

// redactLogErr 脱敏错误里的 URL：只留 scheme://host/path，去掉查询串
// （api_key、签名 s 等都在查询里，http 失败的 url.Error 会带完整 URL 进日志）。
func redactLogErr(err error) string {
	if err == nil {
		return ""
	}
	return logURLRe.ReplaceAllStringFunc(err.Error(), func(m string) string {
		u, e := url.Parse(m)
		if e != nil || u.Host == "" {
			return "***"
		}
		return u.Scheme + "://" + u.Host + u.Path
	})
}

// urlHostOnly 只取 host:port，不带路径/查询（直链路径和参数不进日志）。
func urlHostOnly(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "-"
	}
	return strings.ToLower(u.Host)
}

// lookupPlayUser 区分邀请用户（已绑定且有效）、到期/撤销（inactive，必须拒绝）
// 与管理员。管理员判定优先看 Emby Policy.IsAdministrator：本人是管理员时
// 即使账号上挂着邀请绑定记录（测试绑定/误存 Guid/到期记录）也按管理员放行，
// 不能显示“邀请用户拒绝”。查不到管理员标记时才回退旧规则（未绑定=管理员）。
func (p *EmbyProxy) lookupPlayUser(uid string) (inv *Invite, inactive bool) {
	return p.lookupPlayUserWithToken(uid, "")
}

func (p *EmbyProxy) lookupPlayUserWithToken(uid, tok string) (inv *Invite, inactive bool) {
	if !p.app.communityAvailable() {
		return nil, true // 无法区分管理员/邀请用户时拒绝，绝不全当管理员
	}
	if p.isEmbyAdministrator(uid, tok) {
		return nil, false
	}
	inv, err := p.app.invites.ActiveByEmbyUser(uid)
	if err == nil {
		return inv, false
	}
	if errors.Is(err, errInviteNotActive) {
		return nil, true
	}
	return nil, false
}

// adminRosterSet 用服务端 API Key 列 Emby 用户，IsAdministrator 的
// 绑定为管理员名单，缓存 5 分钟。身份识别优先认这份名单。
func (p *EmbyProxy) adminRosterSet() map[string]bool {
	p.adminMu.Lock()
	if p.adminRoster != nil && time.Now().Before(p.rosterExp) {
		r := p.adminRoster
		p.adminMu.Unlock()
		return r
	}
	p.adminMu.Unlock()
	if p.client == nil || p.client.APIKey == "" {
		return nil
	}
	users, err := p.client.ListUsers("")
	if err != nil {
		log.Printf("[反代] API Key 拉管理员名单失败: %v", err)
		return nil
	}
	roster := map[string]bool{}
	for _, u := range users {
		if u.Policy.IsAdministrator && u.ID != "" {
			roster[normalizeEmbyUserID(u.ID)] = true
		}
	}
	p.adminMu.Lock()
	p.adminRoster = roster
	p.rosterExp = time.Now().Add(5 * time.Minute)
	p.adminMu.Unlock()
	return roster
}

func (p *EmbyProxy) inAdminRoster(uid string) bool {
	return uid != "" && p.adminRosterSet()[normalizeEmbyUserID(uid)]
}

// isEmbyAdministrator 查 Emby 用户 Policy.IsAdministrator（30 秒缓存，
// 只缓存成功结果）。优先 API Key 查任意用户；无 API Key 时用客户端
// token 查自己。查不到返回 false，调用方回退绑定判定，不误放邀请用户。
func (p *EmbyProxy) isEmbyAdministrator(uid, tok string) bool {
	if uid == "" || p.client == nil {
		return false
	}
	if p.inAdminRoster(uid) {
		return true
	}
	key := normalizeEmbyUserID(uid)
	p.adminMu.Lock()
	if e, ok := p.adminCache[key]; ok && time.Now().Before(e.expires) {
		p.adminMu.Unlock()
		return e.isAdmin
	}
	p.adminMu.Unlock()

	u, err := p.client.UserByIDAdmin(uid)
	if err != nil && tok != "" {
		var err2 error
		u, err2 = p.client.UserByID(tok, uid)
		if err2 != nil {
			log.Printf("[反代] 管理员标记查询失败 user=%s APIKey查: %v; 会话token查: %v", uid, err, err2)
			return false
		}
		err = nil
	}
	if err != nil || u == nil || !sameEmbyUserID(u.ID, uid) {
		log.Printf("[反代] 管理员标记查询失败 user=%s: %v", uid, err)
		return false
	}
	isAdmin := u.Policy.IsAdministrator
	p.adminMu.Lock()
	if p.adminCache == nil {
		p.adminCache = map[string]adminCacheEntry{}
	}
	p.adminCache[key] = adminCacheEntry{isAdmin: isAdmin, expires: time.Now().Add(30 * time.Second)}
	p.adminMu.Unlock()
	return isAdmin
}

// ownPlayHostPorts 本项目 STRM 内容 URL 应指向的自有地址（host:port，
// 端口为有效端口）：配置的 server_base、SERVER_BASE、反代公开地址、
// PLAY_EXTRA_HOSTS 显式放行的旧主机，以及本机回环+管理端口。c8bcf17 照抄 MediaWarp 后只按 Emby 给的
// 内容 URL 分类、丢了来源信息，外部软件生成的 STRM 只要内容长得像
// /play/{id}/{etag}/{size}/{name} 就被误判本项目，邀请用户播放时
// etag/size 被拿去用其账号秒传到邀请缓存文件夹。只认格式不够，
// 必须主机也对得上自有服务；对不上的一律外部 STRM。
func (p *EmbyProxy) ownPlayHostPorts() map[string]bool {
	out := map[string]bool{}
	add := func(base string) {
		base = strings.TrimSpace(base)
		if base == "" {
			return
		}
		if !strings.Contains(base, "://") {
			base = "http://" + base
		}
		if u, err := url.Parse(base); err == nil && u.Host != "" {
			out[strings.ToLower(u.Hostname())+":"+effectivePort(u)] = true
		}
	}
	if p.app != nil && p.app.cfg != nil {
		add(asString(p.app.cfg.Config()["server_base"]))
		add(p.app.cfg.DefaultServerBase)
		add(p.app.cfg.defaultServerBase())
	}
	add(p.opt.PublicBase)
	for _, h := range p.opt.PlayExtraHosts {
		h = strings.TrimSpace(h)
		if h == "" {
			continue
		}
		if strings.Contains(h, "://") {
			add(h)
			continue
		}
		if host, port, err := net.SplitHostPort(h); err == nil && host != "" && port != "" {
			out[strings.ToLower(host)+":"+port] = true
		} else {
			// 无端口条目按管理端口匹配（旧 STRM 多为旧 IP/域名+管理端口）
			out[strings.ToLower(strings.Trim(h, "[]"))+":"+p.managementPort()] = true
		}
	}
	for _, h := range []string{"127.0.0.1", "localhost", "::1"} {
		out[h+":"+p.managementPort()] = true
	}
	return out
}

// managementPort 管理服务端口（本项目 /play 所在端口）。
func (p *EmbyProxy) managementPort() string {
	if p.app != nil && p.app.cfg != nil && p.app.cfg.DefaultPort != "" {
		return p.app.cfg.DefaultPort
	}
	return "8000"
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func (p *EmbyProxy) isOwnPlayURL(content string) bool {
	u, err := url.Parse(strings.TrimSpace(content))
	if err != nil || u.Host == "" {
		return false
	}
	return p.ownPlayHostPorts()[strings.ToLower(u.Hostname())+":"+effectivePort(u)]
}

// isPlayFormat 内容是否长得像本项目 /play 链接（新/旧格式，不看主机）。
func (p *EmbyProxy) isPlayFormat(content string) bool {
	if _, err := parsePlayRef(content); err == nil {
		return true
	}
	_, err := p.parseLegacyPlayRef(content)
	return err == nil
}

// isProjectPlayRef 内容是本项目 /play 格式且主机是自有服务。
// 内容来自 Emby MediaSources 时必须主机对得上（server_base /
// PLAY_EXTRA_HOSTS），同端口外部 /play 链接也判外部，绝不秒传误判。
// localFile=true 表示内容读自本机映射目录内的 .strm 文件且 Emby
// 没给 MediaSources：此时放宽到管理端口，兼容旧 IP/旧 server_base
// 生成的本项目 STRM（既有兼容行为，旧 STRM 不用重新生成）。
func (p *EmbyProxy) isProjectPlayRef(content string, localFile bool) bool {
	if !p.isPlayFormat(content) {
		return false
	}
	if p.isOwnPlayURL(content) {
		return true
	}
	if !localFile {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(content))
	return err == nil && u.Host != "" && effectivePort(u) == p.managementPort()
}

// classifyContent 判断 STRM 内容：本项目格式 / 外部 http(s) 直链 / 其它。
// 内容来自 Emby MediaSources（无文件来源信息）时，/play 格式还必须
// 指向自有 server_base，否则是外部 STRM，邀请用户拒绝、绝不秒传。
func (p *EmbyProxy) classifyContent(content string) mediaKind {
	return p.classifyContentFrom(content, false)
}

// classifyLocalStrmContent 内容读自本机 .strm 文件时分类（见 isProjectPlayRef）。
func (p *EmbyProxy) classifyLocalStrmContent(content string) mediaKind {
	return p.classifyContentFrom(content, true)
}

func (p *EmbyProxy) classifyContentFrom(content string, localFile bool) mediaKind {
	content = strings.TrimSpace(content)
	if p.isProjectPlayRef(content, localFile) {
		return mediaProject
	}
	if p.isPlayFormat(content) {
		// 格式像本项目但主机对不上：分类为外部。日志只打 host:port，
		// 便于管理员判断是外部 STRM 还是旧 server_base 需加 PLAY_EXTRA_HOSTS。
		if u, err := url.Parse(content); err == nil && u.Host != "" {
			log.Printf("[播放] /play 格式 STRM 主机 %s:%s 不是自有 server_base/PLAY_EXTRA_HOSTS，按外部 STRM 处理（邀请用户拒绝）", strings.ToLower(u.Hostname()), effectivePort(u))
		}
	}
	if u, err := url.Parse(content); err == nil && u.Host != "" &&
		(strings.EqualFold(u.Scheme, "http") || strings.EqualFold(u.Scheme, "https")) {
		return mediaExternalHTTP
	}
	return mediaAdminOnly
}

func (p *EmbyProxy) classifyItem(itemID string) (mediaKind, string) {
	return p.classifyItemSource(itemID, "")
}

// classifyItemSource 照 MediaWarp VideosHandler 分类：查 Emby 条目
// （Fields=Path,MediaSources），条目 Path 是 .strm 且来源 Protocol=Http 时，
// 来源 Path 就是 STRM 内容 URL，直接按内容分类——不读本机 .strm 文件、
// 不依赖 STRM_PATH_MAP（外部 STRM 不在本机卷里时旧逻辑读不到文件、
// 分类 unknown，管理员被透传 Emby 走中转，这就是上一版没生效的根因）。
// Emby 没给 MediaSources 时才回退读本机文件。
func (p *EmbyProxy) classifyItemSource(itemID, msID string) (mediaKind, string) {
	item, err := p.client.ItemMedia(itemID)
	if err != nil {
		log.Printf("[播放] 查询条目媒体源失败 item=%s: %v", itemID, err)
		return mediaUnknown, ""
	}
	if !strings.HasSuffix(strings.ToLower(item.Path), ".strm") {
		log.Printf("[播放] 媒体分类 item=%s 分类=%s 依据=条目路径非STRM", itemID, mediaAdminOnly)
		return mediaAdminOnly, "" // 本地文件，MediaWarp 同样透传 Emby
	}
	var picked *EmbyMediaSource
	for i := range item.MediaSources {
		ms := &item.MediaSources[i]
		if msID != "" && strings.EqualFold(ms.ID, msID) {
			picked = ms
			break
		}
		if picked == nil && ms.Path != "" {
			picked = ms
		}
	}
	if picked != nil && (strings.EqualFold(picked.Protocol, "Http") ||
		strings.HasPrefix(picked.Path, "http://") || strings.HasPrefix(picked.Path, "https://")) {
		if kind := p.classifyContent(picked.Path); kind == mediaProject || kind == mediaExternalHTTP {
			log.Printf("[播放] 媒体分类 item=%s 分类=%s 依据=Emby媒体源 内容主机=%s", itemID, kind, urlHostOnly(picked.Path))
			return kind, strings.TrimSpace(picked.Path)
		}
	}
	// 回退：读本机 .strm 文件（配置了路径映射时）
	return p.classifyPath(item.Path)
}

type classifiedSource struct {
	kind    mediaKind
	content string
}

// classifyItemAllSources 多版本：逐个 MediaSource 分类，详情预提取全覆盖。
func (p *EmbyProxy) classifyItemAllSources(itemID string) []classifiedSource {
	item, err := p.client.ItemMedia(itemID)
	if err != nil || !strings.HasSuffix(strings.ToLower(item.Path), ".strm") {
		kind, content := p.classifyItem(itemID)
		return []classifiedSource{{kind, content}}
	}
	var out []classifiedSource
	seen := map[string]bool{}
	for i := range item.MediaSources {
		ms := &item.MediaSources[i]
		if ms.Path == "" || seen[ms.Path] {
			continue
		}
		seen[ms.Path] = true
		if strings.EqualFold(ms.Protocol, "Http") || strings.HasPrefix(ms.Path, "http://") || strings.HasPrefix(ms.Path, "https://") {
			if kind := p.classifyContent(ms.Path); kind == mediaProject || kind == mediaExternalHTTP {
				out = append(out, classifiedSource{kind, strings.TrimSpace(ms.Path)})
			}
		}
	}
	if len(out) == 0 {
		kind, content := p.classifyPath(item.Path)
		return []classifiedSource{{kind, content}}
	}
	return out
}

// classifyPath 按路径/链接分类：.strm 读内容判断，http 链接看是不是本项目
// 格式或外部直链，其余（本地文件）一律管理员专属。
// 外部 HTTP STRM 保留内容 URL，供管理员 stream 时 302（不走 Emby 中转）。
func (p *EmbyProxy) classifyPath(embyPath string) (mediaKind, string) {
	embyPath = strings.TrimSpace(embyPath)
	if embyPath == "" {
		return mediaUnknown, ""
	}
	if strings.HasPrefix(embyPath, "http://") || strings.HasPrefix(embyPath, "https://") {
		if kind := p.classifyContent(embyPath); kind == mediaProject || kind == mediaExternalHTTP {
			return kind, embyPath
		}
		return mediaAdminOnly, ""
	}
	if !strings.HasSuffix(strings.ToLower(embyPath), ".strm") {
		return mediaAdminOnly, ""
	}
	content, err := p.strmContentForPath(embyPath)
	if err != nil {
		log.Printf("[播放] 读取 STRM 失败 path=%s: %v", embyPath, err)
		return mediaUnknown, ""
	}
	content = strings.TrimSpace(content)
	if kind := p.classifyLocalStrmContent(content); kind == mediaProject || kind == mediaExternalHTTP {
		return kind, content
	}
	return mediaAdminOnly, ""
}

// classifySource 给 PlaybackInfo 的单个 MediaSource 分类（照 MediaWarp
// ModifyPlaybackInfo：来源 Path 即 STRM 内容 URL、Protocol=Http）：
// 先按来源 Path/Protocol 判断，判断不了再查条目 MediaSources。
func (p *EmbyProxy) classifySource(itemID, msID, msPath, msProtocol string) mediaKind {
	kind, _ := p.classifySourceContent(itemID, msID, msPath, msProtocol)
	return kind
}

// classifySourceContent 同 classifySource，并带回 STRM 内容，
// 供 PlaybackInfo 改写后预解析当前集（stream 的缓存 key 按内容算）。
func (p *EmbyProxy) classifySourceContent(itemID, msID, msPath, msProtocol string) (mediaKind, string) {
	if strings.HasPrefix(msPath, "http://") || strings.HasPrefix(msPath, "https://") {
		if kind := p.classifyContent(msPath); kind == mediaProject || kind == mediaExternalHTTP {
			return kind, strings.TrimSpace(msPath)
		}
	}
	if kind, content := p.classifyPath(msPath); kind != mediaUnknown && kind != mediaAdminOnly {
		return kind, content
	}
	return p.classifyItemSource(itemID, msID)
}

// gatedPlaybackKind 识别 stream 之外同样能拿到媒体的路径：
// 转码/HLS、下载/文件、字幕。返回类别，空串表示不拦截。
func gatedPlaybackKind(mp string) string {
	switch {
	case strings.HasPrefix(mp, "/videos/") && strings.Contains(mp, "/subtitles/"):
		return "subtitle"
	case strings.HasPrefix(mp, "/videos/") &&
		(strings.HasSuffix(mp, ".m3u8") || strings.Contains(mp, "/hls/") || strings.Contains(mp, "/master.m3u8")):
		return "transcode"
	case strings.HasPrefix(mp, "/items/") && (strings.HasSuffix(mp, "/download") || strings.HasSuffix(mp, "/file")):
		return "download"
	}
	return ""
}

// handleGatedPlayback 守住转码/下载/字幕等旁路：
// 本地/外部媒体只有管理员能经这些路径拿到；邀请用户下载本项目 STRM 会
// 泄露签名链接、转码会让 Emby 借项目账号拉流，同样拒绝（字幕除外）。
// 到期/撤销一律拒绝。无身份请求透传给 Emby 自己鉴权。
func (p *EmbyProxy) handleGatedPlayback(w http.ResponseWriter, r *http.Request, mp string) {
	kind := gatedPlaybackKind(mp)
	itemID := streamItemID(r.URL.Path)
	if itemID == "" {
		itemID = pathBaseItemID(r.URL.Path)
	}
	uid, tok := p.identity(r)
	if uid == "" || itemID == "" {
		p.rp.ServeHTTP(w, r)
		return
	}
	if !p.app.communityAvailable() {
		http.Error(w, "邀请码服务暂不可用，请联系管理员", http.StatusServiceUnavailable)
		return
	}
	inv, inactive := p.lookupPlayUserWithToken(uid, tok)
	log.Printf("[播放] 旁路请求 kind=%s item=%s user=%s 角色=%s", kind, itemID, uid, playRole(inv, inactive))
	if inactive {
		log.Printf("[播放] 旁路拒绝 kind=%s item=%s user=%s 原因=到期/撤销", kind, itemID, uid)
		http.Error(w, errInviteNotActive.Error(), http.StatusForbidden)
		return
	}
	if inv == nil {
		log.Printf("[播放] 旁路放行 kind=%s item=%s user=%s 原因=管理员", kind, itemID, uid)
		p.rp.ServeHTTP(w, r) // 管理员放行
		return
	}
	media, _ := p.classifyItem(itemID)
	log.Printf("[播放] 旁路分类 kind=%s item=%s user=%s 分类=%s", kind, itemID, uid, media)
	if media == mediaProject && kind == "subtitle" {
		log.Printf("[播放] 旁路放行 kind=%s item=%s user=%s 原因=本项目STRM字幕", kind, itemID, uid)
		p.rp.ServeHTTP(w, r)
		return
	}
	log.Printf("[反代] 旁路拒绝 kind=%s item=%s user=%s 原因=邀请用户不能经旁路访问%s", kind, itemID, uid, media)
	http.Error(w, "该媒体仅管理员可播放", http.StatusForbidden)
}

// publicBaseForRequest 客户端实际访问反代用的地址
func (p *EmbyProxy) publicBaseForRequest(r *http.Request) string {
	if p.opt.PublicBase != "" {
		return p.opt.PublicBase
	}
	return forwardedProto(r) + "://" + r.Host
}

// /Items/{id}/PlaybackInfo -> id
func pathBaseItemID(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		if strings.EqualFold(s, "Items") && i+1 < len(segs) {
			return segs[i+1]
		}
	}
	return ""
}

// ---------- 流请求 302 ----------

func (p *EmbyProxy) handleStream(w http.ResponseWriter, r *http.Request) {
	if !p.app.communityAvailable() {
		http.Error(w, "邀请码服务暂不可用，请联系管理员", http.StatusServiceUnavailable)
		return
	}
	itemID := streamItemID(r.URL.Path)
	if itemID == "" {
		http.Error(w, "缺少媒体标识", http.StatusBadRequest)
		return
	}

	uid := r.URL.Query().Get("u")
	log.Printf("[播放] stream 开始 item=%s 签名用户=%s 带签名=%v", itemID, uid, r.URL.Query().Get("s") != "")
	tok := ""
	signedAdmin := false
	expStr := r.URL.Query().Get("e")
	sig := r.URL.Query().Get("s")
	if uid != "" && sig != "" {
		exp, _ := strconv.ParseInt(expStr, 10, 64)
		if exp < time.Now().Unix() {
			log.Printf("[播放] stream 拒绝 item=%s user=%s 原因=播放链接已过期", itemID, uid)
			http.Error(w, "播放链接已过期，请重新发起播放", http.StatusForbidden)
			return
		}
		adm := r.URL.Query().Get("a")
		verified := false
		if adm == "0" || adm == "1" {
			verified = p.app.invites.VerifySign(sig, uid, itemID, expStr, "adm="+adm)
			signedAdmin = verified && adm == "1"
		} else {
			// 旧链接无 adm 标记，按旧签名验
			verified = p.app.invites.VerifySign(sig, uid, itemID, expStr)
		}
		if !verified {
			log.Printf("[播放] stream 拒绝 item=%s user=%s 原因=播放链接签名无效", itemID, uid)
			http.Error(w, "播放链接签名无效", http.StatusForbidden)
			return
		}
		// 签名链接是 bearer 票据，但请求若同时带当前会话 token 且能
		// 强证据认出本人，以本人为准：同设备切账号后缓存的旧签名
		// 链接（u=邀请用户）不能把管理员认成邀请用户；反之邀请用户
		// 拿管理员的签名链接也不能冒充管理员。认不出才用签名 uid。
		if tokUID, tok2, strong := p.identityDetailed(r, nil); tokUID != "" {
			if sameEmbyUserID(tokUID, uid) {
				// 会话 token 要留给管理员标记查询：只靠签名 uid 时
				// tok 为空，API Key 又没配/配错，管理员会被当邀请拒绝。
				tok = tok2
			} else if strong || p.isEmbyAdministrator(tokUID, tok2) {
				log.Printf("[播放] 签名 uid 与当前会话用户不一致，以当前会话为准 signed=%s session=%s", uid, tokUID)
				uid, tok = tokUID, tok2
				signedAdmin = false // 标记属于签名 uid，不能带给当前会话用户
			}
		}
	} else {
		uid, tok = p.identity(r)
	}
	if uid == "" {
		log.Printf("[播放] stream 拒绝 item=%s 原因=无法识别播放用户", itemID)
		http.Error(w, "无法识别播放用户", http.StatusUnauthorized)
		return
	}

	inv, inactive := p.lookupPlayUserWithToken(uid, tok)
	if signedAdmin {
		// PlaybackInfo 时已确认管理员并签进链接：无 token、API Key
		// 配错、缓存过期时也不再被邀请绑定误判。
		inv, inactive = nil, false
	}
	log.Printf("[播放] stream 身份 item=%s user=%s 角色=%s 签名管理员=%v", itemID, uid, playRole(inv, inactive), signedAdmin)
	if inactive {
		// 绑定过但已到期/撤销：必须拒绝，绝不回退项目账号（H1）
		log.Printf("[播放] stream 拒绝 item=%s user=%s 原因=到期/撤销", itemID, uid)
		http.Error(w, errInviteNotActive.Error(), http.StatusForbidden)
		return
	}

	msID := ""
	for k, vs := range r.URL.Query() {
		if strings.EqualFold(k, "MediaSourceId") && len(vs) > 0 {
			msID = vs[0]
		}
	}
	kind, content := p.classifyItemSource(itemID, msID)
	log.Printf("[播放] stream 分类 item=%s user=%s 角色=%s 分类=%s 内容主机=%s", itemID, uid, playRole(inv, inactive), kind, urlHostOnly(content))
	if kind == mediaExternalHTTP {
		if inv != nil {
			// 外部 STRM 只有管理员能播，邀请用户拒绝且不泄露直链
			log.Printf("[播放] 拒绝邀请用户播放外部 STRM item=%s user=%s", itemID, uid)
			http.Error(w, "该媒体仅管理员可播放", http.StatusForbidden)
			return
		}
		// 管理员：照 MediaWarp VideosHandler 302 到 STRM 内容 URL，客户端
		// 直连源站，不走 Emby 中转。外部 STRM 常指向局域网 Alist/OpenList，
		// 不做内网地址拒绝（MediaWarp 也不拦；仅管理员可达，邀请已拒绝）。
		target := p.resolveExternalCached(uid, itemID, content, r.UserAgent())
		log.Printf("[播放] 外部 STRM 302 item=%s user=%s 目标域名=%s", itemID, uid, urlHostOnly(target))
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, target, http.StatusFound)
		return
	}
	if kind != mediaProject {
		if inv != nil {
			// 本地文件只有管理员能播，邀请用户拒绝
			log.Printf("[播放] 拒绝邀请用户播放本地媒体 item=%s user=%s", itemID, uid)
			http.Error(w, "该媒体仅管理员可播放", http.StatusForbidden)
			return
		}
		// 管理员：不拦截，透传给 Emby 正常播
		log.Printf("[播放] 管理员本地媒体透传 item=%s user=%s", itemID, uid)
		p.rp.ServeHTTP(w, r)
		return
	}
	if inv == nil && !p.opt.FallbackGlobal {
		// 本项目 STRM：管理员是否走项目账号仍由回退开关决定
		log.Printf("[播放] stream 拒绝 item=%s user=%s 原因=管理员未绑定且项目账号回退关闭", itemID, uid)
		http.Error(w, "该账号未绑定邀请码，无法播放", http.StatusForbidden)
		return
	}
	if inv == nil {
		log.Printf("[播放] 用户 %s 未绑定邀请码，使用项目账号", uid)
	}
	target, err := p.resolveCached(uid, inv, itemID, content)
	if err != nil {
		log.Printf("[播放] 解析直链失败 item=%s user=%s: %v", itemID, uid, err)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusBadGateway)
		json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": "播放直链解析失败"})
		return
	}
	if inv != nil {
		p.app.invites.MarkPlayed(inv.ID)
	}
	// 后台预提取下一集（仅邀请用户用自己账号；到期/撤销在预提取内再查）
	if inv != nil {
		p.prefetchNext(uid, itemID)
	}
	// 日志只打目标域名，不打完整直链（M6）
	log.Printf("[播放] 302 item=%s user=%s 分类=%s 角色=%s 目标域名=%s", itemID, uid, kind, playRole(inv, inactive), urlHostOnly(target))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, target, http.StatusFound)
}

func streamItemID(p string) string {
	segs := strings.Split(strings.Trim(p, "/"), "/")
	for i, s := range segs {
		if strings.EqualFold(s, "videos") && i+1 < len(segs) {
			return segs[i+1]
		}
	}
	return ""
}

// mapPath 先 Clean 再做前缀匹配，并校验结果仍在映射目录内（M2，防 ../ 穿越）。
// 只允许 .strm 文件，避免把映射目录内其它文件内容读出。
func (p *EmbyProxy) mapPath(embyPath string) (string, bool) {
	clean := path.Clean("/" + strings.TrimPrefix(filepath.ToSlash(embyPath), "/"))
	if !strings.HasSuffix(strings.ToLower(clean), ".strm") {
		return "", false
	}
	bestLen := -1
	best := ""
	bestRoot := ""
	for _, m := range p.opt.PathMaps {
		from := path.Clean("/" + strings.TrimPrefix(filepath.ToSlash(m[0]), "/"))
		to := filepath.Clean(m[1])
		if m[0] == "" || to == "." {
			continue
		}
		if clean == from || strings.HasPrefix(clean, from+"/") {
			if len(from) > bestLen {
				rel := strings.TrimPrefix(clean, from)
				local := filepath.Join(to, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
				// 校验最终路径在映射根目录内
				r, err := filepath.Rel(to, local)
				if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
					continue
				}
				bestLen = len(from)
				best = local
				bestRoot = to
			}
		}
	}
	if bestLen >= 0 {
		// 符号链接逃逸也挡掉（文件存在时）
		if real, err := filepath.EvalSymlinks(best); err == nil {
			if realRoot, err := filepath.EvalSymlinks(bestRoot); err == nil {
				r, err := filepath.Rel(realRoot, real)
				if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
					return "", false
				}
				return real, true
			}
		}
		return best, true
	}
	// 没有配置映射时，若 Emby 与本机路径一致也允许（仍限 .strm，上面已校验）
	if len(p.opt.PathMaps) == 0 {
		if _, err := os.Stat(clean); err == nil {
			return clean, true
		}
	}
	return "", false
}

// resolveFor 邀请用户用自己的账号；普通用户走项目账号。
// 旧无签名 STRM 不用重新生成：反代已识别播放用户，这里只从 STRM 内容
// 取 etag/size（旧格式 /play/{lib_id}/{idx} 查库文件），再用该用户自己
// 账号解析；直连管理端口的无签名 /play 也可播（项目账号）。
func (p *EmbyProxy) resolveFor(uid string, inv *Invite, content string) (string, error) {
	ref, err := parsePlayRef(content)
	if err != nil {
		ref, err = p.parseLegacyPlayRef(content)
	}
	if err != nil {
		// 外部直链/非本项目格式不在这里解析：管理员在 handleStream 已 302
		// 到内容 URL，邀请用户已被拒绝，走到这里一律报错防绕过。
		return "", err
	}
	if !p.isProjectPlayRef(content, true) {
		// 防御纵深：外部软件的 /play 格式链接（主机不是自有 server_base/
		// PLAY_EXTRA_HOSTS 且端口不是管理端口）绝不拿 etag/size 秒传；
		// 同端口旧主机靠分类层（Emby 内容主机校验）拦截，见 isProjectPlayRef。
		return "", errors.New("外部 STRM 不解析秒传")
	}
	if inv != nil {
		if p.app.cloud == nil {
			return "", errors.New("邀请码服务暂不可用")
		}
		return p.app.cloud.Resolve(inv, ref.Name, ref.Etag, ref.Size)
	}
	// 项目账号
	cfg := p.app.cfg.Config()
	fastMode := asString(cfg["mode"]) == "fast"
	u := p.app.getFileURLWithEtagCandidates(ref.Name, ref.Etag, ref.Size, fastMode)
	if isPlaceholderPlayURL(u) {
		return "", fmt.Errorf("项目账号未能解析播放直链")
	}
	return u, nil
}

// PlayRef 从 strm 内容里解出 123 秒传需要的三要素
type PlayRef struct {
	Name string
	Etag string
	Size int64
}

// parsePlayRef 支持：
//  1. 本项目的 /play/{file_id}/{etag}/{size}/{filename}
//  2. 直接给 etag|size|filename 的简化写法 etag:xxxx?size=..&name=..
func parsePlayRef(content string) (*PlayRef, error) {
	u, err := url.Parse(content)
	if err != nil {
		return nil, fmt.Errorf("无法解析媒体源: %v", err)
	}
	if u.Path == "" {
		return nil, errors.New("媒体源为空")
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, s := range segs {
		if strings.EqualFold(s, "play") && i+4 < len(segs) {
			size, err := strconv.ParseInt(segs[i+3], 10, 64)
			if err != nil || size <= 0 {
				return nil, errors.New("媒体源尺寸异常")
			}
			name := strings.Join(segs[i+4:], "/")
			if dec, err := url.PathUnescape(name); err == nil {
				name = dec
			}
			name = path.Base(name)
			if name == "" || name == "." || name == "/" {
				return nil, errors.New("媒体源缺少文件名")
			}
			return &PlayRef{Name: name, Etag: segs[i+2], Size: size}, nil
		}
	}
	return nil, errors.New("媒体源不是 123 网盘 STRM 播放地址")
}

// parseLegacyPlayRef 解析旧格式 /play/{lib_id}/{idx}（无签名旧 STRM）。
// 仅反代内部调用：播放用户已在 handleStream 识别并校验邀请状态，
// 这里只查库文件拿 etag/size/文件名，不做任何账号回退。
func (p *EmbyProxy) parseLegacyPlayRef(content string) (*PlayRef, error) {
	u, err := url.Parse(strings.TrimSpace(content))
	if err != nil {
		return nil, fmt.Errorf("无法解析媒体源: %v", err)
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, s := range segs {
		if !strings.EqualFold(s, "play") || i+2 >= len(segs) || i+3 != len(segs) {
			continue
		}
		libID, err1 := url.PathUnescape(segs[i+1])
		idx, err2 := strconv.Atoi(segs[i+2])
		if err1 != nil || err2 != nil || libID == "" || idx < 0 {
			return nil, errors.New("旧 STRM 播放地址异常")
		}
		lib, err := p.app.cfg.LoadLib(libID)
		if err != nil {
			return nil, errors.New("旧 STRM 对应的媒体库不存在")
		}
		files := asAnySlice(lib["files"])
		if idx >= len(files) {
			return nil, errors.New("旧 STRM 对应的文件不存在")
		}
		fm, _ := files[idx].(map[string]any)
		name := filepath.Base(safeRelPath(asString(fm["path"])))
		etag := asString(fm["etag"])
		size := firstInt64(fm, "size")
		if name == "" || name == "." || etag == "" || size <= 0 {
			return nil, errors.New("旧 STRM 对应的文件信息不完整")
		}
		return &PlayRef{Name: name, Etag: etag, Size: size}, nil
	}
	return nil, errors.New("媒体源不是 123 网盘 STRM 播放地址")
}

// proxySwapHandler 让反代实例可原子替换：UI 保存新设置后换新实例，
// 监听端口不变时连接不中断；换端口/启停才动监听器。
type proxySwapHandler struct {
	cur atomic.Pointer[EmbyProxy]
}

func (h *proxySwapHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if p := h.cur.Load(); p != nil {
		p.ServeHTTP(w, r)
		return
	}
	http.Error(w, "反代未启用", http.StatusServiceUnavailable)
}

// RunEmbyProxy 按当前设置启动/同步反代（启动时与 UI 保存后都走这里，全部热生效）
func (a *App) RunEmbyProxy() error {
	return a.reconcileProxy()
}

func (a *App) reconcileProxy() error {
	opt := a.cfg.ProxyOptions()
	a.proxyMu.Lock()
	defer a.proxyMu.Unlock()

	// 同步邀请开户用的 Emby 客户端（地址/Key 改了立即生效）
	a.emby.Store(newEmbyClient(opt.EmbyAddr, opt.EmbyAPIKey))

	if !opt.Enable {
		if a.proxySrv != nil {
			a.proxySrv.Close()
			a.proxySrv, a.proxyLn, a.proxyPort = nil, nil, ""
			log.Printf("[反代] 已停止")
		}
		return nil
	}
	if opt.EmbyAddr == "" {
		return fmt.Errorf("已开启反代但未配置 EMBY_ADDR")
	}
	if opt.EmbyAPIKey == "" {
		log.Printf("[反代] 警告：未配置 EMBY_API_KEY，创建用户/查询条目会失败")
	}
	inst, err := newEmbyProxy(a, opt)
	if err != nil {
		return err
	}
	// 热更新保留直链/身份缓存，避免每次保存设置后详情预提取/播放重新刷接口
	if a.proxyHandler != nil {
		if old := a.proxyHandler.cur.Load(); old != nil {
			if old.cache != nil {
				inst.cache = old.cache
			}
			inst.identCache = old.identCache
		}
	}
	if a.proxySrv != nil && a.proxyPort == opt.Port {
		// 端口不变：原子换实例，其余设置（上游/屏蔽UA/预提取等）立即生效
		a.proxyHandler.cur.Store(inst)
		log.Printf("[反代] 设置已热更新 -> %s", opt.EmbyAddr)
		return nil
	}
	// 首次启动或换端口：先绑新端口成功再停旧的，绑失败保留旧反代
	ln, err := net.Listen("tcp", ":"+opt.Port)
	if err != nil {
		return fmt.Errorf("反代端口 %s 监听失败: %w", opt.Port, err)
	}
	handler := &proxySwapHandler{}
	handler.cur.Store(inst)
	// 不设 WriteTimeout/ReadTimeout：反代要透传长连接流；只限请求头与空闲连接（M3）
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 20 * time.Second, IdleTimeout: 120 * time.Second, MaxHeaderBytes: 1 << 20}
	if a.proxySrv != nil {
		a.proxySrv.Close()
	}
	a.proxySrv, a.proxyLn, a.proxyPort, a.proxyHandler = srv, ln, opt.Port, handler
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("[反代] 服务退出: %v", err)
		}
	}()
	log.Printf("[反代] Emby 反代已启动 http://0.0.0.0:%s -> %s", opt.Port, opt.EmbyAddr)
	return nil
}

// proxyRunning 供 UI 显示反代实际运行状态
func (a *App) proxyRunning() (bool, string) {
	a.proxyMu.Lock()
	defer a.proxyMu.Unlock()
	return a.proxySrv != nil, a.proxyPort
}

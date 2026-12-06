package app

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// 社区版运行时：邀请码存储、按用户网盘解析、Emby 开户客户端
func (a *App) initCommunity() error {
	a.commOnce.Do(func() {
		store, err := newInviteStore(a.cfg.DataDir)
		if err != nil {
			a.commErr = err
			return
		}
		cloud, err := newCloudManager(store, a.cfg.DataDir)
		if err != nil {
			a.commErr = err
			return
		}
		opt := a.cfg.ProxyOptions()
		a.invites = store
		a.cloud = cloud
		a.emby.Store(newEmbyClient(opt.EmbyAddr, opt.EmbyAPIKey))
		log.Printf("[邀请] 邀请码库已加载：%d 条", len(store.List()))
	})
	return a.commErr
}

func (a *App) communityReady(w http.ResponseWriter) bool {
	if err := a.initCommunity(); err != nil {
		log.Printf("[邀请] 初始化失败: %v", err)
		writeJSON(w, 500, map[string]any{"ok": false, "error": "邀请码服务暂不可用，请联系管理员"})
		return false
	}
	return true
}

// ---------- 简单限流：按 IP 限制邀请码兑换尝试 ----------

type attemptLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
	max  int
	win  time.Duration
}

func newAttemptLimiter(max int, win time.Duration) *attemptLimiter {
	return &attemptLimiter{hits: map[string][]time.Time{}, max: max, win: win}
}

func (l *attemptLimiter) Allow(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.win {
			list = append(list, t)
		}
	}
	if len(list) >= l.max {
		l.hits[key] = list
		return false
	}
	l.hits[key] = append(list, now)
	return true
}

// Blocked 只查不记（admin 失败限流用）；Record 只记一次尝试
func (l *attemptLimiter) Blocked(key string) bool {
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.win {
			n++
		}
	}
	return n >= l.max
}

func (l *attemptLimiter) Record(key string) { l.Allow(key) }

// limiters 按 App 实例懒初始化：claim 10/10min、verify 20/10min、admin 失败 20/10min（H5）
func (a *App) limiters() (claim, verify, admin *attemptLimiter) {
	a.limitersOnce.Do(func() {
		a.claimLimiter = newAttemptLimiter(10, 10*time.Minute)
		a.verifyLimiter = newAttemptLimiter(20, 10*time.Minute)
		a.adminLimiter = newAttemptLimiter(20, 10*time.Minute)
	})
	return a.claimLimiter, a.verifyLimiter, a.adminLimiter
}

// trustedProxy 仅当直连对端在 TRUSTED_PROXIES（逗号分隔 IP/CIDR）内才信任转发头（H5）。
// 未配置时默认不信任任何 X-Forwarded-For，限流键取真实对端地址。
func trustedProxy(r *http.Request) bool {
	raw := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES"))
	if raw == "" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			if _, cidr, err := net.ParseCIDR(part); err == nil && cidr.Contains(ip) {
				return true
			}
		} else if pip := net.ParseIP(part); pip != nil && pip.Equal(ip) {
			return true
		}
	}
	return false
}

func clientIP(r *http.Request) string {
	if trustedProxy(r) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			if ip := strings.TrimSpace(strings.Split(xff, ",")[0]); net.ParseIP(ip) != nil {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// forwardedProto 仅可信反代后才认 X-Forwarded-Proto
func forwardedProto(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if trustedProxy(r) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		return "https"
	}
	return "http"
}

// publicInviteRegister 公开邀请注册默认关闭；设 INVITE_PUBLIC_REGISTER=true 才开放 /invite
func publicInviteRegister() bool {
	v := strings.ToLower(strings.TrimSpace(getenv("INVITE_PUBLIC_REGISTER")))
	return v == "true" || v == "1" || v == "yes"
}

var testPanCredential = TestCredential

var embyNameRe = regexp.MustCompile(`^[A-Za-z0-9_\-\x{4e00}-\x{9fa5}]{2,32}$`)

// ---------- 邀请码兑换 ----------

func (a *App) handleInvitePage(w http.ResponseWriter, r *http.Request) {
	if !publicInviteRegister() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte(invitePageHTML))
}

func (a *App) handleInviteVerify(w http.ResponseWriter, r *http.Request) {
	if !publicInviteRegister() {
		writeJSON(w, 403, map[string]any{"ok": false, "error": "公开注册已关闭，请联系管理员创建账号"})
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if _, verify, _ := a.limiters(); !verify.Allow(clientIP(r)) {
		writeJSON(w, 429, map[string]any{"ok": false, "error": "尝试过于频繁，请稍后再试"})
		return
	}
	if !a.communityReady(w) {
		return
	}
	var req struct {
		Code string `json:"code"`
	}
	json.NewDecoder(r.Body).Decode(&req)
	inv, err := a.invites.Verify(req.Code)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":         true,
		"expires_at": inv.ExpiresAt,
		"permanent":  inv.ExpiresAt == 0,
		"note":       inv.Note,
	})
}

func (a *App) handleInviteClaim(w http.ResponseWriter, r *http.Request) {
	if !publicInviteRegister() {
		writeJSON(w, 403, map[string]any{"ok": false, "error": "公开注册已关闭，请联系管理员创建账号"})
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !a.communityReady(w) {
		return
	}
	if claim, _, _ := a.limiters(); !claim.Allow(clientIP(r)) {
		writeJSON(w, 429, map[string]any{"ok": false, "error": "尝试过于频繁，请 10 分钟后再试"})
		return
	}
	var req struct {
		Code         string `json:"code"`
		EmbyUsername string `json:"emby_username"`
		EmbyPassword string `json:"emby_password"`
		PanUsername  string `json:"pan_username"`
		PanPassword  string `json:"pan_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	req.EmbyUsername = strings.TrimSpace(req.EmbyUsername)
	req.PanUsername = strings.TrimSpace(req.PanUsername)
	if !embyNameRe.MatchString(req.EmbyUsername) {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "Emby 用户名只支持 2~32 位中英文、数字、下划线或短横线"})
		return
	}
	if len(req.EmbyPassword) < 6 {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "Emby 密码至少 6 位"})
		return
	}
	if req.PanUsername == "" || req.PanPassword == "" {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "请填写你自己的 123 网盘账号和密码"})
		return
	}

	// 1) 原子占用邀请码
	inv, token, err := a.invites.Reserve(req.Code)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	rollback := func(msg string) {
		a.invites.Release(inv.ID, token)
		writeJSON(w, 200, map[string]any{"ok": false, "error": msg})
	}

	// 2) 先验证网盘账号，避免开了 Emby 号却绑不上盘
	if err := testPanCredential(req.PanUsername, req.PanPassword); err != nil {
		log.Printf("[邀请] 网盘校验失败 %s: %v", maskUser(req.PanUsername), err)
		rollback("123 网盘账号或密码错误，或触发了风控，请稍后再试")
		return
	}

	// 3) 在 Emby 上开户
	user, err := a.emby.Load().CreateUser(req.EmbyUsername)
	if err != nil {
		log.Printf("[邀请] 创建 Emby 用户失败: %v", err)
		rollback("创建 Emby 账号失败，请联系管理员")
		return
	}
	cleanupUser := func() {
		if err := a.emby.Load().DeleteUser(user.ID); err != nil {
			log.Printf("[邀请] 回滚删除 Emby 用户 %s 失败: %v", user.ID, err)
		}
	}
	if err := a.emby.Load().SetPassword(user.ID, req.EmbyPassword); err != nil {
		cleanupUser()
		log.Printf("[邀请] 设置 Emby 密码失败: %v", err)
		rollback("设置 Emby 密码失败，请联系管理员")
		return
	}
	if err := a.emby.Load().SetBasicPolicy(user.ID, 2); err != nil {
		log.Printf("[邀请] 设置策略失败（继续）: %v", err)
	}

	// 4) 加密保存网盘凭据并完成绑定
	secret, err := a.invites.Encrypt(req.PanPassword)
	if err != nil {
		cleanupUser()
		log.Printf("[邀请] 凭据加密失败: %v", err)
		rollback("凭据保存失败，请联系管理员")
		return
	}
	if err := a.invites.Finalize(inv.ID, token, user.ID, req.EmbyUsername, req.PanUsername, secret, 0); err != nil {
		log.Printf("[邀请] 完成绑定失败: %v", err)
		cleanupUser()
		rollback("注册未完成，请重新开始")
		return
	}

	log.Printf("[邀请] 开户成功: emby=%s pan=%s", req.EmbyUsername, maskUser(req.PanUsername))
	writeJSON(w, 200, map[string]any{
		"ok":          true,
		"emby_server": a.publicEmbyBase(r),
		"username":    req.EmbyUsername,
		"expires_at":  inv.ExpiresAt,
		"permanent":   inv.ExpiresAt == 0,
		"message":     "开户完成，请用刚设置的账号登录 Emby。播放会使用你自己绑定的 123 网盘账号。",
	})
}

func maskUser(u string) string {
	if len(u) <= 4 {
		return "****"
	}
	return u[:2] + "****" + u[len(u)-2:]
}

func (a *App) publicEmbyBase(r *http.Request) string {
	opt := a.cfg.ProxyOptions()
	if opt.PublicBase != "" {
		return opt.PublicBase
	}
	host := r.Host
	if opt.Port != "" {
		if h, _, err := net.SplitHostPort(host); err == nil {
			host = h + ":" + opt.Port
		} else {
			host = host + ":" + opt.Port
		}
	}
	return forwardedProto(r) + "://" + host
}

// ---------- 管理端 ----------

func (a *App) adminAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _, adminLim := a.limiters()
		ip := clientIP(r)
		if adminLim.Blocked(ip) {
			writeJSON(w, 429, map[string]any{"ok": false, "error": "尝试过于频繁，请稍后再试"})
			return
		}
		cred := a.cfg.adminCredential()
		if cred == nil {
			// 全新安装未设置管理员：页面引导首次设置，接口一律拒绝（fail-closed）
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
				(r.URL.Path == "/" || r.URL.Path == "/admin" || r.URL.Path == "/archive") {
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				w.Header().Set("Cache-Control", "no-store")
				w.Write([]byte(adminSetupPageHTML))
				return
			}
			writeJSON(w, 503, map[string]any{"ok": false, "error": "管理员尚未设置，请先打开管理页完成首次设置", "setup_required": true})
			return
		}
		user, pass, ok := r.BasicAuth()
		if !ok || !cred.verify(a.cfg.DataDir, user, pass) {
			// 只对带了凭据的失败计数，避免无凭据的页面首访把自己锁死
			if ok {
				adminLim.Record(ip)
			}
			w.Header().Set("WWW-Authenticate", `Basic realm="ttd-admin"`)
			http.Error(w, "需要管理员密码", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// handleAdminSetup 首次设置管理员账号密码：仅未设置时可用，设置后关闭。
func (a *App) handleAdminSetup(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	_, _, adminLim := a.limiters()
	ip := clientIP(r)
	if adminLim.Blocked(ip) {
		writeJSON(w, 429, map[string]any{"ok": false, "error": "尝试过于频繁，请稍后再试"})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" {
		req.Username = "admin"
	}
	if msg := validateAdminSetup(req.Username, req.Password); msg != "" {
		adminLim.Record(ip)
		writeJSON(w, 400, map[string]any{"ok": false, "error": msg})
		return
	}
	if err := a.cfg.setupAdminCredential(req.Username, req.Password); err != nil {
		if errors.Is(err, errAdminAlreadySetup) {
			writeJSON(w, 403, map[string]any{"ok": false, "error": "管理员已设置，首次设置已关闭"})
			return
		}
		log.Printf("[管理端] 首次设置管理员失败: %v", err)
		writeJSON(w, 500, map[string]any{"ok": false, "error": "保存失败，请检查数据目录权限"})
		return
	}
	log.Printf("[管理端] 管理员账号已首次设置（用户 %s）", req.Username)
	writeJSON(w, 200, map[string]any{"ok": true, "username": req.Username})
}

// handleAdminChangePassword 管理页改管理员密码：校验旧密码后哈希落盘。
func (a *App) handleAdminChangePassword(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	_, _, adminLim := a.limiters()
	ip := clientIP(r)
	if adminLim.Blocked(ip) {
		writeJSON(w, 429, map[string]any{"ok": false, "error": "尝试过于频繁，请稍后再试"})
		return
	}
	var req struct {
		OldPassword string `json:"old_password"`
		NewPassword string `json:"new_password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	if len(req.NewPassword) < 8 || len(req.NewPassword) > 128 {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "新密码需 8~128 位"})
		return
	}
	if err := a.cfg.changeAdminPassword(req.OldPassword, req.NewPassword); err != nil {
		if err.Error() == "旧密码不正确" {
			adminLim.Record(ip)
			writeJSON(w, 403, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	log.Printf("[管理端] 管理员密码已修改")
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (a *App) handleAdminPage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	http.Redirect(w, r, "/#/invites", http.StatusFound)
}

func (a *App) handleAdminStats(w http.ResponseWriter, r *http.Request) {
	if !a.communityReady(w) {
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "stats": a.invites.Stats()})
}

func (a *App) handleAdminInvites(w http.ResponseWriter, r *http.Request) {
	if !a.communityReady(w) {
		return
	}
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, map[string]any{"ok": true, "items": a.invites.List()})
	case http.MethodPost:
		var req struct {
			Count int    `json:"count"`
			Days  int    `json:"days"`
			Note  string `json:"note"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
			return
		}
		if req.Count == 0 {
			req.Count = 1
		}
		codes, err := a.invites.CreateInvites(req.Count, req.Days, strings.TrimSpace(req.Note))
		if err != nil {
			log.Printf("[管理端] 生成邀请码失败: %v", err)
			writeJSON(w, 200, map[string]any{"ok": false, "error": "生成邀请码失败，请检查数量与有效期"})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "items": codes})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// handleAdminCreateUser 管理员直接创建用户：开 Emby 账号并绑定其 123 网盘账号
func (a *App) handleAdminCreateUser(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if !a.communityReady(w) {
		return
	}
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		PanUsername string `json:"pan_username"`
		PanPassword string `json:"pan_password"`
		Days        int    `json:"days"`
		Note        string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	req.PanUsername = strings.TrimSpace(req.PanUsername)
	if !embyNameRe.MatchString(req.Username) {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "用户名只支持 2~32 位中英文、数字、下划线或短横线"})
		return
	}
	generated := false
	if req.Password == "" {
		pw, err := randomToken(12)
		if err != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": "生成密码失败，请重试"})
			return
		}
		req.Password = pw
		generated = true
	}
	if len(req.Password) < 6 {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "密码至少 6 位，或留空自动生成"})
		return
	}
	if req.PanUsername == "" || req.PanPassword == "" {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "请填写该用户的 123 网盘账号和密码"})
		return
	}
	if req.Days < 0 || req.Days > 365 {
		writeJSON(w, 200, map[string]any{"ok": false, "error": "有效期需在 0~365 天之间，0 表示永久"})
		return
	}
	if err := testPanCredential(req.PanUsername, req.PanPassword); err != nil {
		log.Printf("[管理端] 创建用户网盘校验失败 %s: %v", maskUser(req.PanUsername), err)
		writeJSON(w, 200, map[string]any{"ok": false, "error": "123 网盘账号或密码错误，或触发了风控，请稍后再试"})
		return
	}
	user, err := a.emby.Load().CreateUser(req.Username)
	if err != nil {
		log.Printf("[管理端] 创建 Emby 用户失败: %v", err)
		writeJSON(w, 200, map[string]any{"ok": false, "error": "创建 Emby 账号失败（用户名可能已存在），请检查 Emby 地址/API Key"})
		return
	}
	cleanup := func() {
		if err := a.emby.Load().DeleteUser(user.ID); err != nil {
			log.Printf("[管理端] 回滚删除 Emby 用户 %s 失败: %v", user.ID, err)
		}
	}
	if err := a.emby.Load().SetPassword(user.ID, req.Password); err != nil {
		cleanup()
		writeJSON(w, 200, map[string]any{"ok": false, "error": "设置 Emby 密码失败"})
		return
	}
	if err := a.emby.Load().SetBasicPolicy(user.ID, 2); err != nil {
		log.Printf("[管理端] 设置策略失败（继续）: %v", err)
	}
	secret, err := a.invites.Encrypt(req.PanPassword)
	if err != nil {
		cleanup()
		writeJSON(w, 200, map[string]any{"ok": false, "error": "凭据保存失败"})
		return
	}
	inv, err := a.invites.CreateClaimed(req.Days, strings.TrimSpace(req.Note), user.ID, req.Username, req.PanUsername, secret)
	if err != nil {
		cleanup()
		writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	log.Printf("[管理端] 管理员创建用户: emby=%s pan=%s", req.Username, maskUser(req.PanUsername))
	resp := map[string]any{"ok": true, "id": inv.ID, "username": req.Username, "expires_at": inv.ExpiresAt, "permanent": inv.ExpiresAt == 0}
	if generated {
		resp["password"] = req.Password
	}
	writeJSON(w, 200, resp)
}

func (a *App) handleAdminInviteItem(w http.ResponseWriter, r *http.Request) {
	if !a.communityReady(w) {
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/admin/invites/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	id, action := parts[0], parts[1]
	switch action {
	case "revoke":
		if err := a.invites.Revoke(id); err != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		// 撤销后清掉该用户的网盘会话，立即停止播放
		a.cloud.DropSession(id)
		writeJSON(w, 200, map[string]any{"ok": true})
	case "delete":
		inv, err := a.invites.Delete(id)
		if err != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		a.cloud.DropSession(id)
		if inv.EmbyUserID != "" {
			if err := a.emby.Load().DeleteUser(inv.EmbyUserID); err != nil {
				log.Printf("[管理端] 删除 Emby 用户 %s 失败（记录已删）: %v", inv.EmbyUserID, err)
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	case "renew":
		var req struct {
			Days int `json:"days"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if req.Days == 0 {
			req.Days = 30
		}
		if err := a.invites.Renew(id, req.Days); err != nil {
			writeJSON(w, 200, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		writeJSON(w, 404, map[string]any{"ok": false, "error": "未知操作"})
	}
}

func envOr(k, def string) string {
	if v := strings.TrimSpace(getenv(k)); v != "" {
		return v
	}
	return def
}

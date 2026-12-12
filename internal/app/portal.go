package app

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"regexp"
	"strings"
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
	if err := a.initCommunity(); err != nil || a.invites == nil || a.cloud == nil {
		log.Printf("[邀请] 初始化失败: %v", err)
		writeJSON(w, 503, map[string]any{"ok": false, "error": "邀请码服务暂不可用，请联系管理员"})
		return false
	}
	return true
}

// communityAvailable 邀请模块是否可用。初始化失败时 invites/cloud 为 nil，
// 反代播放路径必须据此回 503：既不能 panic，也不能把所有人当管理员放行
// （无法区分管理员与邀请用户）。管理页其它功能不受影响，可先修数据再重启。
func (a *App) communityAvailable() bool {
	return a != nil && a.invites != nil
}

// TRUSTED_PROXIES 仅控制是否信任 X-Forwarded-Proto。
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

var testPanCredential = TestCredential

var embyNameRe = regexp.MustCompile(`^[A-Za-z0-9_\-\x{4e00}-\x{9fa5}]{2,32}$`)

func maskUser(u string) string {
	if len(u) <= 4 {
		return "****"
	}
	return u[:2] + "****" + u[len(u)-2:]
}

// ---------- 管理端（不开放公网，不做鉴权） ----------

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
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

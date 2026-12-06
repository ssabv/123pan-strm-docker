package app

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// C1: 主管理接口未授权 401，带管理员凭据可访问
func TestManagementAPIsRequireAuth(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	h := app.handler()
	paths := []struct{ method, path string }{
		{http.MethodGet, "/"},
		{http.MethodGet, "/archive"},
		{http.MethodGet, "/api/config"},
		{http.MethodPost, "/api/config"},
		{http.MethodGet, "/api/libraries"},
		{http.MethodDelete, "/api/libraries/x"},
		{http.MethodPost, "/api/generate"},
		{http.MethodPost, "/api/sync/all"},
		{http.MethodPost, "/api/dedup/apply"},
		{http.MethodPost, "/api/orphan/apply"},
		{http.MethodGet, "/api/pan/list"},
		{http.MethodPost, "/api/pan/export"},
		{http.MethodGet, "/api/task/x"},
		{http.MethodGet, "/api/mode"},
		{http.MethodGet, "/api/backup"},
		{http.MethodPost, "/api/restore/upload"},
		{http.MethodGet, "/api/archive/jobs"},
		{http.MethodDelete, "/api/archive/jobs/x"},
	}
	for _, tc := range paths {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString("{}")))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s 未授权应 401，实际 %d", tc.method, tc.path, rec.Code)
		}
	}
	// 正确凭据可读配置
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.SetBasicAuth("admin", "s3cret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("带凭据读配置应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 公开注册默认关闭，邀请页不开放
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/invite", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("公开注册默认关闭，邀请页应 404，实际 %d", rec.Code)
	}
}

// C1: GET /api/config 不回明文密码，只回 pan_password_set
func TestConfigDoesNotLeakPassword(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	os.WriteFile(app.cfg.SettingsPath, []byte("123PAN_USERNAME: \"13800000000\"\n123PAN_PASSWORD: \"pan-secret-pw\"\n"), 0o600)
	h := app.handler()
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	req.SetBasicAuth("admin", "s3cret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "pan-secret-pw") || strings.Contains(body, `"pan_password":`) {
		t.Fatalf("配置接口泄露明文密码: %s", body)
	}
	if !strings.Contains(body, `"pan_password_set":true`) {
		t.Fatalf("应返回 pan_password_set=true: %s", body)
	}
}

// C2: /play 无签名/伪造签名拒绝；生成链接带签名且可通过校验
func TestPlayRequiresSignature(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	h := app.handler()
	for _, u := range []string{
		"/play/1/abc123/1000/movie.mkv",
		"/play/1/abc123/1000/movie.mkv?e=9999999999&s=forged",
		"/play/lib1/0",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u, nil))
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s 无有效签名应 403，实际 %d", u, rec.Code)
		}
	}
	// 生成的 STRM 链接带签名，校验通过（不真正取直链）
	signed := app.makePlayURL("http://nas:8000", 7, "abc123", 1000, "movie.mkv")
	parsed, err := url.Parse(signed)
	if err != nil || parsed.Query().Get("s") == "" || parsed.Query().Get("e") == "" {
		t.Fatalf("生成链接应带 e/s 签名: %s", signed)
	}
	req := httptest.NewRequest(http.MethodGet, parsed.RequestURI(), nil)
	if !app.verifyProjectPlaySignature(req, "7", "abc123", 1000, "movie.mkv") {
		t.Fatal("生成链接签名应校验通过")
	}
	// 篡改 etag 后签名失效
	if app.verifyProjectPlaySignature(req, "7", "other-etag", 1000, "movie.mkv") {
		t.Fatal("篡改 etag 后签名必须失效")
	}
}

// H2: 归档 job ID 穿越不能写/删 jobs 目录外文件
func TestArchiveJobIDTraversal(t *testing.T) {
	app := newTestAppForHTTP(t)
	outside := filepath.Join(app.cfg.DataDir, "evil.json")
	os.WriteFile(outside, []byte("{}"), 0o600)
	saved, err := app.SaveArchiveJob(ArchiveJob{ID: "../../evil", Name: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(saved.ID, "/") || strings.Contains(saved.ID, "..") {
		t.Fatalf("job ID 未净化: %q", saved.ID)
	}
	// 原 outside 文件未被覆盖（仍是 {}）
	if b, _ := os.ReadFile(outside); string(b) != "{}" {
		t.Fatalf("穿越写覆盖了目录外文件: %s", b)
	}
	if err := app.DeleteArchiveJob("../../evil"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal("穿越删删除了目录外文件")
	}
}

// H1: 邀请到期/撤销后不回退；从未绑定才可回退
func TestExpiredRevokedInviteNoFallback(t *testing.T) {
	s := newTestStore(t)
	// 从未绑定
	if _, err := s.ActiveByEmbyUser("nobody"); !errors.Is(err, errInviteNotClaimed) {
		t.Fatalf("从未绑定应 errInviteNotClaimed，实际 %v", err)
	}
	codes, _ := s.CreateInvites(1, 0, "")
	inv, token, _ := s.Reserve(codes[0]["code"].(string))
	if err := s.Finalize(inv.ID, token, "u-exp", "exp", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}
	// 到期
	s.mu.Lock()
	s.invites[inv.ID].ExpiresAt = time.Now().Add(-time.Hour).Unix()
	s.mu.Unlock()
	if _, err := s.ActiveByEmbyUser("u-exp"); !errors.Is(err, errInviteNotActive) {
		t.Fatalf("到期应 errInviteNotActive（禁止回退），实际 %v", err)
	}
	// 撤销
	s.mu.Lock()
	s.invites[inv.ID].ExpiresAt = 0
	s.mu.Unlock()
	if err := s.Revoke(inv.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActiveByEmbyUser("u-exp"); !errors.Is(err, errInviteNotActive) {
		t.Fatalf("撤销应 errInviteNotActive（禁止回退），实际 %v", err)
	}
	// 默认不回退
	cfg := &Config{DataDir: t.TempDir(), SettingsPath: filepath.Join(t.TempDir(), "settings.yaml")}
	if cfg.ProxyOptions().FallbackGlobal {
		t.Fatal("FallbackGlobal 默认应为 false")
	}
}

// H3: 跨站写请求拒绝、无 CORS *；同源写放行到鉴权层
func TestCORSAndCSRF(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	h := app.handler()
	// 跨站 POST（带管理员凭据模拟浏览器缓存 Basic）应 403
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewBufferString("{}"))
	req.Host = "nas:8000"
	req.Header.Set("Origin", "https://evil.example.com")
	req.SetBasicAuth("admin", "s3cret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("跨站写应 403，实际 %d", rec.Code)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") == "*" {
		t.Fatal("CORS 不应为 *")
	}
	// 同源 POST 放行（200）
	req = httptest.NewRequest(http.MethodPost, "/api/mode", bytes.NewBufferString(`{"mode":"cache"}`))
	req.Host = "nas:8000"
	req.Header.Set("Origin", "http://nas:8000")
	req.SetBasicAuth("admin", "s3cret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("同源写应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "http://nas:8000" {
		t.Fatalf("同源 ACAO 应回显 Origin，实际 %q", got)
	}
}

// H5: 未配置可信反代时 XFF 不能绕过限流；verify 有限流
func TestXFFCannotBypassRateLimit(t *testing.T) {
	t.Setenv("INVITE_PUBLIC_REGISTER", "true")
	t.Setenv("TRUSTED_PROXIES", "")
	app := newTestAppForHTTP(t)
	h := app.handler()
	var last int
	for i := 0; i < 25; i++ {
		req := httptest.NewRequest(http.MethodPost, "/api/invite/verify",
			bytes.NewBufferString(`{"code":"EMBY-AAAA-BBBB-CCCC-DDDD"}`))
		req.RemoteAddr = "203.0.113.9:1234"
		// 每请求换一个伪造 XFF，试图绕过
		req.Header.Set("X-Forwarded-For", "198.51.100."+strconv.Itoa(i))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		last = rec.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("换 XFF 仍应被限流 429，实际 %d", last)
	}
	// 配置可信反代后才认 XFF
	t.Setenv("TRUSTED_PROXIES", "203.0.113.9")
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.9:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	if got := clientIP(req); got != "198.51.100.7" {
		t.Fatalf("可信反代后应认 XFF，实际 %s", got)
	}
}

// H5/M1: admin 失败限流 + 空密码 fail-closed + 密码只首次生成
func TestAdminFailClosedAndRateLimit(t *testing.T) {
	if checkAdminAuth("admin", "", true, "") {
		t.Fatal("管理员密码为空时空密码不应通过")
	}
	if checkAdminAuth("admin", "x", true, "") {
		t.Fatal("管理员密码为空时任何密码都不应通过")
	}
	dir := t.TempDir()
	pw1, created1, err := loadOrCreateAdminPassword(dir)
	if err != nil || pw1 == "" || !created1 {
		t.Fatalf("首次生成异常 pw=%q created=%v err=%v", pw1, created1, err)
	}
	pw2, created2, err := loadOrCreateAdminPassword(dir)
	if err != nil || pw2 != pw1 || created2 {
		t.Fatalf("二次读取不应重新生成 pw2=%q created=%v err=%v", pw2, created2, err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "admin_password.txt")); fi.Mode().Perm() != 0o600 {
		t.Fatalf("管理员密码文件权限应 0600，实际 %o", fi.Mode().Perm())
	}
	// 失败限流：20 次错误凭据后 429
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	h := app.handler()
	var last int
	for i := 0; i < 25; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
		req.RemoteAddr = "203.0.113.10:1234"
		req.SetBasicAuth("admin", "wrong")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		last = rec.Code
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("admin 多次失败应 429，实际 %d", last)
	}
}

// H4: 敏感文件 0600 + 原子写
func TestSensitiveFiles0600(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.json")
	if err := WriteJSONFile(p, map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("config.json 权限应 0600，实际 %o", fi.Mode().Perm())
	}
	yp := filepath.Join(dir, "settings.yaml")
	if err := WriteYAMLFile(yp, map[string]any{"123PAN_PASSWORD": "x"}); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(yp); fi.Mode().Perm() != 0o600 {
		t.Fatalf("settings.yaml 权限应 0600，实际 %o", fi.Mode().Perm())
	}
	// 无临时文件残留
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			t.Fatalf("临时文件残留: %s", e.Name())
		}
	}
}

// M2/M5/M7: mapPath 穿越、hint 末4位、上游 URL 白名单
func TestMapPathHintUpstream(t *testing.T) {
	p := &EmbyProxy{opt: ProxyOptions{PathMaps: [][2]string{{"/media/strm", "/strm"}}}}
	if _, ok := p.mapPath("/media/strm/../../etc/passwd.strm"); ok {
		t.Fatal("mapPath 穿越应拒绝")
	}
	if _, ok := p.mapPath("/media/strm/movie.mkv"); ok {
		t.Fatal("非 .strm 应拒绝")
	}
	if got, ok := p.mapPath("/media/strm/a/b.strm"); !ok || got != "/strm/a/b.strm" {
		t.Fatalf("正常映射异常 %q %v", got, ok)
	}
	if h := codeHint("EMBY-AAAA-BBBB-CCCC-WXYZ"); h != "WXYZ" {
		t.Fatalf("hint 应只留末4位，实际 %q", h)
	}
	for _, bad := range []string{
		"http://yun.123pan.com/x", "https://evil.example.com/x",
		"https://127.0.0.1/x", "https://123pan.com.evil.com/x",
	} {
		if err := validateUpstreamURL(bad); err == nil {
			t.Fatalf("上游 URL 应拒绝: %s", bad)
		}
	}
	if err := validateUpstreamURL("https://cdn.123pan.cn/file.mkv"); err != nil {
		t.Fatalf("123 CDN 应放行: %v", err)
	}
}

// SaveConfig 不再把明文密码写进 config.json，旧密码迁移到 settings.yaml
func TestSaveConfigStripsPassword(t *testing.T) {
	dir := t.TempDir()
	cfg := &Config{
		DataDir:      dir,
		ConfigFile:   filepath.Join(dir, "config.json"),
		SettingsPath: filepath.Join(dir, "settings.yaml"),
	}
	if err := cfg.SaveConfig(map[string]any{"pan_username": "u1", "pan_password": "pw-123", "mode": "cache"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(cfg.ConfigFile)
	if strings.Contains(string(b), "pw-123") {
		t.Fatalf("config.json 不应含明文密码: %s", b)
	}
	if got := cfg.Config()["pan_password"]; got != "pw-123" {
		t.Fatalf("密码应迁移到 settings 并可读回，实际 %v", got)
	}
}

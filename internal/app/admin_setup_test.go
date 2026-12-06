package app

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func adminReq(h http.Handler, method, path, user, pass, body string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, path, bytes.NewBufferString(body))
		r.Header.Set("Content-Type", "application/json")
	} else {
		r = httptest.NewRequest(method, path, nil)
	}
	if user != "" {
		r.SetBasicAuth(user, pass)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

func noAdminEnv(t *testing.T) {
	t.Helper()
	t.Setenv("ADMIN_PASSWORD", "")
	t.Setenv("ADMIN_USERNAME", "")
}

func TestAdminFirstSetupFreshInstall(t *testing.T) {
	noAdminEnv(t)
	app := newTestAppForHTTP(t)
	h := app.handler()

	// 未设置：页面引导首次设置，接口拒绝
	rec := adminReq(h, http.MethodGet, "/", "", "", "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "首次设置管理员") {
		t.Fatalf("全新安装应显示首次设置页，实际 %d", rec.Code)
	}
	rec = adminReq(h, http.MethodGet, "/api/config", "admin", "whatever1", "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "setup_required") {
		t.Fatalf("未设置时接口应 503，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 弱密码拒绝
	rec = adminReq(h, http.MethodPost, "/api/admin/setup", "", "", `{"username":"boss","password":"short"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("弱密码应 400，实际 %d", rec.Code)
	}
	// 正常设置
	rec = adminReq(h, http.MethodPost, "/api/admin/setup", "", "", `{"username":"boss","password":"correct-horse-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("首次设置应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 哈希落盘 0600，不明文
	credPath := filepath.Join(app.cfg.DataDir, adminCredFile)
	b, err := os.ReadFile(credPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "correct-horse-1") || !strings.Contains(string(b), "pbkdf2-sha256$") {
		t.Fatalf("凭据应哈希存储: %s", b)
	}
	if fi, _ := os.Stat(credPath); fi.Mode().Perm() != 0o600 {
		t.Fatalf("凭据文件权限应 0600，实际 %o", fi.Mode().Perm())
	}
	// 设置后接口关闭防抢注
	rec = adminReq(h, http.MethodPost, "/api/admin/setup", "", "", `{"username":"evil","password":"evil-password-1"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("设置后再次设置应 403，实际 %d", rec.Code)
	}
	// 新账号登录：错密码 401，对密码 200，不再弹首次设置
	if rec = adminReq(h, http.MethodGet, "/api/config", "boss", "wrong-password", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("错密码应 401，实际 %d", rec.Code)
	}
	if rec = adminReq(h, http.MethodGet, "/api/config", "boss", "correct-horse-1", ""); rec.Code != http.StatusOK {
		t.Fatalf("新账号应可登录，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if rec = adminReq(h, http.MethodGet, "/", "", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("已设置后未登录应 401 而非首次设置页，实际 %d", rec.Code)
	}
}

func TestAdminFirstSetupKeepsExistingConfig(t *testing.T) {
	noAdminEnv(t)
	app := newTestAppForHTTP(t)
	// 已有配置但无管理员凭据（老数据目录）：首次设置不能动它们
	if err := WriteJSONFile(app.cfg.ConfigFile, map[string]any{"output_dir": "/strm", "pan_username": "13800000000"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteYAMLFile(app.cfg.SettingsPath, map[string]any{"123PAN_USERNAME": "13800000000", "PROXY_PORT": 8097}); err != nil {
		t.Fatal(err)
	}
	h := app.handler()
	if rec := adminReq(h, http.MethodPost, "/api/admin/setup", "", "", `{"username":"admin","password":"first-password-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("首次设置应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	cfg := ReadJSONFile(app.cfg.ConfigFile)
	if cfg["output_dir"] != "/strm" || cfg["pan_username"] != "13800000000" {
		t.Fatalf("config.json 被改动: %v", cfg)
	}
	settings := LoadYAMLMap(app.cfg.SettingsPath)
	if asString(settings["123PAN_USERNAME"]) != "13800000000" {
		t.Fatalf("settings.yaml 被改动: %v", settings)
	}
	if rec := adminReq(h, http.MethodGet, "/api/config", "admin", "first-password-1", ""); rec.Code != http.StatusOK {
		t.Fatalf("设置后应可登录，实际 %d", rec.Code)
	}
}

func TestAdminLegacyEnvPasswordStillWorks(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "legacy-env-pass")
	t.Setenv("ADMIN_USERNAME", "")
	app := newTestAppForHTTP(t)
	h := app.handler()
	if rec := adminReq(h, http.MethodGet, "/", "", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("老 env 部署不应弹首次设置，实际 %d", rec.Code)
	}
	if rec := adminReq(h, http.MethodGet, "/api/config", "admin", "legacy-env-pass", ""); rec.Code != http.StatusOK {
		t.Fatalf("老 env 密码应可登录，实际 %d", rec.Code)
	}
	if rec := adminReq(h, http.MethodPost, "/api/admin/setup", "", "", `{"username":"evil","password":"evil-password-1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("老 env 部署首次设置应关闭，实际 %d", rec.Code)
	}
	// env 密码界面改不了，明确报错
	rec := adminReq(h, http.MethodPost, "/api/admin/password", "admin", "legacy-env-pass", `{"old_password":"legacy-env-pass","new_password":"new-password-1"}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "ADMIN_PASSWORD") {
		t.Fatalf("env 密码改密码应报错说明，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

func TestAdminLegacySettingsPasswordMigrates(t *testing.T) {
	noAdminEnv(t)
	app := newTestAppForHTTP(t)
	if err := WriteYAMLFile(app.cfg.SettingsPath, map[string]any{
		"ADMIN_PASSWORD": "legacy-settings-pass", "123PAN_USERNAME": "13800000000",
	}); err != nil {
		t.Fatal(err)
	}
	h := app.handler()
	if rec := adminReq(h, http.MethodGet, "/api/config", "admin", "legacy-settings-pass", ""); rec.Code != http.StatusOK {
		t.Fatalf("老 settings 密码应可登录，实际 %d: %s", rec.Code, rec.Body.String())
	}
	settings := LoadYAMLMap(app.cfg.SettingsPath)
	if _, ok := settings["ADMIN_PASSWORD"]; ok {
		t.Fatal("迁移后 settings.yaml 不应留明文管理员密码")
	}
	if asString(settings["123PAN_USERNAME"]) != "13800000000" {
		t.Fatalf("迁移丢了其它配置: %v", settings)
	}
	// 迁移后原密码继续可用（哈希校验），首次设置关闭
	if rec := adminReq(h, http.MethodGet, "/api/config", "admin", "legacy-settings-pass", ""); rec.Code != http.StatusOK {
		t.Fatalf("迁移后原密码应继续可用，实际 %d", rec.Code)
	}
	if rec := adminReq(h, http.MethodPost, "/api/admin/setup", "", "", `{"username":"evil","password":"evil-password-1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("老 settings 部署首次设置应关闭，实际 %d", rec.Code)
	}
}

func TestAdminLegacyConfigPasswordMigrates(t *testing.T) {
	noAdminEnv(t)
	app := newTestAppForHTTP(t)
	if err := WriteJSONFile(app.cfg.ConfigFile, map[string]any{
		"admin_password": "legacy-config-pass", "output_dir": "/strm",
	}); err != nil {
		t.Fatal(err)
	}
	h := app.handler()
	if rec := adminReq(h, http.MethodGet, "/api/config", "admin", "legacy-config-pass", ""); rec.Code != http.StatusOK {
		t.Fatalf("老 config 密码应可登录，实际 %d: %s", rec.Code, rec.Body.String())
	}
	cfg := ReadJSONFile(app.cfg.ConfigFile)
	if _, ok := cfg["admin_password"]; ok {
		t.Fatal("迁移后 config.json 不应留明文管理员密码")
	}
	if cfg["output_dir"] != "/strm" {
		t.Fatalf("迁移丢了其它配置: %v", cfg)
	}
	if rec := adminReq(h, http.MethodGet, "/api/config", "admin", "legacy-config-pass", ""); rec.Code != http.StatusOK {
		t.Fatalf("迁移后原密码应继续可用，实际 %d", rec.Code)
	}
}

func TestAdminLegacyPasswordFileMigrates(t *testing.T) {
	noAdminEnv(t)
	app := newTestAppForHTTP(t)
	legacy := filepath.Join(app.cfg.DataDir, adminLegacyPwFile)
	if err := atomicWriteFile(legacy, []byte("legacy-random-pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := app.handler()
	if rec := adminReq(h, http.MethodGet, "/api/config", "admin", "legacy-random-pass", ""); rec.Code != http.StatusOK {
		t.Fatalf("旧随机密码应可登录，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatal("迁移后旧明文密码文件应删除")
	}
	if rec := adminReq(h, http.MethodGet, "/api/config", "admin", "legacy-random-pass", ""); rec.Code != http.StatusOK {
		t.Fatalf("迁移后原密码应继续可用，实际 %d", rec.Code)
	}
	if rec := adminReq(h, http.MethodPost, "/api/admin/setup", "", "", `{"username":"evil","password":"evil-password-1"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("老部署首次设置应关闭，实际 %d", rec.Code)
	}
}

func TestAdminChangePassword(t *testing.T) {
	noAdminEnv(t)
	app := newTestAppForHTTP(t)
	h := app.handler()
	if rec := adminReq(h, http.MethodPost, "/api/admin/setup", "", "", `{"username":"admin","password":"old-password-1"}`); rec.Code != http.StatusOK {
		t.Fatalf("首次设置应 200，实际 %d", rec.Code)
	}
	// 旧密码错拒绝
	rec := adminReq(h, http.MethodPost, "/api/admin/password", "admin", "old-password-1", `{"old_password":"not-the-old-1","new_password":"new-password-1"}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("旧密码错应 403，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 未登录不能改
	rec = adminReq(h, http.MethodPost, "/api/admin/password", "", "", `{"old_password":"old-password-1","new_password":"new-password-1"}`)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未登录改密码应 401，实际 %d", rec.Code)
	}
	// 正确改密码
	rec = adminReq(h, http.MethodPost, "/api/admin/password", "admin", "old-password-1", `{"old_password":"old-password-1","new_password":"new-password-1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("改密码应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if rec = adminReq(h, http.MethodGet, "/api/config", "admin", "old-password-1", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("旧密码应失效，实际 %d", rec.Code)
	}
	if rec = adminReq(h, http.MethodGet, "/api/config", "admin", "new-password-1", ""); rec.Code != http.StatusOK {
		t.Fatalf("新密码应可登录，实际 %d", rec.Code)
	}
	b, _ := os.ReadFile(filepath.Join(app.cfg.DataDir, adminCredFile))
	if strings.Contains(string(b), "new-password-1") {
		t.Fatal("新密码不应明文落盘")
	}
}

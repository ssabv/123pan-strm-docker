package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestAppForHTTP(t *testing.T) *App {
	t.Helper()
	dir := t.TempDir()
	cfg := &Config{
		DataDir:       dir,
		LibDir:        filepath.Join(dir, "libraries"),
		ConfigFile:    filepath.Join(dir, "config.json"),
		SettingsPath:  filepath.Join(dir, "settings.yaml"),
		CachePath:     filepath.Join(dir, "cache.json"),
		DefaultOutDir: filepath.Join(dir, "strm"),
		DefaultPort:   "8000",
	}
	os.MkdirAll(cfg.LibDir, 0o755)
	return NewApp(cfg)
}

func TestAdminNoAuthRequired(t *testing.T) {
	app := newTestAppForHTTP(t)
	h := app.handler()
	for _, path := range []string{"/api/admin/invites", "/api/config", "/api/libraries"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("无鉴权访问 %s 应 200，实际 %d: %s", path, rec.Code, rec.Body.String())
		}
	}
}

func TestCreateAndVerifyInviteOverHTTP(t *testing.T) {
	t.Setenv("INVITE_PUBLIC_REGISTER", "true")
	app := newTestAppForHTTP(t)
	h := app.handler()

	// 生成邀请码接口已删除（管理员直接创建用户），POST 应 405
	req := httptest.NewRequest(http.MethodPost, "/api/admin/invites", bytes.NewBufferString(`{"count":2,"days":30,"note":"群里"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("生成邀请码接口应已删除，POST 应 405，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 旧邀请记录兼容：存量邀请码仍可校验、列表可见（只露尾号）
	codes, err := app.invites.CreateInvites(1, 30, "群里")
	if err != nil {
		t.Fatalf("造存量邀请记录失败: %v", err)
	}
	code, _ := codes[0]["code"].(string)
	if !strings.HasPrefix(code, "EMBY-") {
		t.Fatalf("邀请码格式异常: %s", code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/invite/verify", bytes.NewBufferString(`{"code":"`+code+`"}`))
	h.ServeHTTP(rec, req)
	var v struct {
		OK bool `json:"ok"`
	}
	json.Unmarshal(rec.Body.Bytes(), &v)
	if !v.OK {
		t.Fatalf("存量邀请码应校验通过: %s", rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/admin/invites", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if strings.Contains(rec.Body.String(), code) {
		t.Fatal("列表不应返回明文邀请码")
	}
	if !strings.Contains(rec.Body.String(), codeHint(code)) {
		t.Fatal("列表应返回邀请码尾号提示")
	}
}

func TestInvitePageAndBadCode(t *testing.T) {
	t.Setenv("INVITE_PUBLIC_REGISTER", "true")
	app := newTestAppForHTTP(t)
	h := app.handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/invite", nil))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "邀请码注册") {
		t.Fatalf("注册页异常: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/invite/verify", bytes.NewBufferString(`{"code":"EMBY-AAAA-BBBB-CCCC-DDDD"}`)))
	if !strings.Contains(rec.Body.String(), "邀请码无效") {
		t.Fatalf("无效码提示异常: %s", rec.Body.String())
	}
}

func TestLegacyAdminAndArchivePagesRedirectToSPA(t *testing.T) {
	app := newTestAppForHTTP(t)
	h := app.handler()

	for _, path := range []struct{ path, location string }{
		{"/admin", "/#/invites"},
		{"/archive", "/#/archive"},
	} {
		req := httptest.NewRequest(http.MethodGet, path.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != path.location {
			t.Fatalf("%s 应重定向到 %s，实际 %d Location=%q", path.path, path.location, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// 管理 UI 单地址 SPA：/ 返回含五菜单与五 hash 路由的 index.html，功能标记齐全、无 iframe。
func TestIndexServesSPA(t *testing.T) {
	app := newTestAppForHTTP(t)
	app.cfg.IndexHTMLPath = "../../index.html"
	h := app.handler()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("首页应 200，实际 %d", rec.Code)
	}
	body := rec.Body.String()
	for _, marker := range []string{
		"#/overview", "#/library", "#/archive", "#/invites", "#/proxy",
		"概览", "媒体库", "归档", "邀请码", "反代设置",
		"基础设置", "Emby 反代设置", "屏蔽客户端 UA", "预提取直链（详情+下一集）",
		"保存秒传 JSON", "已保存的秒传库", "运行日志",
		"新建归档任务", "运行历史", "使用须知", "创建用户", "续 30 天",
		"/api/archive/jobs", "/api/admin/invites", "hashchange",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("SPA 首页缺少标记 %q", marker)
		}
	}
	if strings.Contains(body, "生成邀请码") || strings.Contains(body, "spaCreateInvites") {
		t.Fatal("SPA 不应再有生成邀请码入口")
	}
	if strings.Contains(strings.ToLower(body), "<iframe") {
		t.Fatal("SPA 不应使用 iframe 套旧页面")
	}
}

func TestClaimRejectsBadInput(t *testing.T) {
	t.Setenv("INVITE_PUBLIC_REGISTER", "true")
	app := newTestAppForHTTP(t)
	h := app.handler()

	// 存量邀请记录（生成接口已删，直接造一条旧记录；先触发初始化）
	if err := app.initCommunity(); err != nil {
		t.Fatalf("初始化失败: %v", err)
	}
	codes, err := app.invites.CreateInvites(1, 0, "")
	if err != nil {
		t.Fatalf("造存量邀请记录失败: %v", err)
	}
	code, _ := codes[0]["code"].(string)

	cases := []struct{ body, want string }{
		{`{"code":"` + code + `","emby_username":"a","emby_password":"123456","pan_username":"u","pan_password":"p"}`, "2~32 位"},
		{`{"code":"` + code + `","emby_username":"alice","emby_password":"123","pan_username":"u","pan_password":"p"}`, "至少 6 位"},
		{`{"code":"` + code + `","emby_username":"alice","emby_password":"123456","pan_username":"","pan_password":""}`, "123 网盘账号"},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodPost, "/api/invite/claim", bytes.NewBufferString(c.body))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if !strings.Contains(rec.Body.String(), c.want) {
			t.Fatalf("期望包含 %q，实际 %s", c.want, rec.Body.String())
		}
	}
}

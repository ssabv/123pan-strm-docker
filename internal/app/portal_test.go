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

func TestAdminRequiresPassword(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	h := app.handler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/invites", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未带密码应 401，实际 %d", rec.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/admin/invites", nil)
	req.SetBasicAuth("admin", "s3cret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("正确密码应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

func TestCreateAndVerifyInviteOverHTTP(t *testing.T) {
	t.Setenv("INVITE_PUBLIC_REGISTER", "true")
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	h := app.handler()

	body := bytes.NewBufferString(`{"count":2,"days":30,"note":"群里"}`)
	req := httptest.NewRequest(http.MethodPost, "/api/admin/invites", body)
	req.SetBasicAuth("admin", "s3cret")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	var created struct {
		OK    bool `json:"ok"`
		Items []struct {
			Code string `json:"code"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("解析失败: %v %s", err, rec.Body.String())
	}
	if !created.OK || len(created.Items) != 2 {
		t.Fatalf("生成结果异常: %s", rec.Body.String())
	}
	code := created.Items[0].Code
	if !strings.HasPrefix(code, "EMBY-") {
		t.Fatalf("邀请码格式异常: %s", code)
	}

	// 校验接口
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/invite/verify", bytes.NewBufferString(`{"code":"`+code+`"}`))
	h.ServeHTTP(rec, req)
	var v struct {
		OK bool `json:"ok"`
	}
	json.Unmarshal(rec.Body.Bytes(), &v)
	if !v.OK {
		t.Fatalf("邀请码应校验通过: %s", rec.Body.String())
	}

	// 列表里只能看到尾号，不能出现明文
	req = httptest.NewRequest(http.MethodGet, "/api/admin/invites", nil)
	req.SetBasicAuth("admin", "s3cret")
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
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	h := app.handler()

	for _, path := range []struct{ path, location string }{
		{"/admin", "/#/invites"},
		{"/archive", "/#/archive"},
	} {
		req := httptest.NewRequest(http.MethodGet, path.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("未鉴权访问 %s 应返回 401，实际 %d", path.path, rec.Code)
		}

		req = httptest.NewRequest(http.MethodGet, path.path, nil)
		req.SetBasicAuth("admin", "s3cret")
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != path.location {
			t.Fatalf("%s 应重定向到 %s，实际 %d Location=%q", path.path, path.location, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// 管理 UI 单地址 SPA：/ 返回含五菜单与五 hash 路由的 index.html，功能标记齐全、无 iframe。
func TestIndexServesSPA(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	app.cfg.IndexHTMLPath = "../../index.html"
	h := app.handler()

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.SetBasicAuth("admin", "s3cret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("首页应 200，实际 %d", rec.Code)
	}
	body := rec.Body.String()
	for _, marker := range []string{
		"#/overview", "#/library", "#/archive", "#/invites", "#/proxy",
		"概览", "媒体库", "归档", "邀请码", "反代设置",
		"基础设置", "Emby 反代设置", "屏蔽客户端 UA", "预提取下一集直链",
		"保存秒传 JSON", "已保存的秒传库", "运行日志",
		"新建归档任务", "运行历史", "使用须知", "生成邀请码", "续 30 天",
		"/api/archive/jobs", "/api/admin/invites", "hashchange",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("SPA 首页缺少标记 %q", marker)
		}
	}
	if strings.Contains(strings.ToLower(body), "<iframe") {
		t.Fatal("SPA 不应使用 iframe 套旧页面")
	}
}

func TestClaimRejectsBadInput(t *testing.T) {
	t.Setenv("INVITE_PUBLIC_REGISTER", "true")
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	app := newTestAppForHTTP(t)
	h := app.handler()

	// 先生成一个码
	req := httptest.NewRequest(http.MethodPost, "/api/admin/invites", bytes.NewBufferString(`{"count":1,"days":0}`))
	req.SetBasicAuth("admin", "s3cret")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var created struct {
		Items []struct {
			Code string `json:"code"`
		} `json:"items"`
	}
	json.Unmarshal(rec.Body.Bytes(), &created)
	code := created.Items[0].Code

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

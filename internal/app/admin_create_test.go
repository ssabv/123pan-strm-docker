package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 管理员直接创建用户：开 Emby 账号、绑定网盘、列表可见、可删除；公开注册默认关闭
func TestAdminCreateUserAndPublicRegisterClosed(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "s3cret")
	t.Setenv("INVITE_PUBLIC_REGISTER", "")

	var createdName, deletedID string
	emby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/Users/New":
			var body struct{ Name string }
			json.NewDecoder(r.Body).Decode(&body)
			createdName = body.Name
			w.Write([]byte(`{"Id":"u1","Name":"` + body.Name + `"}`))
		case strings.HasSuffix(r.URL.Path, "/Password") || strings.HasSuffix(r.URL.Path, "/Policy"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/Users/"):
			deletedID = strings.TrimPrefix(r.URL.Path, "/Users/")
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer emby.Close()
	t.Setenv("EMBY_ADDR", emby.URL)
	t.Setenv("EMBY_API_KEY", "k")

	old := testPanCredential
	testPanCredential = func(u, p string) error { return nil }
	defer func() { testPanCredential = old }()

	app := newTestAppForHTTP(t)
	h := app.handler()

	// 公开注册默认关闭
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/invite", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/invite 默认应 404，实际 %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/invite/claim", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("claim 默认应 403，实际 %d", rec.Code)
	}

	// 未授权不能创建
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/admin/users", bytes.NewBufferString(`{}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("未授权创建应 401，实际 %d", rec.Code)
	}

	// 管理员创建（密码留空自动生成）
	req := httptest.NewRequest(http.MethodPost, "/api/admin/users",
		bytes.NewBufferString(`{"username":"alice","pan_username":"13800000000","pan_password":"panpw","days":30,"note":"朋友"}`))
	req.SetBasicAuth("admin", "s3cret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var resp struct {
		OK       bool   `json:"ok"`
		ID       string `json:"id"`
		Username string `json:"username"`
		Password string `json:"password"`
		Error    string `json:"error"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK || resp.Username != "alice" || len(resp.Password) < 6 || createdName != "alice" {
		t.Fatalf("创建结果异常: %s created=%s", rec.Body.String(), createdName)
	}

	// 列表可见且已开户、网盘账号脱敏
	req = httptest.NewRequest(http.MethodGet, "/api/admin/invites", nil)
	req.SetBasicAuth("admin", "s3cret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"emby_username":"alice"`) ||
		!strings.Contains(rec.Body.String(), `"status":"claimed"`) ||
		strings.Contains(rec.Body.String(), "13800000000") {
		t.Fatalf("列表异常: %s", rec.Body.String())
	}

	// 删除：记录与 Emby 账号一并删
	req = httptest.NewRequest(http.MethodPost, "/api/admin/invites/"+resp.ID+"/delete", bytes.NewBufferString(`{}`))
	req.SetBasicAuth("admin", "s3cret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"ok":true`) || deletedID != "u1" {
		t.Fatalf("删除异常: %s deleted=%s", rec.Body.String(), deletedID)
	}
}

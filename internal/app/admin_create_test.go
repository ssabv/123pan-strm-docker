package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// 管理员直接创建用户：开 Emby 账号、绑定网盘、列表可见、可删除；公开注册页已移除
func TestAdminCreateUserAndRegisterPageRemoved(t *testing.T) {
	t.Setenv("INVITE_PUBLIC_REGISTER", "true")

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
	credentialChecks := 0
	testPanCredential = func(u, p string) error {
		credentialChecks++
		if u == "bad-pan" {
			return errors.New("invalid credentials")
		}
		return nil
	}
	defer func() { testPanCredential = old }()

	app := newTestAppForHTTP(t)
	h := app.handler()

	// 公开注册页已移除：/invite 与 /api/invite/* 一律 404
	for _, path := range []string{"/invite", "/api/invite/verify", "/api/invite/claim"} {
		rr := httptest.NewRecorder()
		method := http.MethodPost
		if path == "/invite" {
			method = http.MethodGet
		}
		h.ServeHTTP(rr, httptest.NewRequest(method, path, bytes.NewBufferString(`{}`)))
		if rr.Code != http.StatusNotFound {
			t.Fatalf("%s 应 404，实际 %d", path, rr.Code)
		}
	}

	// 密码不足 6 位时返回 ok=false，且不访问网盘校验或 Emby。
	invalidReq := httptest.NewRequest(http.MethodPost, "/api/admin/users",
		bytes.NewBufferString(`{"username":"alice","password":"12345","pan_username":"13800000000","pan_password":"panpw","days":30}`))
	invalidRec := httptest.NewRecorder()
	h.ServeHTTP(invalidRec, invalidReq)
	var invalidResp struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(invalidRec.Body.Bytes(), &invalidResp); err != nil {
		t.Fatal(err)
	}
	if invalidResp.OK || invalidResp.Error == "" || credentialChecks != 0 || createdName != "" {
		t.Fatalf("短密码应拒绝且不触发外部调用: response=%s checks=%d created=%s", invalidRec.Body.String(), credentialChecks, createdName)
	}

	// 123 网盘凭据无效时返回 ok=false，且不能创建 Emby 用户。
	invalidPanReq := httptest.NewRequest(http.MethodPost, "/api/admin/users",
		bytes.NewBufferString(`{"username":"alice","password":"strong-pass","pan_username":"bad-pan","pan_password":"panpw","days":30}`))
	invalidPanRec := httptest.NewRecorder()
	h.ServeHTTP(invalidPanRec, invalidPanReq)
	if err := json.Unmarshal(invalidPanRec.Body.Bytes(), &invalidResp); err != nil {
		t.Fatal(err)
	}
	if invalidResp.OK || invalidResp.Error == "" || credentialChecks != 1 || createdName != "" {
		t.Fatalf("无效网盘凭据应拒绝且不创建 Emby 用户: response=%s checks=%d created=%s", invalidPanRec.Body.String(), credentialChecks, createdName)
	}

	// 用户名格式无效时拒绝，且不访问网盘校验或 Emby。
	invalidUsernameReq := httptest.NewRequest(http.MethodPost, "/api/admin/users",
		bytes.NewBufferString(`{"username":"a","password":"strong-pass","pan_username":"13800000000","pan_password":"panpw","days":30}`))
	invalidUsernameRec := httptest.NewRecorder()
	h.ServeHTTP(invalidUsernameRec, invalidUsernameReq)
	if err := json.Unmarshal(invalidUsernameRec.Body.Bytes(), &invalidResp); err != nil {
		t.Fatal(err)
	}
	if invalidResp.OK || invalidResp.Error == "" || credentialChecks != 1 || createdName != "" {
		t.Fatalf("无效用户名应拒绝且不触发外部调用: response=%s checks=%d created=%s", invalidUsernameRec.Body.String(), credentialChecks, createdName)
	}

	// 网盘用户名为空时拒绝，且不访问网盘校验或 Emby。
	emptyPanUsernameReq := httptest.NewRequest(http.MethodPost, "/api/admin/users",
		bytes.NewBufferString(`{"username":"alice","password":"strong-pass","pan_username":"","pan_password":"panpw","days":30}`))
	emptyPanUsernameRec := httptest.NewRecorder()
	h.ServeHTTP(emptyPanUsernameRec, emptyPanUsernameReq)
	if err := json.Unmarshal(emptyPanUsernameRec.Body.Bytes(), &invalidResp); err != nil {
		t.Fatal(err)
	}
	if invalidResp.OK || invalidResp.Error == "" || credentialChecks != 1 || createdName != "" {
		t.Fatalf("空网盘用户名应拒绝且不触发外部调用: response=%s checks=%d created=%s", emptyPanUsernameRec.Body.String(), credentialChecks, createdName)
	}

	// 网盘密码为空时拒绝，且不访问网盘校验或 Emby。
	emptyPanPasswordReq := httptest.NewRequest(http.MethodPost, "/api/admin/users",
		bytes.NewBufferString(`{"username":"alice","password":"strong-pass","pan_username":"13800000000","pan_password":"","days":30}`))
	emptyPanPasswordRec := httptest.NewRecorder()
	h.ServeHTTP(emptyPanPasswordRec, emptyPanPasswordReq)
	if err := json.Unmarshal(emptyPanPasswordRec.Body.Bytes(), &invalidResp); err != nil {
		t.Fatal(err)
	}
	if invalidResp.OK || invalidResp.Error == "" || credentialChecks != 1 || createdName != "" {
		t.Fatalf("空网盘密码应拒绝且不触发外部调用: response=%s checks=%d created=%s", emptyPanPasswordRec.Body.String(), credentialChecks, createdName)
	}

	// 管理员创建（密码留空自动生成）
	req := httptest.NewRequest(http.MethodPost, "/api/admin/users",
		bytes.NewBufferString(`{"username":"alice","pan_username":"13800000000","pan_password":"panpw","days":30,"note":"朋友"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var resp struct {
		OK       bool   `json:"ok"`
		ID       string `json:"id"`
		Username string `json:"username"`
		Password string `json:"password"`
		Error    string `json:"error"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if !resp.OK || resp.Username != "alice" || len(resp.Password) < 6 || createdName != "alice" || credentialChecks != 2 {
		t.Fatalf("创建结果异常: %s checks=%d created=%s", rec.Body.String(), credentialChecks, createdName)
	}

	// 列表可见且已开户、网盘账号脱敏
	req = httptest.NewRequest(http.MethodGet, "/api/admin/invites", nil)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"emby_username":"alice"`) ||
		!strings.Contains(rec.Body.String(), `"status":"claimed"`) ||
		strings.Contains(rec.Body.String(), "13800000000") {
		t.Fatalf("列表异常: %s", rec.Body.String())
	}

	// 删除：记录与 Emby 账号一并删
	req = httptest.NewRequest(http.MethodPost, "/api/admin/invites/"+resp.ID+"/delete", bytes.NewBufferString(`{}`))
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !strings.Contains(rec.Body.String(), `"ok":true`) || deletedID != "u1" {
		t.Fatalf("删除异常: %s deleted=%s", rec.Body.String(), deletedID)
	}
}

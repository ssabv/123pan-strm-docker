package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// API Key 列用户绑定管理员名单：名单内放行，名单外不放行。
func TestAdminRosterFromAPIKey(t *testing.T) {
	const adminGUID = "11111111111111111111111111111111"
	const inviteGUID = "22222222222222222222222222222222"
	mux := http.NewServeMux()
	mux.HandleFunc("/Users", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "k" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{
			{"Id": adminGUID, "Policy": map[string]any{"IsAdministrator": true}},
			{"Id": inviteGUID, "Policy": map[string]any{"IsAdministrator": false}},
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	if !p.inAdminRoster(adminGUID) || p.inAdminRoster(inviteGUID) {
		t.Fatal("管理员名单判定错误")
	}
	// UserId 提示在名单内直接认管理员
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?UserId="+adminGUID, nil)
	req.Header.Set("X-Emby-Token", "whatever")
	if uid, _, _ := p.identityDetailed(req, nil); uid != adminGUID {
		t.Fatalf("名单内提示应认管理员，实际 %q", uid)
	}
}

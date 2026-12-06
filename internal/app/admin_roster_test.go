package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

// API Key 列用户绑定管理员名单：名单内放行，名单外不放行。
// 捷径必须核验 token 归属：邀请用户带管理员 GUID 提示不能冒充。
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
	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode([]map[string]any{
			{"UserId": adminGUID, "DeviceId": "d1", "AccessToken": "admintok"},
			{"UserId": inviteGUID, "DeviceId": "d1", "AccessToken": "invitetok"},
		})
	})
	mux.HandleFunc("/Users/", func(w http.ResponseWriter, r *http.Request) {
		// 邀请 token 查管理员应失败，查自己成功
		if r.Header.Get("X-Emby-Token") == "invitetok" && r.URL.Path == "/Users/"+adminGUID {
			w.WriteHeader(403)
			return
		}
		id := r.URL.Path[len("/Users/"):]
		json.NewEncoder(w).Encode(map[string]any{"Id": id})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	if !p.inAdminRoster(adminGUID) || p.inAdminRoster(inviteGUID) {
		t.Fatal("管理员名单判定错误")
	}
	// 管理员 token + 管理员提示：认管理员
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?UserId="+adminGUID, nil)
	req.Header.Set("X-Emby-Token", "admintok")
	if uid, _, _ := p.identityDetailed(req, nil); uid != adminGUID {
		t.Fatalf("管理员 token 应认管理员，实际 %q", uid)
	}
	// 邀请 token + 管理员提示：不能冒充，应认邀请用户本人
	req = httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?UserId="+adminGUID, nil)
	req.Header.Set("X-Emby-Token", "invitetok")
	if uid, _, _ := p.identityDetailed(req, nil); uid == adminGUID {
		t.Fatalf("邀请用户带管理员 GUID 冒充成功")
	} else if uid != inviteGUID {
		t.Fatalf("邀请用户应认本人，实际 %q", uid)
	}
}

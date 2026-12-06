package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 窄边界：管理员挂有效邀请绑定 + EMBY_API_KEY 配错 + 签名直链不带
// token + 管理员缓存过期，外部 STRM 不能 403。管理员标记签进链接。
func TestAdminSignedLinkWrongAPIKeyNoToken(t *testing.T) {
	const adminGUID = "11111111111111111111111111111111"
	const inviteGUID = "22222222222222222222222222222222"
	extURL := "https://other.example.com/movie.mkv"
	mux := http.NewServeMux()
	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") == "k" {
			json.NewEncoder(w).Encode([]map[string]any{
				{"UserId": adminGUID, "DeviceId": "dev1", "AccessToken": "admintoken"},
				{"UserId": inviteGUID, "DeviceId": "dev1", "AccessToken": "invitetoken"},
			})
			return
		}
		w.WriteHeader(401)
	})
	mux.HandleFunc("/Users/"+adminGUID, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") == "wrong" {
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"Id": adminGUID, "Policy": map[string]any{"IsAdministrator": true}})
	})
	mux.HandleFunc("/Users/"+inviteGUID, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Id": inviteGUID, "Policy": map[string]any{"IsAdministrator": false}})
	})
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Items": []any{
			map[string]any{"Id": "item1", "Path": "/other/movie.strm",
				"MediaSources": []any{map[string]any{"Id": "ms1", "Path": extURL, "Protocol": "Http"}}},
		}})
	})
	mux.HandleFunc("/Items/item1/PlaybackInfo", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"MediaSources": []any{
			map[string]any{"Id": "ms1", "ItemId": "item1", "Path": extURL, "Protocol": "Http"},
		}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.PathMaps = nil
	for _, uid := range []string{adminGUID, inviteGUID} {
		codes, _ := p.app.invites.CreateInvites(1, 0, "")
		inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
		if err := p.app.invites.Finalize(inv.ID, token, uid, "u", "pan", "sec", 0); err != nil {
			t.Fatal(err)
		}
	}
	// PlaybackInfo（带管理员 token）拿到带 a=1 的签名链接
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?api_key=admintoken", nil)
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("PlaybackInfo %d: %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	json.Unmarshal(rec.Body.Bytes(), &payload)
	dsu := payload["MediaSources"].([]any)[0].(map[string]any)["DirectStreamUrl"].(string)
	if !strings.Contains(dsu, "a=1") {
		t.Fatalf("管理员链接应带 a=1: %s", dsu)
	}
	// API Key 配错 + 缓存清空 + 不带 token 请求签名直链
	p.client.APIKey = "wrong"
	p.adminMu.Lock()
	p.adminCache = nil
	p.adminMu.Unlock()
	req = httptest.NewRequest(http.MethodGet, dsu, nil)
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != extURL {
		t.Fatalf("管理员外部 STRM 应 302，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 邀请用户伪造 a=1（签名按 a=0 签）应签名无效
	exp := time.Now().Add(time.Hour).Unix()
	sig := p.app.invites.Sign(inviteGUID, "item1", strconv.FormatInt(exp, 10), "adm=0")
	req = httptest.NewRequest(http.MethodGet,
		"/videos/item1/stream?MediaSourceId=ms1&u="+inviteGUID+"&e="+strconv.FormatInt(exp, 10)+"&a=1&s="+sig, nil)
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("伪造 a=1 应 403，实际 %d", rec.Code)
	}
}

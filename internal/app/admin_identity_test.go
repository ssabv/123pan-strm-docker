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

// 回归：本人是 Emby 管理员、但账号上挂着邀请绑定记录时，外部 STRM
// 不能显示“邀请用户拒绝”。管理员判定优先看 Policy.IsAdministrator，
// 不只看有没有绑定。邀请用户（IsAdministrator=false）仍拒绝。
func TestExternalStrmAdminWithInviteBinding(t *testing.T) {
	const adminGUID = "11111111111111111111111111111111"
	const inviteGUID = "22222222222222222222222222222222"
	extURL := "https://other.example.com/movie.mkv"
	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte("Unrecognized Guid format."))
	})
	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") == "k" {
			json.NewEncoder(w).Encode([]map[string]any{
				{"UserId": inviteGUID, "DeviceId": "dev1", "AccessToken": "invitetoken"},
				{"UserId": adminGUID, "DeviceId": "dev1", "AccessToken": "admintoken"},
			})
			return
		}
		w.WriteHeader(401)
	})
	// API Key 查用户：管理员 IsAdministrator=true，邀请用户 false
	mux.HandleFunc("/Users/"+adminGUID, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"Id": adminGUID, "Name": "admin",
			"Policy": map[string]any{"IsAdministrator": true},
		})
	})
	mux.HandleFunc("/Users/"+inviteGUID, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"Id": inviteGUID, "Name": "bob",
			"Policy": map[string]any{"IsAdministrator": false},
		})
	})
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Items": []any{
			map[string]any{"Id": "item1", "Path": "/other/strm/movie.strm",
				"MediaSources": []any{map[string]any{
					"Id": "mediasource_31", "Path": extURL, "Protocol": "Http", "Container": "strm",
				}}},
		}})
	})
	mux.HandleFunc("/Items/item1/PlaybackInfo", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"MediaSources": []any{map[string]any{
				"Id": "mediasource_31", "ItemId": "item1", "Path": extURL, "Protocol": "Http",
				"SupportsTranscoding": true, "TranscodingUrl": "/videos/item1/master.m3u8",
			}},
		})
	})
	mux.HandleFunc("/videos/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("emby-upstream")) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.PathMaps = nil

	// 管理员和邀请用户都挂着有效邀请绑定（管理员那条是误绑/测试绑定）
	for _, uid := range []string{adminGUID, inviteGUID} {
		codes, _ := p.app.invites.CreateInvites(1, 0, "")
		inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
		if err := p.app.invites.Finalize(inv.ID, token, uid, "user-"+uid[:4], "pan", "sec", 0); err != nil {
			t.Fatal(err)
		}
	}
	if inv, inactive := p.lookupPlayUser(adminGUID); inv != nil || inactive {
		t.Fatalf("管理员不应被判邀请用户: inv=%v inactive=%v", inv, inactive)
	}
	if inv, inactive := p.lookupPlayUser(inviteGUID); inv == nil || inactive {
		t.Fatalf("邀请用户应判邀请: inv=%v inactive=%v", inv, inactive)
	}

	for _, c := range []struct {
		name, tok, uid string
		admin          bool
	}{
		{"管理员", "admintoken", adminGUID, true},
		{"邀请用户", "invitetoken", inviteGUID, false},
	} {
		req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?api_key="+c.tok, nil)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if c.admin {
			if rec.Code != 200 || strings.Contains(rec.Body.String(), extURL) {
				t.Fatalf("管理员 PlaybackInfo 应改写直链，实际 %d: %s", rec.Code, rec.Body.String())
			}
		} else if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), extURL) {
			t.Fatalf("邀请用户 PlaybackInfo 应 403 且不泄露，实际 %d: %s", rec.Code, rec.Body.String())
		}
		// 签名 stream（无 token，靠 uid 查管理员标记）
		exp := time.Now().Add(time.Hour).Unix()
		sig := p.app.invites.Sign(c.uid, "item1", strconv.FormatInt(exp, 10))
		req = httptest.NewRequest(http.MethodGet,
			"/videos/item1/stream?MediaSourceId=mediasource_31&u="+c.uid+"&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
		rec = httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if c.admin {
			if rec.Code != http.StatusFound || rec.Header().Get("Location") != extURL {
				t.Fatalf("管理员外部 STRM 应 302 直链，实际 %d loc=%q", rec.Code, rec.Header().Get("Location"))
			}
		} else if rec.Code != http.StatusForbidden {
			t.Fatalf("邀请用户外部 STRM 应 403，实际 %d", rec.Code)
		}
	}
}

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

// 回归：用户本人用管理员账号（不是邀请那个 Emby 账号），外部 STRM
// 仍显示邀请用户拒绝。根因不是绑定记录，而是身份识别认错人：
//  1. 缓存 URL 里的邀请 api_key 盖掉管理员 Authorization Token；
//  2. 管理员 token 能查任意用户，旧 UserId 提示核验照样成功；
//  3. api_key 就是服务端 API Key 时同理；
//  4. 缓存的签名链接 u=邀请用户盖掉当前管理员会话。
func TestIdentityAdminNotMisreadAsInvite(t *testing.T) {
	const adminGUID = "11111111111111111111111111111111"
	const inviteGUID = "22222222222222222222222222222222"
	extURL := "https://other.example.com/movie.mkv"
	users := map[string]map[string]any{
		adminGUID:  {"Id": adminGUID, "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}},
		inviteGUID: {"Id": inviteGUID, "Name": "bob", "Policy": map[string]any{"IsAdministrator": false}},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte("Unrecognized Guid format."))
	})
	mux.HandleFunc("/Users", func(w http.ResponseWriter, r *http.Request) {
		// 只有管理员级凭据能列全部用户
		switch r.Header.Get("X-Emby-Token") {
		case "admintoken", "k":
			json.NewEncoder(w).Encode([]map[string]any{users[adminGUID], users[inviteGUID]})
		default:
			w.WriteHeader(403)
		}
	})
	for id, u := range users {
		id, u := id, u
		mux.HandleFunc("/Users/"+id, func(w http.ResponseWriter, r *http.Request) {
			tok := r.Header.Get("X-Emby-Token")
			// 管理员 token / API Key 能查任意用户；邀请 token 只能查自己
			if tok == "admintoken" || tok == "k" || (tok == "invitetoken" && id == inviteGUID) {
				json.NewEncoder(w).Encode(u)
				return
			}
			w.WriteHeader(403)
		})
	}
	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("X-Emby-Token") {
		case "k":
			// API Key 查会话：本测试里不返回 AccessToken（认不出主人）
			json.NewEncoder(w).Encode([]map[string]any{
				{"UserId": inviteGUID, "DeviceId": "dev1"},
				{"UserId": adminGUID, "DeviceId": "dev1"},
			})
		case "admintoken":
			// 管理员能看到别人会话的 AccessToken，自己会话不带
			json.NewEncoder(w).Encode([]map[string]any{
				{"UserId": inviteGUID, "DeviceId": "dev1", "AccessToken": "invitetoken"},
				{"UserId": adminGUID, "DeviceId": "dev1"},
			})
		case "invitetoken":
			json.NewEncoder(w).Encode([]map[string]any{
				{"UserId": inviteGUID, "DeviceId": "dev1", "AccessToken": "invitetoken"},
			})
		default:
			w.WriteHeader(401)
		}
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
			}},
		})
	})
	mux.HandleFunc("/videos/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("emby-upstream")) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.PathMaps = nil

	// 邀请用户挂有效绑定；管理员不挂（用户说的就是这种情况）
	codes, _ := p.app.invites.CreateInvites(1, 0, "")
	inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
	if err := p.app.invites.Finalize(inv.ID, token, inviteGUID, "bob", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}

	// 1. 管理员 Authorization Token + 缓存的邀请 api_key + body 旧 UserId
	body := []byte(`{"UserId":"` + inviteGUID + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?api_key=invitetoken", strings.NewReader(string(body)))
	req.Header.Set("Authorization", `MediaBrowser Client="x", DeviceId="dev1", Token="admintoken", UserId="`+inviteGUID+`"`)
	if uid, _ := p.identityWithBody(req, body); uid != adminGUID {
		t.Fatalf("管理员不应被认成邀请用户，实际 uid=%q", uid)
	}
	rec := httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?api_key=invitetoken", strings.NewReader(string(body)))
	req.Header.Set("Authorization", `MediaBrowser Client="x", DeviceId="dev1", Token="admintoken", UserId="`+inviteGUID+`"`)
	p.ServeHTTP(rec, req)
	if rec.Code != 200 || strings.Contains(rec.Body.String(), extURL) {
		t.Fatalf("管理员外部 STRM PlaybackInfo 应改写，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 2. 只有管理员 token + 旧 UserId 提示（无 API Key 会话匹配）
	p2 := newTestProxy(t, srv.URL)
	p2.opt.PathMaps = nil
	p2.client.APIKey = ""
	p2.opt.EmbyAPIKey = ""
	// p2 是新 app，补同一邀请绑定
	codes, _ = p2.app.invites.CreateInvites(1, 0, "")
	inv, token, _ = p2.app.invites.Reserve(codes[0]["code"].(string))
	if err := p2.app.invites.Finalize(inv.ID, token, inviteGUID, "bob", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodGet, "/Videos/item1/stream?UserId="+inviteGUID, nil)
	req.Header.Set("X-Emby-Token", "admintoken")
	if uid, _ := p2.identity(req); uid != adminGUID {
		t.Fatalf("管理员 token+旧提示不应认成邀请用户，实际 uid=%q", uid)
	}

	// 3. api_key 就是服务端 API Key + 旧 UserId 提示
	req = httptest.NewRequest(http.MethodGet, "/Videos/item1/stream?api_key=k&UserId="+inviteGUID, nil)
	if uid, _ := p.identity(req); uid != adminGUID {
		t.Fatalf("服务端 API Key+旧提示不应认成邀请用户，实际 uid=%q", uid)
	}

	// 4. 缓存签名链接 u=邀请用户 + 当前管理员会话 token -> 302
	exp := time.Now().Add(time.Hour).Unix()
	sig := p.app.invites.Sign(inviteGUID, "item1", strconv.FormatInt(exp, 10))
	req = httptest.NewRequest(http.MethodGet,
		"/videos/item1/stream?MediaSourceId=mediasource_31&u="+inviteGUID+"&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
	req.Header.Set("X-Emby-Token", "admintoken")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != extURL {
		t.Fatalf("管理员持旧签名链接应 302，实际 %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 5. 反之邀请用户持管理员签名链接 + 自己 token -> 403
	sig = p.app.invites.Sign(adminGUID, "item1", strconv.FormatInt(exp, 10))
	req = httptest.NewRequest(http.MethodGet,
		"/videos/item1/stream?MediaSourceId=mediasource_31&u="+adminGUID+"&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
	req.Header.Set("X-Emby-Token", "invitetoken")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("邀请用户持管理员签名链接应 403，实际 %d", rec.Code)
	}

	// 6. 邀请用户本人仍拒绝（PlaybackInfo）
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?api_key=invitetoken", nil)
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("邀请用户外部 STRM 应 403，实际 %d", rec.Code)
	}
}

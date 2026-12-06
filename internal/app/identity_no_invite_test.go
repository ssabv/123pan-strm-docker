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

// 回归：用户把所有邀请用户都删了，管理员播外部 STRM 还是显示
// “邀请用户拒绝/仅管理员”。删除是真删记录，inv 必为 nil，唯一
// 能回这句的是 PlaybackInfo 身份识别失败也回“仅管理员”：
// Emby 的 Sessions 不返回 AccessToken、客户端不带 UserId 提示、
// /Users/Me 在 Emby 上 500、API Key 又配错时，识别全断。
// 修法：能列全部用户（含管理员）的是管理员级凭据，认唯一管理员；
// 列不了的普通用户靠其 Sessions 唯一用户认主人；识别失败文案
// 改“无法识别播放用户”，不再冒充邀请拒绝。
func TestAdminExternalStrmNoInvitesIdentityFallback(t *testing.T) {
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
		if r.Header.Get("X-Emby-Token") == "admintoken" {
			json.NewEncoder(w).Encode([]map[string]any{users[adminGUID], users[inviteGUID]})
			return
		}
		w.WriteHeader(403)
	})
	for id, u := range users {
		id, u := id, u
		mux.HandleFunc("/Users/"+id, func(w http.ResponseWriter, r *http.Request) {
			tok := r.Header.Get("X-Emby-Token")
			if tok == "admintoken" || (tok == "invitetoken" && id == inviteGUID) {
				json.NewEncoder(w).Encode(u)
				return
			}
			w.WriteHeader(403)
		})
	}
	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		// 任何凭据都不返回 AccessToken；服务端 API Key "k" 是错的
		switch r.Header.Get("X-Emby-Token") {
		case "admintoken":
			// 管理员能看到全部会话，且自己会话不在列表里也不能认反
			json.NewEncoder(w).Encode([]map[string]any{
				{"UserId": inviteGUID, "DeviceId": "dev1"},
			})
		case "invitetoken":
			json.NewEncoder(w).Encode([]map[string]any{
				{"UserId": inviteGUID, "DeviceId": "dev1"},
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
	p := newTestProxy(t, srv.URL) // EmbyAPIKey="k"，本测试里是错的
	p.opt.PathMaps = nil
	// 不建任何邀请记录（用户已删光）

	// 管理员：只带 token、无 UserId 提示，PlaybackInfo 应改写
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	req.Header.Set("X-Emby-Token", "admintoken")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "u="+adminGUID) ||
		strings.Contains(rec.Body.String(), extURL) {
		t.Fatalf("删光邀请后管理员外部 STRM PlaybackInfo 应改写，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 管理员 stream 签名链接 + 会话 token -> 302
	exp := time.Now().Add(time.Hour).Unix()
	sig := p.app.invites.Sign(adminGUID, "item1", strconv.FormatInt(exp, 10))
	req = httptest.NewRequest(http.MethodGet,
		"/videos/item1/stream?MediaSourceId=mediasource_31&u="+adminGUID+"&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
	req.Header.Set("X-Emby-Token", "admintoken")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != extURL {
		t.Fatalf("管理员外部 STRM stream 应 302，实际 %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}

	// 邀请用户挂绑定后仍拒绝（普通 token 靠 Sessions 唯一用户识别）
	codes, _ := p.app.invites.CreateInvites(1, 0, "")
	inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
	if err := p.app.invites.Finalize(inv.ID, token, inviteGUID, "bob", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	req.Header.Set("X-Emby-Token", "invitetoken")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "仅管理员") ||
		strings.Contains(rec.Body.String(), extURL) {
		t.Fatalf("邀请用户外部 STRM 应 403 仅管理员，实际 %d: %s", rec.Code, rec.Body.String())
	}

	// 无 token：401 无法识别，不能再显示“仅管理员”，且不泄露直链
	req = httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "无法识别播放用户") ||
		strings.Contains(rec.Body.String(), extURL) {
		t.Fatalf("无身份应 401 无法识别，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

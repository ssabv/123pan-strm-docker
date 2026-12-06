package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const testGUID = "e8837bc1ad67520e8cd2f629e3155721"
const otherGUID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// realEmby 模拟真实 Emby：没有 /Users/Me（"Me" 被当 Guid 解析报 500），
// /Users/{Id} 非管理员 token 只能查自己，/Sessions 返回会话列表。
func realEmby(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte("Unrecognized Guid format."))
	})
	mux.HandleFunc("/Users/"+testGUID, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "usertoken" {
			w.WriteHeader(403)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"Id": testGUID, "Name": "bob"})
	})
	mux.HandleFunc("/Users/"+otherGUID, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(403) // 非管理员查别人被拒
	})
	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "usertoken" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{
			{"UserId": otherGUID, "DeviceId": "dev1"},
			{"UserId": testGUID, "DeviceId": "dev1", "AccessToken": "usertoken"},
		})
	})
	mux.HandleFunc("/Items/item1/PlaybackInfo", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"MediaSources": []any{map[string]any{
				"Id": "ms1", "ItemId": "item1", "Name": "movie",
				"Path": "http://strm.local/play/123/abcdef/1000/movie.mkv",
			}},
		})
	})
	return httptest.NewServer(mux)
}

func TestIdentityEmbyNoUsersMe(t *testing.T) {
	srv := realEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)

	// PlaybackInfo body 带 UserId + api_key token
	body := []byte(`{"UserId":"` + testGUID + `"}`)
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?api_key=usertoken", strings.NewReader(string(body)))
	rec := httptest.NewRecorder()
	p.handlePlaybackInfo(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "u="+testGUID) {
		t.Fatalf("PlaybackInfo 应改写成功: %d %s", rec.Code, rec.Body.String())
	}

	// Authorization MediaBrowser 带 Token + UserId
	req = httptest.NewRequest(http.MethodGet, "/Videos/item1/stream", nil)
	req.Header.Set("Authorization", `MediaBrowser Client="x", DeviceId="dev1", Token="usertoken", UserId="`+testGUID+`"`)
	if uid, _ := p.identity(req); uid != testGUID {
		t.Fatalf("Authorization 识别失败: %q", uid)
	}

	// 只有 token + DeviceId：同设备有他人会话在前，也必须按 AccessToken 认对人
	req = httptest.NewRequest(http.MethodGet, "/Videos/item1/stream?api_key=usertoken", nil)
	req.Header.Set("X-Emby-Authorization", `MediaBrowser DeviceId="dev1", Token="usertoken"`)
	if uid, _ := p.identity(req); uid != testGUID {
		t.Fatalf("Sessions 识别失败: %q", uid)
	}

	// 伪造 UserId（token 不是该用户的）应被拒
	req = httptest.NewRequest(http.MethodGet, "/Videos/item1/stream?api_key=usertoken&UserId="+otherGUID, nil)
	if uid, _ := p.identity(req); uid == otherGUID {
		t.Fatal("伪造 UserId 不应通过")
	}
}

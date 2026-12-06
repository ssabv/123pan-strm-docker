package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// 外部 STRM 预提取：PlaybackInfo 后台解析最终直链缓存，stream 命中直接 302 最终直链。
func TestExternalStrmPrefetchFinalURL(t *testing.T) {
	var extHits atomic.Int32
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		extHits.Add(1)
		if r.URL.Path == "/a" {
			http.Redirect(w, r, "/final/movie.mkv", http.StatusFound)
			return
		}
		w.WriteHeader(200)
	}))
	defer ext.Close()
	content := ext.URL + "/a"

	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Id": "u1", "Name": "admin"})
	})
	mux.HandleFunc("/Items/item1/PlaybackInfo", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"MediaSources": []any{map[string]any{
				"Id": "ms1", "ItemId": "item1", "Path": content, "Protocol": "Http",
			}},
		})
	})
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Items": []any{map[string]any{
			"Id": "item1", "Path": "/media/ext/movie.strm",
			"MediaSources": []any{map[string]any{"Id": "ms1", "Path": content, "Protocol": "Http"}},
		}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := newTestProxy(t, srv.URL) // u1 未绑定 = 管理员
	p.opt.PrefetchEnable = true
	p.opt.PrefetchTTL = time.Hour
	p.prefetchDone = make(chan struct{}, 4)

	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	req.Header.Set("X-Emby-Token", "usertoken")
	rec := httptest.NewRecorder()
	p.handlePlaybackInfo(rec, req)
	if rec.Code != 200 {
		t.Fatalf("PlaybackInfo 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	select {
	case <-p.prefetchDone:
	case <-time.After(5 * time.Second):
		t.Fatal("外部直链预提取未完成")
	}
	if n := extHits.Load(); n != 2 {
		t.Fatalf("预提取应跟随一次重定向（2 次请求），实际 %d", n)
	}

	exp := time.Now().Add(time.Hour).Unix()
	sig := p.app.invites.Sign("u1", "item1", strconv.FormatInt(exp, 10), "adm=1")
	sreq := httptest.NewRequest(http.MethodGet,
		"/videos/item1/stream?MediaSourceId=ms1&u=u1&e="+strconv.FormatInt(exp, 10)+"&a=1&s="+sig, nil)
	srec := httptest.NewRecorder()
	p.handleStream(srec, sreq)
	if srec.Code != http.StatusFound {
		t.Fatalf("stream 应 302，实际 %d: %s", srec.Code, srec.Body.String())
	}
	if loc := srec.Header().Get("Location"); loc != ext.URL+"/final/movie.mkv" {
		t.Fatalf("stream 应 302 到预提取的最终直链，实际 %s", loc)
	}
	if n := extHits.Load(); n != 2 {
		t.Fatalf("stream 应命中缓存不再解析，外部请求实际 %d 次", n)
	}

	// 解析失败回退原始 URL、不写缓存
	p2 := newTestProxy(t, srv.URL)
	p2.opt.PrefetchEnable = true
	p2.opt.PrefetchTTL = time.Hour
	bad := "http://127.0.0.1:1/dead"
	if got := p2.resolveExternalCached("u1", "item1", bad, ""); got != bad {
		t.Fatalf("解析失败应回退原始 URL，实际 %s", got)
	}
	if _, ok := p2.cache.get(directLinkKey("u1", "item1", bad)); ok {
		t.Fatal("解析失败不应写缓存")
	}
}

package app

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// Emby 返回 gzip 时 PlaybackInfo 仍要改写。
func TestPlaybackInfoGzipUpstream(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Id": "u1", "Name": "bob"})
	})
	mux.HandleFunc("/Items/item1/PlaybackInfo", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := json.Marshal(map[string]any{
			"MediaSources": []any{map[string]any{
				"Id": "ms1", "ItemId": "item1", "Name": "movie",
				"Path":               "http://strm.local/play/123/abcdef/1000/movie.mkv",
				"SupportsTranscoding": true,
				"TranscodingUrl":      "/videos/item1/master.m3u8",
			}},
		})
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		gz.Write(raw)
		gz.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Type", "application/json")
		w.Write(buf.Bytes())
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)

	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?api_key=usertoken", nil)
	req.Header.Set("X-Emby-Token", "usertoken")
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	p.handlePlaybackInfo(rec, req)
	if rec.Code != 200 {
		t.Fatalf("状态码 %d", rec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("返回不是 JSON: %v", err)
	}
	ms := payload["MediaSources"].([]any)[0].(map[string]any)
	if ms["SupportsDirectPlay"] != true {
		t.Fatalf("gzip 响应未改写: %+v", ms)
	}
	if rec.Header().Get("Content-Encoding") == "gzip" {
		t.Fatal("不应再带 gzip Content-Encoding")
	}
}

// 热更新共享身份缓存：新旧实例同一把锁，并发读写不竞争。
func TestIdentityCacheSharedAcrossHotSwap(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	old := newTestProxy(t, srv.URL)
	inst := newTestProxy(t, srv.URL)
	inst.identCache = old.identCache // reconcileProxy 热更新同款
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() { defer wg.Done(); old.storeIdentity("tok", "u1", true) }()
		go func() { defer wg.Done(); inst.cachedIdentity("tok") }()
	}
	wg.Wait()
	if uid, _, ok := inst.cachedIdentity("tok"); !ok || uid != "u1" {
		t.Fatalf("共享缓存读不到: %s %v", uid, ok)
	}
	_ = strings.Contains
}

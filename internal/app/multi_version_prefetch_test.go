package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// 多版本：PlaybackInfo 两个内部版本+一个外部版本全部预提取。
func TestMultiVersionPrefetchAllSources(t *testing.T) {
	ext := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	defer ext.Close()
	extContent := ext.URL + "/ext.mkv"
	c1 := "http://strm.local/play/1/aaa/100/v1.mkv"
	c2 := "http://strm.local/play/1/bbb/200/v2.mkv"
	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Id": "u1"})
	})
	mux.HandleFunc("/Items/item1/PlaybackInfo", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"MediaSources": []any{
			map[string]any{"Id": "ms1", "ItemId": "item1", "Path": c1, "Protocol": "Http"},
			map[string]any{"Id": "ms2", "ItemId": "item1", "Path": c2, "Protocol": "Http"},
			map[string]any{"Id": "ms3", "ItemId": "item1", "Path": extContent, "Protocol": "Http"},
		}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.PrefetchEnable = true
	p.opt.PrefetchTTL = time.Hour
	p.opt.FallbackGlobal = true
	p.prefetchDone = make(chan struct{}, 8)
	r := &countingResolver{}
	p.resolver = r
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	req.Header.Set("X-Emby-Token", "usertoken")
	rec := httptest.NewRecorder()
	p.handlePlaybackInfo(rec, req)
	if rec.Code != 200 {
		t.Fatalf("PlaybackInfo %d %s", rec.Code, rec.Body.String())
	}
	for i := 0; i < 3; i++ {
		select {
		case <-p.prefetchDone:
		case <-time.After(5 * time.Second):
			t.Fatalf("多版本预提取未完成 %d/3", i)
		}
	}
	if r.count("u1", c1) != 1 || r.count("u1", c2) != 1 {
		t.Fatalf("两个内部版本都应提取: %+v", r.calls)
	}
	if _, ok := p.cache.get(directLinkKey("u1", "item1", extContent)); !ok {
		t.Fatal("外部版本应预提取缓存")
	}
}

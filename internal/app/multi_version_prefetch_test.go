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

// 下一集多版本：两个内部版本+一个外部版本，邀请用户两个内部都提取、外部跳过。
func TestPrefetchNextMultiVersion(t *testing.T) {
	c1 := "http://strm.local/play/2/aaa/100/e2v1.mkv"
	c2 := "http://strm.local/play/2/bbb/200/e2v2.mkv"
	ext := "https://example.com/e2ext.mkv"
	mux := http.NewServeMux()
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("Ids")
		item := map[string]any{"Id": id, "Path": "/media/strm/" + id + ".strm", "Type": "Episode", "SeriesId": "s1", "IndexNumber": 1, "ParentIndexNumber": 1}
		if id == "e2" {
			item["IndexNumber"] = 2
			item["MediaSources"] = []any{
				map[string]any{"Id": "ms1", "Path": c1, "Protocol": "Http"},
				map[string]any{"Id": "ms2", "Path": c2, "Protocol": "Http"},
				map[string]any{"Id": "ms3", "Path": ext, "Protocol": "Http"},
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"Items": []any{item}})
	})
	mux.HandleFunc("/Shows/s1/Episodes", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Items": []any{
			map[string]any{"Id": "e1", "Path": "/media/strm/e1.strm", "IndexNumber": 1, "ParentIndexNumber": 1},
			map[string]any{"Id": "e2", "Path": "/media/strm/e2.strm", "IndexNumber": 2, "ParentIndexNumber": 1},
		}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.PrefetchEnable = true
	p.opt.PrefetchTTL = time.Hour
	p.prefetchDone = make(chan struct{}, 4)
	r := &countingResolver{}
	p.resolver = r
	codes, _ := p.app.invites.CreateInvites(1, 0, "")
	inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
	if err := p.app.invites.Finalize(inv.ID, token, "u1", "bob", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}
	p.prefetchNext("u1", "e1")
	select {
	case <-p.prefetchDone:
	case <-time.After(5 * time.Second):
		t.Fatal("下一集预提取未完成")
	}
	if r.count("u1", c1) != 1 || r.count("u1", c2) != 1 {
		t.Fatalf("下一集两个内部版本都应提取: %+v", r.calls)
	}
	if r.count("u1", ext) != 0 {
		t.Fatal("邀请用户外部版本不应提取")
	}
}

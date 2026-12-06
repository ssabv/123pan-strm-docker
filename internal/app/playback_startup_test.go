package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// 起播优化 1：PlaybackInfo 改写成功后后台预解析当前集，stream 命中缓存不重复解析。
func TestPlaybackInfoPrefetchCurrent(t *testing.T) {
	content := "http://strm.local/play/123/abcdef/1000/movie.mkv"
	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Id": "u1", "Name": "bob"})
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
			"Id": "item1", "Path": "/media/strm/movie.strm",
			"MediaSources": []any{map[string]any{"Id": "ms1", "Path": content, "Protocol": "Http"}},
		}}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p := newTestProxy(t, srv.URL) // u1 未绑定 = 管理员，回退默认开
	p.opt.PrefetchEnable = true
	p.opt.PrefetchTTL = time.Hour
	p.prefetchDone = make(chan struct{}, 4)
	r := &countingResolver{}
	p.resolver = r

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
		t.Fatal("当前集预解析未完成")
	}
	if r.count("u1", content) != 1 {
		t.Fatalf("当前集应被预解析一次: %+v", r.calls)
	}

	// stream 命中预解析缓存，直接 302 不再解析
	exp := time.Now().Add(time.Hour).Unix()
	sig := p.app.invites.Sign("u1", "item1", strconv.FormatInt(exp, 10), "adm=1")
	sreq := httptest.NewRequest(http.MethodGet,
		"/videos/item1/stream?MediaSourceId=ms1&u=u1&e="+strconv.FormatInt(exp, 10)+"&a=1&s="+sig, nil)
	srec := httptest.NewRecorder()
	p.handleStream(srec, sreq)
	if srec.Code != http.StatusFound {
		t.Fatalf("stream 应 302，实际 %d: %s", srec.Code, srec.Body.String())
	}
	if r.count("u1", content) != 1 {
		t.Fatalf("stream 应命中当前集预解析缓存: %+v", r.calls)
	}

	// 预提取开关关：PlaybackInfo 不预解析
	p2 := newTestProxy(t, srv.URL)
	p2.opt.PrefetchEnable = false
	p2.opt.PrefetchTTL = time.Hour
	r2 := &countingResolver{}
	p2.resolver = r2
	req2 := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	req2.Header.Set("X-Emby-Token", "usertoken")
	p2.handlePlaybackInfo(httptest.NewRecorder(), req2)
	time.Sleep(100 * time.Millisecond)
	if len(r2.calls) != 0 {
		t.Fatalf("预提取关闭时不应预解析当前集: %+v", r2.calls)
	}
}

// 起播优化 2：token→uid 60 秒缓存，key 为 token 哈希；失败不缓存，过期重查。
func TestIdentityCache(t *testing.T) {
	var sessionsCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		sessionsCalls.Add(1)
		json.NewEncoder(w).Encode([]map[string]any{
			{"UserId": testGUID, "DeviceId": "dev1", "AccessToken": "usertoken"},
		})
	})
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)

	mkReq := func(tok string) *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/Videos/item1/stream", nil)
		req.Header.Set("X-Emby-Token", tok)
		return req
	}
	if uid, _ := p.identity(mkReq("usertoken")); uid != testGUID {
		t.Fatalf("首次识别失败: %q", uid)
	}
	if n := sessionsCalls.Load(); n != 1 {
		t.Fatalf("首次应查一次 Sessions，实际 %d", n)
	}
	if uid, _ := p.identity(mkReq("usertoken")); uid != testGUID {
		t.Fatalf("缓存识别失败: %q", uid)
	}
	if n := sessionsCalls.Load(); n != 1 {
		t.Fatalf("60 秒内应命中身份缓存不再查 Sessions，实际 %d 次", n)
	}
	// key 只存哈希，不存 token 原文
	for k := range p.identCache.entries {
		if strings.Contains(k, "usertoken") {
			t.Fatal("身份缓存 key 不应含 token 原文")
		}
	}
	// 过期后重查
	p.identCache.mu.Lock()
	for k, e := range p.identCache.entries {
		e.exp = time.Now().Add(-time.Second)
		p.identCache.entries[k] = e
	}
	p.identCache.mu.Unlock()
	if uid, _ := p.identity(mkReq("usertoken")); uid != testGUID {
		t.Fatalf("过期后识别失败: %q", uid)
	}
	if n := sessionsCalls.Load(); n != 2 {
		t.Fatalf("过期后应重查 Sessions，实际 %d 次", n)
	}
	// 失败不缓存：坏 token 每次都重查
	before := sessionsCalls.Load()
	for i := 0; i < 2; i++ {
		if uid, _ := p.identity(mkReq("badtoken")); uid != "" {
			t.Fatalf("坏 token 不应识别出用户: %q", uid)
		}
	}
	if sessionsCalls.Load() <= before+1 {
		t.Fatal("身份识别失败不应写缓存")
	}
}

// 起播优化 3：管理员自动缓存目录 ID 缓存按账号隔离，失效精确清除。
func TestCacheFolderIDCache(t *testing.T) {
	a := &App{}
	if a.cachedCacheFolderID("hashA") != 0 {
		t.Fatal("无缓存应返回 0")
	}
	a.storeCacheFolderID("hashA", 42)
	if a.cachedCacheFolderID("hashA") != 42 {
		t.Fatal("应命中缓存目录 ID")
	}
	if a.cachedCacheFolderID("hashB") != 0 {
		t.Fatal("换账号不应命中旧账号缓存目录")
	}
	a.clearCacheFolderID("hashA", 999)
	if a.cachedCacheFolderID("hashA") != 42 {
		t.Fatal("清除非当前 ID 不应误清缓存")
	}
	a.clearCacheFolderID("hashB", 42)
	if a.cachedCacheFolderID("hashA") != 42 {
		t.Fatal("清除其他账号不应误清缓存")
	}
	a.clearCacheFolderID("hashA", 42)
	if a.cachedCacheFolderID("hashA") != 0 {
		t.Fatal("失效后应返回 0 重新查找")
	}
	a.storeCacheFolderID("hashA", 0)
	if a.cachedCacheFolderID("hashA") != 0 {
		t.Fatal("ID 为 0 不应写入缓存")
	}
}

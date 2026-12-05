package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

type countingResolver struct {
	mu    sync.Mutex
	calls map[string]int
	err   error
}

func (c *countingResolver) ResolveFor(uid, content string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.calls == nil {
		c.calls = map[string]int{}
	}
	c.calls[uid+"\x00"+content]++
	if c.err != nil {
		return "", c.err
	}
	return "https://cdn.example/" + uid + "/" + content, nil
}

func (c *countingResolver) count(uid, content string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls[uid+"\x00"+content]
}

func TestDirectLinkCachePerUserAndFailureNotCached(t *testing.T) {
	p := &EmbyProxy{opt: ProxyOptions{PrefetchEnable: true, PrefetchTTL: time.Hour}, cache: newDirectLinkCache()}
	r := &countingResolver{}
	p.resolver = r
	u1, err := p.resolveCached("u1", nil, "item1", "c1")
	if err != nil {
		t.Fatal(err)
	}
	u1b, _ := p.resolveCached("u1", nil, "item1", "c1")
	u2, _ := p.resolveCached("u2", nil, "item1", "c1")
	if u1 != u1b || u1 == u2 {
		t.Fatalf("缓存应按用户隔离: %q %q %q", u1, u1b, u2)
	}
	if r.count("u1", "c1") != 1 || r.count("u2", "c1") != 1 {
		t.Fatalf("命中缓存不应重复解析: %+v", r.calls)
	}
	r.err = errors.New("boom")
	if _, err := p.resolveCached("u1", nil, "item2", "c2"); err == nil {
		t.Fatal("解析失败应报错")
	}
	r.err = nil
	if _, err := p.resolveCached("u1", nil, "item2", "c2"); err != nil {
		t.Fatal(err)
	}
	if r.count("u1", "c2") != 2 {
		t.Fatal("失败不应写缓存，第二次应重新解析")
	}
}

func TestPrefetchNextEpisode(t *testing.T) {
	dir := t.TempDir()
	strmDir := filepath.Join(dir, "strm")
	os.MkdirAll(strmDir, 0o755)
	os.WriteFile(filepath.Join(strmDir, "e1.strm"), []byte("http://x/play/1/aaa/100/e1.mkv"), 0o644)
	os.WriteFile(filepath.Join(strmDir, "e2.strm"), []byte("http://x/play/2/bbb/200/e2.mkv"), 0o644)

	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Id": "u1"})
	})
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("Ids")
		json.NewEncoder(w).Encode(map[string]any{"Items": []any{map[string]any{
			"Id": id, "Path": "/media/strm/" + id + ".strm", "Type": "Episode",
			"SeriesId": "s1", "IndexNumber": 1, "ParentIndexNumber": 1,
		}}})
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
	p.opt.PathMaps = [][2]string{{"/media/strm", strmDir}}
	p.opt.PrefetchEnable = true
	p.opt.PrefetchTTL = time.Hour
	p.cache = newDirectLinkCache()
	p.prefetchDone = make(chan struct{}, 4)
	r := &countingResolver{}
	p.resolver = r

	// 绑定邀请用户 u1
	codes, _ := p.app.invites.CreateInvites(1, 0, "")
	inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
	if err := p.app.invites.Finalize(inv.ID, token, "u1", "bob", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}

	exp := time.Now().Add(time.Hour).Unix()
	sig := p.app.invites.Sign("u1", "e1", strconv.FormatInt(exp, 10))
	req := httptest.NewRequest(http.MethodGet, "/videos/e1/stream?u=u1&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
	rec := httptest.NewRecorder()
	p.handleStream(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("应 302，实际 %d: %s", rec.Code, rec.Body.String())
	}
	select {
	case <-p.prefetchDone:
	case <-time.After(5 * time.Second):
		t.Fatal("预提取未完成")
	}
	if r.count("u1", "http://x/play/2/bbb/200/e2.mkv") != 1 {
		t.Fatalf("下一集应被预提取一次: %+v", r.calls)
	}
	// 播放下一集命中缓存，不再解析
	sig2 := p.app.invites.Sign("u1", "e2", strconv.FormatInt(exp, 10))
	req2 := httptest.NewRequest(http.MethodGet, "/videos/e2/stream?u=u1&e="+strconv.FormatInt(exp, 10)+"&s="+sig2, nil)
	rec2 := httptest.NewRecorder()
	p.handleStream(rec2, req2)
	if rec2.Code != http.StatusFound {
		t.Fatalf("下一集应 302，实际 %d", rec2.Code)
	}
	if r.count("u1", "http://x/play/2/bbb/200/e2.mkv") != 1 {
		t.Fatal("下一集应命中预提取缓存")
	}
	// 到期用户不预提取
	p.app.invites.mu.Lock()
	p.app.invites.invites[inv.ID].ExpiresAt = time.Now().Add(-time.Hour).Unix()
	p.app.invites.mu.Unlock()
	p.prefetchNext("u1", "e1")
	select {
	case <-p.prefetchDone:
	case <-time.After(5 * time.Second):
		t.Fatal("到期预提取未返回")
	}
	if r.count("u1", "http://x/play/2/bbb/200/e2.mkv") != 1 {
		t.Fatal("到期用户不应预提取")
	}
}

func TestBlockUAOnStreamPath(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.BlockUA = []string{"infuse", "senplayer"}
	for _, ua := range []string{"Infuse/7.6", "SenPlayer/1.0"} {
		req := httptest.NewRequest(http.MethodGet, "/videos/item1/stream?u=u1", nil)
		req.Header.Set("User-Agent", ua)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s 播放路径应 403，实际 %d", ua, rec.Code)
		}
	}
	// 环境变量也能配
	t.Setenv("PROXY_BLOCK_UA", "Infuse, Fileball")
	cfg := &Config{DataDir: t.TempDir(), SettingsPath: filepath.Join(t.TempDir(), "settings.yaml")}
	opt := cfg.ProxyOptions()
	if len(opt.BlockUA) != 2 || opt.BlockUA[0] != "infuse" {
		t.Fatalf("PROXY_BLOCK_UA 环境变量未生效: %+v", opt.BlockUA)
	}
	if !opt.PrefetchEnable || opt.PrefetchTTL != 2*time.Hour {
		t.Fatalf("预提取默认应开、TTL 2h: %+v", opt)
	}
}

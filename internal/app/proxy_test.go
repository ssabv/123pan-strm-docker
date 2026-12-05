package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type stubResolver struct {
	gotUser    string
	gotContent string
	url        string
	err        error
}

func (s *stubResolver) ResolveFor(uid, content string) (string, error) {
	s.gotUser = uid
	s.gotContent = content
	return s.url, s.err
}

func fakeEmby(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") == "" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"Id": "u1", "Name": "bob"})
	})
	mux.HandleFunc("/Users/New", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Id": "new-1", "Name": "alice"})
	})
	mux.HandleFunc("/Users/new-1/Password", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("/Users/new-1/Policy", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })
	mux.HandleFunc("/Users/AuthenticateByName", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"User": map[string]any{"Id": "new-1", "Name": "alice"}})
	})
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"Items": []any{
			map[string]any{"Id": r.URL.Query().Get("Ids"), "Path": "/media/strm/movie.strm"},
		}})
	})
	mux.HandleFunc("/Items/item1/PlaybackInfo", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"MediaSources": []any{map[string]any{
				"Id": "ms1", "ItemId": "item1", "Name": "movie",
				"Path":                 "http://strm.local/play/123/abcdef/1000/movie.mkv",
				"SupportsDirectPlay":   false,
				"SupportsDirectStream": false,
				"SupportsTranscoding":  true,
				"TranscodingUrl":       "/videos/item1/master.m3u8",
			}},
		})
	})
	return httptest.NewServer(mux)
}

func newTestProxy(t *testing.T, embyURL string) *EmbyProxy {
	t.Helper()
	app := NewApp(&Config{DataDir: t.TempDir()})
	store, err := newInviteStore(app.cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	app.invites = store
	p, err := newEmbyProxy(app, ProxyOptions{
		Enable:         true,
		EmbyAddr:       embyURL,
		EmbyAPIKey:     "k",
		PublicBase:     "https://emby.example.com",
		PathMaps:       [][2]string{{"/media/strm", "/strm"}, {"/media", "/mnt"}},
		FallbackGlobal: true,
		LinkTTL:        time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestRewritePlaybackInfo(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)

	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?api_key=usertoken", nil)
	req.Header.Set("X-Emby-Token", "usertoken")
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
	if ms["SupportsDirectPlay"] != true || ms["SupportsTranscoding"] != false {
		t.Fatalf("直链标记未改写: %+v", ms)
	}
	if _, ok := ms["TranscodingUrl"]; ok {
		t.Fatal("TranscodingUrl 应被删除")
	}
	dsu, _ := ms["DirectStreamUrl"].(string)
	if !strings.Contains(dsu, "u=u1") || !strings.Contains(dsu, "s=") {
		t.Fatalf("DirectStreamUrl 缺少身份/签名: %s", dsu)
	}
	if strings.Contains(dsu, "api_key=") {
		t.Fatalf("DirectStreamUrl 不应包含 Emby token: %s", dsu)
	}
}

func TestRewritePlaybackInfoNoIdentity(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	rec := httptest.NewRecorder()
	p.handlePlaybackInfo(rec, req)
	// 没身份时原样透传，不应出现签名直链
	if strings.Contains(rec.Body.String(), "DirectStreamUrl") {
		t.Fatal("未认证请求不应被改写")
	}
}

func TestParsePlayRef(t *testing.T) {
	cases := []struct {
		in     string
		name   string
		etag   string
		size   int64
		hasErr bool
	}{
		{"http://192.168.1.2:8000/play/42/abc123/12345/%E7%94%B5%E5%BD%B1.mkv", "电影.mkv", "abc123", 12345, false},
		{"http://nas:8000/play/1/ff00/100/a/b/c.mp4", "c.mp4", "ff00", 100, false},
		{"http://nas:8000/play/1/ff00/0/x.mp4", "", "", 0, true},
		{"http://nas:8000/other/1/ff00/100/x.mp4", "", "", 0, true},
	}
	for _, c := range cases {
		ref, err := parsePlayRef(c.in)
		if c.hasErr {
			if err == nil {
				t.Fatalf("%s 应报错", c.in)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s 解析失败: %v", c.in, err)
		}
		if ref.Name != c.name || ref.Etag != c.etag || ref.Size != c.size {
			t.Fatalf("%s 解析结果 %+v", c.in, ref)
		}
	}
}

func TestMapPathLongestPrefix(t *testing.T) {
	p := &EmbyProxy{opt: ProxyOptions{PathMaps: [][2]string{{"/media", "/mnt"}, {"/media/strm", "/strm"}}}}
	got, ok := p.mapPath("/media/strm/电影/a.strm")
	if !ok || got != "/strm/电影/a.strm" {
		t.Fatalf("映射结果 %q ok=%v", got, ok)
	}
	if _, ok := p.mapPath("/volume1/other/a.strm"); ok {
		t.Fatal("未配置且本机不存在的路径不应映射成功")
	}
}

func TestStreamRedirectWithInvitedUser(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "strm"), 0o755); err != nil {
		t.Fatal(err)
	}
	content := "http://strm.local/play/123/abcdef/1000/movie.mkv"
	if err := os.WriteFile(filepath.Join(dir, "strm", "movie.strm"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	p.opt.PathMaps = [][2]string{{"/media/strm", filepath.Join(dir, "strm")}}

	stub := &stubResolver{url: "https://cdn.123pan.com/real.mkv"}
	p.resolver = stub

	exp := time.Now().Add(time.Hour).Unix()
	sig := p.app.invites.Sign("u1", "item1", strconv.FormatInt(exp, 10))
	req := httptest.NewRequest(http.MethodGet, "/videos/item1/stream?u=u1&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
	rec := httptest.NewRecorder()
	p.handleStream(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("应 302，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != stub.url {
		t.Fatalf("跳转地址不对: %s", loc)
	}
	if stub.gotContent != content {
		t.Fatalf("传给解析器的 strm 内容不对: %s", stub.gotContent)
	}
}

func TestStreamRejectsBadSignature(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	exp := time.Now().Add(time.Hour).Unix()
	req := httptest.NewRequest(http.MethodGet, "/videos/item1/stream?u=u1&e="+strconv.FormatInt(exp, 10)+"&s=forged", nil)
	rec := httptest.NewRecorder()
	p.handleStream(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("伪造签名应 403，实际 %d", rec.Code)
	}
}

func TestStreamRejectsExpiredLink(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	exp := time.Now().Add(-time.Minute).Unix()
	sig := p.app.invites.Sign("u1", "item1", strconv.FormatInt(exp, 10))
	req := httptest.NewRequest(http.MethodGet, "/videos/item1/stream?u=u1&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
	rec := httptest.NewRecorder()
	p.handleStream(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("过期链接应 403，实际 %d", rec.Code)
	}
}

func TestClientFilter(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.BlockUA = []string{"infuse"}
	req := httptest.NewRequest(http.MethodGet, "/System/Info/Public", nil)
	req.Header.Set("User-Agent", "Infuse/7.6")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("被屏蔽客户端应 403，实际 %d", rec.Code)
	}
}

// 旧无签名 STRM（含旧格式 /play/{lib}/{idx}）经反代播放不用重新生成：
// 反代识别邀请用户后查库取 etag，用该用户账号解析（此处 stub 解析器）。
func TestOldUnsignedStrmViaProxy(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.FallbackGlobal = false

	// 库文件：旧格式 idx=0 对应 movie.mkv
	p.app.cfg.LibDir = filepath.Join(t.TempDir(), "libraries")
	if err := os.MkdirAll(p.app.cfg.LibDir, 0o755); err != nil {
		t.Fatal(err)
	}
	lib := `{"files":[{"path":"/media/movie.mkv","etag":"abcdef","size":1000}]}`
	if err := os.WriteFile(filepath.Join(p.app.cfg.LibDir, "lib1.json"), []byte(lib), 0o644); err != nil {
		t.Fatal(err)
	}
	ref, err := p.parseLegacyPlayRef("http://nas:8000/play/lib1/0")
	if err != nil || ref.Name != "movie.mkv" || ref.Etag != "abcdef" || ref.Size != 1000 {
		t.Fatalf("旧格式解析失败: %+v err=%v", ref, err)
	}
	if _, err := p.parseLegacyPlayRef("http://nas:8000/play/lib1/9"); err == nil {
		t.Fatal("越界 idx 应报错")
	}

	// STRM 文件内容是旧无签名链接
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "strm"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "strm", "movie.strm"), []byte("http://nas:8000/play/lib1/0"), 0o644); err != nil {
		t.Fatal(err)
	}
	p.opt.PathMaps = [][2]string{{"/media/strm", filepath.Join(dir, "strm")}}
	stub := &stubResolver{url: "https://cdn.example.com/real.mkv"}
	p.resolver = stub

	// 绑定邀请用户 u1（fakeEmby 的 /Users/Me 返回 u1）
	codes, _ := p.app.invites.CreateInvites(1, 0, "")
	inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
	if err := p.app.invites.Finalize(inv.ID, token, "u1", "bob", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}
	exp := time.Now().Add(time.Hour).Unix()
	sig := p.app.invites.Sign("u1", "item1", strconv.FormatInt(exp, 10))
	req := httptest.NewRequest(http.MethodGet, "/videos/item1/stream?u=u1&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
	rec := httptest.NewRecorder()
	p.handleStream(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("旧 STRM 经反代应 302，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if stub.gotUser != "u1" {
		t.Fatalf("应按播放用户解析，实际 %q", stub.gotUser)
	}

	// 到期用户拒绝，不回退
	p.app.invites.mu.Lock()
	p.app.invites.invites[inv.ID].ExpiresAt = time.Now().Add(-time.Hour).Unix()
	p.app.invites.mu.Unlock()
	p.cache = newDirectLinkCache()
	rec2 := httptest.NewRecorder()
	p.handleStream(rec2, httptest.NewRequest(http.MethodGet, "/videos/item1/stream?u=u1&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil))
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("到期用户应 403，实际 %d", rec2.Code)
	}
}

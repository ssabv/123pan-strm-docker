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
	app := NewApp(&Config{DataDir: t.TempDir(), DefaultPort: "8000", DefaultServerBase: "http://strm.local"})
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

// 本地文件/外部 STRM 只有管理员能播：fake Emby 按 itemPath/sourcePath 返回，
// stream/download 等上游路径回固定标记，透传成功即可识别。
func fakeEmbyMedia(t *testing.T, itemPath, sourcePath string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") == "" {
			w.WriteHeader(401)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"Id": "u1", "Name": "bob"})
	})
	protocol := "File"
	if strings.HasPrefix(sourcePath, "http://") || strings.HasPrefix(sourcePath, "https://") {
		protocol = "Http"
	}
	mux.HandleFunc("/Items", func(w http.ResponseWriter, r *http.Request) {
		// 真实 Emby 形态（MediaWarp 依赖）：条目 Path 是 .strm 文件路径，
		// MediaSources[].Path 是 STRM 内容 URL、Protocol=Http。
		json.NewEncoder(w).Encode(map[string]any{"Items": []any{
			map[string]any{"Id": r.URL.Query().Get("Ids"), "Path": itemPath,
				"MediaSources": []any{map[string]any{
					"Id": "mediasource_31", "Path": sourcePath, "Protocol": protocol, "Container": "strm",
				}}},
		}})
	})
	mux.HandleFunc("/Items/item1/PlaybackInfo", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"MediaSources": []any{map[string]any{
				"Id": "mediasource_31", "ItemId": "item1", "Name": "movie",
				"Path":                sourcePath,
				"Protocol":            protocol,
				"IsRemote":            protocol == "Http",
				"DirectStreamUrl":     "/videos/item1/stream?MediaSourceId=mediasource_31&Static=true&api_key=usertoken",
				"SupportsDirectPlay":  true,
				"SupportsTranscoding": true,
				"TranscodingUrl":      "/videos/item1/master.m3u8",
			}},
		})
	})
	upstream := func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("emby-upstream")) }
	mux.HandleFunc("/videos/item1/stream", upstream)
	mux.HandleFunc("/videos/item1/master.m3u8", upstream)
	mux.HandleFunc("/Items/item1/Download", upstream)
	return httptest.NewServer(mux)
}

func bindInviteU1(t *testing.T, p *EmbyProxy) {
	t.Helper()
	codes, _ := p.app.invites.CreateInvites(1, 0, "")
	inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
	if err := p.app.invites.Finalize(inv.ID, token, "u1", "bob", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}
}

func streamReq(p *EmbyProxy) *http.Request {
	exp := time.Now().Add(time.Hour).Unix()
	sig := p.app.invites.Sign("u1", "item1", strconv.FormatInt(exp, 10))
	req := httptest.NewRequest(http.MethodGet, "/videos/item1/stream?u=u1&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
	req.Header.Set("X-Emby-Token", "usertoken")
	return req
}

func TestLocalAndExternalAdminOnly(t *testing.T) {
	// 外部 STRM 文件
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "strm"), 0o755); err != nil {
		t.Fatal(err)
	}
	extURL := "https://other.example.com/movie.mkv"
	if err := os.WriteFile(filepath.Join(dir, "strm", "movie.strm"), []byte(extURL), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name       string
		itemPath   string
		sourcePath string
		external   bool
	}{
		{"本地文件", "/media/movies/movie.mkv", "/media/movies/movie.mkv", false},
		{"外部STRM", "/media/strm/movie.strm", extURL, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv := fakeEmbyMedia(t, c.itemPath, c.sourcePath)
			defer srv.Close()

			// 管理员（未绑定、回退开关关）：本地 stream 透传/PlaybackInfo 原样；
			// 外部 STRM 像 MediaWarp 一样 PlaybackInfo 强制直链、stream 302 到内容 URL。
			p := newTestProxy(t, srv.URL)
			p.opt.FallbackGlobal = false
			p.opt.PathMaps = [][2]string{{"/media/strm", filepath.Join(dir, "strm")}}
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, streamReq(p))
			if c.external {
				if rec.Code != http.StatusFound || rec.Header().Get("Location") != extURL {
					t.Fatalf("管理员外部 STRM stream 应 302 到直链，实际 %d loc=%q", rec.Code, rec.Header().Get("Location"))
				}
			} else if rec.Code != 200 || rec.Body.String() != "emby-upstream" {
				t.Fatalf("管理员 stream 应透传，实际 %d: %s", rec.Code, rec.Body.String())
			}
			req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
			req.Header.Set("X-Emby-Token", "usertoken")
			rec = httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			if c.external {
				body := rec.Body.String()
				if rec.Code != 200 || !strings.Contains(body, "DirectStreamUrl") ||
					strings.Contains(body, "TranscodingUrl") || strings.Contains(body, extURL) ||
					!strings.Contains(body, `"SupportsTranscoding":false`) {
					t.Fatalf("管理员外部 STRM PlaybackInfo 应强制直链改写，实际 %d: %s", rec.Code, body)
				}
			} else if rec.Code != 200 || !strings.Contains(rec.Body.String(), c.sourcePath) ||
				!strings.Contains(rec.Body.String(), "TranscodingUrl") {
				t.Fatalf("管理员 PlaybackInfo 应原样返回，实际 %d: %s", rec.Code, rec.Body.String())
			}
			req = httptest.NewRequest(http.MethodGet, "/Items/item1/Download", nil)
			req.Header.Set("X-Emby-Token", "usertoken")
			rec = httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			if rec.Code != 200 {
				t.Fatalf("管理员下载应放行，实际 %d", rec.Code)
			}

			// 邀请用户：stream/PlaybackInfo(GET+POST)/下载/转码 全拒绝且不泄露路径
			bindInviteU1(t, p)
			rec = httptest.NewRecorder()
			p.ServeHTTP(rec, streamReq(p))
			if rec.Code != http.StatusForbidden || strings.Contains(rec.Header().Get("Location"), extURL) {
				t.Fatalf("邀请用户 stream 应 403 且不泄露直链，实际 %d: %s", rec.Code, rec.Body.String())
			}
			for _, method := range []string{http.MethodPost, http.MethodGet} {
				req = httptest.NewRequest(method, "/Items/item1/PlaybackInfo", nil)
				req.Header.Set("X-Emby-Token", "usertoken")
				rec = httptest.NewRecorder()
				p.ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), c.sourcePath) {
					t.Fatalf("邀请用户 %s PlaybackInfo 应 403 且不泄露，实际 %d: %s", method, rec.Code, rec.Body.String())
				}
			}
			for _, path := range []string{"/Items/item1/Download", "/videos/item1/master.m3u8", "/emby/Items/item1/Download"} {
				req = httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("X-Emby-Token", "usertoken")
				rec = httptest.NewRecorder()
				p.ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden {
					t.Fatalf("邀请用户 %s 应 403，实际 %d", path, rec.Code)
				}
			}
		})
	}
}

// 本项目 STRM 不受影响：邀请用户照常 302 解析，下载仍拒绝防泄露签名链接。
func TestProjectStrmUnaffectedByAdminOnlyRule(t *testing.T) {
	srv := fakeEmbyMedia(t, "/media/strm/movie.strm", "http://strm.local/play/123/abcdef/1000/movie.mkv")
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.FallbackGlobal = false
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "strm"), 0o755); err != nil {
		t.Fatal(err)
	}
	content := "http://strm.local/play/123/abcdef/1000/movie.mkv"
	if err := os.WriteFile(filepath.Join(dir, "strm", "movie.strm"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	p.opt.PathMaps = [][2]string{{"/media/strm", filepath.Join(dir, "strm")}}
	p.resolver = &stubResolver{url: "https://cdn.example.com/real.mkv"}
	bindInviteU1(t, p)

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, streamReq(p))
	if rec.Code != http.StatusFound {
		t.Fatalf("邀请用户本项目 STRM 应 302，实际 %d: %s", rec.Code, rec.Body.String())
	}
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	req.Header.Set("X-Emby-Token", "usertoken")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "DirectStreamUrl") {
		t.Fatalf("邀请用户本项目 PlaybackInfo 应改写直链，实际 %d: %s", rec.Code, rec.Body.String())
	}
	req = httptest.NewRequest(http.MethodGet, "/Items/item1/Download", nil)
	req.Header.Set("X-Emby-Token", "usertoken")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("邀请用户下载本项目 STRM 应 403，实际 %d", rec.Code)
	}
}

// 外部 STRM 指向局域网 Alist 时管理员照 MediaWarp 直接 302（不拦内网），
// 邀请用户仍拒绝。且全程不读本机 .strm 文件、不需要路径映射：
// 条目路径在别的容器里、本机不存在，靠 Emby MediaSources 内容 URL 分类。
func TestExternalStrmNoPathMapRealEmbyShape(t *testing.T) {
	lan := "http://192.168.1.10:5244/d/movie.mkv"
	srv := fakeEmbyMedia(t, "/other-container/strm/movie.strm", lan)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.PathMaps = nil // 无映射、本机无此文件：旧逻辑分类 unknown 走中转

	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, streamReq(p))
	if rec.Code != http.StatusFound || rec.Header().Get("Location") != lan {
		t.Fatalf("管理员外部 STRM 应 302 到内容 URL，实际 %d loc=%q", rec.Code, rec.Header().Get("Location"))
	}
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	req.Header.Set("X-Emby-Token", "usertoken")
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	body := rec.Body.String()
	if rec.Code != 200 || !strings.Contains(body, "DirectStreamUrl") ||
		strings.Contains(body, "TranscodingUrl") || strings.Contains(body, lan) {
		t.Fatalf("管理员外部 STRM PlaybackInfo 应强制直链改写，实际 %d: %s", rec.Code, body)
	}

	bindInviteU1(t, p)
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, streamReq(p))
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Header().Get("Location"), lan) {
		t.Fatalf("邀请用户外部 STRM 应 403 且不泄露，实际 %d", rec.Code)
	}
}

// 回归：同设备登录管理员+邀请用户两个账号、无 UserId 提示时，
// 外部 STRM 不能认反——管理员直链可播、邀请用户拒绝。
// 旧逻辑按 DeviceId 取 /Sessions 第一个会话，两人会被认反；
// 邀请绑定记录存带连字符大写 Guid，也必须能匹配识别出的 ID。
func TestExternalStrmAdminVsInvitedSameDevice(t *testing.T) {
	const adminGUID = "11111111111111111111111111111111"
	const inviteGUID = "22222222222222222222222222222222"
	extURL := "https://other.example.com/movie.mkv"
	mux := http.NewServeMux()
	mux.HandleFunc("/Users/Me", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte("Unrecognized Guid format."))
	})
	mux.HandleFunc("/Sessions", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") == "k" { // API Key：带 AccessToken，邀请会话在前、同设备
			json.NewEncoder(w).Encode([]map[string]any{
				{"UserId": inviteGUID, "DeviceId": "dev1", "AccessToken": "invitetoken"},
				{"UserId": adminGUID, "DeviceId": "dev1", "AccessToken": "admintoken"},
			})
			return
		}
		json.NewEncoder(w).Encode([]map[string]any{
			{"UserId": inviteGUID, "DeviceId": "dev1"},
			{"UserId": adminGUID, "DeviceId": "dev1"},
		})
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
				"SupportsTranscoding": true, "TranscodingUrl": "/videos/item1/master.m3u8",
			}},
		})
	})
	mux.HandleFunc("/videos/", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("emby-upstream")) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.PathMaps = nil

	// 绑定邀请用户，记录里存带连字符大写 Guid
	codes, _ := p.app.invites.CreateInvites(1, 0, "")
	inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
	if err := p.app.invites.Finalize(inv.ID, token, "22222222-2222-2222-2222-222222222222", "bob", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name, tok, uid string
		admin          bool
	}{
		{"管理员", "admintoken", adminGUID, true},
		{"邀请用户", "invitetoken", inviteGUID, false},
	} {
		// 身份识别：同 DeviceId、无 UserId 提示
		req := httptest.NewRequest(http.MethodGet, "/Videos/item1/stream?api_key="+c.tok, nil)
		req.Header.Set("X-Emby-Authorization", `MediaBrowser DeviceId="dev1", Token="`+c.tok+`"`)
		if uid, _ := p.identity(req); uid != c.uid {
			t.Fatalf("%s 身份识别认反: %q", c.name, uid)
		}
		// PlaybackInfo
		req = httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo?api_key="+c.tok, nil)
		req.Header.Set("X-Emby-Authorization", `MediaBrowser DeviceId="dev1", Token="`+c.tok+`"`)
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if c.admin {
			if rec.Code != 200 || !strings.Contains(rec.Body.String(), "u="+adminGUID) ||
				strings.Contains(rec.Body.String(), extURL) {
				t.Fatalf("管理员 PlaybackInfo 应改写直链，实际 %d: %s", rec.Code, rec.Body.String())
			}
		} else if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), extURL) {
			t.Fatalf("邀请用户 PlaybackInfo 应 403 且不泄露，实际 %d: %s", rec.Code, rec.Body.String())
		}
		// stream（签名 u=本人）
		exp := time.Now().Add(time.Hour).Unix()
		sig := p.app.invites.Sign(c.uid, "item1", strconv.FormatInt(exp, 10))
		req = httptest.NewRequest(http.MethodGet,
			"/videos/item1/stream?MediaSourceId=mediasource_31&u="+c.uid+"&e="+strconv.FormatInt(exp, 10)+"&s="+sig, nil)
		rec = httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if c.admin {
			if rec.Code != http.StatusFound || rec.Header().Get("Location") != extURL {
				t.Fatalf("管理员外部 STRM 应 302 直链，实际 %d loc=%q", rec.Code, rec.Header().Get("Location"))
			}
		} else if rec.Code != http.StatusForbidden || strings.Contains(rec.Header().Get("Location"), extURL) {
			t.Fatalf("邀请用户外部 STRM 应 403，实际 %d", rec.Code)
		}
	}
}

// 回归（c8bcf17 引入）：外部软件生成的 STRM 内容长得像本项目
// /play/{id}/{etag}/{size}/{name}、但主机不是自有 server_base 时，
// 不能误判本项目——邀请用户 PlaybackInfo/stream 一律 403 且绝不
// 解析秒传（resolver 不得被调用），管理员照常 302 到内容 URL。
// 旧格式 /play/{lib}/{idx} 指向外部主机同理。
func TestExternalPlayFormatStrmNotRapidTransferred(t *testing.T) {
	for _, extURL := range []string{
		"http://192.168.1.10:12366/play/42/abcdef0123/1000/movie.mkv",
		"http://192.168.1.10:12366/play/lib1/0",
	} {
		srv := fakeEmbyMedia(t, "/other-container/strm/movie.strm", extURL)
		p := newTestProxy(t, srv.URL)
		p.opt.PathMaps = nil // 外部 STRM 文件不在本机，靠 Emby 内容 URL 分类
		stub := &stubResolver{url: "https://cdn.example.com/real.mkv"}
		p.resolver = stub
		if kind := p.classifyContent(extURL); kind != mediaExternalHTTP {
			t.Fatalf("%s 应判外部 STRM，实际 %v", extURL, kind)
		}
		if _, err := p.resolveFor("u1", &Invite{}, extURL); err == nil {
			t.Fatalf("%s 不应被 resolveFor 秒传解析", extURL)
		}
		// 管理员：stream 302 到内容 URL，不走秒传解析
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, streamReq(p))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != extURL {
			t.Fatalf("管理员外部 /play 格式 STRM 应 302 到内容 URL，实际 %d loc=%q", rec.Code, rec.Header().Get("Location"))
		}
		// 邀请用户：PlaybackInfo/stream 全 403、不泄露、resolver 未被调用
		bindInviteU1(t, p)
		for _, method := range []string{http.MethodPost, http.MethodGet} {
			req := httptest.NewRequest(method, "/Items/item1/PlaybackInfo", nil)
			req.Header.Set("X-Emby-Token", "usertoken")
			rec = httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), extURL) {
				t.Fatalf("邀请用户 %s PlaybackInfo 应 403 且不泄露，实际 %d: %s", method, rec.Code, rec.Body.String())
			}
		}
		rec = httptest.NewRecorder()
		p.ServeHTTP(rec, streamReq(p))
		if rec.Code != http.StatusForbidden || strings.Contains(rec.Header().Get("Location"), extURL) {
			t.Fatalf("邀请用户外部 /play 格式 STRM stream 应 403，实际 %d", rec.Code)
		}
		if stub.gotContent != "" {
			t.Fatalf("外部 STRM 不应触发秒传解析，resolver 收到 %q", stub.gotContent)
		}
		srv.Close()
	}
	// 本项目 STRM（自有 server_base 主机）仍判本项目
	srv := fakeEmbyMedia(t, "/media/strm/movie.strm", "http://strm.local/play/42/abcdef0123/1000/movie.mkv")
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	if kind := p.classifyContent("http://strm.local/play/42/abcdef0123/1000/movie.mkv"); kind != mediaProject {
		t.Fatalf("自有主机 /play 应判本项目，实际 %v", kind)
	}
}

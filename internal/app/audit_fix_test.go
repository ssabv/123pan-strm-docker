package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 回归：邀请模块初始化失败（invites/cloud 为 nil）时，管理端与反代
// 播放路径都应回 503，不能 panic，也不能把所有人当管理员放行。
func TestCommunityUnavailableReturns503NoPanic(t *testing.T) {
	dir := t.TempDir()
	// 用普通文件挡住 invites 目录，令 newInviteStore 失败
	if err := os.WriteFile(filepath.Join(dir, "invites"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(&Config{DataDir: dir, DefaultPort: "8000"})
	if err := app.initCommunity(); err == nil {
		t.Fatal("initCommunity 应失败")
	}
	if app.invites != nil || app.cloud != nil {
		t.Fatal("初始化失败后 invites/cloud 应保持 nil")
	}
	// 管理端
	rec := httptest.NewRecorder()
	app.handleAdminStats(rec, httptest.NewRequest(http.MethodGet, "/api/admin/stats", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("管理端应 503，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// /play 带 uid
	rec = httptest.NewRecorder()
	app.handlePlay(rec, httptest.NewRequest(http.MethodGet, "/play/1/abc/100/a.mkv?u=u1&e=9999999999&s=x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/play u= 应 503，实际 %d: %s", rec.Code, rec.Body.String())
	}
	// 反代 stream / PlaybackInfo（管理员也不能 panic）
	srv := fakeEmby(t)
	defer srv.Close()
	p, err := newEmbyProxy(app, ProxyOptions{Enable: true, EmbyAddr: srv.URL, EmbyAPIKey: "k", FallbackGlobal: true, LinkTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	p.handleStream(rec, httptest.NewRequest(http.MethodGet, "/videos/item1/stream?u=u1&e=9999999999&s=x", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("反代 stream 应 503，实际 %d: %s", rec.Code, rec.Body.String())
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	req.Header.Set("X-Emby-Token", "usertoken")
	p.handlePlaybackInfo(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("PlaybackInfo 应 503，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

// 回归：项目账号解析失败时 /play 应回 502 显式错误，绝不 302 到
// 历史占位视频（别人的视频）。
func TestHandlePlayFailure502NotPlaceholder(t *testing.T) {
	for _, stubURL := range []string{"", "http://222.186.21.40:33333/NGGYU.mp4"} {
		app := NewApp(&Config{DataDir: t.TempDir(), DefaultPort: "8000"})
		app.resolvePlayURL = func(name, etag string, size int64, fastMode bool) string { return stubURL }
		rec := httptest.NewRecorder()
		app.handlePlay(rec, httptest.NewRequest(http.MethodGet, "/play/1/abc/100/a.mkv", nil))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("解析失败应 502，实际 %d loc=%q", rec.Code, rec.Header().Get("Location"))
		}
		if strings.Contains(rec.Header().Get("Location"), "NGGYU") {
			t.Fatal("不应跳转占位视频")
		}
	}
}

// PLAY_EXTRA_HOSTS：旧 server_base 主机显式放行后邀请用户可播；
// 未配置的同端口外部 /play 主机仍判外部，绝不秒传误判。
func TestPlayExtraHosts(t *testing.T) {
	srv := fakeEmby(t)
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	oldURL := "http://192.168.1.50:8000/play/42/abcdef0123/1000/movie.mkv"
	if kind := p.classifyContent(oldURL); kind != mediaExternalHTTP {
		t.Fatalf("未配置额外主机时应判外部，实际 %v", kind)
	}
	// Emby 内容分类同端口也必须主机对得上（上面已断言外部）；
	// 本机映射文件 + Emby 无 MediaSources 时的端口兼容是既有旧 STRM 行为，保留。
	p.opt.PlayExtraHosts = []string{"192.168.1.50:8000", "old.example.com"}
	if kind := p.classifyContent(oldURL); kind != mediaProject {
		t.Fatalf("配置 PLAY_EXTRA_HOSTS 后应判本项目，实际 %v", kind)
	}
	// 无端口的条目按管理端口匹配
	if kind := p.classifyContent("http://old.example.com:8000/play/42/abcdef0123/1000/movie.mkv"); kind != mediaProject {
		t.Fatalf("无端口额外主机应按管理端口判本项目，实际 %v", kind)
	}
	if kind := p.classifyContent("http://old.example.com:9999/play/42/abcdef0123/1000/movie.mkv"); kind != mediaExternalHTTP {
		t.Fatalf("额外主机端口不符应判外部，实际 %v", kind)
	}
	// settings.yaml / 环境变量都能配
	dir := t.TempDir()
	settings := filepath.Join(dir, "settings.yaml")
	if err := os.WriteFile(settings, []byte("PLAY_EXTRA_HOSTS: \"192.168.1.50:8000, old.example.com\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{DataDir: dir, SettingsPath: settings}
	if got := cfg.ProxyOptions().PlayExtraHosts; len(got) != 2 {
		t.Fatalf("settings PLAY_EXTRA_HOSTS 未解析: %+v", got)
	}
	t.Setenv("PLAY_EXTRA_HOSTS", "env.example.com:8000")
	cfg2 := &Config{DataDir: dir, SettingsPath: filepath.Join(dir, "none.yaml")}
	if got := cfg2.ProxyOptions().PlayExtraHosts; len(got) != 1 || got[0] != "env.example.com:8000" {
		t.Fatalf("env PLAY_EXTRA_HOSTS 未解析: %+v", got)
	}
}

// 反代 302 播放应记播放统计（此前只在无生产链接的 /play u= 分支记）。
func TestMarkPlayedOnProxyStream(t *testing.T) {
	srv := fakeEmbyMedia(t, "/media/strm/movie.strm", "http://strm.local/play/123/abcdef/1000/movie.mkv")
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	bindInviteU1(t, p)
	p.resolver = &stubResolver{url: "https://cdn.example.com/real.mkv"}
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, streamReq(p))
	if rec.Code != http.StatusFound {
		t.Fatalf("应 302，实际 %d: %s", rec.Code, rec.Body.String())
	}
	inv, ok := p.app.invites.ByEmbyUser("u1")
	if !ok || inv.PlayCount != 1 || inv.LastPlayed == 0 {
		t.Fatalf("播放统计未记录: %+v ok=%v", inv, ok)
	}
}

// STRM 写盘失败：不计数、进 errors（生成与同步两条路径）。
func TestStrmWriteFailureNotCounted(t *testing.T) {
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "block"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	app := NewApp(&Config{DataDir: t.TempDir(), LibDir: t.TempDir(), DefaultPort: "8000"})
	// 同步路径
	strmPath := filepath.Join(out, "block", "movie.strm")
	result := app.syncCore(
		map[string]bool{strmPath: true}, map[string]bool{},
		map[string]map[string]any{strmPath: {"path": "block/movie.mkv", "etag": "abc", "size": int64(100), "idx": int64(0)}},
		map[string]map[string]any{}, out, "http://nas:8000", false, false, "test", out)
	if got := len(result["created_strm"].([]string)); got != 0 {
		t.Fatalf("写盘失败不应计入 created_strm，实际 %d", got)
	}
	if got := len(result["errors"].([]string)); got != 1 {
		t.Fatalf("写盘失败应进 errors，实际 %v", result["errors"])
	}
	// 生成路径
	lib := map[string]any{
		"id": "lib1", "name": "lib1", "category": "",
		"files": []any{map[string]any{"path": "block/movie.mkv", "etag": "abc", "size": float64(100), "idx": float64(0)}},
	}
	if err := app.cfg.writeLibraryFile(app.cfg.LibPath("lib1"), lib); err != nil {
		t.Fatal(err)
	}
	var final map[string]any
	app.generateStrmTask("lib1", out, "http://nas:8000", false)(func(m map[string]any) {
		if r, ok := m["result"].(map[string]any); ok {
			final = r
		}
	})
	if final == nil || final["count"] != 0 || final["failed"] != 1 {
		t.Fatalf("生成写盘失败不应计数且应报 failed=1，实际 %+v", final)
	}
}

// 内存 map 清理：限流 hits 与直链 links 的过期条目应被清掉。
func TestAttemptLimiterAndCloudLinksCleanup(t *testing.T) {
	l := newAttemptLimiter(10, time.Minute)
	old := time.Now().Add(-time.Hour)
	for i := 0; i < 2000; i++ {
		l.hits[strconv.Itoa(i)] = []time.Time{old}
	}
	if !l.Allow("new-ip") {
		t.Fatal("新 IP 应放行")
	}
	if len(l.hits) > 2 {
		t.Fatalf("过期 hits 未清理，剩余 %d", len(l.hits))
	}
	l.hits["stale"] = []time.Time{old}
	if l.Blocked("stale") {
		t.Fatal("过期记录不应拦截")
	}
	if _, ok := l.hits["stale"]; ok {
		t.Fatal("Blocked 应清掉过期 key")
	}

	m := &CloudManager{links: map[string]cachedLink{}}
	for i := 0; i < 100; i++ {
		m.links["inv|etag"+strconv.Itoa(i)+"|1"] = cachedLink{url: "https://cdn.example/x", expiresAt: old}
	}
	m.links["inv|good|100"] = cachedLink{url: "https://cdn.example/good", expiresAt: time.Now().Add(time.Hour)}
	u, err := m.Resolve(&Invite{ID: "inv"}, "a.mkv", "good", 100)
	if err != nil || u != "https://cdn.example/good" {
		t.Fatalf("缓存命中失败: %q %v", u, err)
	}
	if len(m.links) != 1 {
		t.Fatalf("过期 links 未清理，剩余 %d", len(m.links))
	}
}

// settings.yaml 示例账号必须留空，避免把示例账号当真实账号登录。
func TestSettingsExampleAccountEmpty(t *testing.T) {
	m := LoadYAMLMap(filepath.Join("..", "..", "settings.yaml"))
	if m == nil {
		t.Fatal("settings.yaml 解析失败")
	}
	if asString(m["123PAN_USERNAME"]) != "" || asString(m["123PAN_PASSWORD"]) != "" {
		t.Fatal("settings.yaml 示例 123 账号/密码应留空")
	}
}

// 管理员详情预提取已有直链缓存：重复进同一详情不重复解析 123。
func TestAdminDetailPrefetchCached(t *testing.T) {
	p, r, _ := browseTestSetup(t)
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/Users/u1/Items/e1", nil)
		req.Header.Set("X-Emby-Token", "admintoken")
		p.ServeHTTP(httptest.NewRecorder(), req)
		waitPrefetch(t, p)
	}
	if got := r.count("u1", "http://strm.local/play/1/aaa/100/e1.mkv"); got != 1 {
		t.Fatalf("管理员重复详情应命中缓存只解析一次，实际 %d", got)
	}
}

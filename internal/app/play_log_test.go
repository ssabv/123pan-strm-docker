package app

import (
	"bytes"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// 详细播放日志：身份/分类/302 域名要打，token 和完整直链不能打。
func TestDetailedPlayLogNoSecrets(t *testing.T) {
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	srv := fakeEmbyMedia(t, "/media/strm/movie.strm", "http://strm.local/play/123/abcdef/1000/movie.mkv")
	defer srv.Close()
	p := newTestProxy(t, srv.URL)
	p.opt.PathMaps = nil
	p.resolver = &stubResolver{url: "https://cdn.example.com/real.mkv?sign=secretpath"}

	req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
	req.Header.Set("X-Emby-Token", "usertoken")
	rec := httptest.NewRecorder()
	p.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("PlaybackInfo 应 200，实际 %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	p.ServeHTTP(rec, streamReq(p))
	if rec.Code != http.StatusFound {
		t.Fatalf("stream 应 302，实际 %d", rec.Code)
	}

	out := buf.String()
	for _, want := range []string{"身份识别成功", "PlaybackInfo 分类", "本项目STRM", "stream 分类", "目标域名=cdn.example.com", "直链缓存未命中"} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志缺少 %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"usertoken", "secretpath", "real.mkv", "/play/123/abcdef"} {
		if strings.Contains(out, bad) {
			t.Fatalf("日志泄露 %q:\n%s", bad, out)
		}
	}
	if got := urlHostOnly("https://cdn.example.com:8443/a/b?x=1"); got != "cdn.example.com:8443" {
		t.Fatalf("urlHostOnly=%q", got)
	}
}

// 失败路径的 url.Error 带完整 URL，api_key/签名不能进日志。
func TestRedactLogErrStripsQuery(t *testing.T) {
	err := &url.Error{Op: "Post", URL: "http://emby.local:8096/Items/x/PlaybackInfo?api_key=SECRETKEY&s=SIGN", Err: errors.New("connection refused")}
	got := redactLogErr(err)
	for _, bad := range []string{"SECRETKEY", "SIGN", "api_key"} {
		if strings.Contains(got, bad) {
			t.Fatalf("脱敏后仍含 %q: %s", bad, got)
		}
	}
	if !strings.Contains(got, "emby.local:8096/Items/x/PlaybackInfo") {
		t.Fatalf("应保留 host/path: %s", got)
	}
}

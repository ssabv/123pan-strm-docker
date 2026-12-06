package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// 播放链路模拟矩阵：内部/外部 STRM、本地文件 × 管理员/邀请/到期用户。
// mock Emby（fakeEmbyMedia）+ stub 解析器（模拟 123 秒传取链，记录调用用户）。
func TestPlaybackChainSimulationMatrix(t *testing.T) {
	const internalURL = "http://strm.local/play/123/abcdef/1000/movie.mkv"
	const externalURL = "https://other.example.com/movie.mkv"
	const localPath = "/media/movies/movie.mkv"
	const cdnURL = "https://cdn.example.com/real.mkv"

	media := []struct {
		name, itemPath, source string
	}{
		{"内部STRM", "/media/strm/movie.strm", internalURL},
		{"外部STRM", "/other/strm/movie.strm", externalURL},
		{"本地文件", localPath, localPath},
	}
	users := []string{"管理员", "邀请用户", "到期用户"}

	for _, m := range media {
		for _, user := range users {
			t.Run(m.name+"/"+user, func(t *testing.T) {
				srv := fakeEmbyMedia(t, m.itemPath, m.source)
				defer srv.Close()
				p := newTestProxy(t, srv.URL)
				p.opt.PathMaps = nil
				stub := &stubResolver{url: cdnURL}
				p.resolver = stub

				if user != "管理员" {
					codes, _ := p.app.invites.CreateInvites(1, 0, "")
					inv, token, _ := p.app.invites.Reserve(codes[0]["code"].(string))
					if err := p.app.invites.Finalize(inv.ID, token, "u1", "bob", "pan", "sec", 0); err != nil {
						t.Fatal(err)
					}
					if user == "到期用户" {
						p.app.invites.mu.Lock()
						p.app.invites.invites[inv.ID].ExpiresAt = time.Now().Add(-time.Hour).Unix()
						p.app.invites.mu.Unlock()
					}
				}

				allowed := user != "到期用户" &&
					(m.name == "内部STRM" || user == "管理员")

				// PlaybackInfo
				req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
				req.Header.Set("X-Emby-Token", "usertoken")
				rec := httptest.NewRecorder()
				p.ServeHTTP(rec, req)
				body := rec.Body.String()
				if allowed {
					if rec.Code != 200 {
						t.Fatalf("PlaybackInfo 应 200，实际 %d: %s", rec.Code, body)
					}
					if m.name == "本地文件" {
						if !strings.Contains(body, localPath) {
							t.Fatalf("本地文件 PlaybackInfo 应原样保留: %s", body)
						}
					} else if !strings.Contains(body, "DirectStreamUrl") || strings.Contains(body, "TranscodingUrl") {
						t.Fatalf("STRM PlaybackInfo 应改写直链: %s", body)
					}
					if m.name == "外部STRM" && strings.Contains(body, externalURL) {
						t.Fatalf("外部直链不应泄露在 PlaybackInfo: %s", body)
					}
				} else if rec.Code != http.StatusForbidden {
					t.Fatalf("PlaybackInfo 应 403，实际 %d: %s", rec.Code, body)
				}

				// stream
				rec = httptest.NewRecorder()
				p.ServeHTTP(rec, streamReq(p))
				loc := rec.Header().Get("Location")
				switch {
				case !allowed:
					if rec.Code != http.StatusForbidden {
						t.Fatalf("stream 应 403，实际 %d loc=%q", rec.Code, loc)
					}
					if stub.gotContent != "" {
						t.Fatalf("拒绝时不应秒传解析，resolver 收到 %q", stub.gotContent)
					}
				case m.name == "内部STRM":
					if rec.Code != http.StatusFound || loc != cdnURL {
						t.Fatalf("内部 STRM 应 302 到 CDN，实际 %d loc=%q", rec.Code, loc)
					}
					if stub.gotUser != "u1" || stub.gotContent != internalURL {
						t.Fatalf("应按播放用户 u1 秒传解析，实际 user=%q content=%q", stub.gotUser, stub.gotContent)
					}
				case m.name == "外部STRM":
					if rec.Code != http.StatusFound || loc != externalURL {
						t.Fatalf("外部 STRM 应 302 到内容 URL，实际 %d loc=%q", rec.Code, loc)
					}
					if stub.gotContent != "" {
						t.Fatalf("外部 STRM 不应秒传，resolver 收到 %q", stub.gotContent)
					}
				default: // 本地文件管理员透传
					if rec.Code != 200 || rec.Body.String() != "emby-upstream" {
						t.Fatalf("本地文件应透传 Emby，实际 %d: %s", rec.Code, rec.Body.String())
					}
					if stub.gotContent != "" {
						t.Fatalf("本地文件不应秒传，resolver 收到 %q", stub.gotContent)
					}
				}
			})
		}
	}
}

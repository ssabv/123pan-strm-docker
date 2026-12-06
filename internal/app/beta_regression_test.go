package app

import (
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCompressedPlaybackInfo(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Items/item1/PlaybackInfo" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Content-Encoding", "gzip")
		compressed := gzip.NewWriter(w)
		io.WriteString(compressed, `{"MediaSources":[{"Id":"ms1","Path":"http://strm.local/play/1/abc/100/movie.mkv","SupportsTranscoding":true}]}`)
		compressed.Close()
	}))
	defer upstream.Close()
	p := newTestProxy(t, upstream.URL)
	p.storeIdentity("fixture-token", "u1", true)
	for _, encoding := range []string{"", "gzip"} {
		t.Run(fmt.Sprintf("encoding=%s", encoding), func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/Items/item1/PlaybackInfo", nil)
			req.Header.Set("X-Emby-Token", "fixture-token")
			if encoding != "" {
				req.Header.Set("Accept-Encoding", encoding)
			}
			rec := httptest.NewRecorder()
			p.ServeHTTP(rec, req)
			var body io.Reader = rec.Body
			if rec.Header().Get("Content-Encoding") == "gzip" {
				zr, err := gzip.NewReader(body)
				if err != nil {
					t.Fatal(err)
				}
				defer zr.Close()
				body = zr
			}
			var payload struct {
				MediaSources []struct {
					DirectStreamURL string `json:"DirectStreamUrl"`
				}
			}
			if err := json.NewDecoder(body).Decode(&payload); err != nil {
				t.Fatal(err)
			}
			if len(payload.MediaSources) != 1 || payload.MediaSources[0].DirectStreamURL == "" {
				t.Fatalf("status %d, direct stream rewrite missing", rec.Code)
			}
		})
	}
}

func TestMultiVersionFilePaths(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Items" {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"Items":[{"Id":"item1","Path":"/media/one.strm","MediaSources":[{"Id":"one","Path":"/media/one.strm","Protocol":"File"},{"Id":"two","Path":"/media/two.strm","Protocol":"File"}]}]}`)
	}))
	defer upstream.Close()
	p := newTestProxy(t, upstream.URL)
	local := t.TempDir()
	p.opt.PathMaps = [][2]string{{"/media", local}}
	const first = "http://strm.local/play/1/abc/100/first.mkv"
	const second = "http://strm.local/play/2/def/200/second.mkv"
	for name, content := range map[string]string{"one.strm": first, "two.strm": second} {
		if err := os.WriteFile(filepath.Join(local, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("picked-source", func(t *testing.T) {
		resolver := &stubResolver{url: "https://cdn.example.com/second.mkv"}
		p.resolver = resolver
		p.storeIdentity("fixture-token", "u1", true)
		req := httptest.NewRequest(http.MethodGet, "/videos/item1/stream?MediaSourceId=two", nil)
		req.Header.Set("X-Emby-Token", "fixture-token")
		rec := httptest.NewRecorder()
		p.ServeHTTP(rec, req)
		if rec.Code != http.StatusFound || resolver.gotContent != second {
			t.Fatalf("selected source two returned HTTP %d and resolved %q", rec.Code, resolver.gotContent)
		}
		if kind, _ := p.classifyItemSource("item1", "missing"); kind != mediaUnknown {
			t.Fatalf("missing source was classified as %s", kind)
		}
	})
	t.Run("all-sources", func(t *testing.T) {
		found := p.classifyItemAllSources("item1")
		if len(found) != 2 || found[0] != (classifiedSource{mediaProject, first}) ||
			found[1] != (classifiedSource{mediaProject, second}) {
			t.Fatalf("unexpected sources: %+v", found)
		}
	})
}

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func fixtureJSON(jsonBody string) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(jsonBody))}, nil
}

func TestArchiveSTRMConflictAndDeleteResults(t *testing.T) {
	for _, test := range []struct {
		name, existing, strategy, deleteReply string
		collision                             bool
		wantRequests, wantDeleted             int
	}{
		{name: "same stem", strategy: "file", collision: true},
		{name: "existing output", strategy: "folder", existing: "http://strm.local/play/1/other/100/other.mkv\n"},
		{name: "deletion rejected", strategy: "file", deleteReply: `{"code":500,"message":"fixture rejected"}`, wantRequests: 1},
		{name: "deletion confirmed", strategy: "file", deleteReply: `{"code":0}`, wantRequests: 1, wantDeleted: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			a := newTestAppForHTTP(t)
			if err := WriteYAMLFile(a.cfg.SettingsPath, map[string]any{
				"123PAN_USERNAME": "fixture-user",
				"123PAN_PASSWORD": "fixture-password",
			}); err != nil {
				t.Fatal(err)
			}
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			deleteRequests := 0
			http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/api/user/sign_in":
					return fixtureJSON(`{"code":0,"data":{"token":"fixture-token"}}`)
				case "/b/api/file/list/new":
					listing := `{"FileId":1,"FileName":"movie.mkv","Type":0,"Size":100,"Etag":"0123456789abcdef0123456789abcdef"}`
					if test.collision {
						listing += `,{"FileId":2,"FileName":"movie.mp4","Type":0,"Size":200,"Etag":"fedcba9876543210fedcba9876543210"}`
					}
					return fixtureJSON(`{"code":0,"data":{"Next":"-1","InfoList":[` + listing + `]}}`)
				case "/b/api/file/trash":
					deleteRequests++
					return fixtureJSON(test.deleteReply)
				default:
					return nil, fmt.Errorf("unexpected fixture path %s", r.URL.Path)
				}
			})
			out := t.TempDir()
			target := filepath.Join(out, "movie.strm")
			if test.existing != "" {
				if err := os.WriteFile(target, []byte(test.existing), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			job := ArchiveJob{ID: "fixture", Name: "fixture", PanFolderID: 10, OutputDir: out,
				ServerBase: "http://strm.local", DeleteAfter: true, DeleteStrategy: test.strategy, DeleteMode: "trash"}
			var result map[string]any
			a.archiveJobRun(job, func(update map[string]any) {
				if data, ok := update["result"].(map[string]any); ok {
					result = data
				}
			})
			wantStatus := "failed"
			if test.wantDeleted > 0 {
				wantStatus = "ok"
			}
			if deleteRequests != test.wantRequests || result["status"] != wantStatus || result["deleted"] != test.wantDeleted {
				t.Fatalf("delete requests %d, result %+v", deleteRequests, result)
			}
			runs := a.LoadArchiveRuns(job.ID, 1)
			if len(runs) != 1 || runs[0].Status != wantStatus || runs[0].DeletedFiles != test.wantDeleted ||
				(wantStatus == "failed" && len(runs[0].Errors) == 0) {
				t.Fatalf("unexpected archive history %+v", runs)
			}
			if test.collision {
				if _, err := os.Stat(target); !os.IsNotExist(err) {
					t.Fatalf("conflicting STRM should not exist: %v", err)
				}
			}
			if test.existing != "" {
				if body, err := os.ReadFile(target); err != nil || string(body) != test.existing {
					t.Fatalf("existing STRM changed: %q, %v", body, err)
				}
			}
		})
	}
}

func TestProxyReloadCacheOwnership(t *testing.T) {
	a := newTestAppForHTTP(t)
	t.Cleanup(func() {
		if a.proxySrv != nil {
			a.proxySrv.Close()
		}
	})
	port := freePort(t)
	first := fmt.Sprintf(`{"proxy_enable":true,"proxy_port":%d,"emby_addr":"http://127.0.0.1:9191"}`, port)
	if rec := postConfig(t, a.handler(), first); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	old := a.proxyHandler.cur.Load()
	old.storeIdentity("fixture-initial", "first-upstream-user", true)
	old.cache.set("media", "https://cdn.example.com/file.mkv", time.Hour)
	if rec := postConfig(t, a.handler(), `{"proxy_block_ua":"fixture"}`); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	sameUpstream := a.proxyHandler.cur.Load()
	if uid, _, ok := sameUpstream.cachedIdentity("fixture-initial"); !ok || uid != "first-upstream-user" {
		t.Fatal("same upstream reload lost cached identity")
	}
	old.storeIdentity("fixture-after-swap", "first-upstream-user", true)
	if _, _, ok := sameUpstream.cachedIdentity("fixture-after-swap"); ok {
		t.Fatal("old and new instances share the identity map")
	}
	if rec := postConfig(t, a.handler(), `{"emby_addr":"http://127.0.0.1:9292"}`); rec.Code != 200 {
		t.Fatal(rec.Body.String())
	}
	current := a.proxyHandler.cur.Load()
	if _, _, ok := current.cachedIdentity("fixture-initial"); ok {
		t.Fatal("new upstream inherited an old identity")
	}
	if _, ok := current.cache.get("media"); ok {
		t.Fatal("new upstream inherited an old direct link")
	}
}

func TestRestoredPanTokenRefresh(t *testing.T) {
	dir := t.TempDir()
	store, err := newInviteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := newCloudManager(store, dir)
	if err != nil {
		t.Fatal(err)
	}
	secret, err := store.Encrypt("fixture-password")
	if err != nil {
		t.Fatal(err)
	}
	inv := &Invite{ID: "fixture", PanUsername: "fixture-user", PanSecret: secret}
	m.saveToken(inv.ID, "fixture-restored")
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	var logins, expiredRequests atomic.Int32
	bothExpired := make(chan struct{})
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/b/api/file/list/new":
			return fixtureJSON(`{"code":0,"data":{"InfoList":[],"Next":"-1"}}`)
		case "/api/user/sign_in":
			logins.Add(1)
			return fixtureJSON(`{"code":0,"data":{"token":"fixture-refreshed"}}`)
		case "/b/api/file/upload_request":
			if r.Header.Get("authorization") == "Bearer fixture-restored" {
				if expiredRequests.Add(1) == 2 {
					close(bothExpired)
				}
				select {
				case <-bothExpired:
				case <-time.After(5 * time.Second):
					return nil, fmt.Errorf("waiting for both expired requests")
				}
				return fixtureJSON(`{"code":401}`)
			}
			return fixtureJSON(`{"code":0}`)
		default:
			return nil, fmt.Errorf("unexpected fixture path %s", r.URL.Path)
		}
	})
	d, err := m.Driver(inv)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() {
			data, err := d.requestJSON(http.MethodPost, getActionUrl("UploadRequest"), nil, nil)
			if err == nil && data["code"] != float64(0) {
				err = fmt.Errorf("unexpected response %+v", data)
			}
			results <- err
		}()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	if logins.Load() != 1 || d.getAccessToken() != "fixture-refreshed" {
		t.Fatalf("expected one refresh, got %d login attempts", logins.Load())
	}
}

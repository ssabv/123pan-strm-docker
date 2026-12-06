package app

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return port
}

func postConfig(t *testing.T, h http.Handler, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/config", bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// UI 反代设置：GET 不回 API Key 明文；POST 保存后热启动/热更新/热停止；
// UI 保存过的键优先于同名环境变量。
func TestProxySettingsViaUI(t *testing.T) {
	for _, k := range []string{"PROXY_ENABLE", "PROXY_PORT", "EMBY_ADDR", "EMBY_API_KEY", "PROXY_BLOCK_UA", "PROXY_PREFETCH_ENABLE"} {
		t.Setenv(k, "")
	}
	t.Setenv("PROXY_BLOCK_UA", "EnvBlock")
	app := newTestAppForHTTP(t)
	os.WriteFile(app.cfg.SettingsPath, []byte("EMBY_API_KEY: \"emby-secret-key\"\n"), 0o600)
	h := app.handler()

	// GET：不回明文 Key，只回 emby_api_key_set；env 屏蔽 UA 生效（未在 UI 保存过）
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "emby-secret-key") || !strings.Contains(body, `"emby_api_key_set":true`) {
		t.Fatalf("不应回明文 API Key: %s", body)
	}
	if !strings.Contains(body, `"proxy_block_ua":"envblock"`) {
		t.Fatalf("UI 未保存前应以环境变量为准: %s", body)
	}

	// 上游假 Emby
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("emby-ok"))
	}))
	defer up.Close()
	port := freePort(t)

	// POST 启用反代 + 屏蔽 Infuse（Key 留空=不修改）
	rec = postConfig(t, h, fmt.Sprintf(`{"proxy_enable":true,"proxy_port":%d,"emby_addr":%q,"emby_api_key":"","proxy_block_ua":"Infuse","proxy_prefetch_enable":true,"proxy_prefetch_ttl_hours":3}`, port, up.URL))
	if rec.Code != http.StatusOK {
		t.Fatalf("保存反代设置应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if got := app.cfg.ProxyOptions(); !got.Enable || got.EmbyAPIKey != "emby-secret-key" || len(got.BlockUA) != 1 || got.BlockUA[0] != "infuse" {
		t.Fatalf("保存后生效值不对（Key 应保留、UI 屏蔽应覆盖 env）: %+v", got)
	}

	// 热启动后端口可达：普通 UA 转发成功，Infuse 被屏蔽 403
	client := &http.Client{Timeout: 5 * time.Second}
	get := func(ua string) (int, string) {
		r, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/System/Info", port), nil)
		r.Header.Set("User-Agent", ua)
		resp, err := client.Do(r)
		if err != nil {
			t.Fatalf("反代请求失败: %v", err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, b := get("MyPlayer/1.0"); code != 200 || b != "emby-ok" {
		t.Fatalf("反代转发应 200 emby-ok，实际 %d %q", code, b)
	}
	if code, _ := get("Infuse/7.0"); code != http.StatusForbidden {
		t.Fatalf("屏蔽 UA 应 403，实际 %d", code)
	}

	// 热更新屏蔽列表（同端口换实例）：Infuse 放行、SenPlayer 屏蔽
	rec = postConfig(t, h, fmt.Sprintf(`{"proxy_enable":true,"proxy_port":%d,"emby_addr":%q,"proxy_block_ua":"SenPlayer"}`, port, up.URL))
	if rec.Code != http.StatusOK {
		t.Fatalf("热更新应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if code, _ := get("Infuse/7.0"); code != 200 {
		t.Fatalf("热更新后 Infuse 应放行，实际 %d", code)
	}
	if code, _ := get("SenPlayer/1.0"); code != http.StatusForbidden {
		t.Fatalf("热更新后 SenPlayer 应 403，实际 %d", code)
	}

	// 热停止
	rec = postConfig(t, h, `{"proxy_enable":false}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("停用应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if running, _ := app.proxyRunning(); running {
		t.Fatal("停用后反代不应运行")
	}

	// 校验：坏端口/坏地址 400
	if rec = postConfig(t, h, `{"proxy_port":0}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("坏端口应 400，实际 %d", rec.Code)
	}
	if rec = postConfig(t, h, `{"emby_addr":"not-a-url"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("坏 Emby 地址应 400，实际 %d", rec.Code)
	}
	if rec = postConfig(t, h, `{"strm_path_map":"no-colon"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("坏路径映射应 400，实际 %d", rec.Code)
	}
}

// 回归：选缓存目录时前端传字符串 fileId，/api/config 不应报请求格式错误。
func TestConfigCacheFolderStringID(t *testing.T) {
	app := newTestAppForHTTP(t)
	h := app.handler()
	rec := postConfig(t, h, `{"cache_folder_id":"123456","cache_folder_name":"缓存"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("字符串 cache_folder_id 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
	if got := app.cfg.Config()["cache_folder_id"]; got != float64(123456) && got != int64(123456) {
		t.Fatalf("cache_folder_id 应存为 123456，实际 %#v", got)
	}
	rec = postConfig(t, h, `{"cache_folder_id":789,"cache_folder_name":"缓存2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("数字 cache_folder_id 应 200，实际 %d: %s", rec.Code, rec.Body.String())
	}
}

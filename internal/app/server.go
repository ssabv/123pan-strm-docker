package app

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // 内嵌时区数据库, 容器内无需安装 tzdata 也可识别 TZ
)

// ensure_cache_file: 确保 cache.json 存在
func (a *App) ensureCacheFile() {
	a.cfg.EnsureCacheFile()
}

func (a *App) getPanDriver(forceLogin bool) (*Pan123, error) {
	settingsData := LoadYAMLMap(a.cfg.SettingsPath)
	if settingsData == nil {
		settingsData = map[string]any{}
	}
	username, _ := settingsData["123PAN_USERNAME"].(string)
	password, _ := settingsData["123PAN_PASSWORD"].(string)
	driver := NewPan123()
	a.ensureCacheFile()
	cacheData := ReadJSONFile(a.cfg.CachePath)
	if cacheData == nil {
		cacheData = map[string]any{}
	}
	if !forceLogin {
		if tok, _ := cacheData["accessToken"].(string); tok != "" {
			if ct, ok := cacheData["tokenCreateTime"]; ok {
				var t int64
				switch v := ct.(type) {
				case float64:
					t = int64(v)
				case int64:
					t = v
				case string:
					t = parseInt(v)
				}
				if time.Now().Unix()-t < 25*24*60*60 {
					driver.setAccessToken(tok)
				}
			}
		}
	}
	if driver.getAccessToken() == "" {
		if !driver.doLogin(username, password) {
			return nil, fmt.Errorf("123 网盘登录失败，请检查账号密码")
		}
		cacheData["accessToken"] = driver.getAccessToken()
		cacheData["tokenCreateTime"] = float64(time.Now().Unix())
		if err := WriteJSONFile(a.cfg.CachePath, cacheData); err != nil {
			log.Printf("[存储] 保存网盘 token 缓存失败: %v", err)
		}
	}
	return driver, nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	b, _ := json.Marshal(v)
	w.Write(b)
}

func (a *App) handler() http.Handler {
	mux := http.NewServeMux()

	// 首页与全部主管理接口统一管理员鉴权（C1，复用 adminAuth/Basic）。
	// 页面也挂鉴权：浏览器先弹 Basic 登录，之后同源 fetch 自动带凭据。
	mux.HandleFunc("/", a.adminAuth(a.handleIndex))

	// 配置
	mux.HandleFunc("/api/config", a.adminAuth(a.handleConfig))
	mux.HandleFunc("/api/libraries", a.adminAuth(a.handleLibraries))
	mux.HandleFunc("/api/libraries/", a.adminAuth(a.handleLibraryItem))
	mux.HandleFunc("/api/generate", a.adminAuth(a.handleGenerate))
	mux.HandleFunc("/api/sync/all", a.adminAuth(a.handleSyncAll))
	mux.HandleFunc("/api/dedup/scan", a.adminAuth(a.handleDedupScan))
	mux.HandleFunc("/api/dedup/apply", a.adminAuth(a.handleDedupApply))
	mux.HandleFunc("/api/orphan/scan", a.adminAuth(a.handleOrphanScan))
	mux.HandleFunc("/api/orphan/apply", a.adminAuth(a.handleOrphanApply))
	mux.HandleFunc("/api/pan/list", a.adminAuth(a.handlePanList))
	mux.HandleFunc("/api/pan/export", a.adminAuth(a.handlePanExport))
	mux.HandleFunc("/api/task/", a.adminAuth(a.handleTaskStatus))
	mux.HandleFunc("/api/mode", a.adminAuth(a.handleMode))
	mux.HandleFunc("/api/backup", a.adminAuth(a.handleBackup))
	mux.HandleFunc("/api/restore/upload", a.adminAuth(a.handleRestoreUpload))

	// 播放
	mux.HandleFunc("/play/", a.handlePlay)

	// 邀请码注册门户 / 管理端
	mux.HandleFunc("/invite", a.handleInvitePage)
	mux.HandleFunc("/api/invite/verify", a.handleInviteVerify)
	mux.HandleFunc("/api/invite/claim", a.handleInviteClaim)
	// 首次设置管理员：仅未设置时可用，设置后接口关闭（防抢注）
	mux.HandleFunc("/api/admin/setup", a.handleAdminSetup)
	mux.HandleFunc("/api/admin/password", a.adminAuth(a.handleAdminChangePassword))
	mux.HandleFunc("/admin", a.adminAuth(a.handleAdminPage))
	mux.HandleFunc("/api/admin/stats", a.adminAuth(a.handleAdminStats))
	mux.HandleFunc("/api/admin/invites", a.adminAuth(a.handleAdminInvites))
	mux.HandleFunc("/api/admin/users", a.adminAuth(a.handleAdminCreateUser))
	mux.HandleFunc("/api/admin/invites/", a.adminAuth(a.handleAdminInviteItem))

	// 定时归档（同样统一鉴权，C1）
	mux.HandleFunc("/api/archive/jobs", a.adminAuth(a.handleArchiveJobs))
	mux.HandleFunc("/api/archive/jobs/", a.adminAuth(a.handleArchiveJobItem))
	mux.HandleFunc("/archive", a.adminAuth(a.handleArchivePage))

	return a.securityHeaders(gzipHandler(mux))
}

// securityHeaders CORS 同源/白名单 + 写操作 Origin/CSRF 校验 + 请求体上限（H3/M3）。
// 白名单用 CORS_ALLOWED_ORIGINS 逗号分隔完整 Origin（如 https://example.com），默认仅同源。
func (a *App) securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 请求体上限：库/恢复上传可达几十 MB，其余接口收紧
		if r.Body != nil {
			limit := int64(8 << 20)
			switch {
			case strings.HasPrefix(r.URL.Path, "/api/restore/"),
				strings.HasPrefix(r.URL.Path, "/api/libraries"):
				limit = 64 << 20
			case strings.HasPrefix(r.URL.Path, "/api/invite/"),
				strings.HasPrefix(r.URL.Path, "/api/admin/"),
				r.URL.Path == "/api/config", r.URL.Path == "/api/mode":
				limit = 64 << 10
			}
			r.Body = http.MaxBytesReader(w, r.Body, limit)
		}

		origin := strings.TrimSpace(r.Header.Get("Origin"))
		write := r.Method == http.MethodPost || r.Method == http.MethodPut ||
			r.Method == http.MethodDelete || r.Method == http.MethodPatch
		if origin != "" {
			if originAllowed(origin, r.Host) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Access-Control-Allow-Credentials", "true")
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
				w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
				w.Header().Add("Vary", "Origin")
			} else if write || r.Method == http.MethodOptions {
				// 跨站写操作直接拒绝（CSRF），不回 CORS 头
				writeJSON(w, 403, map[string]any{"ok": false, "error": "跨站请求已拒绝"})
				return
			}
			// 跨站读：不回 ACAO，浏览器会拦截读取响应
		} else if write {
			// 无 Origin 时用 Referer / Sec-Fetch-Site 兜底校验（浏览器跨站 POST 必带其一）
			if ref := r.Header.Get("Referer"); ref != "" {
				if u, err := url.Parse(ref); err == nil && u.Host != "" && !strings.EqualFold(u.Host, r.Host) &&
					!originAllowed(u.Scheme+"://"+u.Host, r.Host) {
					writeJSON(w, 403, map[string]any{"ok": false, "error": "跨站请求已拒绝"})
					return
				}
			}
			if strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") {
				writeJSON(w, 403, map[string]any{"ok": false, "error": "跨站请求已拒绝"})
				return
			}
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func originAllowed(origin, host string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	if strings.EqualFold(u.Host, host) {
		return true
	}
	for _, allowed := range strings.Split(os.Getenv("CORS_ALLOWED_ORIGINS"), ",") {
		if strings.EqualFold(strings.TrimSpace(allowed), origin) {
			return true
		}
	}
	return false
}

func (a *App) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if _, err := os.Stat(a.cfg.IndexHTMLPath); err == nil {
		b, err := os.ReadFile(a.cfg.IndexHTMLPath)
		if err == nil {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(b)
			return
		}
	}
	if len(indexHTMLBytes) > 0 {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(indexHTMLBytes)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write([]byte("<h1>123 STRM API</h1><p>Place index.html in project dir or <a href='/api/libraries'>view API</a></p>"))
}

// GET/POST /api/config
func (a *App) handleConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		cfg := a.cfg.Config()
		// 不回明文密码，只回是否已设置（C1）；前端留空保存表示不修改
		pw, _ := cfg["pan_password"].(string)
		delete(cfg, "pan_password")
		cfg["pan_password_set"] = pw != ""
		// Emby 反代设置（生效值；API Key 不回明文，留空保存=不修改）
		opt := a.cfg.ProxyOptions()
		port, _ := strconv.Atoi(opt.Port)
		var maps []string
		for _, m := range opt.PathMaps {
			maps = append(maps, m[0]+":"+m[1])
		}
		running, runPort := a.proxyRunning()
		cfg["proxy_enable"] = opt.Enable
		cfg["proxy_port"] = port
		cfg["emby_addr"] = opt.EmbyAddr
		cfg["emby_api_key_set"] = opt.EmbyAPIKey != ""
		cfg["proxy_public_base"] = opt.PublicBase
		cfg["strm_path_map"] = strings.Join(maps, ",")
		cfg["proxy_block_ua"] = strings.Join(opt.BlockUA, ",")
		cfg["proxy_fallback_global"] = opt.FallbackGlobal
		cfg["proxy_link_ttl_hours"] = int(opt.LinkTTL.Hours())
		cfg["proxy_prefetch_enable"] = opt.PrefetchEnable
		cfg["proxy_prefetch_ttl_hours"] = int(opt.PrefetchTTL.Hours())
		cfg["proxy_running"] = running
		cfg["proxy_running_port"] = runPort
		cfg["ok"] = true
		writeJSON(w, 200, cfg)
	case http.MethodPost:
		var req ConfigReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
			return
		}
		proxyVals, verr := proxySettingsFromReq(req)
		if verr != "" {
			writeJSON(w, 400, map[string]any{"ok": false, "error": verr})
			return
		}
		c := a.cfg.Config()
		if req.OutputDir != "" {
			c["output_dir"] = req.OutputDir
		}
		if req.ServerBase != "" {
			c["server_base"] = req.ServerBase
		}
		if req.PanUsername != "" {
			c["pan_username"] = req.PanUsername
		}
		if req.PanPassword != "" {
			c["pan_password"] = req.PanPassword
		}
		if req.CacheFolderID != nil {
			c["cache_folder_id"] = *req.CacheFolderID
			if req.CacheFolderName != "" {
				c["cache_folder_name"] = req.CacheFolderName
			} else if *req.CacheFolderID == 0 {
				c["cache_folder_name"] = ""
			}
		}
		c["include_subtitles"] = req.IncludeSubtitles
		if err := a.cfg.SaveConfig(c); err != nil {
			log.Printf("[配置] 保存 config.json 失败: %v", err)
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存配置失败"})
			return
		}
		if err := a.cfg.UpdateSettingsAccount(asString(c["pan_username"]), asString(c["pan_password"])); err != nil {
			log.Printf("[配置] 保存账号到 settings.yaml 失败: %v", err)
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存配置失败"})
			return
		}
		a.ensureCacheFile()
		// Emby 反代设置：传了才更新，保存后热生效（启停/换端口/换上游都不用重启）
		if len(proxyVals) > 0 {
			if err := a.cfg.UpdateSettingsValues(proxyVals, true); err != nil {
				log.Printf("[配置] 保存反代设置失败: %v", err)
				writeJSON(w, 500, map[string]any{"ok": false, "error": "保存反代设置失败"})
				return
			}
			if err := a.reconcileProxy(); err != nil {
				log.Printf("[配置] 反代热更新失败: %v", err)
				writeJSON(w, 500, map[string]any{"ok": false, "error": "设置已保存，但反代应用失败：" + err.Error()})
				return
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// proxySettingsFromReq 把请求里的反代字段转成 settings.yaml 键值并校验；
// 未传的字段不出现（不改动），EmbyAPIKey 留空表示不修改。
func proxySettingsFromReq(req ConfigReq) (map[string]any, string) {
	vals := map[string]any{}
	if req.ProxyEnable != nil {
		vals["PROXY_ENABLE"] = *req.ProxyEnable
	}
	if req.ProxyPort != nil {
		if *req.ProxyPort < 1 || *req.ProxyPort > 65535 {
			return nil, "反代端口须在 1-65535 之间"
		}
		vals["PROXY_PORT"] = *req.ProxyPort
	}
	if req.EmbyAddr != nil {
		v := strings.TrimRight(strings.TrimSpace(*req.EmbyAddr), "/")
		if v != "" {
			u, err := url.Parse(v)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return nil, "Emby 地址须是 http(s)://主机:端口 形式"
			}
		}
		vals["EMBY_ADDR"] = v
	}
	if req.EmbyAPIKey != nil && strings.TrimSpace(*req.EmbyAPIKey) != "" {
		vals["EMBY_API_KEY"] = strings.TrimSpace(*req.EmbyAPIKey)
	}
	if req.ProxyPublicBase != nil {
		v := strings.TrimRight(strings.TrimSpace(*req.ProxyPublicBase), "/")
		if v != "" {
			u, err := url.Parse(v)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return nil, "反代公网地址须是 http(s)://域名 形式或留空"
			}
		}
		vals["PROXY_PUBLIC_BASE"] = v
	}
	if req.StrmPathMap != nil {
		v := strings.TrimSpace(*req.StrmPathMap)
		if v != "" {
			for _, pair := range strings.Split(v, ",") {
				kv := strings.SplitN(strings.TrimSpace(pair), ":", 2)
				if len(kv) != 2 || strings.TrimSpace(kv[0]) == "" || strings.TrimSpace(kv[1]) == "" {
					return nil, "路径映射格式须为 Emby路径:本机路径，多组逗号分隔"
				}
			}
		}
		vals["STRM_PATH_MAP"] = v
	}
	if req.ProxyBlockUA != nil {
		vals["PROXY_BLOCK_UA"] = strings.TrimSpace(*req.ProxyBlockUA)
	}
	if req.ProxyFallbackGlobal != nil {
		vals["PROXY_FALLBACK_GLOBAL"] = *req.ProxyFallbackGlobal
	}
	if req.ProxyLinkTTLHours != nil {
		if *req.ProxyLinkTTLHours < 1 || *req.ProxyLinkTTLHours > 24*365 {
			return nil, "播放链接有效期须在 1-8760 小时之间"
		}
		vals["PROXY_LINK_TTL_HOURS"] = *req.ProxyLinkTTLHours
	}
	if req.ProxyPrefetchEnable != nil {
		vals["PROXY_PREFETCH_ENABLE"] = *req.ProxyPrefetchEnable
	}
	if req.ProxyPrefetchTTL != nil {
		if *req.ProxyPrefetchTTL < 1 || *req.ProxyPrefetchTTL > 24*30 {
			return nil, "预提取缓存有效期须在 1-720 小时之间"
		}
		vals["PROXY_PREFETCH_TTL_HOURS"] = *req.ProxyPrefetchTTL
	}
	return vals, ""
}

// GET/POST /api/libraries
func (a *App) handleLibraries(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, map[string]any{"items": a.cfg.ListLibraries()})
	case http.MethodPost:
		var req SaveReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
			return
		}
		lib, err := a.cfg.NormalizeLibrary(req.Content, req.Name, req.Category)
		if err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "库格式不支持"})
			return
		}
		p := a.cfg.LibPath(asString(lib["id"]))
		if _, err := os.Stat(p); err == nil {
			lib["id"] = safeName(fmt.Sprintf("%s_%d", asString(lib["id"]), time.Now().Unix()))
			p = a.cfg.LibPath(asString(lib["id"]))
		}
		if err := a.cfg.writeLibraryFile(p, lib); err != nil {
			log.Printf("[库] 保存失败 %s: %v", p, err)
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存失败"})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": lib["id"], "files": filesCount(lib["files"])})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// GET/PUT/DELETE /api/libraries/{lib_id}
func (a *App) handleLibraryItem(w http.ResponseWriter, r *http.Request) {
	libID := strings.TrimPrefix(r.URL.Path, "/api/libraries/")
	switch r.Method {
	case http.MethodGet:
		lib, err := a.cfg.LoadLib(libID)
		if err != nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "library not found"})
			return
		}
		writeJSON(w, 200, lib)
	case http.MethodPut:
		var req UpdateLibReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
			return
		}
		lib, err := a.cfg.LoadLib(libID)
		if err != nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "library not found"})
			return
		}
		oldPath := a.cfg.LibPath(libID)
		if req.Name != "" {
			newID := safeName(strings.Trim(req.Name, "/\\"))
			lib["name"] = strings.Trim(req.Name, "/\\")
			if newID != libID {
				lib["id"] = newID
				newPath := a.cfg.LibPath(newID)
				if _, err := os.Stat(newPath); err == nil && newPath != oldPath {
					lib["id"] = safeName(fmt.Sprintf("%s_%d", newID, time.Now().Unix()))
					newPath = a.cfg.LibPath(asString(lib["id"]))
				}
				os.Rename(oldPath, newPath)
				oldPath = newPath
			}
		}
		if req.Category != "" {
			lib["category"] = req.Category
		}
		if req.Files != nil {
			files := asAnySlice(req.Files)
			for i, f := range files {
				if fm, ok := f.(map[string]any); ok {
					fm["idx"] = i
				}
			}
			lib["files"] = files
		}
		if req.CommonPath != nil {
			lib["commonPath"] = *req.CommonPath
		}
		if err := a.cfg.writeLibraryFile(oldPath, lib); err != nil {
			log.Printf("[库] 保存失败 %s: %v", oldPath, err)
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存失败"})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": lib["id"], "files": filesCount(lib["files"])})
	case http.MethodDelete:
		p := a.cfg.LibPath(libID)
		os.Remove(p)
		a.cfg.invalidateLibSummary(p)
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func asAnySlice(v any) []any {
	switch t := v.(type) {
	case []any:
		return t
	case nil:
		return nil
	}
	return nil
}

func filesCount(v any) int {
	switch t := v.(type) {
	case []any:
		return len(t)
	case []FileInfo:
		return len(t)
	case nil:
		return 0
	}
	return 0
}

// POST /api/generate
func (a *App) handleGenerate(w http.ResponseWriter, r *http.Request) {
	var req GenReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	c := a.cfg.Config()
	out := req.OutputDir
	if out == "" {
		out = asString(c["output_dir"])
	}
	if out == "" {
		out = a.cfg.DefaultOutDir
	}
	base := req.ServerBase
	if base == "" {
		base = asString(c["server_base"])
	}
	if base == "" {
		base = a.cfg.defaultServerBase()
	}
	c["output_dir"] = out
	c["server_base"] = base
	if err := a.cfg.SaveConfig(c); err != nil {
		log.Printf("[配置] 保存失败: %v", err)
	}
	taskID := a.startTask("generate", a.generateStrmTask(req.LibID, out, base, req.IncludeSubtitles))
	writeJSON(w, 200, map[string]any{"ok": true, "task_id": taskID})
}

// POST /api/strm/sync
func (a *App) handleSyncAll(w http.ResponseWriter, r *http.Request) {
	var req *GenReq
	if r.Body != nil {
		req = &GenReq{}
		if err := json.NewDecoder(r.Body).Decode(req); err != nil {
			req = nil
		}
	}
	var out, base string
	incSub := false
	if req != nil {
		out = req.OutputDir
		base = req.ServerBase
		incSub = req.IncludeSubtitles
	}
	taskID := a.startTask("sync_all", a.syncAllStrmTask(out, base, incSub))
	writeJSON(w, 200, map[string]any{"ok": true, "task_id": taskID})
}

// POST /api/dedup/scan
func (a *App) handleDedupScan(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.dedupScanAll())
}

// POST /api/dedup/apply
func (a *App) handleDedupApply(w http.ResponseWriter, r *http.Request) {
	var req DedupReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	writeJSON(w, 200, a.dedupApply(req.LibID, req.DeletePaths))
}

// POST /api/orphan/scan
func (a *App) handleOrphanScan(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, a.orphanScan(""))
}

// POST /api/orphan/apply
func (a *App) handleOrphanApply(w http.ResponseWriter, r *http.Request) {
	var req DedupReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	writeJSON(w, 200, a.orphanApply(req.LibID, req.DeletePaths))
}

// GET /api/pan/list?parentFileId=0
func (a *App) handlePanList(w http.ResponseWriter, r *http.Request) {
	parentFileID := int64(0)
	if v := r.URL.Query().Get("parentFileId"); v != "" {
		parentFileID, _ = strconv.ParseInt(v, 10, 64)
	}
	driver, err := a.getPanDriver(false)
	if err != nil {
		log.Printf("[网盘] 登录失败: %v", err)
		writeJSON(w, 400, map[string]any{"ok": false, "error": "123 网盘登录失败，请检查账号密码"})
		return
	}
	res := driver.listFilesSingle(parentFileID)
	if e, ok := res["error"]; ok {
		log.Printf("[网盘] 列目录失败: %v", e)
		writeJSON(w, 400, map[string]any{"ok": false, "error": "网盘目录读取失败"})
		return
	}
	items := []map[string]any{}
	for _, it := range asAnySlice(res["items"]) {
		im, _ := it.(map[string]any)
		items = append(items, map[string]any{
			"fileId": im["FileId"],
			"name":   im["FileName"],
			"type":   im["Type"],
			"size":   im["Size"],
			"etag":   im["Etag"],
		})
	}
	writeJSON(w, 200, map[string]any{"ok": true, "items": items})
}

// POST /api/pan/export
func (a *App) handlePanExport(w http.ResponseWriter, r *http.Request) {
	var req PanExportReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	driver, err := a.getPanDriver(false)
	if err != nil {
		log.Printf("[网盘] 登录失败: %v", err)
		writeJSON(w, 400, map[string]any{"ok": false, "error": "123 网盘登录失败，请检查账号密码"})
		return
	}
	taskID := a.startTask("pan_export", a.panExportTask(driver, req.Folders, req.Files))
	writeJSON(w, 200, map[string]any{"ok": true, "task_id": taskID})
}

// GET /api/task/{task_id}
func (a *App) handleTaskStatus(w http.ResponseWriter, r *http.Request) {
	taskID := strings.TrimPrefix(r.URL.Path, "/api/task/")
	t := a.getTask(taskID)
	if t == nil {
		writeJSON(w, 404, map[string]any{"ok": false, "error": "任务不存在或已过期"})
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":       true,
		"state":    t.State,
		"progress": t.Progress,
		"message":  t.Message,
		"result":   t.Result,
		"error":    t.Error,
	})
}

// GET/POST /api/mode
func (a *App) handleMode(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		c := a.cfg.Config()
		mode, _ := c["mode"].(string)
		if mode == "" {
			mode = "cache"
		}
		writeJSON(w, 200, map[string]any{"mode": mode})
	case http.MethodPost:
		var req ModeReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
			return
		}
		if req.Mode != "cache" && req.Mode != "fast" {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "invalid mode"})
			return
		}
		c := a.cfg.Config()
		c["mode"] = req.Mode
		if err := a.cfg.SaveConfig(c); err != nil {
			log.Printf("[配置] 保存模式失败: %v", err)
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存失败"})
			return
		}
		label := "缓存模式(24小时清理)"
		if req.Mode == "fast" {
			label = "入库模式(1分钟清理)"
		}
		writeJSON(w, 200, map[string]any{"ok": true, "mode": req.Mode, "label": label})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// GET /api/backup
func (a *App) handleBackup(w http.ResponseWriter, r *http.Request) {
	libs := []map[string]any{}
	entries, _ := filepath.Glob(filepath.Join(a.cfg.LibDir, "*.json"))
	for _, p := range entries {
		if d := ReadJSONFile(p); d != nil {
			libs = append(libs, d)
		}
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="backup-%d.json"`, time.Now().Unix()))
	writeJSON(w, 200, map[string]any{
		"version":    1,
		"exportedAt": time.Now().Unix(),
		"app":        "123pan-strm-docker",
		"libraries":  libs,
	})
}

// POST /api/restore/upload
func (a *App) handleRestoreUpload(w http.ResponseWriter, r *http.Request) {
	// 请求体已由中间件限 64MB；内存阈值 32MB，超出落临时文件
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "parse error"})
		return
	}
	file, _, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "parse error"})
		return
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, (64<<20)+1))
	if err != nil || len(b) > 64<<20 {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "文件过大或读取失败"})
		return
	}
	var data map[string]any
	if err := json.Unmarshal(b, &data); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "parse error"})
		return
	}
	if data["app"] != "123pan-strm-docker" {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "invalid format"})
		return
	}
	restored := 0
	skipped := 0
	for _, lib := range asAnySlice(data["libraries"]) {
		lm, ok := lib.(map[string]any)
		if !ok {
			continue
		}
		if _, has := lm["category"]; !has {
			lm["category"] = ""
		}
		if _, has := lm["mode"]; !has {
			lm["mode"] = "cache"
		}
		lid := asString(lm["id"])
		if lid == "" {
			lid = asString(lm["name"])
		}
		if lid == "" {
			continue
		}
		p := a.cfg.LibPath(lid)
		if _, err := os.Stat(p); err == nil {
			skipped++
			continue
		}
		if err := a.cfg.writeLibraryFile(p, lm); err != nil {
			log.Printf("[恢复] 写库失败 %s: %v", p, err)
			skipped++
			continue
		}
		restored++
	}
	writeJSON(w, 200, map[string]any{"ok": true, "restored": restored, "skipped": skipped})
}

// GET /play/{file_id}/{etag}/{size}/{filename} 以及 /play/{lib_id}/{idx}
func (a *App) handlePlay(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/play/")
	parts := strings.Split(rest, "/")
	if len(parts) == 2 {
		// legacy: /play/{lib_id}/{idx}，同样要求签名，无签名拒绝（C2）
		if !a.verifyLegacyPlaySignature(r, parts[0], parts[1]) {
			http.Error(w, "播放链接签名无效或已过期", http.StatusForbidden)
			return
		}
		libID := parts[0]
		idx, err := strconv.Atoi(parts[1])
		if err != nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "not found"})
			return
		}
		lib, err := a.cfg.LoadLib(libID)
		if err != nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "not found"})
			return
		}
		files := asAnySlice(lib["files"])
		if idx < 0 || idx >= len(files) {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "not found"})
			return
		}
		fm, _ := files[idx].(map[string]any)
		name := filepath.Base(safeRelPath(asString(fm["path"])))
		cfg := a.cfg.Config()
		fastMode := asString(cfg["mode"]) == "fast"
		url := a.getFileURLWithEtagCandidates(name, asString(fm["etag"]), firstInt64(fm, "size"), fastMode)
		if url == "" {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte("failed"))
			return
		}
		http.Redirect(w, r, url, http.StatusFound)
		return
	}
	// 新格式: /play/{file_id}/{etag}/{size}/{filename}
	if len(parts) >= 4 {
		_, err1 := strconv.Atoi(parts[0])
		etag := parts[1]
		size, err2 := strconv.ParseInt(parts[2], 10, 64)
		filename := strings.Join(parts[3:], "/")
		if err1 != nil || err2 != nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "not found"})
			return
		}
		// 带 uid 签名的请求：用该邀请用户自己的网盘账号解析
		if uid := r.URL.Query().Get("u"); uid != "" {
			if !a.communityReady(w) {
				return
			}
			expStr := r.URL.Query().Get("e")
			sig := r.URL.Query().Get("s")
			exp, _ := strconv.ParseInt(expStr, 10, 64)
			if exp < time.Now().Unix() {
				http.Error(w, "播放链接已过期", http.StatusForbidden)
				return
			}
			if !a.invites.VerifySign(sig, uid, "play", parts[0], expStr) {
				http.Error(w, "播放链接签名无效", http.StatusForbidden)
				return
			}
			inv, err := a.invites.ActiveByEmbyUser(uid)
			if err != nil {
				// 到期/撤销/未绑定都拒绝，不回退项目账号（H1）
				http.Error(w, "邀请码账户已到期或已撤销，播放已停止", http.StatusForbidden)
				return
			}
			url, err := a.cloud.Resolve(inv, filepath.Base(filename), etag, size)
			if err != nil {
				log.Printf("[播放] 邀请用户直链解析失败: %v", err)
				writeJSON(w, 502, map[string]any{"ok": false, "error": "播放直链解析失败"})
				return
			}
			a.invites.MarkPlayed(inv.ID)
			http.Redirect(w, r, url, http.StatusFound)
			return
		}
		// 无 uid 的项目账号播放必须带有效签名，无签名拒绝（C2）
		if !a.verifyProjectPlaySignature(r, parts[0], etag, size, filename) {
			http.Error(w, "播放链接签名无效或已过期", http.StatusForbidden)
			return
		}
		cfg := a.cfg.Config()
		fastMode := asString(cfg["mode"]) == "fast"
		url := a.getFileURLWithEtagCandidates(filename, etag, size, fastMode)
		if url == "" {
			w.WriteHeader(http.StatusInternalServerError)
			w.Write([]byte("failed"))
			return
		}
		http.Redirect(w, r, url, http.StatusFound)
		return
	}
	writeJSON(w, 404, map[string]any{"ok": false, "error": "not found"})
}

func RunServer() {
	// 时区: 优先使用 TZ 环境变量(compose 里 TZ=Asia/Shanghai), 保证 cron/库名时间与本地一致
	if tz := os.Getenv("TZ"); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			time.Local = loc
			fmt.Printf("时区: %s\n", tz)
		} else {
			fmt.Printf("警告: TZ=%s 解析失败: %v\n", tz, err)
		}
	}
	baseDir, err := os.Getwd()
	if err != nil {
		baseDir = "."
	}
	cfg := NewConfig(baseDir)
	cfg.initDirs()
	cfg.EnsureSettingsYAML(settingsYAMLBytes)
	cfg.EnsureCacheFile()
	app := NewApp(cfg)
	app.startArchiveScheduler()
	if err := app.initCommunity(); err != nil {
		fmt.Printf("警告: 邀请码模块初始化失败: %v\n", err)
	}
	if err := app.RunEmbyProxy(); err != nil {
		fmt.Printf("Emby 反代启动失败: %v\n", err)
	}
	addr := "0.0.0.0:" + cfg.DefaultPort
	if host := os.Getenv("HOST"); host != "" {
		addr = host + ":" + cfg.DefaultPort
	}
	fmt.Printf("STRM API: http://127.0.0.1:%s/\n", cfg.DefaultPort)
	if publicInviteRegister() {
		fmt.Printf("邀请码注册: http://127.0.0.1:%s/invite\n", cfg.DefaultPort)
	} else {
		fmt.Printf("公开注册已关闭，用户由管理员在管理页创建\n")
	}
	fmt.Printf("邀请码管理: http://127.0.0.1:%s/#/invites（旧 /admin 自动跳转）\n", cfg.DefaultPort)
	fmt.Printf("定时归档: http://127.0.0.1:%s/#/archive（旧 /archive 自动跳转）\n", cfg.DefaultPort)
	srv := &http.Server{
		Addr:              addr,
		Handler:           app.handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       120 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatalf("服务启动失败: %v", err)
	}
}

// ---------- 定时归档 API ----------

// GET/POST /api/archive/jobs
func (a *App) handleArchiveJobs(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, 200, map[string]any{"items": a.LoadArchiveJobs()})
	case http.MethodPost:
		var job ArchiveJob
		if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
			writeJSON(w, 400, map[string]any{"ok": false, "error": "请求格式错误"})
			return
		}
		saved, err := a.SaveArchiveJob(job)
		if err != nil {
			log.Printf("[归档] 保存任务失败: %v", err)
			writeJSON(w, 500, map[string]any{"ok": false, "error": "保存任务失败"})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "id": saved.ID})
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// DELETE /api/archive/jobs/{id} | POST /api/archive/jobs/{id}/run | GET /api/archive/jobs/{id}/runs
func (a *App) handleArchiveJobItem(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/archive/jobs/")
	parts := strings.Split(rest, "/")
	id := parts[0]
	if id == "" {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if len(parts) == 1 {
		if r.Method == http.MethodDelete {
			if err := a.DeleteArchiveJob(id); err != nil {
				log.Printf("[归档] 删除任务失败: %v", err)
				writeJSON(w, 400, map[string]any{"ok": false, "error": "删除任务失败"})
				return
			}
			writeJSON(w, 200, map[string]any{"ok": true})
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	switch parts[1] {
	case "run":
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		job := a.LoadArchiveJob(id)
		if job == nil {
			writeJSON(w, 404, map[string]any{"ok": false, "error": "job not found"})
			return
		}
		jobCopy := *job
		taskID := a.startTask("archive_"+jobCopy.ID, func(emit func(map[string]any)) {
			a.archiveJobRun(jobCopy, emit)
		})
		writeJSON(w, 200, map[string]any{"ok": true, "task_id": taskID})
	case "runs":
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, 200, map[string]any{"items": a.LoadArchiveRuns(id, 50)})
	default:
		writeJSON(w, 404, map[string]any{"ok": false, "error": "not found"})
	}
}

// GET /archive redirects to the SPA archive view after admin authentication.
func (a *App) handleArchivePage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	http.Redirect(w, r, "/#/archive", http.StatusFound)
}

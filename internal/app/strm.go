package app

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// playLinkTTL STRM 是长期文件，签名有效期默认 365 天，可用 PLAY_LINK_TTL_HOURS 调整。
// 过期后重新生成/同步 STRM 即可刷新签名。
func playLinkTTL() time.Duration {
	if v := strings.TrimSpace(os.Getenv("PLAY_LINK_TTL_HOURS")); v != "" {
		if h, err := strconv.Atoi(v); err == nil && h > 0 {
			return time.Duration(h) * time.Hour
		}
	}
	return 365 * 24 * time.Hour
}

// makePlayURL 生成带 HMAC 签名的播放链接（C2）：/play 无签名一律拒绝，
// STRM 里必须带签名才能保持播放可用。签名绑定 file_id+etag+size+filename+过期时间，
// 复用邀请模块的 master key（initCommunity 懒初始化，保证与校验端同一把钥匙）。
func (a *App) makePlayURL(base string, fileID int, etag string, size int64, filename string) string {
	etagEnc := url.PathEscape(etag)
	fnEnc := url.PathEscape(filename)
	u := strings.TrimRight(base, "/") + fmt.Sprintf("/play/%d/%s/%d/%s", fileID, etagEnc, size, fnEnc)
	if err := a.initCommunity(); err != nil || a.invites == nil {
		log.Printf("[播放] 签名密钥初始化失败，生成的 STRM 链接将无法播放: %v", err)
		return u
	}
	exp := time.Now().Add(playLinkTTL()).Unix()
	expStr := strconv.FormatInt(exp, 10)
	sig := a.invites.Sign("play", strconv.Itoa(fileID), etag, strconv.FormatInt(size, 10), filename, expStr)
	return u + "?e=" + expStr + "&s=" + sig
}

// verifyProjectPlaySignature 校验无 uid 的项目账号播放链接签名（C2）
func (a *App) verifyProjectPlaySignature(r *http.Request, fileID, etag string, size int64, filename string) bool {
	expStr := r.URL.Query().Get("e")
	sig := r.URL.Query().Get("s")
	if expStr == "" || sig == "" {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || exp < time.Now().Unix() {
		return false
	}
	if err := a.initCommunity(); err != nil || a.invites == nil {
		return false
	}
	return a.invites.VerifySign(sig, "play", fileID, etag, strconv.FormatInt(size, 10), filename, expStr)
}

// verifyLegacyPlaySignature 直连管理端口的旧格式 /play/{lib_id}/{idx} 仍要求签名（C2）。
// 旧无签名 STRM 经 Emby 反代播放不用重新生成：反代识别用户后查库解析，见 proxy.go。
func (a *App) verifyLegacyPlaySignature(r *http.Request, libID, idx string) bool {
	expStr := r.URL.Query().Get("e")
	sig := r.URL.Query().Get("s")
	if expStr == "" || sig == "" {
		return false
	}
	exp, err := strconv.ParseInt(expStr, 10, 64)
	if err != nil || exp < time.Now().Unix() {
		return false
	}
	if err := a.initCommunity(); err != nil || a.invites == nil {
		return false
	}
	return a.invites.VerifySign(sig, "play-legacy", libID, idx, expStr)
}

func (a *App) downloadSubtitleFile(fileInfo map[string]any, targetPath string, fastMode bool) bool {
	name := filepath.Base(asString(fileInfo["path"]))
	url := a.getFileURLWithEtagCandidates(name, asString(fileInfo["etag"]), firstInt64(fileInfo, "size"), fastMode)
	if url == "" || strings.Contains(url, "222.186.21.40:33333/NGGYU.mp4") {
		log.Printf("[字幕] 获取直链失败，跳过: %s", name)
		return false
	}
	if err := validateUpstreamURL(url); err != nil {
		log.Printf("[字幕] 直链校验失败，跳过: %s: %v", name, err)
		return false
	}
	client := &http.Client{Timeout: 30 * time.Second}
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Referer", "https://yun.123pan.com/")
	resp, err := client.Do(req)
	if err != nil {
		log.Printf("[字幕] 下载失败: %s: %v", name, err)
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode == 200 {
		// 字幕下载限大小（64MB，含 .sup 图形字幕），超限拒绝落盘（M7）
		const maxSubtitleBytes = 64 << 20
		b, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes+1))
		if err != nil || len(b) > maxSubtitleBytes {
			log.Printf("[字幕] 下载失败或超过大小上限: %s", name)
			return false
		}
		os.MkdirAll(filepath.Dir(targetPath), 0o755)
		if err := os.WriteFile(targetPath, b, 0o644); err != nil {
			log.Printf("[字幕] 写盘失败: %s: %v", name, err)
			return false
		}
		log.Printf("[字幕] 已下载: %s", targetPath)
		return true
	}
	log.Printf("[字幕] 下载状态异常 %d: %s", resp.StatusCode, name)
	return false
}

// generateStrmTask: 先生成 STRM，再下载字幕（带百分比进度）
// progress 回调返回事件 map
func (a *App) generateStrmTask(libID, outputDir, serverBase string, includeSubtitles bool) func(emit func(map[string]any)) {
	return func(emit func(map[string]any)) {
		lib, err := a.cfg.LoadLib(libID)
		if err != nil {
			panic("library not found")
		}
		category, _ := lib["category"].(string)
		cfg := a.cfg.Config()
		fastMode := cfg["mode"] == "fast"
		outRoot := filepath.Clean(outputDir)
		if sub, ok := CATEGORY_DIRS[category]; ok {
			outRoot = filepath.Join(outRoot, sub)
		}

		type fl struct {
			path string
			idx  int
			etag string
			size int64
		}
		var videos, subs []fl
		files, _ := lib["files"].([]any)
		for _, f := range files {
			fm, ok := f.(map[string]any)
			if !ok {
				continue
			}
			rel := safeRelPath(asString(fm["path"]))
			ext := strings.ToLower(filepath.Ext(rel))
			item := fl{path: asString(fm["path"]), idx: int(firstInt64(fm, "idx")), etag: asString(fm["etag"]), size: firstInt64(fm, "size")}
			if VIDEO_EXTS[ext] {
				videos = append(videos, item)
			} else if includeSubtitles && SUBTITLE_EXTS[ext] {
				subs = append(subs, item)
			}
		}

		count := 0
		subtitles := 0
		skipped := 0
		examples := []string{}

		// 第一阶段：生成所有 STRM
		for i, f := range videos {
			rel := safeRelPath(f.path)
			target := filepath.Join(outRoot, relWithoutSuffix(rel, filepath.Ext(rel))+".strm")
			os.MkdirAll(filepath.Dir(target), 0o755)
			fileName := filepath.Base(rel)
			url := a.makePlayURL(serverBase, f.idx, f.etag, f.size, fileName)
			os.WriteFile(target, []byte(url+"\n"), 0o644)
			count++
			if len(examples) < 10 {
				examples = append(examples, target)
			}
			emit(map[string]any{
				"message":  fmt.Sprintf("正在生成 %s (%d/%d)...", rel, i+1, len(videos)),
				"progress": int((i + 1) * 80 / maxInt(len(videos), 1)),
			})
		}

		// 第二阶段：下载字幕
		if len(subs) > 0 {
			emit(map[string]any{"message": "生成完成，正在下载字幕...", "progress": 80})
			for j, f := range subs {
				rel := safeRelPath(f.path)
				target := filepath.Join(outRoot, rel)
				if a.downloadSubtitleFile(map[string]any{"path": f.path, "etag": f.etag, "size": f.size}, target, fastMode) {
					subtitles++
				} else {
					skipped++
				}
				if len(examples) < 10 {
					examples = append(examples, target)
				}
				emit(map[string]any{
					"message":  fmt.Sprintf("正在下载字幕 (%d/%d)...", j+1, len(subs)),
					"progress": 80 + int((j+1)*20/len(subs)),
				})
			}
		} else {
			emit(map[string]any{"message": "无字幕文件", "progress": 100})
		}

		emit(map[string]any{"result": map[string]any{
			"count":      count,
			"subtitles":  subtitles,
			"skipped":    skipped,
			"output_dir": outRoot,
			"examples":   examples,
		}})
		log.Printf("[生成] 库 %s 完成: 生成 STRM %d 个, 字幕 %d 个, 跳过 %d 个 → %s",
			libID, count, subtitles, skipped, outRoot)
	}
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func relWithoutSuffix(rel, ext string) string {
	return strings.TrimSuffix(rel, ext)
}

// syncAllStrmTask: 同步所有库
func (a *App) syncAllStrmTask(outputDir, serverBase string, includeSubtitles bool) func(emit func(map[string]any)) {
	return func(emit func(map[string]any)) {
		emit(map[string]any{"message": "准备同步所有库...", "progress": 0})
		result := a.syncAllLibraries(outputDir, serverBase, includeSubtitles)
		emit(map[string]any{
			"message":  fmt.Sprintf("同步完成: 删除 %d 个, 生成 %d 个", result["total_to_delete_strm"], result["total_to_create_strm"]),
			"progress": 100,
			"result":   result,
		})
	}
}

// panExportTask: 多线程递归扫描账号盘选中内容，生成秒传 JSON（带进度）
func (a *App) panExportTask(driver *Pan123, folders, files []map[string]any) func(emit func(map[string]any)) {
	return func(emit func(map[string]any)) {
		emit(map[string]any{"message": "准备扫描网盘目录...", "progress": 0})
		folderPaths := []string{}
		for _, f := range folders {
			folderPaths = append(folderPaths, strings.Trim(asString(f["path"]), "/"))
		}
		underFolder := func(p string) bool {
			p = strings.Trim(p, "/")
			for _, fp := range folderPaths {
				if fp != "" && (p == fp || strings.HasPrefix(p, fp+"/")) {
					return true
				}
			}
			return false
		}
		plainFiles := []map[string]any{}
		for _, f := range files {
			if !underFolder(asString(f["path"])) {
				plainFiles = append(plainFiles, f)
			}
		}

		type task struct {
			fid  int64
			path string
			name string
		}
		queue := []task{}
		for i, fd := range folders {
			queue = append(queue, task{fid: int64(asFloat(fd["fileId"])), path: folderPaths[i], name: asString(fd["name"])})
		}
		discovered := len(queue)
		processed := 0
		type scanned struct {
			path string
			size int64
			etag string
			name string
		}
		scannedFiles := map[int64]scanned{}
		errors := []string{}
		var mu sync.Mutex

		// 有限并发扫描:4 并发 + 请求错峰 + 限流退避重试(listFilesWithRetry)。
		// 123 个人盘 /file/list 接口频控严格,并发过高会触发"请勿频繁操作"(code 100011)
		sem := make(chan struct{}, 4)
		for len(queue) > 0 {
			batch := queue
			queue = []task{}
			var wg sync.WaitGroup
			type scanResult struct {
				t   task
				out []map[string]any
				err string
			}
			results := make(chan scanResult, len(batch))
			for _, t := range batch {
				wg.Add(1)
				go func(t task) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					time.Sleep(250 * time.Millisecond) // 错峰,避免并发请求突发触发限流
					res := driver.listFilesWithRetry(t.fid)
					if e, ok := res["error"]; ok {
						results <- scanResult{t: t, err: asString(e)}
						return
					}
					out := []map[string]any{}
					items, _ := res["items"].([]any)
					for _, it := range items {
						im, _ := it.(map[string]any)
						cname := asString(im["FileName"])
						cpath := cname
						if t.path != "" {
							cpath = t.path + "/" + cname
						}
						if typ, _ := im["Type"].(float64); typ == 1 {
							out = append(out, map[string]any{"kind": "folder", "fid": asFloat(im["FileId"]), "path": cpath, "name": cname})
						} else {
							out = append(out, map[string]any{"kind": "file", "item": im, "path": cpath})
						}
					}
					results <- scanResult{t: t, out: out}
				}(t)
			}
			wg.Wait()
			close(results)
			for r := range results {
				mu.Lock()
				processed++
				if r.err != "" {
					errors = append(errors, r.t.name+": "+r.err)
				} else {
					for _, o := range r.out {
						if o["kind"] == "folder" {
							discovered++
							queue = append(queue, task{fid: int64(o["fid"].(float64)), path: asString(o["path"]), name: asString(o["name"])})
						} else {
							im, _ := o["item"].(map[string]any)
							fid := int64(asFloat(im["FileId"]))
							if _, ok := scannedFiles[fid]; !ok {
								scannedFiles[fid] = scanned{
									path: asString(o["path"]),
									size: int64(asFloat(im["Size"])),
									etag: asString(im["Etag"]),
									name: asString(im["FileName"]),
								}
							}
						}
					}
				}
				pct := 99
				if discovered > 0 {
					pct = processed * 100 / discovered
					if pct > 99 {
						pct = 99
					}
				}
				mu.Unlock()
				emit(map[string]any{"message": fmt.Sprintf("正在扫描文件夹 %d/%d...", processed, discovered), "progress": pct})
			}
		}

		for _, f := range plainFiles {
			fid := int64(asFloat(f["fileId"]))
			if fid != 0 {
				if _, ok := scannedFiles[fid]; !ok {
					p := asString(f["path"])
					if p == "" {
						p = asString(f["name"])
					}
					scannedFiles[fid] = scanned{
						path: strings.Trim(p, "/"),
						size: int64(asFloat(f["size"])),
						etag: asString(f["etag"]),
						name: asString(f["name"]),
					}
				}
			}
		}

		emit(map[string]any{"message": "扫描完成，正在生成秒传 JSON...", "progress": 99})
		filesOut := []map[string]any{}
		failed := 0
		for _, meta := range scannedFiles {
			if meta.path == "" || meta.etag == "" {
				failed++
				continue
			}
			filesOut = append(filesOut, map[string]any{
				"path": meta.path,
				"size": meta.size,
				"etag": toSecEtag(meta.etag),
			})
		}
		rootName := ""
		if len(folderPaths) > 0 {
			rootName = strings.Split(folderPaths[0], "/")[0]
		}
		common := ""
		if rootName != "" && len(folderPaths) == 1 {
			common = rootName + "/"
		}
		secJSON := map[string]any{
			"scriptVersion":           "114514",
			"exportVersion":           "114514",
			"usesBase62EtagsInExport": true,
			"commonPath":              common,
			"files":                   filesOut,
		}
		if len(errors) > 0 {
			secJSON["warnings"] = errors
		}
		failCount := failed + len(errors)
		emit(map[string]any{
			"message":  fmt.Sprintf("完成：成功 %d 个，失败 %d 个", len(filesOut), failCount),
			"progress": 100,
			"result":   secJSON,
		})
	}
}

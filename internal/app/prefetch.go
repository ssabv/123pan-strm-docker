package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// 预提取直链（参考 MediaWarp prefetch 思路）：
// 用户播放某集时，后台用该用户自己的网盘账号提前解析下一集直链并缓存，
// 缓存按 用户+条目+STRM内容 隔离，命中直接 302；解析失败不写缓存；
// 到期/撤销用户不预提取。确定不了下一集时只缓存当前集（重播/续播命中）。

type directLinkCache struct {
	mu      sync.Mutex
	entries map[string]directLinkEntry
}

type directLinkEntry struct {
	url string
	exp time.Time
}

func newDirectLinkCache() *directLinkCache {
	return &directLinkCache{entries: map[string]directLinkEntry{}}
}

func directLinkKey(uid, itemID, content string) string {
	sum := sha256.Sum256([]byte(content))
	return uid + "\x00" + itemID + "\x00" + hex.EncodeToString(sum[:8])
}

func (c *directLinkCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return "", false
	}
	if time.Now().After(e.exp) {
		delete(c.entries, key)
		return "", false
	}
	return e.url, true
}

func (c *directLinkCache) set(key, url string, ttl time.Duration) {
	if url == "" || ttl <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for k, e := range c.entries {
		if now.After(e.exp) {
			delete(c.entries, k)
		}
	}
	c.entries[key] = directLinkEntry{url: url, exp: now.Add(ttl)}
}

// resolveCached 先查按用户隔离的直链缓存，未命中再解析；失败不写缓存。
func (p *EmbyProxy) resolveCached(uid string, inv *Invite, itemID, content string) (string, error) {
	key := directLinkKey(uid, itemID, content)
	if p.cache != nil {
		if u, ok := p.cache.get(key); ok {
			return u, nil
		}
	}
	var target string
	var err error
	if p.resolver != nil {
		target, err = p.resolver.ResolveFor(uid, content)
	} else {
		target, err = p.resolveFor(uid, inv, content)
	}
	if err != nil {
		return "", err
	}
	if p.cache != nil {
		p.cache.set(key, target, p.opt.PrefetchTTL)
	}
	return target, nil
}

// prefetchNext 后台预提取下一集直链。仅邀请用户（自己账号）触发，
// 解析前再查一次绑定状态，到期/撤销直接放弃，绝不回退项目账号。
func (p *EmbyProxy) prefetchNext(uid, itemID string) {
	if !p.opt.PrefetchEnable || p.cache == nil {
		return
	}
	key := uid + "\x00" + itemID
	p.inflightMu.Lock()
	if p.inflight == nil {
		p.inflight = map[string]bool{}
	}
	if p.inflight[key] {
		p.inflightMu.Unlock()
		return
	}
	p.inflight[key] = true
	p.inflightMu.Unlock()

	go func() {
		defer func() {
			p.inflightMu.Lock()
			delete(p.inflight, key)
			p.inflightMu.Unlock()
			if p.prefetchDone != nil {
				p.prefetchDone <- struct{}{}
			}
		}()
		inv, err := p.app.invites.ActiveByEmbyUser(uid)
		if err != nil || inv == nil {
			return
		}
		nextID, nextPath, err := p.client.NextEpisode(itemID)
		if err != nil || nextID == "" {
			return // 确定不了下一集：当前集已缓存，不再预提取
		}
		content, err := p.strmContentForPath(nextPath)
		if err != nil {
			log.Printf("[预提取] 读取下一集 STRM 失败 item=%s: %v", nextID, err)
			return
		}
		if p.classifyLocalStrmContent(content) != mediaProject {
			return // 本地/外部媒体邀请用户不能播，不预提取（外部 /play 格式也不秒传）
		}
		if _, err := p.resolveCached(uid, inv, nextID, content); err != nil {
			log.Printf("[预提取] 解析下一集直链失败 item=%s user=%s: %v", nextID, uid, err)
			return
		}
		log.Printf("[预提取] 下一集直链已缓存 item=%s user=%s", nextID, uid)
	}()
}

// strmContentForPath 映射 Emby 路径到本机并读 STRM 内容。
func (p *EmbyProxy) strmContentForPath(embyPath string) (string, error) {
	local, ok := p.mapPath(embyPath)
	if !ok {
		return "", fmt.Errorf("媒体路径 %s 未配置到本机的映射（检查 STRM_PATH_MAP）", embyPath)
	}
	b, err := os.ReadFile(local)
	if err != nil {
		return "", err
	}
	content := strings.TrimSpace(string(b))
	if content == "" {
		return "", fmt.Errorf("STRM 文件为空: %s", local)
	}
	return content, nil
}

// ---------- 进入详情时预提取 ----------

// detailItem 详情响应里可播放条目的最小信息。
type detailItem struct {
	ID   string `json:"Id"`
	Path string `json:"Path"`
	Type string `json:"Type"`
}

// parseDetailItems 从详情响应 JSON 提取可播放条目：
// 详情是单个条目对象（兼容 {"Items":[...]} 包装）。剧集/季/文件夹等
// 不可直接播放的类型跳过；类型缺失时靠后续 STRM 分类把关。
func parseDetailItems(raw []byte) []detailItem {
	var list struct {
		Items []detailItem `json:"Items"`
	}
	items := []detailItem{}
	if json.Unmarshal(raw, &list) == nil && len(list.Items) > 0 {
		items = list.Items
	} else {
		var one detailItem
		if json.Unmarshal(raw, &one) != nil || one.ID == "" {
			return nil
		}
		items = []detailItem{one}
	}
	out := items[:0]
	for _, it := range items {
		if it.ID == "" {
			continue
		}
		switch it.Type {
		case "", "Movie", "Episode", "Video":
			out = append(out, it)
		}
	}
	return out
}

const detailPrefetchMaxItems = 30

// prefetchDetailAsync 进入详情后后台预提取：识别用户后按身份分流——
// 邀请用户用自己账号、管理员（未绑定）走项目账号、到期/撤销不提取不回退。
// 只提取本项目 STRM，本地/外部媒体跳过；失败不写缓存（resolveCached 保证）。
func (p *EmbyProxy) prefetchDetailAsync(r *http.Request, items []detailItem) {
	if !p.opt.PrefetchEnable || p.cache == nil || len(items) == 0 {
		return
	}
	// 去重 + 限量，防大列表刷爆网盘解析
	seen := map[string]bool{}
	uniq := items[:0]
	for _, it := range items {
		if seen[it.ID] {
			continue
		}
		seen[it.ID] = true
		uniq = append(uniq, it)
		if len(uniq) >= detailPrefetchMaxItems {
			break
		}
	}
	items = uniq

	go func() {
		defer func() {
			if p.prefetchDone != nil {
				p.prefetchDone <- struct{}{}
			}
		}()
		uid, _ := p.identity(r)
		if uid == "" {
			return
		}
		inv, inactive := p.lookupPlayUser(uid)
		if inactive {
			return // 到期/撤销：不提取、不回退项目账号
		}
		if inv == nil && !p.opt.FallbackGlobal {
			return // 管理员回退关：播不了本项目 STRM，不提取
		}
		p.inflightMu.Lock()
		if p.inflight == nil {
			p.inflight = map[string]bool{}
		}
		p.inflightMu.Unlock()
		var wg sync.WaitGroup
		for _, it := range items {
			key := uid + "\x00" + it.ID
			p.inflightMu.Lock()
			if p.inflight[key] {
				p.inflightMu.Unlock()
				continue
			}
			p.inflight[key] = true
			p.inflightMu.Unlock()
			wg.Add(1)
			go func(it detailItem, key string) {
				defer wg.Done()
				defer func() {
					p.inflightMu.Lock()
					delete(p.inflight, key)
					p.inflightMu.Unlock()
				}()
				if p.prefetchSem != nil {
					p.prefetchSem <- struct{}{}
					defer func() { <-p.prefetchSem }()
				}
				kind, content := mediaUnknown, ""
				if it.Path != "" {
					kind, content = p.classifyPath(it.Path)
				} else {
					kind, content = p.classifyItem(it.ID)
				}
				if kind != mediaProject {
					return // 本地/外部媒体不提取
				}
				if _, ok := p.cache.get(directLinkKey(uid, it.ID, content)); ok {
					return // 已缓存
				}
				if _, err := p.resolveCached(uid, inv, it.ID, content); err != nil {
					log.Printf("[预提取] 详情解析直链失败 item=%s user=%s: %v", it.ID, uid, err)
					return
				}
				log.Printf("[预提取] 详情直链已缓存 item=%s user=%s", it.ID, uid)
			}(it, key)
		}
		wg.Wait()
	}()
}

// isDetailPath 判断是不是进入条目详情的 GET 请求（mp 已去 /emby 前缀、转小写）。
// 只认详情：/items/{id}、/users/{uid}/items/{id}。
// 列表浏览不提取：/items、/users/{uid}/items[/latest|/resume...]、
// /shows/{id}/episodes 等一律不触发，避免刷列表就批量解析直链。
func isDetailPath(mp, method string) bool {
	if method != http.MethodGet {
		return false
	}
	segs := strings.Split(strings.Trim(mp, "/"), "/")
	switch {
	case len(segs) == 2 && segs[0] == "items" && segs[1] != "":
		return true
	case len(segs) == 4 && segs[0] == "users" && segs[2] == "items":
		// /users/{uid}/items/{id} 是详情；latest/resume 等是列表接口
		switch segs[3] {
		case "", "latest", "resume", "nextup", "suggestions", "intros":
			return false
		}
		return true
	}
	return false
}

// handleDetail 透传详情响应并在后台预提取该条目的直链。
// 响应原样返回客户端（仅去掉压缩以便解析），预提取不阻塞详情页。
func (p *EmbyProxy) handleDetail(w http.ResponseWriter, r *http.Request) {
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, p.opt.EmbyAddr+r.URL.RequestURI(), nil)
	if err != nil {
		p.rp.ServeHTTP(w, r)
		return
	}
	copyHeaders(upReq.Header, r.Header)
	upReq.Header.Del("Accept-Encoding")
	upReq.Host = p.up.Host
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(upReq)
	if err != nil {
		log.Printf("[反代] 详情上游失败: %v", err)
		http.Error(w, "上游 Emby 不可达", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	const maxDetailBody = 16 << 20
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxDetailBody+1))
	copyHeaders(w.Header(), resp.Header)
	w.Header().Del("Content-Length")
	w.WriteHeader(resp.StatusCode)
	w.Write(raw)
	if len(raw) > maxDetailBody {
		io.Copy(w, resp.Body)
		return
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "" {
		return
	}
	items := parseDetailItems(raw)
	if len(items) == 0 || extractEmbyToken(r) == "" {
		return
	}
	// 克隆请求供后台识别身份，避免与已结束的请求生命周期耦合
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
	p.prefetchDetailAsync(clone, items)
}

package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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
			log.Printf("[预提取] 直链缓存命中 item=%s user=%s 目标域名=%s", itemID, uid, urlHostOnly(u))
			return u, nil
		}
		log.Printf("[预提取] 直链缓存未命中 item=%s user=%s 开始解析", itemID, uid)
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
	log.Printf("[预提取] 下一集触发 item=%s user=%s 开关=%v", itemID, uid, p.opt.PrefetchEnable)
	if !p.opt.PrefetchEnable || p.cache == nil || !p.app.communityAvailable() {
		log.Printf("[预提取] 下一集跳过 item=%s user=%s 原因=开关关闭/缓存不可用/邀请服务不可用", itemID, uid)
		return
	}
	key := uid + "\x00" + itemID
	p.inflightMu.Lock()
	if p.inflight == nil {
		p.inflight = map[string]bool{}
	}
	if p.inflight[key] {
		p.inflightMu.Unlock()
		log.Printf("[预提取] 下一集跳过 item=%s user=%s 原因=已有预提取进行中", itemID, uid)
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
			log.Printf("[预提取] 下一集跳过 item=%s user=%s 原因=绑定无效/到期/撤销", itemID, uid)
			return
		}
		nextID, _, err := p.client.NextEpisode(itemID)
		if err != nil || nextID == "" {
			log.Printf("[预提取] 下一集跳过 item=%s user=%s 原因=确定不了下一集 err=%v", itemID, uid, err)
			return // 确定不了下一集：当前集已缓存，不再预提取
		}
		log.Printf("[预提取] 下一集开始 item=%s next=%s user=%s", itemID, nextID, uid)
		// 按 Emby 条目内容分类（主机校验），不直接读本机文件靠端口放行，
		// 避免外部同端口 /play STRM 被预提取秒传到邀请用户缓存。
		// 多版本逐个提取：每个 MediaSource 都分类解析（邀请用户只提取本项目版本）
		for _, src := range p.classifyItemAllSources(nextID) {
			kind, content := src.kind, src.content
			log.Printf("[预提取] 下一集分类 item=%s next=%s user=%s 分类=%s", itemID, nextID, uid, kind)
			if kind != mediaProject {
				log.Printf("[预提取] 下一集跳过 next=%s user=%s 原因=非本项目STRM 分类=%s", nextID, uid, kind)
				continue // 本地/外部媒体邀请用户不能播，不预提取（外部 /play 格式也不秒传）
			}
			if _, err := p.resolveCached(uid, inv, nextID, content); err != nil {
				log.Printf("[预提取] 解析下一集直链失败 item=%s user=%s: %v", nextID, uid, err)
				continue
			}
			log.Printf("[预提取] 下一集直链已缓存 item=%s user=%s", nextID, uid)
		}
	}()
}

// prefetchCurrent PlaybackInfo 改写成功后后台预解析当前集直链进缓存，
// stream 到达时命中直接 302，省掉起播时现解析网盘直链的等待。
// 复用详情/下一集预提取的开关、inflight 去重与并发上限；已缓存不重复解析，
// 邀请用户解析前再查绑定状态（到期/撤销放弃，绝不回退项目账号）。
func (p *EmbyProxy) prefetchCurrent(uid string, inv *Invite, itemID, content string) {
	if !p.opt.PrefetchEnable || p.cache == nil || p.opt.PrefetchTTL <= 0 || content == "" {
		return
	}
	if _, ok := p.cache.get(directLinkKey(uid, itemID, content)); ok {
		return // 已缓存（含详情预提取），stream 直接命中
	}
	key := directLinkKey(uid, itemID, content) // 多版本按内容区分，逐个提取
	p.inflightMu.Lock()
	if p.inflight == nil {
		p.inflight = map[string]bool{}
	}
	if p.inflight[key] {
		p.inflightMu.Unlock()
		return // 已有预提取进行中（详情/下一集/重复 PlaybackInfo）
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
		if p.prefetchSem != nil {
			p.prefetchSem <- struct{}{}
			defer func() { <-p.prefetchSem }()
		}
		if inv != nil {
			fresh, err := p.app.invites.ActiveByEmbyUser(uid)
			if err != nil || fresh == nil {
				log.Printf("[预提取] 当前集跳过 item=%s user=%s 原因=绑定无效/到期/撤销", itemID, uid)
				return
			}
			inv = fresh
		}
		if _, err := p.resolveCached(uid, inv, itemID, content); err != nil {
			log.Printf("[预提取] 解析当前集直链失败 item=%s user=%s: %v", itemID, uid, err)
			return
		}
		log.Printf("[预提取] 当前集直链已缓存 item=%s user=%s", itemID, uid)
	}()
}

// ---------- 外部 STRM 预提取最终直链（照 MediaWarp FinalURL） ----------

// externalFinalURL 跟随外部 STRM 内容 URL 的重定向链，拿到最终直链。
// 只看响应头、立即关 body，不下载内容；失败返回错误，调用方回退原始 URL。
func externalFinalURL(content, ua string) (string, error) {
	client := &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	current := strings.TrimSpace(content)
	for i := 0; i < 10; i++ {
		req, err := http.NewRequest(http.MethodGet, current, nil)
		if err != nil {
			return "", err
		}
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", err
		}
		loc := resp.Header.Get("Location")
		status := resp.StatusCode
		resp.Body.Close()
		if status >= 300 && status < 400 && loc != "" {
			next, err := resp.Location()
			if err != nil {
				return "", err
			}
			current = next.String()
			continue
		}
		if status >= 200 && status < 300 {
			return current, nil
		}
		return "", fmt.Errorf("外部直链解析 HTTP %d", status)
	}
	return "", errors.New("外部直链重定向次数过多")
}

// resolveExternalCached 外部 STRM 最终直链：先查缓存，未命中解析并缓存；
// 解析失败回退原始 URL 且不写缓存（下次可重试），不影响播放。
func (p *EmbyProxy) resolveExternalCached(uid, itemID, content, ua string) string {
	if !p.opt.PrefetchEnable || p.cache == nil {
		return content
	}
	key := directLinkKey(uid, itemID, content)
	if u, ok := p.cache.get(key); ok {
		log.Printf("[预提取] 外部直链缓存命中 item=%s user=%s 目标域名=%s", itemID, uid, urlHostOnly(u))
		return u
	}
	final, err := externalFinalURL(content, ua)
	if err != nil || final == "" {
		log.Printf("[预提取] 外部直链解析失败 item=%s user=%s 回退原始URL err=%s", itemID, uid, redactLogErr(err))
		return content
	}
	p.cache.set(key, final, p.opt.PrefetchTTL)
	log.Printf("[预提取] 外部直链已缓存 item=%s user=%s 目标域名=%s", itemID, uid, urlHostOnly(final))
	return final
}

// prefetchExternal PlaybackInfo/详情时后台预解析外部 STRM 最终直链，
// stream 到达时命中缓存直接 302 最终直链，省客户端再跳一跳。仅管理员可达。
func (p *EmbyProxy) prefetchExternal(uid, itemID, content, ua string) {
	if !p.opt.PrefetchEnable || p.cache == nil || p.opt.PrefetchTTL <= 0 || content == "" {
		return
	}
	if _, ok := p.cache.get(directLinkKey(uid, itemID, content)); ok {
		return
	}
	key := directLinkKey(uid, itemID, content)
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
		if p.prefetchSem != nil {
			p.prefetchSem <- struct{}{}
			defer func() { <-p.prefetchSem }()
		}
		p.resolveExternalCached(uid, itemID, content, ua)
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
	log.Printf("[预提取] 详情触发 条目数=%d 开关=%v path=%s", len(items), p.opt.PrefetchEnable, r.URL.Path)
	if !p.opt.PrefetchEnable || p.cache == nil || len(items) == 0 || !p.app.communityAvailable() {
		log.Printf("[预提取] 详情跳过 条目数=%d 原因=开关关闭/缓存不可用/无条目/邀请服务不可用", len(items))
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
		uid, tok := p.identity(r)
		if uid == "" {
			log.Printf("[预提取] 详情跳过 原因=身份识别失败")
			return
		}
		inv, inactive := p.lookupPlayUserWithToken(uid, tok)
		log.Printf("[预提取] 详情身份 user=%s 角色=%s 条目数=%d", uid, playRole(inv, inactive), len(items))
		if inactive {
			log.Printf("[预提取] 详情跳过 user=%s 原因=到期/撤销", uid)
			return // 到期/撤销：不提取、不回退项目账号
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
				log.Printf("[预提取] 详情跳过 item=%s user=%s 原因=已有预提取进行中", it.ID, uid)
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
				// 多版本逐个提取：每个 MediaSource 都分类解析（内部+外部）
				for _, src := range p.classifyItemAllSources(it.ID) {
					kind, content := src.kind, src.content
					log.Printf("[预提取] 详情分类 item=%s user=%s 分类=%s", it.ID, uid, kind)
					if kind == mediaExternalHTTP {
						if inv != nil {
							log.Printf("[预提取] 详情跳过 item=%s user=%s 原因=邀请用户不能播外部STRM", it.ID, uid)
							continue
						}
						p.resolveExternalCached(uid, it.ID, content, r.UserAgent())
						continue
					}
					if kind != mediaProject {
						log.Printf("[预提取] 详情跳过 item=%s user=%s 原因=本地/未知媒体 分类=%s", it.ID, uid, kind)
						continue
					}
					if inv == nil && !p.opt.FallbackGlobal {
						log.Printf("[预提取] 详情跳过 item=%s user=%s 原因=管理员项目账号回退关闭", it.ID, uid)
						continue
					}
					if _, ok := p.cache.get(directLinkKey(uid, it.ID, content)); ok {
						log.Printf("[预提取] 详情缓存命中 item=%s user=%s", it.ID, uid)
						continue
					}
					if _, err := p.resolveCached(uid, inv, it.ID, content); err != nil {
						log.Printf("[预提取] 详情解析直链失败 item=%s user=%s: %v", it.ID, uid, err)
						continue
					}
					log.Printf("[预提取] 详情直链已缓存 item=%s user=%s", it.ID, uid)
				}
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
		log.Printf("[反代] 详情上游失败: %s", redactLogErr(err))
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

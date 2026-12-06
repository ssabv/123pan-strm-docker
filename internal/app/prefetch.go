package app

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log"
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
		if p.classifyContent(content) != mediaProject {
			return // 本地/外部媒体邀请用户不能播，不预提取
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

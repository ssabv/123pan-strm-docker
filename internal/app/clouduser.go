package app

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// 每个受邀用户一个缓存目录，互不干扰；目录名固定，创建后复用
const inviteCacheFolderName = "__邀请用户缓存_请勿删除__"

// 直链短缓存：123 的下载直链带时效，这里只做 10 分钟内的复用，避免一次播放
// 因为客户端多次 Range/重连反复秒传+取链
const inviteLinkTTL = 10 * time.Minute

type cachedLink struct {
	url       string
	expiresAt time.Time
}

// CloudManager 负责“用某个邀请用户自己的 123 网盘账号”解析播放直链。
// 它不读全局 settings.yaml 里的账号，凭据只来自邀请记录。
type CloudManager struct {
	store  *InviteStore
	tokDir string

	mu       sync.Mutex
	sessions map[string]*Pan123    // inviteID -> driver（含 token/密码，进程内复用）
	links    map[string]cachedLink // inviteID|etag|size -> 直链
	loginMu  sync.Mutex            // 123 登录串行化，降低风控概率
}

func newCloudManager(store *InviteStore, dataDir string) (*CloudManager, error) {
	dir := filepath.Join(dataDir, "tokens")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &CloudManager{
		store:    store,
		tokDir:   dir,
		sessions: map[string]*Pan123{},
		links:    map[string]cachedLink{},
	}, nil
}

func (m *CloudManager) tokenPath(inviteID string) string {
	return filepath.Join(m.tokDir, safeName(inviteID)+".json")
}

func (m *CloudManager) loadToken(inviteID string) (string, int64) {
	b, err := os.ReadFile(m.tokenPath(inviteID))
	if err != nil {
		return "", 0
	}
	var d struct {
		AccessToken     string `json:"accessToken"`
		TokenCreateTime int64  `json:"tokenCreateTime"`
	}
	if json.Unmarshal(b, &d) != nil {
		return "", 0
	}
	return d.AccessToken, d.TokenCreateTime
}

func (m *CloudManager) saveToken(inviteID, token string) {
	d := map[string]any{
		"accessToken":     token,
		"tokenCreateTime": time.Now().Unix(),
	}
	b, _ := json.Marshal(d)
	if err := atomicWriteFile(m.tokenPath(inviteID), b, 0o600); err != nil {
		log.Printf("[邀请] 保存网盘 token 失败: %v", err)
	}
}

// Driver 返回该邀请用户的 123 网盘驱动；token 失效时自动用他自己的账号密码重登
func (m *CloudManager) Driver(inv *Invite) (*Pan123, error) {
	if inv == nil {
		return nil, errors.New("邀请码不存在")
	}
	if inv.PanSecret == "" || inv.PanUsername == "" {
		return nil, errors.New("该邀请码账户尚未绑定 123 网盘")
	}

	m.mu.Lock()
	if d, ok := m.sessions[inv.ID]; ok && d.getAccessToken() != "" {
		m.mu.Unlock()
		return d, nil
	}
	m.mu.Unlock()

	password, err := m.store.Decrypt(inv.PanSecret)
	if err != nil {
		return nil, err
	}

	driver := NewPan123()
	if tok, ct := m.loadToken(inv.ID); tok != "" && time.Now().Unix()-ct < 25*24*60*60 {
		driver.restoreSession(inv.PanUsername, password, tok)
	}

	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	initialToken := driver.getAccessToken()
	if initialToken == "" || !m.ping(driver) {
		if !driver.doLogin(inv.PanUsername, password) {
			return nil, errors.New("该邀请码绑定的 123 网盘登录失败，请重新绑定或检查账号密码")
		}
	}
	if token := driver.getAccessToken(); token != initialToken {
		m.saveToken(inv.ID, token)
	}

	m.mu.Lock()
	m.sessions[inv.ID] = driver
	m.mu.Unlock()
	return driver, nil
}

// ping 轻量校验 token 是否还有效（列根目录一页即可）
func (m *CloudManager) ping(driver *Pan123) bool {
	res := driver.listFilesSingle(0)
	if _, bad := res["error"]; bad {
		return false
	}
	return true
}

// cacheFolder 返回该用户专属缓存目录的 FileId，没有则创建
func (m *CloudManager) cacheFolder(inv *Invite, driver *Pan123) (int64, error) {
	if inv.CacheFolderID > 0 {
		return inv.CacheFolderID, nil
	}
	res := driver.createFolder(0, inviteCacheFolderName, false)
	if ok, _ := res["isFinish"].(bool); !ok {
		return 0, fmt.Errorf("创建网盘缓存目录失败: %v", res["message"])
	}
	fid, _ := res["message"].(int64)
	if fid <= 0 {
		return 0, errors.New("创建网盘缓存目录失败：未返回目录 ID")
	}
	// 写回邀请记录，后续播放直接复用
	m.store.mu.Lock()
	if cur := m.store.invites[inv.ID]; cur != nil {
		cur.CacheFolderID = fid
		_ = m.store.saveLocked()
	}
	m.store.mu.Unlock()
	inv.CacheFolderID = fid
	return fid, nil
}

// Resolve 用该用户账号秒传 + 取直链，返回可 302 的最终地址。
// name 必须是纯文件名（123 接口不接受带目录）。
func (m *CloudManager) Resolve(inv *Invite, name, etag string, size int64) (string, error) {
	if m == nil || inv == nil {
		return "", errors.New("邀请码服务暂不可用")
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return "", errors.New("缺少媒体文件名")
	}
	// 先把 .strm / 异常字符挡掉，避免把指针文件当视频秒传
	if strings.HasSuffix(strings.ToLower(name), ".strm") {
		return "", errors.New("媒体指针文件未被解析为真实路径")
	}

	cacheKey := inv.ID + "|" + etag + "|" + fmt.Sprintf("%d", size)
	m.mu.Lock()
	// 顺手清过期直链，避免不同 etag 的条目只增不减（播放不是热路径）
	now := time.Now()
	for k, c := range m.links {
		if !now.Before(c.expiresAt) {
			delete(m.links, k)
		}
	}
	if c, ok := m.links[cacheKey]; ok && c.url != "" {
		m.mu.Unlock()
		return c.url, nil
	}
	m.mu.Unlock()

	driver, err := m.Driver(inv)
	if err != nil {
		return "", err
	}
	folderID, err := m.cacheFolder(inv, driver)
	if err != nil {
		return "", err
	}

	var lastErr error
	for _, candidate := range base62ToHexCandidates(etag) {
		url, err := m.uploadAndLink(driver, folderID, name, candidate, size)
		if err != nil {
			lastErr = err
			continue
		}
		m.mu.Lock()
		m.links[cacheKey] = cachedLink{url: url, expiresAt: time.Now().Add(inviteLinkTTL)}
		m.mu.Unlock()
		// 登录过程中 token 可能被刷新
		if tok := driver.getAccessToken(); tok != "" {
			m.saveToken(inv.ID, tok)
		}
		return url, nil
	}
	if lastErr == nil {
		lastErr = errors.New("该文件没有可用的 ETag")
	}
	return "", lastErr
}

func (m *CloudManager) uploadAndLink(driver *Pan123, folderID int64, name, etag string, size int64) (string, error) {
	res := driver.uploadFile(etag, name, folderID, size, true)
	if ok, _ := res["isFinish"].(bool); !ok {
		return "", fmt.Errorf("秒传失败: %v", res["message"])
	}
	data, _ := res["message"].(map[string]any)
	info, _ := data["Info"].(map[string]any)
	if info == nil {
		return "", errors.New("秒传成功但未返回文件信息")
	}
	fileID := int64(asFloat(info["FileId"]))
	res = driver.downloadFile(
		asString(info["Etag"]),
		fileID,
		asString(info["S3KeyFlag"]),
		int64(asFloat(info["Type"])),
		asString(info["FileName"]),
		int64(asFloat(info["Size"])),
	)
	if ok, _ := res["isFinish"].(bool); !ok {
		return "", fmt.Errorf("获取下载直链失败: %v", res["message"])
	}
	downloadLink, _ := res["message"].(string)
	final, err := resolveRedirect(downloadLink)
	if err != nil {
		return "", err
	}
	if final == "" {
		return "", errors.New("网盘未返回播放直链")
	}
	return final, nil
}

// resolveRedirect 123 返回的是带 base64 params 的跳转地址，跟随一次拿到真正的 CDN 地址
func resolveRedirect(downloadLink string) (string, error) {
	realURL := ""
	if parts := strings.Split(downloadLink, "params="); len(parts) > 1 {
		realURL = strings.Split(parts[len(parts)-1], "&")[0]
	}
	if realURL == "" {
		return "", errors.New("下载链接格式异常")
	}
	decoded, err := base64.StdEncoding.DecodeString(realURL)
	if err != nil {
		return "", err
	}
	// 上游返回 URL 先校验 https + host 白名单再请求（M7，防 SSRF）
	if err := validateUpstreamURL(string(decoded)); err != nil {
		return "", err
	}
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, _ := http.NewRequest("GET", string(decoded), nil)
	req.Header.Set("Referer", "https://yun.123pan.com/")
	resp, err := client.Do(req)
	if err != nil {
		return "", errors.New(redactLogErr(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusMovedPermanently ||
		resp.StatusCode == http.StatusTemporaryRedirect {
		loc := resp.Header.Get("Location")
		if err := validateUpstreamURL(loc); err != nil {
			return "", err
		}
		return loc, nil
	}
	if resp.StatusCode < 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		var rd map[string]any
		if json.Unmarshal(body, &rd) == nil {
			if d, ok := rd["data"].(map[string]any); ok {
				if u, _ := d["redirect_url"].(string); u != "" {
					if err := validateUpstreamURL(u); err != nil {
						return "", err
					}
					return u, nil
				}
			}
		}
		return "", errors.New("网盘直链响应异常")
	}
	return "", fmt.Errorf("网盘直链返回状态 %d", resp.StatusCode)
}

// TestCredential 注册时验证网盘账号密码是否可用
func TestCredential(username, password string) error {
	d := NewPan123()
	if !d.doLogin(username, password) {
		return errors.New("123 网盘账号或密码错误，或触发了风控，请稍后再试")
	}
	if res := d.listFilesSingle(0); res["error"] != nil {
		return fmt.Errorf("123 网盘登录成功但读取目录失败: %v", res["error"])
	}
	return nil
}

// DropSession 用户换绑后清掉旧会话
func (m *CloudManager) DropSession(inviteID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	delete(m.sessions, inviteID)
	for k := range m.links {
		if strings.HasPrefix(k, inviteID+"|") {
			delete(m.links, k)
		}
	}
	m.mu.Unlock()
	_ = os.Remove(m.tokenPath(inviteID))
	log.Printf("[邀请] 已清理用户 %s 的网盘会话", inviteID)
}

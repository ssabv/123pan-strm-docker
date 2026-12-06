package app

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 邀请码状态机（与 tgtodrive 对齐）：
// unused -> registering -> claimed -> revoked / deleted
// registering 超过 reservationTTL 未完成会自动回退到 unused
const (
	inviteUnused      = "unused"
	inviteRegistering = "registering"
	inviteClaimed     = "claimed"
	inviteRevoked     = "revoked"
	inviteDeleted     = "deleted"

	inviteReservationTTL = 10 * time.Minute

	// 去掉 I O 0 1，避免口头/手抄混淆
	inviteAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
)

var (
	errInviteInvalid    = errors.New("邀请码无效")
	errInviteExpired    = errors.New("邀请码已到期")
	errInviteUsed       = errors.New("邀请码已使用或不可用")
	errInviteNotActive  = errors.New("邀请码账户已到期或已撤销，播放已停止")
	errInviteNotClaimed = errors.New("邀请码尚未完成注册")
)

// normalizeEmbyUserID 归一 Emby 用户 ID 格式：不同接口返回的 Guid 可能
// 带/不带连字符、大小写不同。绑定记录与播放识别若格式不一致，邀请
// 用户会查不到绑定、被误判管理员放行外部 STRM，必须归一后比较。
func normalizeEmbyUserID(id string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimSpace(id), "-", ""))
}

func sameEmbyUserID(a, b string) bool {
	na, nb := normalizeEmbyUserID(a), normalizeEmbyUserID(b)
	return na != "" && na == nb
}

// Invite 一条邀请码的完整生命周期数据。网盘密码只保存密文。
type Invite struct {
	ID        string `json:"id"`
	CodeHash  string `json:"code_hash"`
	CodeHint  string `json:"code_hint"`
	Note      string `json:"note"`
	CreatedAt int64  `json:"created_at"`
	ExpiresAt int64  `json:"expires_at"` // 0 表示永久

	Status           string `json:"status"`
	ReservationToken string `json:"reservation_token,omitempty"`
	ReservationAt    int64  `json:"reservation_at,omitempty"`

	ClaimedAt    int64  `json:"claimed_at,omitempty"`
	EmbyUserID   string `json:"emby_user_id,omitempty"`
	EmbyUsername string `json:"emby_username,omitempty"`

	PanUsername   string `json:"pan_username,omitempty"`
	PanSecret     string `json:"pan_secret,omitempty"` // AES-GCM 密文
	CacheFolderID int64  `json:"cache_folder_id,omitempty"`

	RevokedAt  int64 `json:"revoked_at,omitempty"`
	LastPlayed int64 `json:"last_played_at,omitempty"`
	PlayCount  int64 `json:"play_count,omitempty"`
}

// Active 是否处于可播放状态（已开户且未到期/未撤销）
func (i *Invite) Active(now int64) bool {
	if i == nil || i.Status != inviteClaimed {
		return false
	}
	if i.ExpiresAt > 0 && i.ExpiresAt <= now {
		return false
	}
	return true
}

func (i *Invite) expired(now int64) bool {
	return i.ExpiresAt > 0 && i.ExpiresAt <= now
}

// MaskedPanUser 展示用脱敏账号
func (i *Invite) MaskedPanUser() string {
	u := i.PanUsername
	if len(u) <= 4 {
		if u == "" {
			return ""
		}
		return "****"
	}
	return u[:2] + "****" + u[len(u)-2:]
}

type inviteFile struct {
	Version int       `json:"version"`
	Invites []*Invite `json:"invites"`
}

// InviteStore 单文件 JSON 存储 + 进程内互斥。
// 邀请数量级在几十到几百，JSON 足够；写入走 临时文件 + rename，避免半截文件。
type InviteStore struct {
	mu   sync.RWMutex
	path string
	key  []byte // 32 字节主密钥，用于凭据加密与链接签名

	invites map[string]*Invite // id -> invite
	byHash  map[string]*Invite // code_hash -> invite
}

func newInviteStore(dataDir string) (*InviteStore, error) {
	dir := filepath.Join(dataDir, "invites")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	key, err := loadOrCreateKey(filepath.Join(dir, "master.key"))
	if err != nil {
		return nil, err
	}
	s := &InviteStore{
		path:    filepath.Join(dir, "invites.json"),
		key:     key,
		invites: map[string]*Invite{},
		byHash:  map[string]*Invite{},
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	return s, nil
}

func loadOrCreateKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		if len(b) != 32 {
			return nil, fmt.Errorf("密钥文件 %s 长度异常（%d 字节），应为 32", path, len(b))
		}
		return b, nil
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	if err := atomicWriteFile(path, buf, 0o600); err != nil {
		return nil, err
	}
	return buf, nil
}

func (s *InviteStore) load() error {
	b, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var f inviteFile
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	for _, inv := range f.Invites {
		if inv == nil || inv.ID == "" {
			continue
		}
		s.invites[inv.ID] = inv
		if inv.CodeHash != "" {
			s.byHash[inv.CodeHash] = inv
		}
	}
	return nil
}

// saveLocked 调用方必须已持有写锁
func (s *InviteStore) saveLocked() error {
	list := make([]*Invite, 0, len(s.invites))
	for _, inv := range s.invites {
		list = append(list, inv)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].CreatedAt > list[j].CreatedAt })
	b, err := json.MarshalIndent(inviteFile{Version: 1, Invites: list}, "", "  ")
	if err != nil {
		return err
	}
	return atomicWriteFile(s.path, b, 0o600)
}

func normalizeCode(code string) string {
	return strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), " ", ""))
}

func codeHash(code string) string {
	sum := sha256.Sum256([]byte(normalizeCode(code)))
	return hex.EncodeToString(sum[:])
}

// codeHint 只留末 4 位（M5）；旧数据里存的 9 位 hint 在 List 输出时同样截断
func codeHint(code string) string {
	c := normalizeCode(code)
	if len(c) <= 4 {
		return "****"
	}
	return c[len(c)-4:]
}

func truncateHint(h string) string {
	if len(h) <= 4 {
		return h
	}
	return h[len(h)-4:]
}

// newInviteCode crypto/rand 失败直接报错，不退化为可预测种子（L1）
func newInviteCode() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	var sb strings.Builder
	sb.WriteString("EMBY-")
	for i := 0; i < 16; i++ {
		if i > 0 && i%4 == 0 {
			sb.WriteByte('-')
		}
		sb.WriteByte(inviteAlphabet[int(buf[i])%len(inviteAlphabet)])
	}
	return sb.String(), nil
}

func inviteID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "inv_" + hex.EncodeToString(buf), nil
}

// CreateInvites 生成 n 个邀请码，明文只在此处返回一次。days<=0 表示永久。
func (s *InviteStore) CreateInvites(n int, days int, note string) ([]map[string]any, error) {
	if n < 1 || n > 100 {
		return nil, errors.New("一次只能生成 1~100 个邀请码")
	}
	if days > 365 || (days > 0 && days < 1) {
		return nil, errors.New("有效期需在 1~365 天之间，或填 0 表示永久")
	}
	now := time.Now().Unix()
	var expires int64
	if days > 0 {
		expires = now + int64(days)*86400
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]map[string]any, 0, n)
	for i := 0; i < n; i++ {
		var code, hash string
		ok := false
		for try := 0; try < 8; try++ {
			var err error
			code, err = newInviteCode()
			if err != nil {
				return nil, err
			}
			hash = codeHash(code)
			if _, exists := s.byHash[hash]; !exists {
				ok = true
				break
			}
		}
		if !ok {
			return nil, errors.New("邀请码生成冲突，请重试")
		}
		id, err := inviteID()
		if err != nil {
			return nil, err
		}
		inv := &Invite{
			ID:        id,
			CodeHash:  hash,
			CodeHint:  codeHint(code),
			Note:      note,
			CreatedAt: now,
			ExpiresAt: expires,
			Status:    inviteUnused,
		}
		s.invites[inv.ID] = inv
		s.byHash[hash] = inv
		out = append(out, map[string]any{
			"id":         inv.ID,
			"code":       code,
			"expires_at": expires,
			"permanent":  expires == 0,
		})
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *InviteStore) releaseStaleLocked(now int64) {
	changed := false
	for _, inv := range s.invites {
		if inv.Status == inviteRegistering && inv.ReservationAt > 0 &&
			now-inv.ReservationAt > int64(inviteReservationTTL.Seconds()) {
			inv.Status = inviteUnused
			inv.ReservationToken = ""
			inv.ReservationAt = 0
			changed = true
		}
	}
	if changed {
		_ = s.saveLocked()
	}
}

// Verify 只校验，不占用（用于前端第一步确认码可用）
func (s *InviteStore) Verify(code string) (*Invite, error) {
	if normalizeCode(code) == "" {
		return nil, errors.New("请输入邀请码")
	}
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseStaleLocked(now)
	inv := s.byHash[codeHash(code)]
	if inv == nil {
		return nil, errInviteInvalid
	}
	if inv.expired(now) {
		return nil, errInviteExpired
	}
	if inv.Status != inviteUnused {
		return nil, errInviteUsed
	}
	cp := *inv
	return &cp, nil
}

// Reserve 原子占用邀请码，返回 reservation token。
// 条件更新（在锁内检查 status）防止同一码被两个请求同时占用。
func (s *InviteStore) Reserve(code string) (*Invite, string, error) {
	if normalizeCode(code) == "" {
		return nil, "", errors.New("请输入邀请码")
	}
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.releaseStaleLocked(now)

	inv := s.byHash[codeHash(code)]
	if inv == nil {
		return nil, "", errInviteInvalid
	}
	if inv.expired(now) {
		return nil, "", errInviteExpired
	}
	if inv.Status != inviteUnused {
		return nil, "", errInviteUsed
	}
	tok, err := randomToken(30)
	if err != nil {
		return nil, "", err
	}
	inv.Status = inviteRegistering
	inv.ReservationToken = tok
	inv.ReservationAt = now
	if err := s.saveLocked(); err != nil {
		return nil, "", err
	}
	cp := *inv
	return &cp, tok, nil
}

// Release 注册失败时主动回滚占用
func (s *InviteStore) Release(id, token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv := s.invites[id]
	if inv == nil || inv.Status != inviteRegistering || inv.ReservationToken != token {
		return
	}
	inv.Status = inviteUnused
	inv.ReservationToken = ""
	inv.ReservationAt = 0
	_ = s.saveLocked()
}

// Finalize 把占用转为已开户，并写入绑定信息
func (s *InviteStore) Finalize(id, token, embyUserID, embyUsername, panUsername, panSecret string, cacheFolderID int64) error {
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()

	inv := s.invites[id]
	if inv == nil || inv.Status != inviteRegistering || inv.ReservationToken != token {
		return errors.New("注册状态已失效，请重新开始")
	}
	if inv.expired(now) {
		return errInviteExpired
	}
	// 同一个 Emby 账号只能绑定一条有效邀请
	for _, other := range s.invites {
		if other.ID != id && sameEmbyUserID(other.EmbyUserID, embyUserID) &&
			(other.Status == inviteClaimed || other.Status == inviteRegistering) {
			return errors.New("该 Emby 用户已绑定邀请码账户")
		}
	}
	inv.Status = inviteClaimed
	inv.ClaimedAt = now
	inv.EmbyUserID = embyUserID
	inv.EmbyUsername = embyUsername
	inv.PanUsername = panUsername
	inv.PanSecret = panSecret
	inv.CacheFolderID = cacheFolderID
	inv.ReservationToken = ""
	inv.ReservationAt = 0
	return s.saveLocked()
}

// SetPanBinding 已开户用户换绑网盘账号
func (s *InviteStore) SetPanBinding(id, panUsername, panSecret string, cacheFolderID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv := s.invites[id]
	if inv == nil {
		return errors.New("邀请码不存在")
	}
	inv.PanUsername = panUsername
	inv.PanSecret = panSecret
	inv.CacheFolderID = cacheFolderID
	return s.saveLocked()
}

func (s *InviteStore) ByID(id string) (*Invite, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	inv, ok := s.invites[id]
	if !ok {
		return nil, false
	}
	cp := *inv
	return &cp, true
}

func (s *InviteStore) ByEmbyUser(embyUserID string) (*Invite, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, inv := range s.invites {
		if sameEmbyUserID(inv.EmbyUserID, embyUserID) && inv.Status == inviteClaimed {
			cp := *inv
			return &cp, true
		}
	}
	return nil, false
}

// ActiveByEmbyUser 播放时使用：必须是 claimed 且未过期。
// 区分「从未绑定」（errInviteNotClaimed，可按配置回退）与
// 「绑定过但已到期/撤销」（errInviteNotActive，必须拒绝，不得回退项目账号，H1）。
func (s *InviteStore) ActiveByEmbyUser(embyUserID string) (*Invite, error) {
	if s == nil {
		return nil, errInviteNotActive
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	now := time.Now().Unix()
	boundButInactive := false
	for _, inv := range s.invites {
		if embyUserID == "" || !sameEmbyUserID(inv.EmbyUserID, embyUserID) {
			continue
		}
		if inv.Status == inviteClaimed && !inv.expired(now) {
			cp := *inv
			return &cp, nil
		}
		// 曾完成绑定（claimed 已过期 / revoked / deleted）都算失效绑定
		if inv.Status == inviteClaimed || inv.Status == inviteRevoked || inv.Status == inviteDeleted {
			boundButInactive = true
		}
	}
	if boundButInactive {
		return nil, errInviteNotActive
	}
	return nil, errInviteNotClaimed
}

// CreateClaimed 管理员直接创建已开户用户（无邀请码），绑定 Emby 与网盘账号
func (s *InviteStore) CreateClaimed(days int, note, embyUserID, embyUsername, panUsername, panSecret string) (*Invite, error) {
	if days < 0 || days > 365 {
		return nil, errors.New("有效期需在 0~365 天之间，0 表示永久")
	}
	now := time.Now().Unix()
	var expires int64
	if days > 0 {
		expires = now + int64(days)*86400
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, other := range s.invites {
		if sameEmbyUserID(other.EmbyUserID, embyUserID) && other.Status == inviteClaimed {
			return nil, errors.New("该 Emby 用户已绑定账户")
		}
		if strings.EqualFold(other.EmbyUsername, embyUsername) && other.Status == inviteClaimed {
			return nil, errors.New("该用户名已存在")
		}
	}
	id, err := inviteID()
	if err != nil {
		return nil, err
	}
	inv := &Invite{
		ID: id, CodeHint: "管理员创建", Note: note, CreatedAt: now, ExpiresAt: expires,
		Status: inviteClaimed, ClaimedAt: now, EmbyUserID: embyUserID,
		EmbyUsername: embyUsername, PanUsername: panUsername, PanSecret: panSecret,
	}
	s.invites[id] = inv
	if err := s.saveLocked(); err != nil {
		delete(s.invites, id)
		return nil, err
	}
	cp := *inv
	return &cp, nil
}

// Delete 删除一条记录，返回被删记录（供清理 Emby 账号）
func (s *InviteStore) Delete(id string) (*Invite, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv := s.invites[id]
	if inv == nil {
		return nil, errors.New("记录不存在")
	}
	cp := *inv
	delete(s.invites, id)
	if inv.CodeHash != "" {
		delete(s.byHash, inv.CodeHash)
	}
	if err := s.saveLocked(); err != nil {
		s.invites[id] = inv
		if inv.CodeHash != "" {
			s.byHash[inv.CodeHash] = inv
		}
		return nil, err
	}
	return &cp, nil
}

func (s *InviteStore) Revoke(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	inv := s.invites[id]
	if inv == nil {
		return errors.New("邀请码不存在")
	}
	if inv.Status != inviteClaimed && inv.Status != inviteUnused && inv.Status != inviteRegistering {
		return errors.New("当前状态不可撤销")
	}
	inv.Status = inviteRevoked
	inv.RevokedAt = time.Now().Unix()
	inv.ReservationToken = ""
	inv.ReservationAt = 0
	return s.saveLocked()
}

func (s *InviteStore) Renew(id string, days int) error {
	if days < 1 || days > 365 {
		return errors.New("续期天数需在 1~365 之间")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	inv := s.invites[id]
	if inv == nil {
		return errors.New("邀请码不存在")
	}
	if inv.Status != inviteClaimed {
		return errors.New("只有已开户的邀请码可以续期")
	}
	base := time.Now().Unix()
	if inv.ExpiresAt > base {
		base = inv.ExpiresAt
	}
	inv.ExpiresAt = base + int64(days)*86400
	return s.saveLocked()
}

func (s *InviteStore) MarkPlayed(id string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if inv := s.invites[id]; inv != nil {
		inv.LastPlayed = time.Now().Unix()
		inv.PlayCount++
		_ = s.saveLocked()
	}
}

// List 管理端列表（不含密文、不返回明文码）
func (s *InviteStore) List() []map[string]any {
	now := time.Now().Unix()
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]map[string]any, 0, len(s.invites))
	for _, inv := range s.invites {
		status := inv.Status
		if (status == inviteClaimed || status == inviteUnused) && inv.expired(now) {
			status = "expired"
		}
		out = append(out, map[string]any{
			"id":             inv.ID,
			"hint":           truncateHint(inv.CodeHint),
			"note":           inv.Note,
			"status":         status,
			"created_at":     inv.CreatedAt,
			"expires_at":     inv.ExpiresAt,
			"claimed_at":     inv.ClaimedAt,
			"emby_username":  inv.EmbyUsername,
			"pan_username":   inv.MaskedPanUser(),
			"play_count":     inv.PlayCount,
			"last_played_at": inv.LastPlayed,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i]["created_at"].(int64) > out[j]["created_at"].(int64)
	})
	return out
}

func (s *InviteStore) Stats() map[string]any {
	now := time.Now().Unix()
	s.mu.RLock()
	defer s.mu.RUnlock()
	var unused, claimed, expired, revoked int
	for _, inv := range s.invites {
		switch {
		case inv.Status == inviteRevoked:
			revoked++
		case inv.Status == inviteClaimed && inv.expired(now):
			expired++
		case inv.Status == inviteClaimed:
			claimed++
		case inv.Status == inviteUnused:
			unused++
		}
	}
	return map[string]any{
		"total":   len(s.invites),
		"unused":  unused,
		"claimed": claimed,
		"expired": expired,
		"revoked": revoked,
	}
}

// ---------- 凭据加密（AES-256-GCM）----------

func (s *InviteStore) Encrypt(plain string) (string, error) {
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return base64.RawStdEncoding.EncodeToString(sealed), nil
}

func (s *InviteStore) Decrypt(enc string) (string, error) {
	raw, err := base64.RawStdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("密文长度异常")
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", errors.New("凭据解密失败，请重新绑定网盘")
	}
	return string(plain), nil
}

// Sign 生成播放直链的签名，防止用户拿别人的 uid 构造链接蹭账号
func (s *InviteStore) Sign(parts ...string) string {
	if s == nil {
		return ""
	}
	mac := hmacSHA256(s.key, []byte(strings.Join(parts, "|")))
	return base64.RawURLEncoding.EncodeToString(mac)
}

func (s *InviteStore) VerifySign(sig string, parts ...string) bool {
	if s == nil || sig == "" {
		return false
	}
	want := s.Sign(parts...)
	return subtleCompare(want, sig)
}

func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

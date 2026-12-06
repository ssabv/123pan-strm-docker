package app

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

func getenv(k string) string { return os.Getenv(k) }

// 管理员凭据来源（优先级从高到低，老版本更新兼容）：
//  1. 环境变量 ADMIN_PASSWORD（+ 可选 ADMIN_USERNAME）——老部署继续用原密码，
//     不强制重设；环境变量无法由程序改写，改密码需改环境变量后重启。
//  2. data/admin_credentials.json —— 首次设置 / 明文迁移 / 改密码后落盘的
//     PBKDF2 哈希（0600），不明文保存。
//  3. settings.yaml 的 ADMIN_PASSWORD（+ ADMIN_USERNAME）——老明文配置，
//     首次校验时迁移为哈希并从 settings.yaml 剥离明文，其余配置不动。
//  4. config.json 的 admin_password（+ admin_username）——同上迁移剥离。
//  5. data/admin_password.txt —— 旧版随机生成密码，迁移为哈希后删除明文文件。
//
// 以上都没有 = 全新安装未设置：管理页引导首次设置账号密码，设置接口
// 仅在未设置时可用，设置后关闭防抢注。已有配置（网盘账号、媒体库等）
// 与管理员凭据相互独立，首次设置/迁移都不触碰它们，不丢配置。

const (
	adminCredFile     = "admin_credentials.json"
	adminLegacyPwFile = "admin_password.txt"
	pbkdf2Iterations  = 210000
)

var adminUsernameRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]{2,32}$`)

// adminCredMu 串行化凭据的检测/迁移/首次设置/改密码，防并发抢注与竞态迁移。
var adminCredMu sync.Mutex

type adminCredential struct {
	Username string
	// Hash 非空时用哈希校验；Plain 非空时为尚未迁移的明文（仅环境变量，
	// 或迁移失败时的兜底，避免把老用户锁在门外）。
	Hash   string
	Plain  string
	Source string // env / file / settings / config / legacy-file
}

type adminCredFileData struct {
	Username     string `json:"username"`
	PasswordHash string `json:"password_hash"`
}

func (c *Config) adminCredPath() string {
	return filepath.Join(c.DataDir, adminCredFile)
}

// hashAdminPassword PBKDF2-HMAC-SHA256（标准库实现，不引新依赖）。
func hashAdminPassword(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, 32)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

func verifyAdminPasswordHash(password, encoded string) bool {
	parts := strings.Split(encoded, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iter, err := strconv.Atoi(parts[1])
	if err != nil || iter <= 0 || iter > 5000000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(want) == 0 {
		return false
	}
	got := pbkdf2SHA256([]byte(password), salt, iter, len(want))
	return subtle.ConstantTimeCompare(got, want) == 1
}

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	hLen := sha256.Size
	blocks := (keyLen + hLen - 1) / hLen
	var dk []byte
	for block := 1; block <= blocks; block++ {
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		var buf [4]byte
		binary.BigEndian.PutUint32(buf[:], uint32(block))
		mac.Write(buf[:])
		u := mac.Sum(nil)
		t := make([]byte, len(u))
		copy(t, u)
		for i := 1; i < iter; i++ {
			mac = hmac.New(sha256.New, password)
			mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		dk = append(dk, t...)
	}
	return dk[:keyLen]
}

// 最近一次成功校验缓存：Basic 鉴权每个请求都走，PBKDF2 全量校验太贵。
// 键含数据目录+用户名+密码摘要+存储哈希，改密码/换配置后自动失效。
var (
	adminVerifyMu    sync.Mutex
	adminVerifyCache string
)

func (cred *adminCredential) verify(dataDir, user, pass string) bool {
	if cred == nil || user != cred.Username || pass == "" {
		return false
	}
	if cred.Plain != "" {
		return subtleCompare(pass, cred.Plain)
	}
	if cred.Hash == "" {
		return false
	}
	sum := sha256.Sum256([]byte(dataDir + "\x00" + user + "\x00" + pass + "\x00" + cred.Hash))
	key := fmt.Sprintf("%x", sum)
	adminVerifyMu.Lock()
	hit := adminVerifyCache == key
	adminVerifyMu.Unlock()
	if hit {
		return true
	}
	if !verifyAdminPasswordHash(pass, cred.Hash) {
		return false
	}
	adminVerifyMu.Lock()
	adminVerifyCache = key
	adminVerifyMu.Unlock()
	return true
}

func (c *Config) saveAdminCredential(username, password string) error {
	hash, err := hashAdminPassword(password)
	if err != nil {
		return err
	}
	b, err := json.MarshalIndent(adminCredFileData{Username: username, PasswordHash: hash}, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.DataDir, 0o700); err != nil {
		return err
	}
	return atomicWriteFile(c.adminCredPath(), append(b, '\n'), 0o600)
}

func (c *Config) loadAdminCredentialFile() *adminCredential {
	b, err := os.ReadFile(c.adminCredPath())
	if err != nil {
		return nil
	}
	var d adminCredFileData
	if err := json.Unmarshal(b, &d); err != nil {
		log.Printf("[管理端] 管理员凭据文件损坏，已忽略: %v", err)
		return nil
	}
	d.Username = strings.TrimSpace(d.Username)
	if d.Username == "" || d.PasswordHash == "" {
		return nil
	}
	_ = os.Chmod(c.adminCredPath(), 0o600)
	return &adminCredential{Username: d.Username, Hash: d.PasswordHash, Source: "file"}
}

// migrateLegacyAdminPlaintext 把老明文密码迁移为哈希落盘；成功后调用方
// 再剥离明文来源。失败返回 error，调用方回退明文校验不锁门。
func (c *Config) migrateLegacyAdminPlaintext(username, password, source string) (*adminCredential, error) {
	if err := c.saveAdminCredential(username, password); err != nil {
		return nil, err
	}
	cred := c.loadAdminCredentialFile()
	if cred == nil {
		return nil, errors.New("迁移后凭据文件不可读")
	}
	cred.Source = source
	log.Printf("[管理端] 老版本管理员密码已迁移为哈希存储（来源 %s）", source)
	return cred, nil
}

// adminCredentialLocked 检测当前管理员凭据；nil 表示全新安装未设置。
// 调用方须持有 adminCredMu（迁移写文件需要串行化）。
func (c *Config) adminCredentialLocked() *adminCredential {
	// 1. 环境变量（老部署原密码继续可用，不迁移、不强制重设）
	if p := strings.TrimSpace(envOr("ADMIN_PASSWORD", "")); p != "" {
		user := strings.TrimSpace(envOr("ADMIN_USERNAME", ""))
		if user == "" {
			user = "admin"
		}
		return &adminCredential{Username: user, Plain: p, Source: "env"}
	}
	// 2. 哈希凭据文件（首次设置 / 已迁移）
	if cred := c.loadAdminCredentialFile(); cred != nil {
		return cred
	}
	// 3. settings.yaml 老明文
	if settings := LoadYAMLMap(c.SettingsPath); settings != nil {
		if p := strings.TrimSpace(asString(settings["ADMIN_PASSWORD"])); p != "" {
			user := strings.TrimSpace(asString(settings["ADMIN_USERNAME"]))
			if user == "" {
				user = "admin"
			}
			if cred, err := c.migrateLegacyAdminPlaintext(user, p, "settings"); err == nil {
				// 剥离明文，其余配置原样保留
				delete(settings, "ADMIN_PASSWORD")
				delete(settings, "ADMIN_USERNAME")
				if err := WriteYAMLFile(c.SettingsPath, settings); err != nil {
					log.Printf("[管理端] settings.yaml 明文剥离失败（哈希已生效）: %v", err)
				} else {
					c.settingsMu.Lock()
					c.settings = settings
					c.settingsMu.Unlock()
				}
				return cred
			} else {
				log.Printf("[管理端] settings.yaml 管理员密码迁移失败，回退明文校验: %v", err)
				return &adminCredential{Username: user, Plain: p, Source: "settings"}
			}
		}
	}
	// 4. config.json 老明文
	if cfg := ReadJSONFile(c.ConfigFile); cfg != nil {
		p := strings.TrimSpace(asString(cfg["admin_password"]))
		if p == "" {
			p = strings.TrimSpace(asString(cfg["ADMIN_PASSWORD"]))
		}
		if p != "" {
			user := strings.TrimSpace(asString(cfg["admin_username"]))
			if user == "" {
				user = strings.TrimSpace(asString(cfg["ADMIN_USERNAME"]))
			}
			if user == "" {
				user = "admin"
			}
			if cred, err := c.migrateLegacyAdminPlaintext(user, p, "config"); err == nil {
				delete(cfg, "admin_password")
				delete(cfg, "ADMIN_PASSWORD")
				delete(cfg, "admin_username")
				delete(cfg, "ADMIN_USERNAME")
				if err := WriteJSONFile(c.ConfigFile, cfg); err != nil {
					log.Printf("[管理端] config.json 明文剥离失败（哈希已生效）: %v", err)
				}
				return cred
			} else {
				log.Printf("[管理端] config.json 管理员密码迁移失败，回退明文校验: %v", err)
				return &adminCredential{Username: user, Plain: p, Source: "config"}
			}
		}
	}
	// 5. 旧版随机密码文件
	legacyPath := filepath.Join(c.DataDir, adminLegacyPwFile)
	if b, err := os.ReadFile(legacyPath); err == nil {
		if p := strings.TrimSpace(string(b)); p != "" {
			if cred, err := c.migrateLegacyAdminPlaintext("admin", p, "legacy-file"); err == nil {
				if err := os.Remove(legacyPath); err != nil {
					log.Printf("[管理端] 删除旧明文密码文件失败（哈希已生效）: %v", err)
				}
				return cred
			} else {
				log.Printf("[管理端] 旧密码文件迁移失败，回退明文校验: %v", err)
				return &adminCredential{Username: "admin", Plain: p, Source: "legacy-file"}
			}
		}
	}
	return nil
}

// adminCredential 当前凭据；nil = 未设置（全新安装）。
func (c *Config) adminCredential() *adminCredential {
	adminCredMu.Lock()
	defer adminCredMu.Unlock()
	return c.adminCredentialLocked()
}

var errAdminAlreadySetup = errors.New("管理员已设置")

// setupAdminCredential 首次设置：仅未设置时可用，锁内复检防并发抢注。
func (c *Config) setupAdminCredential(username, password string) error {
	adminCredMu.Lock()
	defer adminCredMu.Unlock()
	if c.adminCredentialLocked() != nil {
		return errAdminAlreadySetup
	}
	return c.saveAdminCredential(username, password)
}

// changeAdminPassword 校验旧密码后改新密码（用户名不变，哈希落盘）。
// 环境变量设置的密码程序改不了，明确报错让用户改环境变量。
func (c *Config) changeAdminPassword(oldPassword, newPassword string) error {
	adminCredMu.Lock()
	defer adminCredMu.Unlock()
	cred := c.adminCredentialLocked()
	if cred == nil {
		return errors.New("管理员尚未设置")
	}
	if cred.Source == "env" {
		return errors.New("管理员密码由环境变量 ADMIN_PASSWORD 设置，请修改环境变量后重启，界面改密码不生效")
	}
	if !cred.verify(c.DataDir, cred.Username, oldPassword) {
		return errors.New("旧密码不正确")
	}
	return c.saveAdminCredential(cred.Username, newPassword)
}

func validateAdminSetup(username, password string) string {
	if !adminUsernameRe.MatchString(username) {
		return "用户名需 2~32 位字母、数字、下划线、点或连字符"
	}
	if len(password) < 8 {
		return "密码至少 8 位"
	}
	if len(password) > 128 {
		return "密码过长（最多 128 位）"
	}
	return ""
}

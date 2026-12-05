package app

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
)

func getenv(k string) string { return os.Getenv(k) }

// loadOrCreateAdminPassword 在 data 目录维护一个稳定的随机管理密码。
// created=true 仅当本次真正新生成（供上层只在首次打日志，M1）。
func loadOrCreateAdminPassword(dataDir string) (pw string, created bool, err error) {
	p := filepath.Join(dataDir, "admin_password.txt")
	if b, err := os.ReadFile(p); err == nil {
		if v := strings.TrimSpace(string(b)); v != "" {
			_ = os.Chmod(p, 0o600)
			return v, false, nil
		}
	}
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return "", false, err
	}
	pw = base64.RawURLEncoding.EncodeToString(buf)
	if err := atomicWriteFile(p, []byte(pw+"\n"), 0o600); err != nil {
		return "", false, err
	}
	return pw, true, nil
}

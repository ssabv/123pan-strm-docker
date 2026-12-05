package app

import (
	"sync"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *InviteStore {
	t.Helper()
	s, err := newInviteStore(t.TempDir())
	if err != nil {
		t.Fatalf("newInviteStore: %v", err)
	}
	return s
}

func TestInviteCodeFormat(t *testing.T) {
	for i := 0; i < 50; i++ {
		code, err := newInviteCode()
		if err != nil {
			t.Fatalf("newInviteCode: %v", err)
		}
		if len(code) != 5+16+3 { // EMBY- + 16 位 + 3 个分隔符
			t.Fatalf("邀请码长度异常: %s", code)
		}
		if code[:5] != "EMBY-" {
			t.Fatalf("邀请码前缀异常: %s", code)
		}
		for _, r := range code[5:] {
			if r == '-' {
				continue
			}
			if !containsRune(inviteAlphabet, r) {
				t.Fatalf("邀请码出现易混字符 %q: %s", r, code)
			}
		}
	}
}

func containsRune(s string, r rune) bool {
	for _, c := range s {
		if c == r {
			return true
		}
	}
	return false
}

func TestCreateVerifyReserveFinalize(t *testing.T) {
	s := newTestStore(t)
	codes, err := s.CreateInvites(1, 30, "测试")
	if err != nil {
		t.Fatalf("CreateInvites: %v", err)
	}
	code := codes[0]["code"].(string)

	if _, err := s.Verify(code); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	inv, token, err := s.Reserve(code)
	if err != nil {
		t.Fatalf("Reserve: %v", err)
	}
	if inv.Status != inviteRegistering {
		t.Fatalf("占用后状态应为 registering，实际 %s", inv.Status)
	}
	if _, _, err := s.Reserve(code); err == nil {
		t.Fatal("同一邀请码不应被第二次占用")
	}

	secret, err := s.Encrypt("pan-password")
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if plain, _ := s.Decrypt(secret); plain != "pan-password" {
		t.Fatalf("解密结果不一致: %q", plain)
	}
	if err := s.Finalize(inv.ID, token, "emby-1", "bob", "13800000000", secret, 123); err != nil {
		t.Fatalf("Finalize: %v", err)
	}
	active, err := s.ActiveByEmbyUser("emby-1")
	if err != nil {
		t.Fatalf("ActiveByEmbyUser: %v", err)
	}
	if active.ID != inv.ID || active.CacheFolderID != 123 {
		t.Fatalf("绑定信息不正确: %+v", active)
	}
	if _, err := s.Verify(code); err == nil {
		t.Fatal("已使用邀请码不应再通过校验")
	}
}

func TestFinalizeWrongToken(t *testing.T) {
	s := newTestStore(t)
	codes, _ := s.CreateInvites(1, 0, "")
	code := codes[0]["code"].(string)
	inv, _, err := s.Reserve(code)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Finalize(inv.ID, "wrong-token", "u", "u", "p", "x", 0); err == nil {
		t.Fatal("错误 reservation token 必须被拒绝")
	}
}

func TestReserveConcurrent(t *testing.T) {
	s := newTestStore(t)
	codes, _ := s.CreateInvites(1, 0, "")
	code := codes[0]["code"].(string)

	var wg sync.WaitGroup
	var mu sync.Mutex
	success := 0
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, _, err := s.Reserve(code); err == nil {
				mu.Lock()
				success++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if success != 1 {
		t.Fatalf("并发占用应只有 1 次成功，实际 %d", success)
	}
}

func TestExpiredInvite(t *testing.T) {
	s := newTestStore(t)
	codes, _ := s.CreateInvites(1, 1, "")
	code := codes[0]["code"].(string)
	s.mu.Lock()
	for _, inv := range s.invites {
		inv.ExpiresAt = time.Now().Add(-time.Hour).Unix()
	}
	s.mu.Unlock()
	if _, err := s.Verify(code); err == nil {
		t.Fatal("过期邀请码应校验失败")
	}
}

func TestRevokeStopsPlayback(t *testing.T) {
	s := newTestStore(t)
	codes, _ := s.CreateInvites(1, 0, "")
	inv, token, _ := s.Reserve(codes[0]["code"].(string))
	if err := s.Finalize(inv.ID, token, "u-9", "u9", "pan", "sec", 0); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(inv.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActiveByEmbyUser("u-9"); err == nil {
		t.Fatal("撤销后必须拒绝播放")
	}
}

func TestStaleReservationReleased(t *testing.T) {
	s := newTestStore(t)
	codes, _ := s.CreateInvites(1, 0, "")
	code := codes[0]["code"].(string)
	inv, _, _ := s.Reserve(code)
	s.mu.Lock()
	s.invites[inv.ID].ReservationAt = time.Now().Add(-30 * time.Minute).Unix()
	s.mu.Unlock()
	if _, err := s.Verify(code); err != nil {
		t.Fatalf("超时占用应自动回退为 unused: %v", err)
	}
}

func TestSignTamper(t *testing.T) {
	s := newTestStore(t)
	sig := s.Sign("u1", "item1", "1700000000")
	if !s.VerifySign(sig, "u1", "item1", "1700000000") {
		t.Fatal("签名应校验通过")
	}
	if s.VerifySign(sig, "u2", "item1", "1700000000") {
		t.Fatal("换 uid 后签名必须失效")
	}
}

func TestListMasksSecrets(t *testing.T) {
	s := newTestStore(t)
	codes, _ := s.CreateInvites(1, 0, "n")
	inv, token, _ := s.Reserve(codes[0]["code"].(string))
	secret, _ := s.Encrypt("super-secret")
	_ = s.Finalize(inv.ID, token, "u2", "alice", "13912345678", secret, 0)
	rows := s.List()
	if len(rows) != 1 {
		t.Fatalf("列表条数异常: %d", len(rows))
	}
	for k := range rows[0] {
		if k == "pan_secret" || k == "code" {
			t.Fatalf("列表泄露敏感字段 %s", k)
		}
	}
	if rows[0]["pan_username"] != "13****78" {
		t.Fatalf("脱敏结果异常: %v", rows[0]["pan_username"])
	}
}

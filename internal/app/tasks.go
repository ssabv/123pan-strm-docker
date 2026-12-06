package app

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/robfig/cron/v3"
)

type App struct {
	cfg           *Config
	tasks         map[string]*TaskState
	mu            sync.Mutex
	cron          *cron.Cron
	cronMu        sync.Mutex
	cronEntries   map[string]cron.EntryID
	archiveSTRMMu sync.Mutex

	// 限流器（按 App 实例隔离，避免全局状态串扰，H5）
	limitersOnce  sync.Once
	claimLimiter  *attemptLimiter
	verifyLimiter *attemptLimiter

	// 邀请码 / 多用户相关（首次访问时懒加载）
	invites  *InviteStore
	cloud    *CloudManager
	emby     atomic.Pointer[EmbyClient]
	commOnce sync.Once
	commErr  error

	// Emby 反代运行时（UI 保存后热切换：启停/换端口/换上游都不用重启进程）
	proxyMu      sync.Mutex
	proxySrv     *http.Server
	proxyLn      net.Listener
	proxyPort    string
	proxyHandler *proxySwapHandler

	// resolvePlayURL 项目账号直链解析（测试可注入，nil 时走真实解析）
	resolvePlayURL func(name, etag string, size int64, fastMode bool) string

	// 管理员自动缓存目录 ID 缓存（按账号哈希隔离）：免得每次播放都
	// createFolder 撞同名冲突再列根目录查找。目录被删/秒传失败即失效。
	cacheFolderMu      sync.Mutex
	cacheFolderAccount string
	cacheFolderID      int64
}

// resolveProjectPlayURL 解析项目账号播放直链
func (a *App) resolveProjectPlayURL(name, etag string, size int64, fastMode bool) string {
	if a.resolvePlayURL != nil {
		return a.resolvePlayURL(name, etag, size, fastMode)
	}
	return a.getFileURLWithEtagCandidates(name, etag, size, fastMode)
}

func NewApp(cfg *Config) *App {
	return &App{
		cfg:         cfg,
		tasks:       map[string]*TaskState{},
		cronEntries: map[string]cron.EntryID{},
	}
}

func randTaskID() string {
	b := make([]byte, 6)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func (a *App) cleanupTasks() {
	now := time.Now().Unix()
	a.mu.Lock()
	defer a.mu.Unlock()
	for tid, t := range a.tasks {
		if now-t.Updated > 3600 {
			delete(a.tasks, tid)
		}
	}
}

func (a *App) startTask(name string, run func(emit func(map[string]any))) string {
	taskID := randTaskID()
	state := &TaskState{
		ID:       taskID,
		Name:     name,
		State:    "running",
		Progress: 0,
		Message:  "准备中...",
		Updated:  time.Now().Unix(),
	}
	a.mu.Lock()
	a.tasks[taskID] = state
	a.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				a.mu.Lock()
				state.State = "error"
				state.Error = fmtErrMsg(r)
				state.Message = fmtErrMsg(r)
				state.Updated = time.Now().Unix()
				a.mu.Unlock()
				if os.Getenv("PAN123_DEBUG") != "" {
					buf := make([]byte, 4096)
					n := runtime.Stack(buf, false)
					fmt.Fprintf(os.Stderr, "task %s panic: %v\n%s\n", name, r, buf[:n])
				}
			}
		}()
		emit := func(upd map[string]any) {
			a.mu.Lock()
			defer a.mu.Unlock()
			if state.State == "cancelled" {
				return
			}
			if v, ok := upd["message"].(string); ok {
				state.Message = v
			}
			if v, ok := upd["progress"].(int); ok {
				state.Progress = v
			}
			if v, ok := upd["result"]; ok {
				state.Result = v
			}
			state.Updated = time.Now().Unix()
		}
		run(emit)
		a.mu.Lock()
		state.State = "done"
		state.Progress = 100
		state.Updated = time.Now().Unix()
		a.mu.Unlock()
	}()
	return taskID
}

// getTask 返回副本，调用方在锁外读字段不与 emit 写竞态（M4）。
// Result 为浅拷贝：emit 只整体替换 Result、不原地改其内部 map。
func (a *App) getTask(taskID string) *TaskState {
	a.cleanupTasks()
	a.mu.Lock()
	defer a.mu.Unlock()
	t := a.tasks[taskID]
	if t == nil {
		return nil
	}
	cp := *t
	return &cp
}

func fmtErrMsg(r any) string {
	if e, ok := r.(error); ok {
		return e.Error()
	}
	if s, ok := r.(string); ok {
		return s
	}
	return "unknown error"
}

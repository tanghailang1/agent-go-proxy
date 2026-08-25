package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

const grokSignupScript = "/Users/chenxy/codex_home/test/skills/grok-signup-automation/scripts/grok_signup.js"

type grokSignupStatus struct {
	ID          string    `json:"id"`
	Email       string    `json:"email"`
	State       string    `json:"state"` // running / completed / failed / cancelled
	Message     string    `json:"message,omitempty"`
	Error       string    `json:"error,omitempty"`
	Password    string    `json:"password,omitempty"`
	FinalURL    string    `json:"final_url,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at,omitempty"`
}

func (s grokSignupStatus) done() bool {
	return s.State == "completed" || s.State == "failed" || s.State == "cancelled"
}

type grokSignupProcess struct {
	status grokSignupStatus
	cancel context.CancelFunc
	cmd    *exec.Cmd
}

type grokSignupManager struct {
	srv *proxyServer
	mu  sync.Mutex
	wg  sync.WaitGroup
	all map[string]*grokSignupProcess
}

func newGrokSignupManager(srv *proxyServer) *grokSignupManager {
	return &grokSignupManager{srv: srv, all: make(map[string]*grokSignupProcess)}
}

func (m *grokSignupManager) running() bool {
	for _, p := range m.all {
		if !p.status.done() {
			return true
		}
	}
	return false
}

func (m *grokSignupManager) Start(email string) (grokSignupStatus, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return grokSignupStatus{}, errors.New("缺少邮箱")
	}
	m.mu.Lock()
	if m.running() {
		m.mu.Unlock()
		return grokSignupStatus{}, errStartConflict
	}
	id, err := randomLoginID()
	if err != nil {
		m.mu.Unlock()
		return grokSignupStatus{}, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	proc := &grokSignupProcess{status: grokSignupStatus{ID: id, Email: email, State: "running", Message: "启动 Grok 注册脚本…", StartedAt: time.Now()}, cancel: cancel}
	m.all[id] = proc
	m.wg.Add(1)
	m.mu.Unlock()
	go func() { defer m.wg.Done(); m.run(ctx, id, email) }()
	return proc.status, nil
}

func (m *grokSignupManager) set(id, state, message, errMsg, finalURL, password string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.all[id]
	if p == nil {
		return
	}
	if p.status.done() && p.status.State != state {
		return
	}
	p.status.State = state
	if message != "" {
		p.status.Message = message
	}
	if errMsg != "" {
		p.status.Error = errMsg
	}
	if finalURL != "" {
		p.status.FinalURL = finalURL
	}
	if password != "" {
		p.status.Password = password
	}
	if p.status.done() && p.status.CompletedAt.IsZero() {
		p.status.CompletedAt = time.Now()
	}
}

func (m *grokSignupManager) Status(id string) (grokSignupStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.all[id]
	if p == nil {
		return grokSignupStatus{}, false
	}
	return p.status, true
}
func (m *grokSignupManager) Cancel(id string) {
	var cmd *exec.Cmd
	m.mu.Lock()
	p := m.all[id]
	if p != nil && !p.status.done() {
		p.status.State = "cancelled"
		p.status.Message = "已取消"
		p.status.CompletedAt = time.Now()
		p.cancel()
		cmd = p.cmd
	}
	m.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
func (m *grokSignupManager) Close() {
	m.mu.Lock()
	for id, p := range m.all {
		if p != nil && !p.status.done() {
			go m.Cancel(id)
		}
	}
	m.mu.Unlock()
	done := make(chan struct{})
	go func() { m.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
	}
}

func (m *grokSignupManager) run(ctx context.Context, id, email string) {
	abs, _ := filepath.Abs(grokSignupScript)
	cmd := exec.CommandContext(ctx, "node", abs, "--email", email, "--headless", "false", "--timeout-ms", "180000")
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	m.mu.Lock()
	if p := m.all[id]; p != nil {
		p.cmd = cmd
	}
	m.mu.Unlock()
	if err := cmd.Start(); err != nil {
		m.set(id, "failed", "", "启动 Grok 注册脚本失败: "+err.Error(), "", "")
		return
	}
	go m.tailProgress(ctx, id, &out)
	err := cmd.Wait()
	text := out.String()
	res, ok := parseGrokSignupResult(text)
	if ok && res.OK {
		password := strings.TrimSpace(res.Password)
		if password == "" {
			password = parseGrokSignupPasswordFromLog(text)
		}
		if _, e := m.srv.store.SaveRegisteredXAIAccount(context.Background(), email, password, firstNonEmpty(res.First, email)); e != nil {
			m.set(id, "failed", "", "注册成功但写入 XAI 账号失败: "+e.Error(), res.FinalURL, password)
			return
		}
		if e := m.srv.store.MarkOutlookRegisteredGrokByEmail(context.Background(), email); e != nil {
			m.set(id, "failed", "", "注册成功但写入 registered_grok_account 失败: "+e.Error(), res.FinalURL, password)
			return
		}
		m.set(id, "completed", "Grok 注册成功", "", res.FinalURL, password)
		return
	}
	// 兼容旧版脚本：注册成功后落在 accounts.x.ai/account，但脚本尚未识别该状态时会
	// exit 1。只在明确看到账号页证据时兜底判成功，避免成功账号被误报失败。
	if grokSignupLooksCompleted(text) {
		password := parseGrokSignupPasswordFromLog(text)
		if _, e := m.srv.store.SaveRegisteredXAIAccount(context.Background(), email, password, email); e != nil {
			m.set(id, "failed", "", "注册成功但写入 XAI 账号失败: "+e.Error(), "https://accounts.x.ai/account", password)
			return
		}
		if e := m.srv.store.MarkOutlookRegisteredGrokByEmail(context.Background(), email); e != nil {
			m.set(id, "failed", "", "注册成功但写入 registered_grok_account 失败: "+e.Error(), "https://accounts.x.ai/account", password)
			return
		}
		m.set(id, "completed", "Grok 注册成功", "", "https://accounts.x.ai/account", password)
		return
	}
	if ctx.Err() != nil {
		m.set(id, "cancelled", "已取消", "", "", "")
		return
	}
	msg := strings.TrimSpace(lastNonEmptyLine(text))
	if msg == "" && err != nil {
		msg = err.Error()
	}
	if msg == "" {
		msg = "Grok 注册脚本失败"
	}
	m.set(id, "failed", "", msg, "", parseGrokSignupPasswordFromLog(text))
}

func (m *grokSignupManager) tailProgress(ctx context.Context, id string, buf *bytes.Buffer) {
	last := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(1200 * time.Millisecond):
		}
		text := buf.String()
		if len(text) == last {
			continue
		}
		last = len(text)
		line := lastNonEmptyLine(text)
		if line != "" {
			m.set(id, "running", line, "", "", parseGrokSignupPasswordFromLog(text))
		}
	}
}

type grokSignupScriptResult struct {
	OK       bool   `json:"ok"`
	Email    string `json:"email"`
	First    string `json:"first"`
	Last     string `json:"last"`
	Password string `json:"password"`
	LogDir   string `json:"logDir"`
	FinalURL string `json:"finalUrl"`
	State    string `json:"state"`
}

func parseGrokSignupResult(s string) (grokSignupScriptResult, bool) {
	idx := strings.LastIndex(s, "{\n")
	if idx < 0 {
		idx = strings.LastIndex(s, "{")
	}
	if idx < 0 {
		return grokSignupScriptResult{}, false
	}
	var r grokSignupScriptResult
	if json.Unmarshal([]byte(s[idx:]), &r) == nil && r.OK {
		return r, true
	}
	return grokSignupScriptResult{}, false
}
func parseGrokSignupPasswordFromLog(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "start") && strings.Contains(line, "password") {
			i := strings.Index(line, "{")
			if i >= 0 {
				var v map[string]any
				if json.Unmarshal([]byte(line[i:]), &v) == nil {
					if p, _ := v["password"].(string); p != "" {
						return p
					}
				}
			}
		}
	}
	return ""
}
func grokSignupLooksCompleted(s string) bool {
	return strings.Contains(s, "https://accounts.x.ai/account") &&
		(strings.Contains(s, "管理您的账户") || strings.Contains(s, "正在重定向") || strings.Contains(strings.ToLower(s), "manage your account") || strings.Contains(strings.ToLower(s), "redirecting"))
}
func lastNonEmptyLine(s string) string {
	scanner := bufio.NewScanner(strings.NewReader(s))
	out := ""
	for scanner.Scan() {
		if t := strings.TrimSpace(scanner.Text()); t != "" {
			out = t
		}
	}
	if len(out) > 500 {
		out = out[len(out)-500:]
	}
	return out
}

func (m *grokSignupManager) handleStart(w http.ResponseWriter, r *http.Request) {
	id, err := parseAccountID(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	acc, err := m.srv.store.GetOutlookAccountByID(r.Context(), id)
	if err != nil {
		http.Error(w, "账号不存在", http.StatusNotFound)
		return
	}
	if acc.RegisteredGrokAccount {
		http.Error(w, "该邮箱已注册过 Grok", http.StatusBadRequest)
		return
	}
	st, err := m.Start(acc.Email)
	if err != nil {
		if errors.Is(err, errStartConflict) {
			http.Error(w, "已有 Grok 注册任务在进行中", http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, st, nil)
}
func (m *grokSignupManager) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, ok := m.Status(chi.URLParam(r, "id"))
	if !ok {
		http.Error(w, "任务不存在", http.StatusNotFound)
		return
	}
	writeJSON(w, st, nil)
}
func (m *grokSignupManager) handleCancel(w http.ResponseWriter, r *http.Request) {
	m.Cancel(chi.URLParam(r, "id"))
	writeJSON(w, map[string]any{"ok": true}, nil)
}

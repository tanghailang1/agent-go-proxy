package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"
)

const (
	grokClientVersion = "1.0.52"
	grokClientMode    = "cli"
)

type grokLoginStatus struct {
	ID           string    `json:"id"`
	State        string    `json:"state"`
	AuthURL      string    `json:"auth_url,omitempty"`
	CallbackPort uint16    `json:"callback_port,omitempty"`
	AccountID    string    `json:"account_id,omitempty"`
	Email        string    `json:"email,omitempty"`
	AuthMode     string    `json:"auth_mode,omitempty"`
	Error        string    `json:"error,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	CompletedAt  time.Time `json:"completed_at,omitempty"`
}

func (s grokLoginStatus) done() bool {
	return s.State == "completed" || s.State == "failed" || s.State == "cancelled"
}

type grokLoginStarted struct {
	AuthURL      string `json:"auth_url"`
	CallbackPort uint16 `json:"callback_port"`
	GrokHome     string `json:"grok_home"`
	Mode         string `json:"mode"`
}

type grokLoginProcess struct {
	status      grokLoginStatus
	displayName string
	home        string
	bridge      *grokNativeBridge
	session     unsafe.Pointer
}

type grokLoginManager struct {
	mu        sync.Mutex
	refreshMu sync.Mutex
	bridge    *grokNativeBridge
	store     *Store
	logins    map[string]*grokLoginProcess
	proxyURL  string
}

func newGrokLoginManager(bridgePath string, store *Store, proxyURL string) *grokLoginManager {
	return &grokLoginManager{bridge: newGrokNativeBridge(bridgePath), store: store, proxyURL: proxyURL, logins: make(map[string]*grokLoginProcess)}
}

func (m *grokLoginManager) Start(displayName string) (grokLoginStatus, error) {
	id, err := randomGrokLoginID()
	if err != nil {
		return grokLoginStatus{}, err
	}
	home, err := os.MkdirTemp("", "agent-go-proxy-xai-login-")
	if err != nil {
		return grokLoginStatus{}, err
	}
	config, err := json.Marshal(map[string]any{"grok_home": home, "open_browser": false})
	if err != nil {
		_ = os.RemoveAll(home)
		return grokLoginStatus{}, err
	}
	session, startJSON, err := m.bridge.loginStart(config)
	if err != nil {
		_ = os.RemoveAll(home)
		return grokLoginStatus{}, fmt.Errorf("启动 Grok Bridge 登录失败: %w", err)
	}
	var started grokLoginStarted
	if err := json.Unmarshal([]byte(startJSON), &started); err != nil || started.AuthURL == "" {
		m.bridge.sessionFree(session)
		_ = os.RemoveAll(home)
		return grokLoginStatus{}, errors.New("Grok Bridge 返回了无效的登录信息")
	}
	process := &grokLoginProcess{status: grokLoginStatus{ID: id, State: "waiting", AuthURL: started.AuthURL, CallbackPort: started.CallbackPort, StartedAt: time.Now()}, displayName: strings.TrimSpace(displayName), home: home, bridge: m.bridge, session: session}
	m.mu.Lock()
	m.logins[id] = process
	m.mu.Unlock()
	go m.wait(process)
	return process.status, nil
}

func (m *grokLoginManager) wait(process *grokLoginProcess) {
	defer process.bridge.sessionFree(process.session)
	out, err := process.bridge.loginWait(process.session)
	if err != nil {
		m.complete(process.status.ID, "failed", nil, err.Error())
		return
	}
	account, err := parseGrokCredential(out, process.displayName)
	if err != nil {
		m.complete(process.status.ID, "failed", nil, "解析 XAI 账号失败: "+err.Error())
		return
	}
	if _, err := m.store.UpsertXAIAccount(context.Background(), account); err != nil {
		m.complete(process.status.ID, "failed", nil, "保存 XAI 账号失败: "+err.Error())
		return
	}
	m.complete(process.status.ID, "completed", &account, "")
}

func parseGrokCredential(raw, displayName string) (XAIAccount, error) {
	var payload struct {
		GrokHome string `json:"grok_home"`
		Scope    string `json:"scope"`
		Auth     struct {
			Key       string     `json:"key"`
			AuthMode  string     `json:"auth_mode"`
			UserID    string     `json:"user_id"`
			Email     string     `json:"email"`
			ExpiresAt *time.Time `json:"expires_at"`
		} `json:"auth"`
	}
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		return XAIAccount{}, err
	}
	if payload.Auth.Key == "" {
		return XAIAccount{}, errors.New("auth.key 为空")
	}
	id := payload.Auth.UserID
	if id == "" {
		id = payload.Auth.Email
	}
	if id == "" {
		id = shortSecretID(payload.Auth.Key)
	}
	name := strings.TrimSpace(displayName)
	if name == "" {
		name = payload.Auth.Email
	}
	if name == "" {
		name = id
	}
	acc := XAIAccount{Name: name, Email: payload.Auth.Email, AccountID: id, AuthMode: payload.Auth.AuthMode, Scope: payload.Scope, AuthJSON: raw, Enabled: true}
	if payload.Auth.ExpiresAt != nil {
		acc.TokenExpiresAt = *payload.Auth.ExpiresAt
	}
	return acc, nil
}

func shortSecretID(s string) string {
	if len(s) <= 16 {
		return s
	}
	return s[:8] + "…" + s[len(s)-6:]
}

func (m *grokLoginManager) complete(id, state string, account *XAIAccount, message string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.logins[id]
	if p == nil {
		return
	}
	p.status.State = state
	p.status.CompletedAt = time.Now()
	p.status.Error = message
	if account != nil {
		p.status.AccountID = account.AccountID
		p.status.Email = account.Email
		p.status.AuthMode = account.AuthMode
	}
}

func (m *grokLoginManager) Status(id string) (grokLoginStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.logins[id]
	if p == nil {
		return grokLoginStatus{}, false
	}
	return p.status, true
}

func (m *grokLoginManager) Cancel(id string) error {
	m.mu.Lock()
	p := m.logins[id]
	if p == nil {
		m.mu.Unlock()
		return errors.New("login not found")
	}
	if p.status.done() {
		m.mu.Unlock()
		return nil
	}
	p.status.State = "cancelled"
	p.status.CompletedAt = time.Now()
	session := p.session
	m.mu.Unlock()
	return p.bridge.loginCancel(session)
}

func (m *grokLoginManager) Close() {
	m.mu.Lock()
	sessions := make([]unsafe.Pointer, 0, len(m.logins))
	for _, p := range m.logins {
		if p != nil && !p.status.done() {
			p.status.State = "cancelled"
			sessions = append(sessions, p.session)
		}
	}
	m.mu.Unlock()
	for _, s := range sessions {
		_ = m.bridge.loginCancel(s)
	}
}

func randomGrokLoginID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func defaultGrokBridgeBin() string {
	candidates := []string{}
	if env := strings.TrimSpace(os.Getenv("GROK_BRIDGE_LIB")); env != "" {
		candidates = append(candidates, env)
	}
	extension := ".dylib"
	if runtime.GOOS == "linux" {
		extension = ".so"
	}
	libName := "libgrok_bridge" + extension
	if _, file, _, ok := runtime.Caller(0); ok {
		dir := filepath.Dir(file)
		candidates = append(candidates,
			filepath.Join(dir, libName),
			filepath.Join(dir, "..", "codex-bridge", "upstream", "grok", "target", "release", libName),
		)
	}
	candidates = append(candidates, libName)
	for _, path := range candidates {
		if st, err := os.Stat(path); err == nil && !st.IsDir() {
			return path
		}
	}
	log.Printf("Grok Bridge library not found in candidates: %v", candidates)
	return candidates[0]
}

type grokStoredAuth struct {
	GrokHome string `json:"grok_home"`
	Scope    string `json:"scope"`
	Auth     struct {
		Key       string     `json:"key"`
		AuthMode  string     `json:"auth_mode"`
		UserID    string     `json:"user_id"`
		Email     string     `json:"email"`
		ExpiresAt *time.Time `json:"expires_at"`
	} `json:"auth"`
}

func parseGrokStoredAuth(raw string) (grokStoredAuth, error) {
	var a grokStoredAuth
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		return a, err
	}
	if a.Auth.Key == "" {
		return a, errors.New("auth.key 为空")
	}
	return a, nil
}

func (m *grokLoginManager) xaiHTTPClient() *http.Client {
	proxyURL, _ := url.Parse(m.proxyURL)
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxyURL), ForceAttemptHTTP2: true}}
}

func (m *grokLoginManager) grokProxyBaseURL() string {
	return strings.TrimRight(envOrDefault("GROK_CLI_CHAT_PROXY_BASE_URL", "https://cli-chat-proxy.grok.com/v1"), "/")
}

func (m *grokLoginManager) addGrokHeaders(req *http.Request, auth grokStoredAuth) {
	req.Header.Set("Authorization", "Bearer "+auth.Auth.Key)
	if auth.Auth.AuthMode != "api_key" {
		req.Header.Set("X-XAI-Token-Auth", "xai-grok-cli")
	}
	if auth.Auth.UserID != "" {
		req.Header.Set("x-userid", auth.Auth.UserID)
	}
	if auth.Auth.Email != "" {
		req.Header.Set("x-email", auth.Auth.Email)
	}
	req.Header.Set("x-grok-client-version", grokClientVersion)
	req.Header.Set("x-grok-client-mode", grokClientMode)
}

func (m *grokLoginManager) RefreshStatus(ctx context.Context, id int64) error {
	acc, err := m.store.GetXAIAccount(ctx, id)
	if err != nil {
		return err
	}
	if fresh, err := m.EnsureFreshAuth(ctx, acc); err != nil {
		log.Printf("refresh xai account %d before billing: %v", id, err)
		return err
	} else {
		acc = fresh
	}
	auth, err := parseGrokStoredAuth(acc.AuthJSON)
	if err != nil {
		return err
	}
	url := m.grokProxyBaseURL() + "/billing?format=credits"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	m.addGrokHeaders(req, auth)
	resp, err := m.xaiHTTPClient().Do(req)
	if err != nil {
		_ = m.store.UpdateXAIAccountStatus(context.Background(), id, "", err.Error())
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		if refreshed, ferr := m.ForceRefreshAccount(ctx, id); ferr == nil {
			acc = refreshed
			auth, _ = parseGrokStoredAuth(acc.AuthJSON)
			req, err = http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
			if err != nil {
				return err
			}
			m.addGrokHeaders(req, auth)
			resp, err = m.xaiHTTPClient().Do(req)
			if err != nil {
				_ = m.store.UpdateXAIAccountStatus(context.Background(), id, "", err.Error())
				return err
			}
			defer resp.Body.Close()
			body, _ = io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := fmt.Errorf("Grok billing HTTP %d: %s", resp.StatusCode, string(body))
		_ = m.store.UpdateXAIAccountStatus(context.Background(), id, "", err.Error())
		return err
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		_ = m.store.UpdateXAIAccountStatus(context.Background(), id, "", err.Error())
		return err
	}
	compact, _ := json.Marshal(v)
	return m.store.UpdateXAIAccountStatus(ctx, id, string(compact), "")
}

func (m *grokLoginManager) RefreshModels(ctx context.Context, id int64) error {
	acc, err := m.store.GetXAIAccount(ctx, id)
	if err != nil {
		return err
	}
	if fresh, err := m.EnsureFreshAuth(ctx, acc); err != nil {
		log.Printf("refresh xai account %d before models: %v", id, err)
		return err
	} else {
		acc = fresh
	}
	auth, err := parseGrokStoredAuth(acc.AuthJSON)
	if err != nil {
		return err
	}
	url := m.grokProxyBaseURL() + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	m.addGrokHeaders(req, auth)
	resp, err := m.xaiHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Grok models HTTP %d: %s", resp.StatusCode, string(body))
	}
	var v any
	if err := json.Unmarshal(body, &v); err != nil {
		return err
	}
	compact, _ := json.Marshal(v)
	return m.store.UpdateXAIAccountModels(ctx, id, string(compact))
}

func grokAuthExpiry(raw string) (time.Time, bool) {
	auth, err := parseGrokStoredAuth(raw)
	if err != nil || auth.Auth.ExpiresAt == nil {
		return time.Time{}, false
	}
	return *auth.Auth.ExpiresAt, true
}

func needsGrokRefresh(account XAIAccount) bool {
	if strings.EqualFold(account.AuthMode, "api_key") {
		return false
	}
	expiresAt := account.TokenExpiresAt
	if expiresAt.IsZero() {
		if t, ok := grokAuthExpiry(account.AuthJSON); ok {
			expiresAt = t
		}
	}
	if expiresAt.IsZero() {
		return false
	}
	return time.Now().Add(tokenRefreshWindow).After(expiresAt)
}

func (m *grokLoginManager) EnsureFreshAuth(ctx context.Context, account XAIAccount) (XAIAccount, error) {
	if account.TokenExpiresAt.IsZero() {
		if t, ok := grokAuthExpiry(account.AuthJSON); ok {
			_ = m.store.UpdateXAIAccountTokenExpiry(ctx, account.ID, t)
			account.TokenExpiresAt = t
		}
	}
	if !needsGrokRefresh(account) {
		return account, nil
	}
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	if latest, err := m.store.GetXAIAccount(ctx, account.ID); err == nil {
		account = latest
		if account.TokenExpiresAt.IsZero() {
			if t, ok := grokAuthExpiry(account.AuthJSON); ok {
				_ = m.store.UpdateXAIAccountTokenExpiry(ctx, account.ID, t)
				account.TokenExpiresAt = t
			}
		}
		if !needsGrokRefresh(account) {
			return account, nil
		}
	}
	return m.refreshAuth(ctx, account)
}

func (m *grokLoginManager) ForceRefreshAccount(ctx context.Context, id int64) (XAIAccount, error) {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	account, err := m.store.GetXAIAccount(ctx, id)
	if err != nil {
		return account, err
	}
	return m.refreshAuth(ctx, account)
}

func normalizeGrokHome(raw []byte) []byte {
	var payload map[string]any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return raw
	}
	gh, _ := payload["grok_home"].(string)
	needsNew := gh == ""
	if !needsNew {
		if err := os.MkdirAll(gh, 0700); err != nil {
			needsNew = true
		}
	}
	if needsNew {
		dir, err := os.MkdirTemp("", "agent-go-proxy-xai-home-")
		if err == nil {
			payload["grok_home"] = dir
			if updated, err := json.Marshal(payload); err == nil {
				return updated
			}
		}
	}
	return raw
}

func (m *grokLoginManager) refreshAuth(ctx context.Context, account XAIAccount) (XAIAccount, error) {
	authPayload := normalizeGrokHome([]byte(account.AuthJSON))
	raw, err := m.bridge.tokenRefresh(authPayload)
	if err != nil {
		return account, fmt.Errorf("调用 Grok Bridge 刷新凭证失败: %w", err)
	}
	var result struct {
		Refreshed bool            `json:"refreshed"`
		Permanent bool            `json:"permanent"`
		Message   string          `json:"message"`
		Auth      json.RawMessage `json:"auth"`
	}
	if err := json.Unmarshal([]byte(raw), &result); err != nil {
		return account, fmt.Errorf("解析 Grok 刷新结果失败: %w", err)
	}
	if !result.Refreshed {
		msg := strings.TrimSpace(result.Message)
		if msg == "" {
			msg = "Grok 凭证刷新失败"
		}
		if result.Permanent {
			_ = m.store.SetXAIAccountRefreshError(ctx, account.ID, msg)
			return account, fmt.Errorf("Grok 凭证已失效，需要重新登录该账号: %s", msg)
		}
		return account, fmt.Errorf("Grok 凭证刷新失败: %s", msg)
	}
	authJSON := string(result.Auth)
	expiresAt, _ := grokAuthExpiry(authJSON)
	if err := m.store.UpdateXAIAccountAuth(ctx, account.ID, authJSON, expiresAt); err != nil {
		return account, fmt.Errorf("回写刷新后的 Grok 凭证失败: %w", err)
	}
	account.AuthJSON = authJSON
	account.TokenExpiresAt = expiresAt
	account.RefreshError = ""
	log.Printf("xai account %d token refreshed, expires at %s", account.ID, expiresAt.Format(time.RFC3339))
	return account, nil
}

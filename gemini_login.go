package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	geminiOAuthClientID     = "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com"
	geminiOAuthClientSecret = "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"
	geminiOAuthScope        = "https://www.googleapis.com/auth/cloud-platform https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/userinfo.profile https://www.googleapis.com/auth/cclog https://www.googleapis.com/auth/experimentsandconfigs https://www.googleapis.com/auth/aicode"
	geminiUserAgent         = "antigravity/hub/2.9.1 (aidev_client; os_type=darwin; arch=arm64; cl=967871920)"
)

type geminiLoginStatus struct {
	ID           string    `json:"id"`
	State        string    `json:"state"`
	AuthURL      string    `json:"auth_url,omitempty"`
	CallbackPort int       `json:"callback_port,omitempty"`
	AccountID    string    `json:"account_id,omitempty"`
	Email        string    `json:"email,omitempty"`
	AuthMode     string    `json:"auth_mode,omitempty"`
	Error        string    `json:"error,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	CompletedAt  time.Time `json:"completed_at,omitempty"`
}

func (s geminiLoginStatus) done() bool {
	return s.State == "completed" || s.State == "failed" || s.State == "cancelled"
}

type geminiLoginProcess struct {
	status      geminiLoginStatus
	displayName string
	verifier    string
	state       string
	redirectURI string
	server      *http.Server
	codeCh      chan string
	errCh       chan error
}

type geminiLoginManager struct {
	mu        sync.Mutex
	refreshMu sync.Mutex
	store     *Store
	logins    map[string]*geminiLoginProcess
	proxyURL  string
}

func newGeminiLoginManager(store *Store, proxyURL string) *geminiLoginManager {
	return &geminiLoginManager{store: store, proxyURL: proxyURL, logins: map[string]*geminiLoginProcess{}}
}

func (m *geminiLoginManager) httpClient() *http.Client {
	proxy, _ := url.Parse(m.proxyURL)
	return &http.Client{Timeout: 45 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy), ForceAttemptHTTP2: true}}
}

func (m *geminiLoginManager) Start(displayName string) (geminiLoginStatus, error) {
	id, _ := randomHex(8)
	verifier, _ := randomURLSafe(48)
	state, _ := randomURLSafe(24)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return geminiLoginStatus{}, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	redirectURI := fmt.Sprintf("http://localhost:%d/auth/callback", port)
	challenge := pkceChallenge(verifier)
	v := url.Values{}
	v.Set("access_type", "offline")
	v.Set("client_id", geminiOAuthClientID)
	v.Set("code_challenge", challenge)
	v.Set("code_challenge_method", "S256")
	v.Set("prompt", "consent")
	v.Set("redirect_uri", redirectURI)
	v.Set("response_type", "code")
	v.Set("scope", geminiOAuthScope)
	v.Set("state", state)
	authURL := "https://accounts.google.com/o/oauth2/auth?" + v.Encode()
	p := &geminiLoginProcess{status: geminiLoginStatus{ID: id, State: "waiting", AuthURL: authURL, CallbackPort: port, StartedAt: time.Now()}, displayName: strings.TrimSpace(displayName), verifier: verifier, state: state, redirectURI: redirectURI, codeCh: make(chan string, 1), errCh: make(chan error, 1)}
	mux := http.NewServeMux()
	mux.HandleFunc("/auth/callback", func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("state"); got != p.state {
			http.Error(w, "state mismatch", 400)
			p.errCh <- errors.New("OAuth state mismatch")
			return
		}
		if e := r.URL.Query().Get("error"); e != "" {
			http.Error(w, e, 400)
			p.errCh <- errors.New(e)
			return
		}
		code := r.URL.Query().Get("code")
		if code == "" {
			http.Error(w, "missing code", 400)
			p.errCh <- errors.New("missing code")
			return
		}
		_, _ = w.Write([]byte("Gemini 登录完成，可以关闭这个页面。"))
		p.codeCh <- code
	})
	p.server = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	m.mu.Lock()
	m.logins[id] = p
	m.mu.Unlock()
	go func() {
		if err := p.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			p.errCh <- err
		}
	}()
	go m.wait(p)
	return p.status, nil
}

func (m *geminiLoginManager) wait(p *geminiLoginProcess) {
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = p.server.Shutdown(ctx)
	}()
	var code string
	select {
	case code = <-p.codeCh:
	case err := <-p.errCh:
		m.complete(p.status.ID, "failed", nil, err.Error())
		return
	case <-time.After(10 * time.Minute):
		m.complete(p.status.ID, "failed", nil, "登录超时")
		return
	}
	tok, err := m.exchangeCode(context.Background(), code, p.verifier, p.redirectURI)
	if err != nil {
		m.complete(p.status.ID, "failed", nil, "换取 token 失败: "+err.Error())
		return
	}
	acc, err := m.accountFromToken(context.Background(), tok, p.displayName)
	if err != nil {
		m.complete(p.status.ID, "failed", nil, "读取 Gemini 用户信息失败: "+err.Error())
		return
	}
	if id, err := m.store.UpsertGeminiAccount(context.Background(), acc); err != nil {
		m.complete(p.status.ID, "failed", nil, "保存 Gemini 账号失败: "+err.Error())
		return
	} else {
		acc.ID = id
	}
	_ = m.RefreshModels(context.Background(), acc.ID)
	m.complete(p.status.ID, "completed", &acc, "")
}

func (m *geminiLoginManager) exchangeCode(ctx context.Context, code, verifier, redirectURI string) (geminiStoredAuth, error) {
	form := url.Values{"client_id": {geminiOAuthClientID}, "client_secret": {geminiOAuthClientSecret}, "grant_type": {"authorization_code"}, "redirect_uri": {redirectURI}, "code_verifier": {verifier}, "code": {code}}
	return m.tokenRequest(ctx, form)
}
func (m *geminiLoginManager) tokenRequest(ctx context.Context, form url.Values) (geminiStoredAuth, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://oauth2.googleapis.com/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return geminiStoredAuth{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return geminiStoredAuth{}, fmt.Errorf("oauth token HTTP %d: %s", resp.StatusCode, string(body))
	}
	var tr struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int    `json:"expires_in"`
		Scope        string `json:"scope"`
		TokenType    string `json:"token_type"`
		IDToken      string `json:"id_token"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return geminiStoredAuth{}, err
	}
	if tr.AccessToken == "" {
		return geminiStoredAuth{}, errors.New("access_token 为空")
	}
	if tr.TokenType == "" {
		tr.TokenType = "Bearer"
	}
	return geminiStoredAuth{Token: geminiToken{AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken, TokenType: tr.TokenType, Expiry: time.Now().Add(time.Duration(tr.ExpiresIn) * time.Second), Scope: tr.Scope, IDToken: tr.IDToken}, AuthMethod: "consumer"}, nil
}

func (m *geminiLoginManager) accountFromToken(ctx context.Context, tok geminiStoredAuth, displayName string) (GeminiAccount, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.googleapis.com/oauth2/v2/userinfo", nil)
	req.Header.Set("Authorization", "Bearer "+tok.Token.AccessToken)
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return GeminiAccount{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return GeminiAccount{}, fmt.Errorf("userinfo HTTP %d: %s", resp.StatusCode, string(body))
	}
	var u struct {
		ID    string `json:"id"`
		Email string `json:"email"`
		Name  string `json:"name"`
	}
	_ = json.Unmarshal(body, &u)
	id := fallback(u.ID, u.Email)
	name := strings.TrimSpace(displayName)
	if name == "" {
		name = fallback(u.Name, u.Email)
	}
	raw, _ := json.Marshal(tok)
	return GeminiAccount{Name: name, Email: u.Email, AccountID: id, AuthMode: "consumer", Scope: tok.Token.Scope, AuthJSON: string(raw), TokenExpiresAt: tok.Token.Expiry, Enabled: true, Available: true}, nil
}

func (m *geminiLoginManager) complete(id, state string, acc *GeminiAccount, msg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.logins[id]
	if p == nil {
		return
	}
	p.status.State = state
	p.status.CompletedAt = time.Now()
	p.status.Error = msg
	if acc != nil {
		p.status.AccountID = acc.AccountID
		p.status.Email = acc.Email
		p.status.AuthMode = acc.AuthMode
	}
}
func (m *geminiLoginManager) Status(id string) (geminiLoginStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.logins[id]
	if p == nil {
		return geminiLoginStatus{}, false
	}
	return p.status, true
}
func (m *geminiLoginManager) Cancel(id string) error {
	m.mu.Lock()
	p := m.logins[id]
	if p == nil {
		m.mu.Unlock()
		return errors.New("login not found")
	}
	p.status.State = "cancelled"
	p.status.CompletedAt = time.Now()
	srv := p.server
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	return srv.Shutdown(ctx)
}
func (m *geminiLoginManager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.logins {
		if p != nil && !p.status.done() {
			_ = p.server.Close()
			p.status.State = "cancelled"
		}
	}
}

type geminiToken struct {
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type"`
	RefreshToken string    `json:"refresh_token"`
	Expiry       time.Time `json:"expiry"`
	Scope        string    `json:"scope,omitempty"`
	IDToken      string    `json:"id_token,omitempty"`
}
type geminiStoredAuth struct {
	Token      geminiToken `json:"token"`
	AuthMethod string      `json:"auth_method"`
}

func parseGeminiStoredAuth(raw string) (geminiStoredAuth, error) {
	var a geminiStoredAuth
	err := json.Unmarshal([]byte(raw), &a)
	if err != nil {
		return a, err
	}
	if a.Token.AccessToken == "" {
		return a, errors.New("access_token 为空")
	}
	return a, nil
}
func needsGeminiRefresh(a GeminiAccount) bool {
	exp := a.TokenExpiresAt
	if exp.IsZero() {
		if st, err := parseGeminiStoredAuth(a.AuthJSON); err == nil {
			exp = st.Token.Expiry
		}
	}
	return !exp.IsZero() && time.Now().Add(tokenRefreshWindow).After(exp)
}
func (m *geminiLoginManager) EnsureFreshAuth(ctx context.Context, a GeminiAccount) (GeminiAccount, error) {
	if !needsGeminiRefresh(a) {
		return a, nil
	}
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	latest, err := m.store.GetGeminiAccount(ctx, a.ID)
	if err == nil {
		a = latest
		if !needsGeminiRefresh(a) {
			return a, nil
		}
	}
	return m.refreshAuth(ctx, a)
}
func (m *geminiLoginManager) ForceRefreshAccount(ctx context.Context, id int64) (GeminiAccount, error) {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	a, err := m.store.GetGeminiAccount(ctx, id)
	if err != nil {
		return a, err
	}
	return m.refreshAuth(ctx, a)
}
func (m *geminiLoginManager) refreshAuth(ctx context.Context, a GeminiAccount) (GeminiAccount, error) {
	st, err := parseGeminiStoredAuth(a.AuthJSON)
	if err != nil {
		return a, err
	}
	if st.Token.RefreshToken == "" {
		_ = m.store.SetGeminiAccountRefreshError(ctx, a.ID, "没有 refresh_token，需要重新登录")
		return a, errors.New("Gemini refresh_token 为空，需要重新登录")
	}
	form := url.Values{"client_id": {geminiOAuthClientID}, "client_secret": {geminiOAuthClientSecret}, "grant_type": {"refresh_token"}, "refresh_token": {st.Token.RefreshToken}}
	nt, err := m.tokenRequest(ctx, form)
	if err != nil {
		_ = m.store.SetGeminiAccountRefreshError(ctx, a.ID, err.Error())
		return a, err
	}
	if nt.Token.RefreshToken == "" {
		nt.Token.RefreshToken = st.Token.RefreshToken
	}
	if nt.Token.Scope == "" {
		nt.Token.Scope = st.Token.Scope
	}
	raw, _ := json.Marshal(nt)
	if err := m.store.UpdateGeminiAccountAuth(ctx, a.ID, string(raw), nt.Token.Expiry); err != nil {
		return a, err
	}
	a.AuthJSON = string(raw)
	a.TokenExpiresAt = nt.Token.Expiry
	a.RefreshError = ""
	return a, nil
}

func (m *geminiLoginManager) addHeaders(req *http.Request, auth geminiStoredAuth) {
	req.Header.Set("Authorization", "Bearer "+auth.Token.AccessToken)
	req.Header.Set("User-Agent", geminiUserAgent)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Encoding", "gzip")
}
func (m *geminiLoginManager) RefreshStatus(ctx context.Context, id int64) error {
	acc, err := m.store.GetGeminiAccount(ctx, id)
	if err != nil {
		return err
	}
	if fresh, err := m.EnsureFreshAuth(ctx, acc); err == nil {
		acc = fresh
	} else {
		return err
	}
	auth, _ := parseGeminiStoredAuth(acc.AuthJSON)
	body := []byte(`{"project":"aicode-consumers"}`)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary", strings.NewReader(string(body)))
	m.addHeaders(req, auth)
	resp, err := m.httpClient().Do(req)
	if err != nil {
		_ = m.store.UpdateGeminiAccountStatus(context.Background(), id, "", err.Error())
		return err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	decoded := decodeResponseBody(out, resp.Header.Get("Content-Encoding"))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := fmt.Errorf("Gemini quota HTTP %d: %s", resp.StatusCode, decoded)
		_ = m.store.UpdateGeminiAccountStatus(context.Background(), id, "", e.Error())
		return e
	}
	return m.store.UpdateGeminiAccountStatus(ctx, id, decoded, "")
}
func (m *geminiLoginManager) RefreshModels(ctx context.Context, id int64) error {
	acc, err := m.store.GetGeminiAccount(ctx, id)
	if err != nil {
		return err
	}
	if acc.ID == 0 {
		return nil
	}
	if fresh, err := m.EnsureFreshAuth(ctx, acc); err == nil {
		acc = fresh
	} else {
		_ = m.store.SetGeminiAccountModelsError(context.Background(), id, err.Error())
		return err
	}
	auth, _ := parseGeminiStoredAuth(acc.AuthJSON)
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://daily-cloudcode-pa.googleapis.com/v1internal:fetchAvailableModels", strings.NewReader(`{"project":"aicode-consumers"}`))
	m.addHeaders(req, auth)
	resp, err := m.httpClient().Do(req)
	if err != nil {
		_ = m.store.SetGeminiAccountModelsError(context.Background(), id, err.Error())
		return err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	decoded := decodeResponseBody(out, resp.Header.Get("Content-Encoding"))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := fmt.Errorf("Gemini models HTTP %d: %s", resp.StatusCode, decoded)
		_ = m.store.SetGeminiAccountModelsError(context.Background(), id, e.Error())
		return e
	}
	var v any
	if json.Unmarshal([]byte(decoded), &v) != nil {
		return m.store.UpdateGeminiAccountModels(ctx, id, decoded)
	}
	if normalized := normalizeGeminiModels(v); normalized != nil {
		compact, _ := json.Marshal(normalized)
		return m.store.UpdateGeminiAccountModels(ctx, id, string(compact))
	}
	compact, _ := json.Marshal(v)
	return m.store.UpdateGeminiAccountModels(ctx, id, string(compact))
}

func normalizeGeminiModels(v any) any {
	root, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	var details map[string]any
	if m, ok := root["modelDetails"].(map[string]any); ok {
		details = m
	}
	if details == nil {
		if m, ok := root["models"].(map[string]any); ok {
			details = m
		}
	}
	if details == nil {
		return nil
	}
	data := make([]any, 0, len(details))
	for id, raw := range details {
		item, _ := raw.(map[string]any)
		if item == nil {
			item = map[string]any{}
		}
		copyItem := make(map[string]any, len(item)+2)
		for k, val := range item {
			if k == "modelExperiments" {
				continue
			}
			copyItem[k] = val
		}
		copyItem["id"] = id
		if _, ok := copyItem["name"]; !ok {
			if d, ok := copyItem["displayName"]; ok {
				copyItem["name"] = d
			}
		}
		data = append(data, copyItem)
	}
	return map[string]any{"object": "list", "data": data, "defaultAgentModelId": root["defaultAgentModelId"], "agentModelSorts": root["agentModelSorts"]}
}

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return hex.EncodeToString(b), err
}
func randomURLSafe(n int) (string, error) {
	b := make([]byte, n)
	_, err := rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b), err
}
func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func init() { log.SetFlags(log.Flags()) }

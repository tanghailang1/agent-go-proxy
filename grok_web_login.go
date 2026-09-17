package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
)

type grokWebLoginStatus struct {
	ID          string    `json:"id"`
	Email       string    `json:"email"`
	State       string    `json:"state"`
	Message     string    `json:"message,omitempty"`
	Error       string    `json:"error,omitempty"`
	BridgeID    string    `json:"bridge_id,omitempty"`
	AuthURL     string    `json:"auth_url,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at,omitempty"`
}

func (s grokWebLoginStatus) done() bool {
	return s.State == "completed" || s.State == "failed" || s.State == "cancelled"
}

type grokWebLoginProcess struct {
	status grokWebLoginStatus
	cancel context.CancelFunc
	driver *gptDriver
}

type grokWebLoginManager struct {
	mu  sync.Mutex
	srv *proxyServer
	all map[string]*grokWebLoginProcess
}

func newGrokWebLoginManager(srv *proxyServer) *grokWebLoginManager {
	return &grokWebLoginManager{srv: srv, all: make(map[string]*grokWebLoginProcess)}
}

func (m *grokWebLoginManager) hasRunningLocked() bool {
	for _, p := range m.all {
		if p != nil && !p.status.done() {
			return true
		}
	}
	return false
}

func (m *grokWebLoginManager) running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.hasRunningLocked()
}

func (m *grokWebLoginManager) StartOutlookAccount(ctx context.Context, accountID int64) (grokWebLoginStatus, error) {
	email, password, err := m.srv.store.GetOutlookCredentials(ctx, accountID)
	if err != nil {
		return grokWebLoginStatus{}, err
	}
	email = strings.TrimSpace(email)
	password = strings.TrimSpace(password)
	if email == "" {
		return grokWebLoginStatus{}, errors.New("该 Outlook 行没有邮箱")
	}
	if xaiPassword, e := m.srv.store.XAIAccountPasswordByEmail(ctx, email); e == nil && strings.TrimSpace(xaiPassword) != "" {
		// Grok 注册流程会生成独立密码，通常不同于 Outlook 密码。
		// 登录 Grok 时优先使用 XAI 表保存的 Grok 密码，避免拿 Outlook 密码登录失败。
		password = strings.TrimSpace(xaiPassword)
	}
	return m.startEmailPassword(ctx, email, password)
}

func (m *grokWebLoginManager) StartXAIAccount(ctx context.Context, accountID int64) (grokWebLoginStatus, error) {
	account, err := m.srv.store.GetXAIAccount(ctx, accountID)
	if err != nil {
		return grokWebLoginStatus{}, err
	}
	email := strings.TrimSpace(account.Email)
	if email == "" {
		email = strings.TrimSpace(account.AccountID)
	}
	password := strings.TrimSpace(account.Password)
	if password == "" && account.Email != "" {
		if xaiPassword, e := m.srv.store.XAIAccountPasswordByEmail(ctx, account.Email); e == nil {
			password = strings.TrimSpace(xaiPassword)
		}
	}
	if email == "" {
		return grokWebLoginStatus{}, errors.New("该 XAI 行没有邮箱")
	}
	return m.startEmailPassword(ctx, email, password)
}

func (m *grokWebLoginManager) startEmailPassword(ctx context.Context, email, password string) (grokWebLoginStatus, error) {
	email = strings.TrimSpace(email)
	password = strings.TrimSpace(password)
	if email == "" {
		return grokWebLoginStatus{}, errors.New("缺少 Grok 邮箱")
	}
	if password == "" {
		return grokWebLoginStatus{}, errors.New("该账号没有保存 Grok 密码，请先在 XAI 账号里补充密码")
	}
	m.mu.Lock()
	if m.hasRunningLocked() || (m.srv.gptLogins != nil && m.srv.gptLogins.hasRunning()) || (m.srv.gptSignups != nil && m.srv.gptSignups.running()) || (m.srv.grokSignups != nil && m.srv.grokSignups.running()) {
		m.mu.Unlock()
		return grokWebLoginStatus{}, errStartConflict
	}
	id, err := randomGrokWebLoginID()
	if err != nil {
		m.mu.Unlock()
		return grokWebLoginStatus{}, err
	}
	runCtx, cancel := context.WithCancel(context.WithValue(context.Background(), scopedProxyContextKey{}, true))
	proc := &grokWebLoginProcess{status: grokWebLoginStatus{ID: id, Email: email, State: "running", Message: "启动 Grok OAuth 登录…", StartedAt: time.Now()}, cancel: cancel}
	m.all[id] = proc
	status := proc.status
	m.mu.Unlock()
	go m.run(runCtx, id, email, password)
	return status, nil
}

func randomGrokWebLoginID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (m *grokWebLoginManager) set(id, state, message, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.all[id]
	if p == nil || p.status.done() {
		return
	}
	p.status.State = state
	p.status.Message = message
	p.status.Error = errMsg
	if state == "completed" || state == "failed" || state == "cancelled" {
		p.status.CompletedAt = time.Now()
	}
}

func (m *grokWebLoginManager) note(id, message string) { m.set(id, "running", message, "") }

func (m *grokWebLoginManager) attachBridge(id string, st grokLoginStatus) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.all[id]
	if p == nil || p.status.done() {
		return
	}
	p.status.BridgeID = st.ID
	p.status.AuthURL = st.AuthURL
	p.status.Message = "已获取 Grok OAuth 链接，启动隔离 Chrome…"
}

func (m *grokWebLoginManager) attachDriver(id string, d *gptDriver) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.all[id]; p != nil {
		p.driver = d
	}
}

func (m *grokWebLoginManager) Status(id string) (grokWebLoginStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.all[id]
	if p == nil {
		return grokWebLoginStatus{}, false
	}
	return p.status, true
}

func (m *grokWebLoginManager) Cancel(id string) error {
	m.mu.Lock()
	p := m.all[id]
	if p == nil {
		m.mu.Unlock()
		return errors.New("grok login not found")
	}
	if p.status.done() {
		m.mu.Unlock()
		return nil
	}
	p.status.State = "cancelled"
	p.status.Message = "已取消"
	p.status.CompletedAt = time.Now()
	bridgeID := p.status.BridgeID
	cancel := p.cancel
	driver := p.driver
	m.mu.Unlock()
	if bridgeID != "" {
		_ = m.srv.grokLogins.Cancel(bridgeID)
	}
	if cancel != nil {
		cancel()
	}
	if driver != nil {
		driver.Close()
	}
	return nil
}

func (m *grokWebLoginManager) Close() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.all))
	for id, p := range m.all {
		if p != nil && !p.status.done() {
			ids = append(ids, id)
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		_ = m.Cancel(id)
	}
}

func (m *grokWebLoginManager) run(ctx context.Context, id, email, password string) {
	defer func() {
		m.mu.Lock()
		if p := m.all[id]; p != nil {
			p.driver = nil
		}
		m.mu.Unlock()
	}()
	// 先确保 XAI 表里有同邮箱占位行或把真实行密码补上；OAuth 成功后 UpsertXAIAccount 会复用占位并保留密码。
	if err := m.srv.store.EnsureXAIAccountPasswordPlaceholder(context.Background(), email, password); err != nil {
		m.set(id, "failed", "", "准备 XAI 账号占位失败: "+err.Error())
		return
	}
	bridge, err := m.srv.grokLogins.Start(email)
	if err != nil {
		m.set(id, "failed", "", "启动 Grok Bridge 登录失败: "+err.Error())
		return
	}
	m.attachBridge(id, bridge)
	d, err := newGPTDriver(ctx, bridge.AuthURL)
	if err != nil {
		_ = m.srv.grokLogins.Cancel(bridge.ID)
		m.set(id, "failed", "", "启动隔离 Chrome 失败: "+err.Error())
		return
	}
	m.attachDriver(id, d)
	defer d.Close()

	m.note(id, "隔离 Chrome 已打开，自动填写 xAI 邮箱登录…")
	autoErr := m.driveXAI(ctx, id, d, bridge, email, password)
	if autoErr != nil {
		_ = m.srv.grokLogins.Cancel(bridge.ID)
		m.set(id, "failed", "", autoErr.Error())
		return
	}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			_ = m.srv.grokLogins.Cancel(bridge.ID)
			return
		}
		st, ok := m.srv.grokLogins.Status(bridge.ID)
		if !ok {
			m.set(id, "failed", "", "Grok Bridge 登录任务丢失")
			return
		}
		if st.State == "completed" {
			_ = m.srv.store.MarkOutlookRegisteredGrokByEmail(context.Background(), email)
			m.set(id, "completed", "Grok 登录完成，账号已写入 XAI", "")
			return
		}
		if st.State == "failed" || st.State == "cancelled" {
			m.set(id, st.State, st.Error, st.Error)
			return
		}
		m.note(id, "等待本地 callback 接收 Grok 授权结果…")
		sleepCtx(ctx, 1*time.Second)
	}
	m.set(id, "failed", "", "等待 Grok callback 完成超时")
}

type grokPageState struct {
	URL                 string `json:"url"`
	Title               string `json:"title"`
	Text                string `json:"text"`
	Ready               string `json:"ready"`
	HasEmailChoice      bool   `json:"hasEmailChoice"`
	HasEmailInput       bool   `json:"hasEmailInput"`
	EmailValue          string `json:"emailValue"`
	HasPasswordInput    bool   `json:"hasPasswordInput"`
	PasswordValueLength int    `json:"passwordValueLength"`
	HasSubmit           bool   `json:"hasSubmit"`
	HasTurnstile        bool   `json:"hasTurnstile"`
	TurnstileValue      string `json:"turnstileValue"`
	HasConsentForm      bool   `json:"hasConsentForm"`
	ConsentButtonCount  int    `json:"consentButtonCount"`
	HasConsentAllow     bool   `json:"hasConsentAllow"`
	ConsentClientID     string `json:"consentClientID"`
}

const grokEmailLoginButtonExpr = `(()=>{
  const vis=e=>{if(!e)return false;const r=e.getBoundingClientRect(),cs=getComputedStyle(e);return r.width>1&&r.height>1&&cs.display!=='none'&&cs.visibility!=='hidden'&&cs.pointerEvents!=='none'};
  const text=e=>String(e?.innerText||e?.textContent||e?.getAttribute?.('aria-label')||'').replace(/\s+/g,' ').trim();
  const candidates=[...document.querySelectorAll('button,a,[role="button"]')].filter(e=>!e.disabled&&vis(e));
  return candidates.find(e=>e.matches('button[data-testid="continue-with-email"]'))
    || candidates.find(e=>/(使用)?邮箱登录|email login|login with email|continue with email|sign in with email/i.test(text(e)));
})()`

const grokEmailInputExpr = `document.querySelector('input[data-testid="email"],input[name="email"][type="email"],input[type="email"],input[autocomplete="email"]')`
const grokPasswordInputExpr = `document.querySelector('input[data-testid="password"],input[name="password"][type="password"],input[type="password"],input[autocomplete="current-password"]')`
const grokSubmitButtonExpr = `(()=>{
  const vis=e=>{if(!e)return false;const r=e.getBoundingClientRect(),cs=getComputedStyle(e);return r.width>1&&r.height>1&&cs.display!=='none'&&cs.visibility!=='hidden'&&cs.pointerEvents!=='none'};
  const text=e=>String(e?.innerText||e?.textContent||e?.getAttribute?.('aria-label')||'').replace(/\s+/g,' ').trim();
  const form=document.querySelector('form');
  const root=form||document;
  const candidates=[...root.querySelectorAll('button,input[type=submit],input[type=button],[role="button"]')].filter(e=>!e.disabled&&vis(e));
  return candidates.find(e=>e.matches('button[data-testid="sign-in-submit"]'))
    || candidates.find(e=>/登录|继续|下一步|sign in|log in|continue|next|submit/i.test(text(e)))
    || candidates[candidates.length-1];
})()`

const grokPageStateJS = `(()=>{
  const vis=e=>{if(!e)return false;const r=e.getBoundingClientRect(),cs=getComputedStyle(e);return r.width>1&&r.height>1&&cs.display!=='none'&&cs.visibility!=='hidden'&&cs.pointerEvents!=='none'};
  const val=s=>document.querySelector(s)?.value||'';
  const text=e=>String(e?.innerText||e?.textContent||e?.getAttribute?.('aria-label')||'').replace(/\s+/g,' ').trim();
  const oauthForm=document.querySelector('form input[name="client_id"]')?.closest('form')||null;
  const consentClientID=document.querySelector('input[name="client_id"]')?.value||new URLSearchParams(location.search).get('client_id')||'';
  const form=document.querySelector('form');
  const clickable=[...document.querySelectorAll('button,a,input[type=submit],input[type=button],[role="button"]')].filter(e=>!e.disabled&&vis(e));
  const formButtons=oauthForm?[...oauthForm.querySelectorAll('button,input[type=submit],input[type=button],[role="button"]')].filter(b=>!b.disabled&&vis(b)):[];
  const consentButtons=(oauthForm?[...oauthForm.querySelectorAll('button,input[type=submit],input[type=button],[role="button"]')]:clickable).filter(e=>!e.disabled&&vis(e));
  const consentAllow=clickable.find(e=>/允许|allow|authorize|continue|同意|继续/i.test(text(e)));
  const emailChoice=clickable.find(e=>e.matches('button[data-testid="continue-with-email"]'))||clickable.find(e=>/(使用)?邮箱登录|email login|login with email|continue with email|sign in with email/i.test(text(e)));
  const emailInput=document.querySelector('input[data-testid="email"],input[name="email"][type="email"],input[type="email"],input[autocomplete="email"]');
  const passwordInput=document.querySelector('input[data-testid="password"],input[name="password"][type="password"],input[type="password"],input[autocomplete="current-password"]');
  const submitButton=document.querySelector('button[data-testid="sign-in-submit"],form button[type="submit"],form input[type="submit"]')
    || [...(form||document).querySelectorAll('button,input[type=submit],input[type=button],[role="button"]')].filter(e=>!e.disabled&&vis(e)).find(e=>/登录|继续|下一步|sign in|log in|continue|next|submit/i.test(text(e)));
  return {
    url:location.href,title:document.title,ready:document.readyState,text:String(document.body?.innerText||'').replace(/\s+/g,' ').trim().slice(0,1000),
    hasEmailChoice:!!emailChoice,
    hasEmailInput:!!emailInput,
    emailValue:emailInput?.value||'',
    hasPasswordInput:!!passwordInput,
    passwordValueLength:(passwordInput?.value||'').length,
    hasSubmit:!!submitButton,
    hasTurnstile:!!document.querySelector('input[name="cf-turnstile-response"],iframe[src*="challenges.cloudflare.com"],.cf-turnstile'),
    turnstileValue:val('input[name="cf-turnstile-response"]'),
    // xAI 新版授权页可能没有旧版 <form><input name=client_id>，client_id 只在 URL query 里。
    // 只要还停在 /oauth2/consent 且页面上有可点击授权按钮，就必须继续点击「允许」，不能误判成已提交。
    hasConsentForm:!!oauthForm || (location.pathname.toLowerCase()==='/oauth2/consent' && consentButtons.length>0),
    consentClientID:consentClientID,
    consentButtonCount:formButtons.length || consentButtons.length,
    hasConsentAllow:!!consentAllow
  };
})()`

func (m *grokWebLoginManager) grokState(ctx context.Context, d *gptDriver) (grokPageState, error) {
	var st grokPageState
	err := d.chrome.Evaluate(ctx, grokPageStateJS, &st)
	return st, err
}

// grokInvalidCredential 判定 xAI 登录页是否已明确报"邮箱或密码错误"。
// 这类失败改不了(邮箱密码来自库,重试也没用),命中即判失败结束任务,别死等超时。
func grokInvalidCredential(pageText string) bool {
	t := strings.ToLower(pageText)
	markers := []string{
		"错误的邮箱地址或密码",
		"邮箱地址或密码错误",
		"邮箱或密码错误",
		"incorrect email or password",
		"wrong email or password",
		"invalid email or password",
		"email or password is incorrect",
		"email or password you entered is incorrect",
	}
	for _, m := range markers {
		if strings.Contains(t, strings.ToLower(m)) {
			return true
		}
	}
	return false
}

func grokLoginURLPath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u == nil {
		return strings.ToLower(raw)
	}
	return strings.ToLower(u.Path)
}

type grokTurnstileClickPoint struct {
	OK bool    `json:"ok"`
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
}

func (m *grokWebLoginManager) clickXAITurnstile(ctx context.Context, d *gptDriver) bool {
	// Turnstile 有时不会自动出 token，需要点一下 checkbox。checkbox 在跨域 iframe 内、
	// 外层读不到它的精确坐标，但 CF managed 组件布局固定:checkbox 在竖直中心、距左约 30px。
	// 这里优先锁定 CF iframe(而非更宽的外层容器,避免偏移把点击落到 padding 上),
	// 先把它滚进视口,再返回 checkbox 命中点。不按文字匹配。
	var p grokTurnstileClickPoint
	expr := `(()=>{
  const vis=e=>{if(!e)return false;const r=e.getBoundingClientRect(),cs=getComputedStyle(e);return r.width>20&&r.height>20&&cs.display!=='none'&&cs.visibility!=='hidden'&&r.bottom>0&&r.top<innerHeight&&r.right>0&&r.left<innerWidth};
  // 优先真正的 CF iframe;拿不到再退回 .cf-turnstile/[data-sitekey] 容器。
  let e=[...document.querySelectorAll('iframe[src*="challenges.cloudflare.com"],iframe[src*="turnstile"]')].filter(vis)
        .sort((a,b)=>{const ra=a.getBoundingClientRect(),rb=b.getBoundingClientRect();return (rb.width*rb.height)-(ra.width*ra.height)})[0];
  if(!e){e=[...document.querySelectorAll('.cf-turnstile,[data-sitekey]')].filter(vis)
        .sort((a,b)=>{const ra=a.getBoundingClientRect(),rb=b.getBoundingClientRect();return (rb.width*rb.height)-(ra.width*ra.height)})[0];}
  if(!e)return {ok:false};
  e.scrollIntoView({block:'center',inline:'center'});
  const r=e.getBoundingClientRect();
  // checkbox 命中点:距容器左边 ~30px(限制在容器宽度内),竖直居中。
  const x=r.left+Math.max(24,Math.min(34,r.width*0.5));
  const y=r.top+r.height/2;
  return {ok:true,x:x,y:y};
})()`
	if err := d.chrome.Evaluate(ctx, expr, &p); err != nil || !p.OK {
		return false
	}
	// 先把指针从组件左上方一点真人式挪到 checkbox,再点击,帮助通过 CF 的指针轨迹检测。
	d.chrome.MouseApproach(ctx, p.X-120, p.Y-40, p.X, p.Y)
	sleepCtx(ctx, 60*time.Millisecond)
	return d.chrome.MouseClick(ctx, p.X, p.Y) == nil
}

func (m *grokWebLoginManager) fillXAIInput(ctx context.Context, d *gptDriver, findExpr, value string) bool {
	quoted, _ := json.Marshal(value)
	expr := fmt.Sprintf(`(()=>{const e=%s;if(!e)return false;e.scrollIntoView({block:'center',inline:'center'});const setter=Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,'value')?.set;if(setter){setter.call(e,%s)}else{e.value=%s}e.dispatchEvent(new Event('input',{bubbles:true}));e.dispatchEvent(new Event('change',{bubbles:true}));e.focus();return e.value===%s;})()`, findExpr, string(quoted), string(quoted), string(quoted))
	var ok bool
	if err := d.chrome.Evaluate(ctx, expr, &ok); err == nil && ok {
		return true
	}
	// 兜底再用可信键盘事件。xAI 当前 React 表单接受原生 setter，优先 setter
	// 可避免 CDP Meta+A 偶尔未清空导致密码被拼接。
	return d.reactFill(ctx, findExpr, value)
}

func (m *grokWebLoginManager) clickXAIConsentAllow(ctx context.Context, d *gptDriver) bool {
	// 优先按文字匹配（允许/Allow/Authorize/同意/继续等），其次用 DOM 结构兜底。
	findAllow := `(()=>{
  const vis=e=>{if(!e)return false;const r=e.getBoundingClientRect(),cs=getComputedStyle(e);return r.width>20&&r.height>20&&cs.display!=='none'&&cs.visibility!=='hidden'&&cs.pointerEvents!=='none'&&r.bottom>0&&r.top<innerHeight&&r.right>0&&r.left<innerWidth};
  const rect=e=>{const r=e.getBoundingClientRect();return {x:r.left+r.width/2,y:r.top+r.height/2,left:r.left,top:r.top,right:r.right,bottom:r.bottom,w:r.width,h:r.height}};
  const text=e=>String(e?.innerText||e?.textContent||e?.getAttribute?.('aria-label')||'').replace(/\s+/g,' ').trim();

  // 1. 文字匹配优先
  const textCandidates=[...document.querySelectorAll('button,input[type=submit],input[type=button],[role="button"]')]
    .filter(vis)
    .filter(e => !e.closest('#onetrust-consent-sdk') && !e.id?.includes('onetrust'))
    .filter(e => /^(允许|allow|authorize|同意|继续|accept)$/i.test(text(e)) || /(允许|allow|authorize|同意)/i.test(text(e)));
  if(textCandidates.length>0) return textCandidates[0];

  // 2. 结构兜底
  const all=[...document.querySelectorAll('button,input[type=submit],input[type=button],[role="button"]')]
    .filter(vis)
    .filter(e => !e.closest('#onetrust-consent-sdk') && !e.id?.includes('onetrust'))
    .map(e=>({e,...rect(e),cs:getComputedStyle(e)}))
    .filter(o=>o.w>=50 && o.h>=28)
    .filter(o=>o.y>innerHeight*0.45)
    .filter(o=>o.x>innerWidth*0.20 && o.x<innerWidth*0.80)
    .filter(o=>o.y<innerHeight*0.92);
  if(!all.length) return null;
  all.sort((a,b)=> (b.y-a.y) || (b.x-a.x));
  const bottomY=all[0].y;
  const row=all.filter(o=>Math.abs(o.y-bottomY)<80).sort((a,b)=>a.x-b.x);
  if(row.length>=2) return row[row.length-1].e;
  row.sort((a,b)=>{
    const darkA = colorDarkness(a.cs.backgroundColor);
    const darkB = colorDarkness(b.cs.backgroundColor);
    return (darkB-darkA) || (b.x-a.x);
  });
  return row[0]?.e || null;
  function colorDarkness(c){const m=String(c||'').match(/rgba?\((\d+),\s*(\d+),\s*(\d+)/);if(!m)return 0;return 255-((+m[1])+(+m[2])+(+m[3]))/3;}
})()`
	// 只做坐标定位 + CDP 真·鼠标点击；不做任何 DOM 操作(DOM 仅用于读状态/找坐标)。
	return d.mouseClickFind(ctx, findAllow)
}

func (m *grokWebLoginManager) driveXAI(ctx context.Context, id string, d *gptDriver, bridge grokLoginStatus, email, password string) error {
	deadline := time.Now().Add(8 * time.Minute)
	lastConsentClickAt := time.Time{}
	consentClicks := 0
	lastAccountAt := time.Time{}
	lastPasswordClick := time.Time{}
	turnstileSeenAt := time.Time{}
	lastTurnstileClick := time.Time{}
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !d.Alive() {
			return errors.New("隔离 Chrome 已关闭")
		}
		if bst, ok := m.srv.grokLogins.Status(bridge.ID); ok {
			if bst.State == "completed" {
				return nil
			}
			if bst.State == "failed" || bst.State == "cancelled" {
				return fmt.Errorf("Grok Bridge 登录%s: %s", bst.State, bst.Error)
			}
		}
		st, err := m.grokState(ctx, d)
		if err != nil {
			m.note(id, "读取 xAI 页面状态失败，等待重试…")
			sleepCtx(ctx, time.Second)
			continue
		}
		lowPath := grokLoginURLPath(st.URL)
		// 登录页明确报"邮箱或密码错误"就是死账号,立即判失败结束,不再重试/等超时。
		if strings.Contains(lowPath, "/sign-in") && grokInvalidCredential(st.Text) {
			return errors.New("邮箱或密码错误(登录页报错)")
		}
		switch {
		case lowPath == "/oauth2/consent" && st.HasConsentForm:
			if st.ConsentClientID != "" && st.ConsentClientID != "b1a00492-073a-47ea-816f-4c329264a828" {
				return fmt.Errorf("OAuth client_id 异常: %s", st.ConsentClientID)
			}
			// 只要还停在授权表单,就每隔 ~3s 用真·鼠标重点一次「允许」,直到页面跳走。
			// 坐标合成点击偶发只让按钮聚焦却没触发提交,单次点击不可信,必须靠"仍在表单则重试"兜底。
			if consentClicks == 0 || time.Since(lastConsentClickAt) > 3*time.Second {
				if consentClicks == 0 {
					m.note(id, "已到 Grok 授权页，点击允许…")
				} else {
					m.note(id, fmt.Sprintf("授权页仍在，重点一次「允许」(第 %d 次)…", consentClicks+1))
				}
				if m.clickXAIConsentAllow(ctx, d) {
					consentClicks++
					lastConsentClickAt = time.Now()
				} else {
					m.note(id, "等待授权页允许按钮可用…")
				}
				sleepCtx(ctx, 1500*time.Millisecond)
			} else {
				m.note(id, "已点击允许，等待授权提交生效…")
				sleepCtx(ctx, 700*time.Millisecond)
			}
		case lowPath == "/oauth2/consent" && !st.HasConsentForm:
			m.note(id, "授权页面已提交，等待本地 callback…")
			sleepCtx(ctx, time.Second)
		case strings.Contains(lowPath, "/account"):
			if lastAccountAt.IsZero() {
				lastAccountAt = time.Now()
			}
			if time.Since(lastAccountAt) > 5*time.Second {
				m.note(id, "xAI 已登录，重新打开 OAuth 链接进入授权页…")
				_ = d.navigate(ctx, bridge.AuthURL)
				lastAccountAt = time.Now()
			} else {
				m.note(id, "xAI 登录成功，等待跳转授权页…")
				sleepCtx(ctx, time.Second)
			}
		case strings.Contains(lowPath, "/sign-in"):
			lastAccountAt = time.Time{}
			if st.HasEmailChoice && !st.HasEmailInput {
				m.note(id, "选择邮箱登录方式…")
				if !d.mouseClickFind(ctx, grokEmailLoginButtonExpr) {
					return errors.New("找不到邮箱登录按钮")
				}
				sleepCtx(ctx, time.Second)
				continue
			}
			if st.HasEmailInput && !st.HasPasswordInput {
				if strings.TrimSpace(st.EmailValue) != email {
					m.note(id, "填写 xAI 邮箱…")
					if !m.fillXAIInput(ctx, d, grokEmailInputExpr, email) {
						return errors.New("找不到邮箱输入框 data-testid=email")
					}
				}
				m.note(id, "提交邮箱，进入密码页…")
				if !d.mouseClickFind(ctx, grokSubmitButtonExpr) {
					d.pressEnter(ctx)
				}
				sleepCtx(ctx, 1500*time.Millisecond)
				continue
			}
			if st.HasPasswordInput {
				if st.PasswordValueLength == 0 {
					m.note(id, "填写 xAI 密码…")
					if !m.fillXAIInput(ctx, d, grokPasswordInputExpr, password) {
						return errors.New("找不到密码输入框 data-testid=password")
					}
					lastPasswordClick = time.Time{}
					turnstileSeenAt = time.Time{}
					lastTurnstileClick = time.Time{}
					sleepCtx(ctx, 800*time.Millisecond)
					continue
				}
				if st.HasTurnstile && strings.TrimSpace(st.TurnstileValue) == "" {
					if turnstileSeenAt.IsZero() {
						turnstileSeenAt = time.Now()
						m.note(id, "等待 Cloudflare Turnstile 加载并自动通过…")
						sleepCtx(ctx, 1200*time.Millisecond)
						continue
					}
					if time.Since(turnstileSeenAt) < 3500*time.Millisecond {
						m.note(id, "等待 Cloudflare Turnstile 自动通过…")
						sleepCtx(ctx, 1200*time.Millisecond)
						continue
					}
					// 如果等了 15 秒还卡在 turnstile，先尝试提交一次密码（很多情况下验证已就绪只是未同步至隐藏框）
					if time.Since(turnstileSeenAt) > 15*time.Second && (lastPasswordClick.IsZero() || time.Since(lastPasswordClick) > 10*time.Second) {
						m.note(id, "Turnstile 耗时较长，尝试直接提交密码…")
						if !d.mouseClickFind(ctx, grokSubmitButtonExpr) {
							d.pressEnter(ctx)
						}
						lastPasswordClick = time.Now()
						sleepCtx(ctx, 1500*time.Millisecond)
						continue
					}
					if lastTurnstileClick.IsZero() || time.Since(lastTurnstileClick) > 6*time.Second {
						m.note(id, "Cloudflare 未自动通过，点击 Turnstile 验证框…")
						if m.clickXAITurnstile(ctx, d) {
							lastTurnstileClick = time.Now()
							sleepCtx(ctx, 1800*time.Millisecond)
						} else {
							sleepCtx(ctx, 1200*time.Millisecond)
						}
					} else {
						m.note(id, "已点击 Cloudflare Turnstile，等待验证结果…")
						sleepCtx(ctx, 1200*time.Millisecond)
					}
					continue
				}
				turnstileSeenAt = time.Time{}
				lastTurnstileClick = time.Time{}
				if lastPasswordClick.IsZero() || time.Since(lastPasswordClick) > 8*time.Second {
					m.note(id, "提交 xAI 密码登录…")
					if !d.mouseClickFind(ctx, grokSubmitButtonExpr) {
						d.pressEnter(ctx)
					}
					lastPasswordClick = time.Now()
				}
				sleepCtx(ctx, 1500*time.Millisecond)
				continue
			}
			m.note(id, "等待 xAI 登录页加载…")
			sleepCtx(ctx, time.Second)
		default:
			m.note(id, "等待 xAI OAuth 跳转…")
			sleepCtx(ctx, time.Second)
		}
	}
	return errors.New("xAI/Grok 登录自动化超时")
}

func (m *grokWebLoginManager) handleStart(w http.ResponseWriter, r *http.Request) {
	accountID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || accountID <= 0 {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	st, err := m.StartOutlookAccount(r.Context(), accountID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		if errors.Is(err, errStartConflict) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, st, nil)
}

func (m *grokWebLoginManager) handleStartXAI(w http.ResponseWriter, r *http.Request) {
	accountID, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || accountID <= 0 {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	st, err := m.StartXAIAccount(r.Context(), accountID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		if errors.Is(err, errStartConflict) {
			http.Error(w, err.Error(), http.StatusConflict)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, st, nil)
}

func (m *grokWebLoginManager) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, ok := m.Status(chi.URLParam(r, "id"))
	if !ok {
		http.Error(w, "grok login not found", http.StatusNotFound)
		return
	}
	writeJSON(w, st, nil)
}

func (m *grokWebLoginManager) handleCancel(w http.ResponseWriter, r *http.Request) {
	if err := m.Cancel(chi.URLParam(r, "id")); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

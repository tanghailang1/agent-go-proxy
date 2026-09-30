package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (p *proxyServer) handleGemini(w http.ResponseWriter, r *http.Request) {
	if err := baseTemplate.ExecuteTemplate(w, "gemini", nil); err != nil {
		http.Error(w, err.Error(), 500)
	}
}
func (p *proxyServer) handleAPIGeminiAccounts(w http.ResponseWriter, r *http.Request) {
	a, err := p.store.ListGeminiAccounts(r.Context())
	writeJSON(w, a, err)
}
func (p *proxyServer) handleAPIGeminiAccountRefresh(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", 400)
		return
	}
	_ = p.geminiLogins.RefreshStatus(r.Context(), id)
	a, err := p.store.GetGeminiAccount(r.Context(), id)
	if err == nil {
		a.AuthJSON = ""
	}
	writeJSON(w, a, err)
}
func (p *proxyServer) startGeminiRefreshAllQuota(ctx context.Context) (int, bool, error) {
	accounts, err := p.store.ListGeminiAccounts(ctx)
	if err != nil {
		return 0, false, err
	}
	ids := []int64{}
	labels := map[int64]string{}
	for _, a := range accounts {
		ids = append(ids, a.ID)
		labels[a.ID] = firstNonEmpty(a.Name, a.Email, a.AccountID)
	}
	total, started := startBatchRefresh(p.geminiJob, ids, openaiQuotaRefreshConcurrency, 60*time.Second, func(ctx context.Context, id int64) error {
		if err := p.geminiLogins.RefreshStatus(ctx, id); err != nil {
			return fmt.Errorf("%s：%w", orDefaultStr(labels[id], "?"), err)
		}
		return nil
	})
	return total, started, nil
}
func (p *proxyServer) handleAPIGeminiRefreshAllQuota(w http.ResponseWriter, r *http.Request) {
	total, started, err := p.startGeminiRefreshAllQuota(r.Context())
	if err != nil {
		writeJSON(w, nil, err)
		return
	}
	if !started {
		http.Error(w, "已有刷新任务在进行中", 409)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "total": total}, nil)
}
func (p *proxyServer) handleAPIGeminiRefreshAllQuotaStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, p.geminiJob.snapshot(), nil)
}
func (p *proxyServer) handleAPIGeminiAccountModels(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", 400)
		return
	}
	if err := p.geminiLogins.RefreshModels(r.Context(), id); err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	a, err := p.store.GetGeminiAccount(r.Context(), id)
	if err == nil {
		a.AuthJSON = ""
	}
	writeJSON(w, a, err)
}

func (p *proxyServer) handleAPIGeminiAccountSettings(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", 400)
		return
	}
	var in struct {
		SelectedModel string `json:"selected_model"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad json", 400)
		return
	}
	if err := p.store.UpdateGeminiAccountSettings(r.Context(), id, in.SelectedModel); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPIGeminiAccountDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", 400)
		return
	}
	if err := p.store.DeleteGeminiAccount(r.Context(), id); err != nil {
		http.Error(w, err.Error(), 404)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}
func (p *proxyServer) handleAPIGeminiAccountAvailableToggle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", 400)
		return
	}
	v, err := p.store.ToggleGeminiAccountAvailable(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), 404)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "available": v}, nil)
}
func (p *proxyServer) handleAPIGeminiLoginStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad json", 400)
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	st, err := p.geminiLogins.Start(in.Name)
	if err != nil {
		http.Error(w, err.Error(), 502)
		return
	}
	writeJSON(w, st, nil)
}
func (p *proxyServer) handleAPIGeminiLoginStatus(w http.ResponseWriter, r *http.Request) {
	st, ok := p.geminiLogins.Status(chi.URLParam(r, "id"))
	if !ok {
		http.Error(w, "login not found", 404)
		return
	}
	writeJSON(w, st, nil)
}
func (p *proxyServer) handleAPIGeminiLoginCancel(w http.ResponseWriter, r *http.Request) {
	if err := p.geminiLogins.Cancel(chi.URLParam(r, "id")); err != nil {
		http.Error(w, err.Error(), 404)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

const geminiHTML = `
{{define "gemini"}}
<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>AGENT-GO-PROXY</title>
  <link rel="icon" type="image/svg+xml" href="/assets/favicon.svg?v=20260912">
  <link rel="icon" type="image/png" sizes="32x32" href="/assets/favicon-32.png?v=20260912">
  <link rel="icon" type="image/png" sizes="16x16" href="/assets/favicon-16.png?v=20260912">
  <link rel="icon" type="image/png" href="/assets/favicon.png?v=20260912">
  <link rel="shortcut icon" href="/favicon.ico?v=20260912"><style>
:root{--bg:#f6f7fb;--panel:#fff;--line:#dfe5ee;--text:#20242c;--muted:#6f7787;--blue:#2f6fed;--red:#c94040;--green:#139a55}*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,"PingFang SC","Microsoft YaHei",sans-serif}.app{display:flex;min-height:100vh}
.sidebar{width:fit-content;min-width:220px;flex-shrink:0;background:#fff;border-right:1px solid var(--line);padding:20px 14px;position:sticky;top:0;align-self:flex-start;height:100vh;transition:width .16s ease,padding .16s ease}
.sidebar .brand-row,.brand-row{display:flex;align-items:center;justify-content:space-between;gap:8px;padding:4px 0 16px 2px}
.sidebar .brand,.brand{display:flex;align-items:center;gap:7px;text-decoration:none;flex-shrink:0}
.brand-logo{width:22px;height:22px;border-radius:6px;background:linear-gradient(135deg,#2563eb,#7c3aed);display:inline-flex;align-items:center;justify-content:center;box-shadow:0 2px 5px rgba(37,99,235,.25);flex-shrink:0}
.brand-logo svg{width:13px;height:13px;display:block}
.brand-text{font-size:12.5px;font-weight:800;color:#0f172a;letter-spacing:.04em;white-space:nowrap;font-family:ui-sans-serif,system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Inter","Helvetica Neue",sans-serif;flex-shrink:0}
.brand-sub{color:#2563eb;font-weight:850}
.sidebar-toggle{width:26px;height:26px;padding:0;border-radius:6px;border:1px solid var(--line);background:#fff;color:#667284;font-size:15px;font-weight:700;cursor:pointer;flex-shrink:0;display:inline-flex;align-items:center;justify-content:center}
.app.sidebar-collapsed .sidebar{width:58px !important;min-width:58px;max-width:58px;padding-left:10px;padding-right:10px}.app.sidebar-collapsed .brand{display:none}.app.sidebar-collapsed .nav-text,.app.sidebar-collapsed .nav-prio{display:none}.app.sidebar-collapsed .nav-item{padding:9px 0;justify-content:center}.app.sidebar-collapsed .sidebar-toggle{transform:rotate(180deg)}
.nav-item{display:flex;align-items:center;gap:10px;padding:9px 12px;border-radius:8px;color:var(--text);font-weight:500;margin-bottom:4px;text-decoration:none;transition:background .15s}
.nav-item:hover{background:#eef2fa}
.nav-item.active{background:#eaf1ff;color:var(--blue);font-weight:600}
.nav-icon{display:inline-flex;align-items:center;justify-content:center;width:18px;height:18px;flex-shrink:0}
.nav-icon svg{width:100%;height:100%;display:block}
.nav-text{flex:1;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.nav-prio{display:inline-flex;align-items:center;justify-content:center;min-width:16px;height:16px;padding:0 4px;font-size:10px;line-height:1;margin-left:auto;border-radius:999px;background:#eef1f6;color:#6b7280;font-weight:700}
.nav-item.active .nav-prio{background:#dbe8ff;color:var(--blue)}
.page{flex:1;min-width:0;padding:22px 28px 56px}.top{display:flex;align-items:center;gap:16px}.top h1{font-size:18px;margin:0;flex:1;display:flex;align-items:center;gap:10px}.count{color:var(--muted)}
.count-badge{margin-left:0;font-size:12.5px;font-weight:600;color:var(--muted);background:#eef1f6;border-radius:999px;padding:3px 9px;vertical-align:baseline;display:inline-flex;align-items:center}
.count-badge .cnt-ok{color:var(--green)}.count-badge .cnt-bad{color:var(--red)}.count-badge .cnt-sep{color:#c2c8d4;margin:0 6px}
button{height:42px;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;font:inherit;cursor:pointer}.btn-primary{background:var(--blue);border-color:var(--blue);color:#fff;font-weight:600}.notice{margin-top:12px;color:var(--muted)}.login-box{display:none;margin-top:18px;padding:18px 22px;border:1px solid var(--line);border-radius:8px;background:#f8fbff}.login-box.show{display:block}.login-url{display:block;margin-top:8px;color:var(--blue);word-break:break-all}.small{font-size:12px;color:var(--muted)}.panel{margin-top:18px;background:#fff;border:1px solid var(--line);border-radius:8px;overflow-x:auto}table{width:100%;min-width:1380px;border-collapse:collapse}th,td{padding:14px 18px;border-bottom:1px solid var(--line);text-align:left;white-space:nowrap;vertical-align:middle}th{font-size:12px;color:#606a7a;background:#fbfcfe}tbody tr:hover{background:#fafcff}.email-link{color:var(--blue);text-decoration:none;font-weight:600}.email-link:hover{text-decoration:underline;color:#1e52b7}.empty{padding:28px;color:var(--muted);text-align:center}.mini-btn,.stat-link{height:32px}.stat-link{display:inline-flex;align-items:center;justify-content:center;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;color:var(--text);text-decoration:none}.delete-btn{height:32px;color:var(--red);border-color:#f0b3b3;background:#fff6f6}.token-ok{color:#2f855a}.token-warn{color:#b7791f}.token-bad{color:var(--red);font-weight:600}.actions{display:grid;grid-template-columns:1fr 1fr;gap:6px}.err{color:var(--red)}.model-list{max-width:260px;white-space:normal}.model-list select{width:230px;height:34px;border:1px solid var(--line);border-radius:7px;padding:0 10px;background:#fff}.quota-cell{min-width:460px;max-width:560px;white-space:normal}.quota-groups{display:grid;grid-template-columns:1fr 1fr;gap:10px}.quota-group{border:1px solid var(--line);border-radius:8px;background:#fbfcfe;padding:10px 12px}.quota-title{font-weight:700;margin-bottom:7px}.quota-row{display:grid;grid-template-columns:minmax(72px,1fr) 48px 72px;align-items:center;gap:8px;margin-top:6px}.quota-name{font-size:12px;color:var(--muted);overflow:hidden;text-overflow:ellipsis}.quota-pct{font-weight:700;text-align:right}.quota-bar{display:block;height:7px;border-radius:999px;background:#e7ebf2;overflow:hidden}.quota-fill{display:block;height:100%;background:var(--green);border-radius:999px}.quota-fill.warn{background:#d99b25}.quota-fill.bad{background:var(--red)}
.quota-link{display:block;text-decoration:none;color:inherit;cursor:pointer}.quota-link:hover .quota-group{border-color:#93c5fd;background:#f0f6ff;transition:all .15s}.quota-link:hover .quota-title{color:var(--blue)}
.account-row{display:inline-flex;align-items:center;gap:6px}.email-text{color:var(--blue);font-weight:600}.copy-email-btn{display:inline-flex;align-items:center;justify-content:center;width:20px;height:20px;min-width:20px;padding:0;margin:0;border-radius:4px;border:1px solid var(--line);background:#fff;color:var(--muted);cursor:pointer;transition:all .15s ease}.copy-email-btn:hover{color:var(--blue);border-color:#93c5fd;background:#eff6ff}.copy-email-btn:active{transform:scale(.92)}.copy-email-btn.copied{color:var(--green);border-color:#86efac;background:#f0fdf4}.copy-email-btn svg{width:12px;height:12px;display:block}
</style></head><body><div class="app"><aside class="sidebar"><div class="brand-row"><div class="brand"><span class="brand-logo"><svg viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2L2 7l10 5 10-5-10-5Z"/><path d="M2 17l10 5 10-5"/><path d="M2 12l10 5 10-5"/></svg></span><span class="brand-text">AGENT<span class="brand-sub">-GO-</span>PROXY</span></div><button class="sidebar-toggle" id="sidebar-toggle" type="button" title="收起/展开侧栏">‹</button></div><nav>
  <a class="nav-item" href="/dashboard"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#4f46e5" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 15l3.5-3.5"/><circle cx="12" cy="15" r="2" fill="#4f46e5"/><path d="M20.2 15a8.2 8.2 0 1 0-16.4 0" fill="#4f46e5" fill-opacity="0.16"/><path d="M4 19h16"/></svg></span><span class="nav-text">仪表盘</span></a>
  <a class="nav-item" href="/api-keys"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#f59e0b" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="7.5" cy="15.5" r="5.5" fill="#f59e0b" fill-opacity="0.16"/><path d="m21 2-9.6 9.6"/><path d="m15.5 7.5 3 3"/></svg></span><span class="nav-text">API Key</span></a>
  <a class="nav-item" href="/chains"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0891b2" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><line x1="8" x2="16" y1="12" y2="12"/></svg></span><span class="nav-text">链式代理</span></a>
  <a class="nav-item" href="/routes"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#7c3aed" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="19" r="3" fill="#7c3aed" fill-opacity="0.16"/><path d="M9 19h8.5a3.5 3.5 0 0 0 0-7h-11a3.5 3.5 0 0 1 0-7H15"/><circle cx="18" cy="5" r="3" fill="#7c3aed" fill-opacity="0.16"/></svg></span><span class="nav-text">路由</span></a>
  <a class="nav-item" href="/openai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#10a37f"><path fill-rule="evenodd" clip-rule="evenodd" d="M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.8956zm16.0993 3.8558L12.5973 8.3829l2.02-1.1638a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.4018-.6813zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.407 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z"/></svg></span><span class="nav-text">GPT</span></a>
  <a class="nav-item" href="/xai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#000"><path d="M18.244 2.25h3.308l-7.227 8.26 8.502 11.24H16.17l-5.214-6.817L4.99 21.75H1.68l7.73-8.835L1.254 2.25H8.08l4.713 6.231zm-1.161 17.52h1.833L7.084 4.126H5.117z"/></svg></span><span class="nav-text">XAI</span></a>
  <a class="nav-item active" href="/gemini"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none"><defs><linearGradient id="geminiNavGrad" x1="0%" y1="0%" x2="100%" y2="100%"><stop offset="0%" stop-color="#1ba1e3"/><stop offset="45%" stop-color="#5b7cf6"/><stop offset="100%" stop-color="#9b51e0"/></linearGradient></defs><path fill="url(#geminiNavGrad)" d="M10.5 22C10.5 15.65 5.35 10.5-1 10.5C5.35 10.5 10.5 5.35 10.5-1C10.5 5.35 15.65 10.5 22 10.5C15.65 10.5 10.5 15.65 10.5 22Z" transform="matrix(0.85 0 0 0.85 2 2)"/><path fill="#5b7cf6" opacity="0.85" d="M19 8C19 5.8 17.2 4 15 4C17.2 4 19 2.2 19 0C19 2.2 20.8 4 23 4C20.8 4 19 5.8 19 8Z" transform="matrix(0.7 0 0 0.7 5.5 0.5)"/></svg></span><span class="nav-text">GEMINI</span></a>
  <a class="nav-item" href="/outlook"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0078d4" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></span><span class="nav-text">OUTLOOK</span></a>
  <a class="nav-item" href="/herosms"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#e056fd" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="14" height="20" x="5" y="2" rx="2" ry="2"/><path d="M12 18h.01"/><path d="M9 7h6"/><path d="M9 11h6"/></svg></span><span class="nav-text">HeroSMS</span></a>
<a class="nav-item" href="/catpool"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3h7l4 4v13a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a3 3 0 0 1 3-3Z" fill="#dbeafe" stroke="#2563eb" stroke-width="1.8"/><path d="M15 3v4h4" stroke="#2563eb" stroke-width="1.8"/><rect x="8" y="11" width="8" height="6" rx="1" fill="#ccfbf1" stroke="#0d9488" stroke-width="1.5"/><path d="M10 13h4M10 15h4" stroke="#0d9488" stroke-width="1.3"/></svg></span><span class="nav-text">CatPool</span></a>
  <a class="nav-item" href="/conversations"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#2563eb" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" fill="#2563eb" fill-opacity="0.16"/><path d="M8 9h8"/><path d="M8 13h5"/></svg></span><span class="nav-text">对话日志</span></a>
</nav>
</nav></aside><main class="page"><div class="top"><h1>GEMINI · Antigravity 账号 <span class="count-badge" id="account-count"></span></h1><button id="login-btn" class="btn-primary">+ 登录 Gemini 账号</button><button id="refresh-all-btn">刷新全部额度</button></div><div class="notice">按 Antigravity OAuth consumer 登录；对话接口走 <code>daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse</code>。</div><div id="login-box" class="login-box"><div id="login-title">等待浏览器登录</div><a id="login-url" class="login-url" target="_blank" rel="noopener"></a><p id="login-status" class="small"></p></div><div class="panel"><table><thead><tr><th>名称</th><th>邮箱</th><th>额度</th><th>Token 过期</th><th>模型</th><th>操作</th><th>Google User ID</th><th>Auth Mode</th><th>创建时间</th></tr></thead><tbody id="account-rows"></tbody></table><div id="empty" class="empty">暂无 Gemini 账号，点击右上角开始登录。</div></div></main></div><script>
const appEl=document.querySelector('.app');if(localStorage.getItem('sidebarCollapsed')==='1')appEl.classList.add('sidebar-collapsed');const stBtn=document.getElementById('sidebar-toggle');if(stBtn)stBtn.addEventListener('click',()=>{appEl.classList.toggle('sidebar-collapsed');localStorage.setItem('sidebarCollapsed',appEl.classList.contains('sidebar-collapsed')?'1':'0')});
function esc(s){return String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))}async function copyText(text){try{if(navigator.clipboard&&navigator.clipboard.writeText){await navigator.clipboard.writeText(text);return true}}catch(_){}try{const ta=document.createElement('textarea');ta.value=text;ta.style.position='fixed';ta.style.opacity='0';document.body.appendChild(ta);ta.select();const ok=document.execCommand('copy');document.body.removeChild(ta);return ok}catch(_){return false}}function fmtTime(v){if(!v)return '-';const d=new Date(v);if(!d||isNaN(d.getTime())||d.getFullYear()<2000)return '-';return d.toLocaleString('zh-CN',{hour12:false})}function modelArray(a){const m=a.models||{};return Array.isArray(m.data)?m.data:(Array.isArray(m.models)?m.models:[])}function modelLabel(id){id=String(id||'');return id.replace(/-/g,' ').replace(/\b\w/g,c=>c.toUpperCase()).replace(/Gpt Oss/i,'GPT-OSS').replace(/Gemini (\d) /,'Gemini $1.').replace(/(Low|Medium|High)$/,' · $1')}function isGeminiInvalid(a){
  if(a.refresh_error)return true;
  if(a.status_error)return true;
  if(a.models_error)return true;
  const at=a.token_expires_at?new Date(a.token_expires_at):null;
  if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return true;
  return at.getTime()<=Date.now();
}
function modelCell(a){const arr=modelArray(a).filter(x=>{const id=String(x.id||x.model||x.name||x||'');return id&&/^(gemini|claude|gpt-oss)/.test(id)&&!/^(chat_|tab_|models\/)/.test(id)});const selected=a.selected_model||'gemini-3.7-flash-medium';const base=['gemini-3.7-flash-medium','gemini-3.7-flash-high','gemini-3.7-flash-low','gemini-3.6-flash-medium','gemini-3.5-flash-low','gemini-3.1-pro-low','claude-sonnet-4-6','claude-opus-4-6-thinking','gpt-oss-120b-medium'];const ids=[];base.concat(arr.map(x=>x.id||x.model||x.name||String(x))).forEach(id=>{id=String(id||'');if(id&&!ids.includes(id))ids.push(id)});const errLine=a.models_error?'<div class="small token-bad" title="'+esc(a.models_error)+'">拉模型失败</div>':'';return '<div class="model-list"><select data-model-setting="'+a.id+'">'+ids.map(id=>'<option value="'+esc(id)+'"'+(id===selected?' selected':'')+'>'+esc(modelLabel(id))+'</option>').join('')+'</select><div class="small">当前：'+esc(modelLabel(selected))+' · '+(arr.length?('共 '+arr.length+' 个'):'默认列表')+'</div>'+errLine+'</div>'}function tokenText(a){if(a.refresh_error)return '<span class="token-bad" title="'+esc(a.refresh_error)+'">需重新登录</span>';const at=a.token_expires_at?new Date(a.token_expires_at):null;if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return '<span class="small">未知</span>';const left=at.getTime()-Date.now();const cls=left<=0?'token-bad':(left<3600000?'token-warn':'token-ok');return '<span class="'+cls+'">'+esc(fmtTime(a.token_expires_at))+'</span>'}function bucketLabel(b){const w=String(b.window||'');if(w==='weekly')return '周额度';if(w==='5h')return '5小时';return b.displayName||b.bucketId||'-'}function pctClass(p){return p<=15?'bad':(p<=40?'warn':'')}function quotaCell(a){if(a.status_error)return '<div class="quota-cell"><span class="token-bad">'+esc(a.status_error)+'</span></div>';const groups=Array.isArray(a.status?.groups)?a.status.groups:[];if(!groups.length)return '<div class="quota-cell"><span class="small">未刷新</span></div>';return '<div class="quota-cell"><div class="quota-groups">'+groups.map(g=>{const buckets=Array.isArray(g.buckets)?g.buckets:[];return '<div class="quota-group"><div class="quota-title">'+esc(g.displayName||'-')+'</div>'+buckets.map(b=>{const pct=Math.max(0,Math.min(100,Math.round(Number(b.remainingFraction||0)*100)));return '<div class="quota-row" title="'+esc(b.description||('reset: '+(b.resetTime||'')))+'"><span class="quota-name">'+esc(bucketLabel(b))+'</span><span class="quota-pct">'+pct+'%</span><span class="quota-bar"><span class="quota-fill '+pctClass(pct)+'" style="width:'+pct+'%"></span></span></div>'}).join('')+'</div>'}).join('')+'</div></div>'}function row(a){const stats='/stats/tokens?dim=gemini_account&id='+a.id+'&name='+encodeURIComponent(a.name||a.email||a.account_id||'');const copyBtn=a.email?'<button type="button" class="copy-email-btn" data-copy-email="'+esc(a.email)+'" title="复制邮箱"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg></button>':'';return '<tr><td>'+esc(a.name||'-')+'</td><td><div class="account-row"><span class="email-text">'+esc(a.email||'-')+'</span>'+copyBtn+'</div></td><td><a class="quota-link" href="'+stats+'" title="点击查看 Token 消耗详情">'+quotaCell(a)+'</a></td><td>'+tokenText(a)+'</td><td>'+modelCell(a)+'</td><td><div class="actions"><a class="stat-link" href="'+stats+'">统计</a><button class="mini-btn" data-refresh="'+a.id+'">额度</button><button class="mini-btn" data-models="'+a.id+'">模型</button><button class="delete-btn" data-delete="'+a.id+'">删除</button></div></td><td>'+esc(a.account_id||'-')+'</td><td>'+esc(a.auth_mode||'-')+'</td><td>'+esc(fmtTime(a.created_at))+'</td></tr>'}async function loadAccounts(){const r=await fetch('/api/gemini/accounts',{cache:'no-store'});if(!r.ok)throw new Error(await r.text());const list=await r.json()||[];document.getElementById('account-rows').innerHTML=list.map(row).join('');document.getElementById('empty').style.display=list.length?'none':'block';const bad=list.filter(isGeminiInvalid).length;const ok=list.length-bad;document.getElementById('account-count').innerHTML=list.length?('有效：<span class="cnt-ok">'+ok+'</span><span class="cnt-sep">·</span>失效：<span class="cnt-bad">'+bad+'</span>'):''}async function beginLogin(){const name=prompt('账号名称（可选）','');if(name===null)return;const tab=window.open('about:blank','_blank');const btn=document.getElementById('login-btn');btn.disabled=true;try{const rsp=await fetch('/api/gemini/logins',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:name.trim()})});if(!rsp.ok)throw new Error(await rsp.text());const task=await rsp.json();if(task.auth_url){if(tab&&!tab.closed)tab.location.href=task.auth_url;else window.open(task.auth_url,'_blank','noopener')}document.getElementById('login-box').classList.add('show');const link=document.getElementById('login-url');link.href=task.auth_url||'#';link.textContent=task.auth_url||'';document.getElementById('login-status').textContent='请在新标签页完成 Google 授权…';pollLogin(task.id)}catch(e){if(tab&&!tab.closed)tab.close();alert('启动登录失败：'+e.message);btn.disabled=false}}async function pollLogin(id){try{const rsp=await fetch('/api/gemini/logins/'+encodeURIComponent(id),{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());const t=await rsp.json();if(t.state==='waiting'){setTimeout(()=>pollLogin(id),1000);return}document.getElementById('login-btn').disabled=false;if(t.state==='completed'){document.getElementById('login-box').classList.remove('show');await loadAccounts();return}document.getElementById('login-status').textContent=t.error||t.state}catch(e){document.getElementById('login-btn').disabled=false;document.getElementById('login-status').textContent='查询失败：'+e.message}}function setupBatchButton(){const btn=document.getElementById('refresh-all-btn');let timer=null;const set=(t,b)=>{btn.textContent=t;btn.disabled=!!b};async function poll(announce){let st;try{const rsp=await fetch('/api/gemini/refresh-all',{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());st=await rsp.json()}catch(e){timer=null;set('刷新全部额度',false);return}await loadAccounts().catch(()=>{});if(st.running){set('刷新中 '+st.done+'/'+st.total+'…',true);timer=setTimeout(()=>poll(announce),2000);return}timer=null;set('刷新全部额度',false);if(announce&&st.total&&st.failed)alert('刷新完成：成功 '+st.ok+' 个，失败 '+st.failed+' 个。\n\n'+(st.errors||[]).join('\n'))}btn.addEventListener('click',async()=>{if(timer)return;set('启动中…',true);try{const rsp=await fetch('/api/gemini/accounts/refresh-all',{method:'POST'});if(!rsp.ok&&rsp.status!==409)throw new Error(await rsp.text());if(rsp.ok){const r=await rsp.json();if(!r.total){set('刷新全部额度',false);alert('暂无 Gemini 账号可操作。');return}}}catch(e){set('刷新全部额度',false);alert('发起失败：'+e.message);return}poll(true)});fetch('/api/gemini/refresh-all',{cache:'no-store'}).then(r=>r.json()).then(st=>{if(st&&st.running){set('刷新中 '+st.done+'/'+st.total+'…',true);timer=setTimeout(()=>poll(false),2000)}}).catch(()=>{})}setupBatchButton();document.getElementById('login-btn').onclick=beginLogin;document.addEventListener('change',async e=>{const s=e.target.closest('[data-model-setting]');if(!s)return;try{const r=await fetch('/api/gemini/accounts/'+s.dataset.modelSetting+'/settings',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({selected_model:s.value})});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('保存模型失败：'+err.message)}});document.addEventListener('click',async e=>{const copyBtn=e.target.closest('.copy-email-btn');if(copyBtn){e.preventDefault();e.stopPropagation();const email=copyBtn.dataset.copyEmail||'';if(!email)return;const ok=await copyText(email);if(ok){copyBtn.classList.add('copied');copyBtn.setAttribute('title','已复制！');copyBtn.innerHTML='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>';setTimeout(()=>{copyBtn.classList.remove('copied');copyBtn.setAttribute('title','复制邮箱');copyBtn.innerHTML='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>';},1000)}return}const b=e.target.closest('button');if(!b)return;if(b.dataset.refresh){b.disabled=true;try{const r=await fetch('/api/gemini/accounts/'+b.dataset.refresh+'/refresh',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('刷新失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.models){b.disabled=true;try{const r=await fetch('/api/gemini/accounts/'+b.dataset.models+'/models',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('拉取模型失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.delete){if(!confirm('确认删除这个 Gemini 账号吗？'))return;const r=await fetch('/api/gemini/accounts/'+b.dataset.delete,{method:'DELETE'});if(!r.ok){alert('删除失败：'+await r.text());return}await loadAccounts()}});loadAccounts().catch(e=>document.getElementById('empty').textContent='加载失败：'+e.message);
</script></body></html>{{end}}`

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

func (p *proxyServer) handleXAI(w http.ResponseWriter, r *http.Request) {
	if err := baseTemplate.ExecuteTemplate(w, "xai", nil); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (p *proxyServer) handleAPIXAIAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := p.store.ListXAIAccounts(r.Context())
	writeJSON(w, accounts, err)
}

func (p *proxyServer) handleAPIXAIAccountRefresh(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	_ = p.grokLogins.RefreshStatus(r.Context(), id)
	account, err := p.store.GetXAIAccount(r.Context(), id)
	writeJSON(w, account, err)
}

func (p *proxyServer) startXAIRefreshAllQuota(ctx context.Context) (total int, started bool, err error) {
	accounts, err := p.store.ListXAIAccounts(ctx)
	if err != nil {
		return 0, false, err
	}
	ids := make([]int64, 0, len(accounts))
	labels := make(map[int64]string, len(accounts))
	for _, a := range accounts {
		ids = append(ids, a.ID)
		labels[a.ID] = firstNonEmpty(a.Name, a.Email, a.AccountID)
	}
	total, started = startBatchRefresh(p.xaiJob, ids, openaiQuotaRefreshConcurrency, 60*time.Second,
		func(ctx context.Context, id int64) error {
			if err := p.grokLogins.RefreshStatus(ctx, id); err != nil {
				return fmt.Errorf("%s：%w", orDefaultStr(labels[id], "?"), err)
			}
			return nil
		})
	return total, started, nil
}

func (p *proxyServer) handleAPIXAIRefreshAllQuota(w http.ResponseWriter, r *http.Request) {
	total, started, err := p.startXAIRefreshAllQuota(r.Context())
	if err != nil {
		writeJSON(w, nil, err)
		return
	}
	if !started {
		http.Error(w, "已有刷新任务在进行中", http.StatusConflict)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "total": total}, nil)
}

func (p *proxyServer) handleAPIXAIRefreshAllQuotaStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, p.xaiJob.snapshot(), nil)
}

func (p *proxyServer) handleAPIXAIAccountModels(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	if err := p.grokLogins.RefreshModels(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	account, err := p.store.GetXAIAccount(r.Context(), id)
	writeJSON(w, account, err)
}

func (p *proxyServer) handleAPIXAIModelsAll(w http.ResponseWriter, r *http.Request) {
	onlyIDs, err := parseOptionalBatchIDs(r)
	if err != nil {
		http.Error(w, "invalid json body", http.StatusBadRequest)
		return
	}
	accounts, err := p.store.ListXAIAccounts(r.Context())
	if err != nil {
		writeJSON(w, nil, err)
		return
	}
	selected := make(map[int64]bool, len(onlyIDs))
	for _, id := range onlyIDs {
		if id > 0 {
			selected[id] = true
		}
	}
	ids := make([]int64, 0, len(accounts))
	labels := make(map[int64]string, len(accounts))
	for _, a := range accounts {
		if len(selected) > 0 && !selected[a.ID] {
			continue
		}
		ids = append(ids, a.ID)
		labels[a.ID] = firstNonEmpty(a.Name, a.Email, a.AccountID)
	}
	total, started := startBatchRefresh(p.xaiModelsJob, ids, openaiQuotaRefreshConcurrency, 60*time.Second,
		func(ctx context.Context, id int64) error {
			if err := p.grokLogins.RefreshModels(ctx, id); err != nil {
				return fmt.Errorf("%s：%w", orDefaultStr(labels[id], "?"), err)
			}
			return nil
		})
	if !started {
		http.Error(w, "已有拉取任务在进行中", http.StatusConflict)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "total": total}, nil)
}

func (p *proxyServer) handleAPIXAIModelsAllStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, p.xaiModelsJob.snapshot(), nil)
}

func (p *proxyServer) handleAPIXAIAccountDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	if err := p.store.DeleteXAIAccount(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPIXAIAccountAvailableToggle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	available, err := p.store.ToggleXAIAccountAvailable(r.Context(), id)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	// 手动启用回来时,顺手清掉 429/失败留下的内存冷却,让它立刻可被调度。
	if available {
		p.accounts.ClearCooldown(xaiPoolAccountID(id))
	}
	writeJSON(w, map[string]any{"ok": true, "available": available}, nil)
}

// handleAPIXAIAccountTags 给单个 Grok/XAI 账号设置标签(body {tags:string})。
func (p *proxyServer) handleAPIXAIAccountTags(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	var payload struct {
		Tags string `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := p.store.SetXAIAccountTags(r.Context(), id, payload.Tags); err != nil {
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

// handleAPIXAIAvailableAll 一键把全部 Grok 账号设为可用/不可用(body {available:bool})。
// 置为可用(是)时,需重新登录或 token 过期的账号会被跳过(无法变是)。
func (p *proxyServer) handleAPIXAIAvailableAll(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Available bool `json:"available"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	updated, skipped, err := p.store.SetAllXAIAccountsAvailable(r.Context(), input.Available)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// 全部启用时,把每个账号的内存冷却也一并清掉,让它们立刻可被调度。
	if input.Available {
		if list, lerr := p.store.ListXAIAccounts(r.Context()); lerr == nil {
			for _, a := range list {
				p.accounts.ClearCooldown(xaiPoolAccountID(a.ID))
			}
		}
	}
	writeJSON(w, map[string]any{"ok": true, "available": input.Available, "updated": updated, "skipped": skipped}, nil)
}

func (p *proxyServer) handleAPIXAILoginStart(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if len(input.Name) > 128 {
		http.Error(w, "账号名称过长", http.StatusBadRequest)
		return
	}
	status, err := p.grokLogins.Start(input.Name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, status, nil)
}

func (p *proxyServer) handleAPIXAILoginStatus(w http.ResponseWriter, r *http.Request) {
	status, ok := p.grokLogins.Status(chi.URLParam(r, "id"))
	if !ok {
		http.Error(w, "login not found", http.StatusNotFound)
		return
	}
	writeJSON(w, status, nil)
}

func (p *proxyServer) handleAPIXAILoginCancel(w http.ResponseWriter, r *http.Request) {
	if err := p.grokLogins.Cancel(chi.URLParam(r, "id")); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

const xaiHTML = `
{{define "xai"}}
<!doctype html>
<html lang="zh-CN">
<head>
  <title>AGENT-GO-PROXY</title>
  <link rel="icon" type="image/svg+xml" href="/assets/favicon.svg?v=20260912">
  <link rel="icon" type="image/png" sizes="32x32" href="/assets/favicon-32.png?v=20260912">
  <link rel="icon" type="image/png" sizes="16x16" href="/assets/favicon-16.png?v=20260912">
  <link rel="icon" type="image/png" href="/assets/favicon.png?v=20260912">
  <link rel="shortcut icon" href="/favicon.ico?v=20260912">
  <style>
    :root{--bg:#f6f7fb;--panel:#fff;--line:#dfe5ee;--text:#20242c;--muted:#6f7787;--blue:#2f6fed;--green:#139a55;--red:#c94040;--purple:#6750d8}
    *{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,"PingFang SC","Microsoft YaHei",sans-serif}.app{display:flex;min-height:100vh}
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
    .page{flex:1;min-width:0;padding:22px 28px 56px}.top{display:flex;align-items:center;gap:12px;flex-wrap:wrap}.top h1{font-size:18px;font-weight:600;margin:0;flex:1;min-width:260px}.count{color:var(--muted);font-weight:600}button{height:42px;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;font:inherit;color:var(--text);cursor:pointer}button:disabled{opacity:.6;cursor:not-allowed}.btn-primary{background:var(--blue);border-color:var(--blue);color:#fff;font-weight:600}.batch-login-btn{color:#5a4bc4;border-color:#cfc7f2;background:#f6f4ff;font-weight:600}.batch-login-btn:hover:not(:disabled){background:#efeaff}.delete-btn{height:32px;color:var(--red);border-color:#f0b3b3;background:#fff6f6}.mini-btn,.stat-link{height:32px}.stat-link{display:inline-flex;align-items:center;justify-content:center;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;color:var(--text);text-decoration:none}.web-login-btn{color:#5a4bc4;border-color:#cfc7f2;background:#f6f4ff;font-weight:600}.notice{margin-top:12px;color:var(--muted)}.login-box{display:none;margin-top:18px;padding:18px 22px;border:1px solid var(--line);border-radius:8px;background:#f8fbff}.login-box.show{display:block}.login-title{font-weight:600}.login-url{display:block;margin-top:8px;color:var(--blue);word-break:break-all}.small{font-size:12px;color:var(--muted)}.panel{margin-top:18px;background:var(--panel);border:1px solid var(--line);border-radius:8px;box-shadow:0 1px 3px rgba(20,30,50,.05);overflow-x:auto}
    table{width:100%;min-width:1260px;border-collapse:collapse}th,td{padding:14px 16px;border-bottom:1px solid var(--line);text-align:left;vertical-align:middle;white-space:nowrap}th{font-size:12px;color:#606a7a;font-weight:600;background:#fbfcfe}tbody tr:hover{background:#fafcff}.email-copy{color:var(--blue);cursor:pointer;font-weight:600;border-bottom:1px dashed #bfdbfe;transition:all .15s}.email-copy:hover{color:#1e52b7;border-bottom-color:#1e52b7}.name-copy{cursor:pointer;border-bottom:1px dashed #c2ccda;transition:all .15s}.name-copy:hover{color:var(--blue);border-bottom-color:var(--blue)}.quota-link{display:block;text-decoration:none;color:inherit;cursor:pointer}.quota-link:hover .mini-line span:last-child{color:var(--blue)}.quota-link:hover .mini-reset{color:var(--blue)}
    .account-row{display:inline-flex;align-items:center;gap:6px}
    .email-text{color:var(--blue);font-weight:600}
    .copy-email-btn,.mail-link-btn{display:inline-flex;align-items:center;justify-content:center;width:20px;height:20px;min-width:20px;padding:0;margin:0;border-radius:4px;border:1px solid var(--line);background:#fff;color:var(--muted);cursor:pointer;text-decoration:none;box-sizing:border-box;transition:all .15s ease}
    .copy-email-btn:hover,.mail-link-btn:hover{color:var(--blue);border-color:#93c5fd;background:#eff6ff}
    .copy-email-btn:active,.mail-link-btn:active{transform:scale(.92)}
    .copy-email-btn.copied{color:var(--green);border-color:#86efac;background:#f0fdf4}
    .copy-email-btn svg,.mail-link-btn svg{width:12px;height:12px;display:block}
    th.col-sel,td.col-sel{width:36px;text-align:center;padding-left:12px;padding-right:6px}.row-check,.select-all{width:16px;height:16px;cursor:pointer;margin:0;vertical-align:middle}
    th.col-switch,td.switch-cell{width:64px;text-align:center}
    th.col-degraded,td.degraded-cell{width:60px;text-align:center}
    th.col-actions,td.actions-cell{width:144px;min-width:144px;white-space:nowrap}
    th.col-tag,td.tag-cell{width:80px}
    th.col-auth{width:90px}
    th.col-time{width:150px}
    .empty{padding:28px;color:var(--muted);text-align:center}.pill{display:inline-block;border-radius:6px;padding:3px 9px;font-size:13px;font-weight:600;color:var(--purple);background:#f4f1ff;border:1px solid #ddd4ff}.usage{font-size:12px;line-height:1.55;color:#526074}.mini-quota{min-width:200px}.mini-line{font-size:12px;font-weight:600;white-space:nowrap}.mini-label{display:inline-block;color:#4b5563;font-weight:600;font-size:11px;padding:1px 8px;margin-right:6px;border-radius:999px;background:#eef1f6}.mini-progress{width:210px;height:7px;background:#edf1f7;border-radius:999px;overflow:hidden;margin:5px 0}.mini-progress span{display:block;height:100%;background:#3b73e6}.mini-reset{font-size:11px;color:var(--muted);margin-top:4px}.token-ok{color:#2f855a}.token-warn{color:#b7791f}.token-bad{color:var(--red);font-weight:600}#th-quota{cursor:pointer;user-select:none;white-space:nowrap}#th-quota:hover{color:var(--blue)}
    .actions{display:grid;grid-template-columns:repeat(2,1fr);gap:6px;width:136px}
    .actions .web-login-btn{grid-column:1 / -1;color:#5a4bc4;border-color:#cfc7f2;background:#f6f4ff;font-weight:600}
    .actions .web-login-btn:hover:not(:disabled){background:#efeaff}
    .actions .stat-link,.actions button{display:inline-flex;align-items:center;justify-content:center;height:30px;padding:0 8px;font-size:12px;border:1px solid var(--line);border-radius:6px;background:#fff;text-decoration:none;cursor:pointer}
    .actions .stat-link:hover,.actions button:hover:not(:disabled){background:#f3f6fc;border-color:#b8c7dc}
    .actions .delete-btn{color:var(--red);border-color:#f0b3b3;background:#fff6f6}
    .actions .delete-btn:hover:not(:disabled){background:#fff1f1;border-color:#e07d7d}
    .model-list{max-width:260px;white-space:normal}.model-list select{width:230px;height:34px;border:1px solid var(--line);border-radius:7px;padding:0 10px;background:#fff}.err{color:var(--red)}.pw-copy{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;cursor:pointer;color:#3a4658;border-bottom:1px dashed #c2ccda}.pw-copy:hover{color:var(--blue);border-bottom-color:var(--blue)}.master-toggle{display:inline-flex;align-items:center;gap:8px;font-size:13px;font-weight:600;color:var(--muted)}.switch{display:inline-flex;align-items:center;justify-content:center;min-width:52px;height:30px;padding:0 14px;border-radius:16px;border:1px solid var(--line);background:#fff;color:var(--muted);font-weight:700;font-size:12px;cursor:pointer}.switch:hover:not(:disabled){border-color:#b8c7dc}.switch.on{background:var(--green);border-color:var(--green);color:#fff}.switch.on:hover:not(:disabled){background:#0f8548}.switch.mixed{background:#fff6e8;border-color:#f0cf9a;color:#a56b12}.btn-enable-all{color:#0f8548;border-color:#bfe6cf;background:#f1fbf5;font-weight:600}.btn-enable-all:hover:not(:disabled){background:#e3f6ec}.btn-disable-all{color:var(--red);border-color:#f0b3b3;background:#fff6f6;font-weight:600}.btn-disable-all:hover:not(:disabled){background:#ffecec}tbody tr.off td{opacity:.55}tbody tr.off td.actions-cell,tbody tr.off td.switch-cell{opacity:1}.count-badge{margin-left:10px;font-size:13px;font-weight:600;color:var(--muted);background:#eef1f6;border-radius:999px;padding:3px 11px;vertical-align:2px}.count-badge .cnt-ok{color:var(--green)}.count-badge .cnt-bad{color:var(--red)}.count-badge .cnt-sep{color:#c2c8d4;margin:0 7px}.count-badge .cnt-banned{color:#dc2626;font-size:12px;font-weight:600;margin-left:1px}.filter-bar{display:flex;align-items:center;gap:14px;flex-wrap:wrap;padding:12px 16px;border-bottom:1px solid var(--line)}.filter-bar .fi{display:flex;align-items:center;gap:6px}.filter-bar label{font-size:13px;color:var(--muted);font-weight:600}.filter-bar input,.filter-bar select{height:30px;font-size:13px}.filter-bar input[type=text]{width:170px;padding:0 8px}.filter-bar input[type=date]{width:140px;padding:0 8px}.filter-bar .filter-dash{color:var(--muted)}.filter-bar .filter-clear{height:30px;padding:0 10px;font-size:13px}.tag-btn{height:auto;max-width:92px;padding:3px 9px;border-radius:6px;border:1px solid #d8e0eb;background:#f7f9fc;color:#526074;text-align:left;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;box-shadow:none;font-size:13px;font-weight:600}.tag-btn:hover{background:#eef2fa;border-color:#c7d3e4;color:#334155}
    .pager{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:12px 16px;border-top:1px solid var(--line);flex-wrap:wrap}
    .pager-info{font-size:13px;color:var(--muted)}
    .pager-nav{display:flex;align-items:center;gap:6px}
    .pager-nav button{height:30px;padding:0 10px;font-size:13px}
    .pager-cur{font-size:13px;color:#4b5563;font-weight:600;padding:0 6px}
    .pager-nav select{height:30px}
    .scroll-float-btns{position:fixed;right:24px;bottom:28px;z-index:99;display:flex;flex-direction:column;gap:8px}
    .scroll-btn{width:38px;height:38px;padding:0;display:inline-flex;align-items:center;justify-content:center;border-radius:50%;background:#fff;border:1px solid var(--line);color:var(--muted);box-shadow:0 3px 12px rgba(20,30,50,0.12);cursor:pointer;transition:all .18s ease}
    .scroll-btn:hover{background:var(--blue);border-color:var(--blue);color:#fff;box-shadow:0 4px 16px rgba(47,111,237,0.35);transform:translateY(-2px)}
    .scroll-btn:active{transform:translateY(0)}
    .scroll-btn svg{width:16px;height:16px;display:block}
    .sticky-hscrollbar{position:fixed;bottom:0;height:12px;overflow-x:auto;overflow-y:hidden;z-index:95;background:rgba(248,250,252,.92);backdrop-filter:blur(4px);border-top:1px solid var(--line);box-shadow:0 -2px 10px rgba(15,23,42,.07);display:none}
    .sticky-hscrollbar::-webkit-scrollbar,.panel::-webkit-scrollbar{height:10px}
    .sticky-hscrollbar::-webkit-scrollbar-track,.panel::-webkit-scrollbar-track{background:#f1f5f9}
    .sticky-hscrollbar::-webkit-scrollbar-thumb,.panel::-webkit-scrollbar-thumb{background:#94a3b8;border-radius:5px;border:2px solid #f1f5f9}
    .sticky-hscrollbar::-webkit-scrollbar-thumb:hover,.panel::-webkit-scrollbar-thumb:hover{background:#64748b}
    .sticky-hscrollbar-inner{height:1px}
  </style>
</head>
<body><div class="app"><aside class="sidebar"><div class="brand-row"><div class="brand"><span class="brand-logo"><svg viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2L2 7l10 5 10-5-10-5Z"/><path d="M2 17l10 5 10-5"/><path d="M2 12l10 5 10-5"/></svg></span><span class="brand-text">AGENT<span class="brand-sub">-GO-</span>PROXY</span></div><button class="sidebar-toggle" id="sidebar-toggle" type="button" title="收起/展开侧栏">‹</button></div><nav>
  <a class="nav-item" href="/dashboard"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#4f46e5" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 15l3.5-3.5"/><circle cx="12" cy="15" r="2" fill="#4f46e5"/><path d="M20.2 15a8.2 8.2 0 1 0-16.4 0" fill="#4f46e5" fill-opacity="0.16"/><path d="M4 19h16"/></svg></span><span class="nav-text">仪表盘</span></a>
  <a class="nav-item" href="/api-keys"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#f59e0b" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="7.5" cy="15.5" r="5.5" fill="#f59e0b" fill-opacity="0.16"/><path d="m21 2-9.6 9.6"/><path d="m15.5 7.5 3 3"/></svg></span><span class="nav-text">API Key</span></a>
  <a class="nav-item" href="/chains"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0891b2" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><line x1="8" x2="16" y1="12" y2="12"/></svg></span><span class="nav-text">链式代理</span></a>
  <a class="nav-item" href="/routes"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#7c3aed" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="19" r="3" fill="#7c3aed" fill-opacity="0.16"/><path d="M9 19h8.5a3.5 3.5 0 0 0 0-7h-11a3.5 3.5 0 0 1 0-7H15"/><circle cx="18" cy="5" r="3" fill="#7c3aed" fill-opacity="0.16"/></svg></span><span class="nav-text">路由</span></a>
  <a class="nav-item" href="/openai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#10a37f"><path fill-rule="evenodd" clip-rule="evenodd" d="M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.8956zm16.0993 3.8558L12.5973 8.3829l2.02-1.1638a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.4018-.6813zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.407 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z"/></svg></span><span class="nav-text">GPT</span></a>
  <a class="nav-item active" href="/xai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#000"><path d="M18.244 2.25h3.308l-7.227 8.26 8.502 11.24H16.17l-5.214-6.817L4.99 21.75H1.68l7.73-8.835L1.254 2.25H8.08l4.713 6.231zm-1.161 17.52h1.833L7.084 4.126H5.117z"/></svg></span><span class="nav-text">XAI</span></a>
  <a class="nav-item" href="/gemini"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none"><defs><linearGradient id="geminiNavGrad" x1="0%" y1="0%" x2="100%" y2="100%"><stop offset="0%" stop-color="#1ba1e3"/><stop offset="45%" stop-color="#5b7cf6"/><stop offset="100%" stop-color="#9b51e0"/></linearGradient></defs><path fill="url(#geminiNavGrad)" d="M10.5 22C10.5 15.65 5.35 10.5-1 10.5C5.35 10.5 10.5 5.35 10.5-1C10.5 5.35 15.65 10.5 22 10.5C15.65 10.5 10.5 15.65 10.5 22Z" transform="matrix(0.85 0 0 0.85 2 2)"/><path fill="#5b7cf6" opacity="0.85" d="M19 8C19 5.8 17.2 4 15 4C17.2 4 19 2.2 19 0C19 2.2 20.8 4 23 4C20.8 4 19 5.8 19 8Z" transform="matrix(0.7 0 0 0.7 5.5 0.5)"/></svg></span><span class="nav-text">GEMINI</span></a>
  <a class="nav-item" href="/outlook"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0078d4" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></span><span class="nav-text">OUTLOOK</span></a>
  <a class="nav-item" href="/herosms"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#e056fd" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="14" height="20" x="5" y="2" rx="2" ry="2"/><path d="M12 18h.01"/><path d="M9 7h6"/><path d="M9 11h6"/></svg></span><span class="nav-text">HeroSMS</span></a>
<a class="nav-item" href="/catpool"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3h7l4 4v13a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a3 3 0 0 1 3-3Z" fill="#dbeafe" stroke="#2563eb" stroke-width="1.8"/><path d="M15 3v4h4" stroke="#2563eb" stroke-width="1.8"/><rect x="8" y="11" width="8" height="6" rx="1" fill="#ccfbf1" stroke="#0d9488" stroke-width="1.5"/><path d="M10 13h4M10 15h4" stroke="#0d9488" stroke-width="1.3"/></svg></span><span class="nav-text">CatPool</span></a>
  <a class="nav-item" href="/conversations"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#2563eb" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" fill="#2563eb" fill-opacity="0.16"/><path d="M8 9h8"/><path d="M8 13h5"/></svg></span><span class="nav-text">对话日志</span></a>
</nav></aside><main class="page">
  <div class="top"><h1>XAI · Grok 账号 <span id="account-count" class="count-badge"></span></h1><button id="login-btn" class="btn-primary" type="button">+ 登录 Grok 账号</button><button id="batch-web-login-btn" class="batch-login-btn" type="button" disabled>批量登录Grok</button><button id="refresh-all-btn" type="button" title="逐个刷新所有 Grok 账号的 token 与额度(后台异步执行)">刷新全部额度</button><button id="models-all-btn" type="button" title="逐个拉取所有 Grok 账号的可用模型目录(后台异步执行)">拉取全部模型</button><button id="avail-all-on" class="btn-enable-all" type="button" title="把全部 Grok 账号设为启用；需重新登录或 token 已过期的账号会被自动跳过（无法变是）" disabled>全部启用</button><button id="avail-all-off" class="btn-disable-all" type="button" title="把全部 Grok 账号设为停用；停用后它们不会参与 XAI 多账号调度" disabled>全部关闭</button></div>
  <div class="notice">模型接口来自 Grok 源码 <code>/v1/models</code>；额度接口来自 <code>/billing?format=credits</code>。邮箱密码登录入口已迁移到本页每行「登录Grok」。</div>
  <div id="login-box" class="login-box"><div id="login-title" class="login-title">等待浏览器登录</div><a id="login-url" class="login-url" target="_blank" rel="noopener"></a><p id="login-status" class="small"></p></div>
  <div class="panel">
    <div class="filter-bar">
      <div class="fi"><label for="filter-email">名称/邮箱</label><input id="filter-email" type="text" placeholder="包含关键字" autocomplete="off"></div>
      <div class="fi"><label for="filter-tags">标签</label><input id="filter-tags" type="text" placeholder="包含关键字" autocomplete="off"></div>
      <div class="fi"><label for="filter-status">状态</label><select id="filter-status"><option value="">全部</option><option value="ok">有效</option><option value="bad">失效</option></select></div>
      <div class="fi"><label for="filter-available">启用</label><select id="filter-available"><option value="">全部</option><option value="on">启用</option><option value="off">禁用</option></select></div>
      <div class="fi"><label for="filter-degraded">降智</label><select id="filter-degraded"><option value="">全部</option><option value="yes">是</option><option value="no">否</option></select></div>
      <div class="fi"><label for="filter-date-from">创建时间</label><input id="filter-date-from" type="date" title="起始日期(含)"><span class="filter-dash">~</span><input id="filter-date-to" type="date" title="结束日期(含)"></div>
      <button class="filter-clear" id="filter-clear" type="button">清空</button>
    </div>
    <table><thead><tr><th class="col-sel"><input id="select-all-page" class="select-all" type="checkbox" title="全选本页"></th><th>名称</th><th>邮箱</th><th id="th-quota" title="点击切换按额度排序">额度使用 <span id="sort-quota-arrow" style="font-size:11px;color:var(--blue);margin-left:4px"></span></th><th>Token 过期</th><th>模型</th><th class="col-switch">启用</th><th class="col-degraded">降智</th><th class="col-actions">操作</th><th>密码</th><th class="col-tag">标签</th><th>XAI User ID</th><th class="col-auth">Auth Mode</th><th class="col-time">创建时间</th></tr></thead><tbody id="account-rows"></tbody></table><div id="empty" class="empty">暂无 Grok 账号，点击右上角开始登录。</div><div class="pager" id="pager"></div></div>
  <div class="scroll-float-btns" id="scroll-float-btns">
    <button type="button" class="scroll-btn" id="scroll-to-top" title="回到顶部" aria-label="回到顶部">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><path d="M18 15l-6-6-6 6"/></svg>
    </button>
    <button type="button" class="scroll-btn" id="scroll-to-bottom" title="回到底部" aria-label="回到底部">
      <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><path d="M6 9l6 6 6-6"/></svg>
    </button>
  </div>
  <div class="sticky-hscrollbar" id="sticky-hscrollbar">
    <div class="sticky-hscrollbar-inner" id="sticky-hscrollbar-inner"></div>
  </div>
</main></div>
<script>
document.getElementById('scroll-to-top').addEventListener('click',()=>window.scrollTo({top:0,behavior:'smooth'}));
document.getElementById('scroll-to-bottom').addEventListener('click',()=>window.scrollTo({top:Math.max(document.body.scrollHeight,document.documentElement.scrollHeight),behavior:'smooth'}));
const appEl=document.querySelector('.app');
if(localStorage.getItem('sidebarCollapsed')==='1')appEl.classList.add('sidebar-collapsed');
document.getElementById('sidebar-toggle').addEventListener('click',()=>{
  appEl.classList.toggle('sidebar-collapsed');
  localStorage.setItem('sidebarCollapsed',appEl.classList.contains('sidebar-collapsed')?'1':'0');
  setTimeout(updateStickyHScrollbar,180);
});
const stickyBar=document.getElementById('sticky-hscrollbar');
const stickyBarInner=document.getElementById('sticky-hscrollbar-inner');
let isSyncingBar=false,isSyncingPanel=false;
function updateStickyHScrollbar(){
  const panel=document.querySelector('.panel');
  if(!stickyBar||!stickyBarInner||!panel)return;
  const rect=panel.getBoundingClientRect();
  const hasHScroll=panel.scrollWidth>panel.clientWidth+1;
  const panelBottomOut=rect.bottom>window.innerHeight;
  const panelTopIn=rect.top<window.innerHeight-30;
  if(hasHScroll&&panelBottomOut&&panelTopIn){
    stickyBar.style.display='block';
    stickyBar.style.left=rect.left+'px';
    stickyBar.style.width=rect.width+'px';
    stickyBarInner.style.width=panel.scrollWidth+'px';
    if(!isSyncingBar){
      stickyBar.scrollLeft=panel.scrollLeft;
    }
  }else{
    stickyBar.style.display='none';
  }
}
if(stickyBar){
  stickyBar.addEventListener('scroll',()=>{
    const panel=document.querySelector('.panel');
    if(!panel||isSyncingPanel)return;
    isSyncingBar=true;
    panel.scrollLeft=stickyBar.scrollLeft;
    requestAnimationFrame(()=>{isSyncingBar=false});
  });
  window.addEventListener('scroll',updateStickyHScrollbar,{passive:true});
  window.addEventListener('resize',updateStickyHScrollbar,{passive:true});
  const pEl=document.querySelector('.panel');
  if(pEl){
    pEl.addEventListener('scroll',()=>{
      if(isSyncingBar)return;
      isSyncingPanel=true;
      stickyBar.scrollLeft=pEl.scrollLeft;
      requestAnimationFrame(()=>{isSyncingPanel=false});
    },{passive:true});
  }
}
function esc(s){return String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))}
function fmtTime(v){if(!v)return '-';const d=new Date(v);if(!d||isNaN(d.getTime())||d.getFullYear()<2000)return '-';return d.toLocaleString('zh-CN',{hour12:false})}
function modelArray(a){const m=a.models||{};return Array.isArray(m.data)?m.data:(Array.isArray(m.models)?m.models:[])}
function modelCell(a){const arr=modelArray(a);if(!arr.length)return '<span class="small">未拉取，点「模型」</span>';return '<div class="model-list"><select>'+arr.map(x=>{const id=x.id||x.model||x.name||'';return '<option>'+esc(id)+'</option>'}).join('')+'</select><div class="small">共 '+arr.length+' 个 · '+esc(fmtTime(a.models_at))+'</div></div>'}
function tokenText(a){if(a.refresh_error)return '<span class="token-bad" title="'+esc(a.refresh_error)+'">需重新登录</span>';const at=a.token_expires_at?new Date(a.token_expires_at):null;if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return '<span class="small">未知</span>';const left=at.getTime()-Date.now();const cls=left<=0?'token-bad':(left<3600000?'token-warn':'token-ok');return '<span class="'+cls+'">'+esc(fmtTime(a.token_expires_at))+'</span>'}
// availableCell 渲染「启用」开关,与 OPENAI 页「启用」列同款胶囊 switch。
function availableCell(a){const on=a.available!==false;const title=on?'已启用：请求会参与 XAI 多账号调度；遇到 429 会自动切为否':'已停用：不会参与 XAI 多账号调度，点此手动启用';return '<td class="switch-cell"><button class="switch'+(on?' on':'')+'" data-available="'+a.id+'" type="button" title="'+esc(title)+'">'+(on?'是':'否')+'</button></td>'}
// degradedCell 渲染「降智」标记:账号因连续多次响应无思考(reasoning_tokens=0)被自动禁用时显示红色
// 「降智」徽标,否则留空。手动或批量启用、重新登录都会清除这个标记(后端 degraded 置 0)。
function degradedCell(a){if(!a.degraded)return '<td class="degraded-cell small" style="color:#9ca3af">-</td>';return '<td class="degraded-cell"><span class="token-bad" title="连续多次响应 reasoning_tokens=0，疑似模型降智，已自动禁用；点「启用」可清除此标记并重新参与调度">降智</span></td>'}
function pwCell(a){const p=a.password||'';if(!p)return '<span class="small">-</span>';return '<span class="pw-copy" data-pw="'+esc(p)+'" title="点击复制">'+esc(p)+'</span>'}
function labelOf(a){return a.email||a.name||a.account_id||('#'+a.id)}
const shortTag=v=>{v=String(v||'');return v.length>10?v.slice(0,10)+'…':v};
function tagCell(a){return '<td class="tag-cell"><button class="tag-btn" title="'+esc(a.tags||'')+'" data-tag-id="'+a.id+'" data-tags="'+esc(a.tags||'')+'">'+esc(a.tags?shortTag(a.tags):'+')+'</button></td>'}
// isInvalid 判断账号是否失效:refresh_error(需重新登录)、status_error 报 token 吊销/401、
// 或没有有效的未过期 token(未知或已过期)。有效=登录了且 token 未过期。
function isInvalid(a){if(String(a.tags||'').includes('封'))return true;if(a.refresh_error)return true;if(a.status_error&&/token_revoked|401/i.test(a.status_error))return true;const at=a.token_expires_at?new Date(a.token_expires_at):null;if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return true;return at.getTime()<=Date.now()}
const XAI_STATE_KEY='xai_state_v1';
let savedXAIState={};
try{savedXAIState=JSON.parse(localStorage.getItem(XAI_STATE_KEY)||'{}')}catch(e){}
const filters=Object.assign({email:'',tags:'',status:'',available:'',degraded:'',dateFrom:'',dateTo:''},savedXAIState.filters||{});
function saveXAIState(){
  try{
    localStorage.setItem(XAI_STATE_KEY,JSON.stringify({filters:filters,pageSize:pageSize}));
  }catch(e){}
}
function initXAIFilterInputs(){
  const setV=(id,v)=>{const el=document.getElementById(id);if(el&&v!==undefined)el.value=v};
  setV('filter-email',filters.email);
  setV('filter-tags',filters.tags);
  setV('filter-status',filters.status);
  setV('filter-available',filters.available);
  setV('filter-degraded',filters.degraded);
  setV('filter-date-from',filters.dateFrom);
  setV('filter-date-to',filters.dateTo);
}
initXAIFilterInputs();
function ymd(v){const d=v?new Date(v):null;if(!d||isNaN(d.getTime()))return '';const p=n=>String(n).padStart(2,'0');return d.getFullYear()+'-'+p(d.getMonth()+1)+'-'+p(d.getDate())}
function applyFilters(list){const kw=filters.email.trim().toLowerCase();const tag=filters.tags.trim().toLowerCase();return list.filter(a=>{if(kw&&!(String(a.name||'').toLowerCase().includes(kw)||String(a.email||'').toLowerCase().includes(kw)))return false;if(tag&&!String(a.tags||'').toLowerCase().includes(tag))return false;if(filters.status==='ok'&&isInvalid(a))return false;if(filters.status==='bad'&&!isInvalid(a))return false;if(filters.available==='on'&&a.available===false)return false;if(filters.available==='off'&&a.available!==false)return false;if(filters.degraded==='yes'&&!a.degraded)return false;if(filters.degraded==='no'&&a.degraded)return false;if(filters.dateFrom||filters.dateTo){const d=ymd(a.created_at);if(!d)return false;if(filters.dateFrom&&d<filters.dateFrom)return false;if(filters.dateTo&&d>filters.dateTo)return false}return true})}
let allAccounts=[];let viewAccounts=[];const selectedIds=new Set();let webLoginId=null;let batchRunning=false;
let currentPage=1;let pageSize=parseInt(savedXAIState.pageSize,10)||50;
let quotaSortOrder='';
function currentPageIds(){const start=(currentPage-1)*pageSize;return viewAccounts.slice(start,start+pageSize).map(a=>String(a.id))}
function selectedInOrder(){return allAccounts.filter(a=>selectedIds.has(String(a.id))).map(a=>String(a.id))}
function selectedLoginIds(){return selectedInOrder().filter(id=>{const a=allAccounts.find(x=>String(x.id)===String(id));return a&&a.email&&a.password})}
function updateSelectUI(){
  const pageIds=currentPageIds();
  const all=document.getElementById('select-all-page');
  const c=pageIds.filter(id=>selectedIds.has(id)).length;
  if(all){all.checked=pageIds.length>0&&c===pageIds.length;all.indeterminate=c>0&&c<pageIds.length}
  const info=document.querySelector('#pager .pager-info');
  if(info){const total=viewAccounts.length,start=(currentPage-1)*pageSize,to=Math.min(start+pageSize,total);info.textContent='共 '+total+' 条，第 '+(total?start+1:0)+'–'+to+' 条 · 已选 '+selectedInOrder().length}
  const b=document.getElementById('batch-web-login-btn');const n=selectedLoginIds().length;
  if(b){b.textContent='批量登录Grok'+(n?'（'+n+'）':'');b.disabled=batchRunning||!!webLoginId||!n}
  syncAvailAll(allAccounts);
  const bad=allAccounts.filter(isInvalid).length,ok=allAccounts.length-bad;
  const banned=allAccounts.filter(a=>String(a.tags||'').includes('封')).length;
  const bannedHtml=banned?('<span class="cnt-banned" title="已标记为封禁：'+banned+' 个">（封：'+banned+'）</span>'):'';
  document.getElementById('account-count').innerHTML=allAccounts.length?('有效：<span class="cnt-ok">'+ok+'</span><span class="cnt-sep">·</span>失效：<span class="cnt-bad">'+bad+'</span>'+bannedHtml):'';
}
function renderPager(total,maxPage,start,pageCount){
  const p=document.getElementById('pager');if(!p)return;
  if(!total){p.innerHTML='';return}
  const from=start+1,to=start+pageCount;
  p.innerHTML=
    '<span class="pager-info">共 '+total+' 条，第 '+from+'–'+to+' 条 · 已选 '+selectedInOrder().length+'</span>'+
    '<span class="pager-nav">'+
      '<button id="page-first" type="button"'+(currentPage<=1?' disabled':'')+'>« 首页</button>'+
      '<button id="page-prev" type="button"'+(currentPage<=1?' disabled':'')+'>‹ 上一页</button>'+
      '<span class="pager-cur">'+currentPage+' / '+maxPage+'</span>'+
      '<button id="page-next" type="button"'+(currentPage>=maxPage?' disabled':'')+'>下一页 ›</button>'+
      '<button id="page-last" type="button"'+(currentPage>=maxPage?' disabled':'')+'>末页 »</button>'+
      '<select id="page-size">'+[10,20,50,100,200,300].map(n=>'<option value="'+n+'"'+(n===pageSize?' selected':'')+'>'+n+'/页</option>').join('')+'</select>'+
    '</span>';
}
// renderAccounts 按当前过滤条件及分页渲染列表(默认 50 条/页)。
function billingRoot(item){
  const status=item.status||{};
  return status.config?status:(status.billing||status.usage||status);
}
function periodLabel(period){
  const t=String((period&&(period.type||period.period_type||period.name))||'').toUpperCase();
  if(t.includes('WEEK'))return '周';
  if(t.includes('MONTH'))return '月';
  if(t.includes('DAY'))return '日';
  if(t.includes('HOUR'))return '小时';
  return period&&(period.type||period.name)?String(period.type||period.name):'额度';
}
function periodResetLine(period){
  if(!period)return '';
  const end=period.end||period.reset_at||period.resetAt||period.ends_at;
  if(!end)return '';
  let at=null;
  const n=Number(end);
  if(!Number.isNaN(n)&&n>0)at=n>1e12?new Date(n):(n>1e9?new Date(n*1000):new Date(end));
  else at=new Date(end);
  if(!at||isNaN(at.getTime()))return '';
  const when=new Intl.DateTimeFormat('zh-CN',{timeZone:'Asia/Shanghai',month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false}).format(at);
  const left=at.getTime()-Date.now();
  const rest=left<=0?'可重置':(left>=86400000?Math.round(left/86400000)+' 天后':(left>=3600000?Math.round(left/3600000)+' 小时后':Math.max(1,Math.round(left/60000))+' 分钟后'));
  return '<div class="mini-reset">'+esc(when)+' 重置 · '+esc(rest)+'</div>';
}
function formatWanTokens(tokens){
  tokens=Number(tokens)||0;
  if(tokens<=0)return '0 万';
  const wan=tokens/10000;
  if(wan<0.005)return '<0.01 万';
  let s=wan.toFixed(2);
  if(s.indexOf('.')!==-1){
    s=s.replace(/0+$/,'').replace(/\.$/,'');
  }
  return s+' 万';
}
function quotaUsedPercent(item){
  const root=billingRoot(item);
  const cfg=root.config||root;
  const n=cfg.creditUsagePercent??cfg.credit_usage_percent??root.creditUsagePercent;
  if(n===undefined||n===null||n==='')return -1;
  const used=Number(n);
  return Number.isNaN(used)?-1:used;
}
function quotaMetric(item){
  const p=quotaUsedPercent(item);
  if(p>=0)return p;
  return (Number(item.used_tokens)||0)/10000;
}
function usageText(item){
  if(item.status_error)return '<span title="'+esc(item.status_error)+'">查询失败</span>';
  const usedTokens=Number(item.used_tokens)||0;
  if(!item.status){
    if(usedTokens>0){
      const tip='累积使用 '+usedTokens.toLocaleString()+' tokens';
      return '<div class="mini-quota" title="'+esc(tip)+'"><div class="mini-line"><span>累积使用 '+formatWanTokens(usedTokens)+'</span></div><div class="mini-reset small">未查询重置</div></div>';
    }
    return '<span class="small">未查询</span>';
  }
  const root=billingRoot(item);
  const cfg=root.config||{};
  const period=cfg.currentPeriod||cfg.current_period||root.currentPeriod||{};
  const label=periodLabel(period);
  const raw=cfg.creditUsagePercent??cfg.credit_usage_percent??root.creditUsagePercent;
  const tip=[
    '累积使用 '+usedTokens.toLocaleString()+' tokens',
    item.status_at?'额度数据拉取于 '+fmtTime(item.status_at):'',
    root.subscriptionTier||cfg.subscriptionTier||''
  ].filter(Boolean).join(' · ');
  if(raw===undefined||raw===null||raw===''){
    return '<div class="mini-quota"'+(tip?' title="'+esc(tip)+'"':'')+'>'+
      '<div class="mini-line">'+(label?'<span class="mini-label">'+esc(label)+'</span>':'')+'<span>累积使用 '+formatWanTokens(usedTokens)+'</span></div>'+
      periodResetLine(period)+
    '</div>';
  }
  const used=Number(raw);
  if(Number.isNaN(used))return '<span class="small">未查询</span>';
  const remaining=Math.max(0,Math.round((100-used)*10)/10);
  const usedShow=Math.round(used*10)/10;
  const remainCls=remaining>=100?'token-ok':(used>=100?'token-bad':'');
  return '<div class="mini-quota"'+(tip?' title="'+esc(tip)+'"':'')+'>'+
    '<div class="mini-line"><span class="mini-label">'+esc(label)+'</span><span>已用 '+esc(usedShow)+'% · 剩余 <span class="'+remainCls+'">'+esc(remaining)+'%</span></span></div>'+
    '<div class="mini-progress"><span style="width:'+Math.min(100,Math.max(0,used))+'%"></span></div>'+
    periodResetLine(period)+
  '</div>';
}
function renderAccounts(){
  viewAccounts=applyFilters(allAccounts);
  if(quotaSortOrder==='asc'||quotaSortOrder==='desc'){
    viewAccounts=viewAccounts.slice().sort((a,b)=>{
      const pA=quotaMetric(a),pB=quotaMetric(b);
      return quotaSortOrder==='asc'?(pA-pB):(pB-pA);
    });
  }
  const arrowEl=document.getElementById('sort-quota-arrow');
  if(arrowEl)arrowEl.textContent=quotaSortOrder==='asc'?'▲ 升序':(quotaSortOrder==='desc'?'▼ 降序':'');
  const total=viewAccounts.length;
  const maxPage=Math.max(1,Math.ceil(total/pageSize));
  if(currentPage<1)currentPage=1;if(currentPage>maxPage)currentPage=maxPage;
  const start=(currentPage-1)*pageSize;
  const pageItems=viewAccounts.slice(start,start+pageSize);
  document.getElementById('account-rows').innerHTML=pageItems.map(row).join('');
  const empty=document.getElementById('empty');
  empty.style.display=total?'none':'block';
  if(!total)empty.textContent=allAccounts.length?'没有符合当前过滤条件的账号。':'暂无 Grok 账号，点击右上角开始登录。';
  renderPager(total,maxPage,start,pageItems.length);
  updateSelectUI();
  updateStickyHScrollbar();
}
function onFilterChange(){
  filters.email=document.getElementById('filter-email').value;
  filters.tags=document.getElementById('filter-tags').value;
  filters.status=document.getElementById('filter-status').value;
  filters.available=document.getElementById('filter-available').value;
  filters.degraded=document.getElementById('filter-degraded').value;
  filters.dateFrom=document.getElementById('filter-date-from').value;
  filters.dateTo=document.getElementById('filter-date-to').value;
  currentPage=1;selectedIds.clear();saveXAIState();renderAccounts();
}
// editTags 编辑单个账号标签(逗号或空格自便,后端只存字符串)。
async function editTags(button){const id=button.dataset.tagId||'';if(!id)return;const next=prompt('标签',button.dataset.tags||'');if(next===null)return;const rsp=await fetch('/api/xai/accounts/'+encodeURIComponent(id)+'/tags',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({tags:next.trim()})});if(!rsp.ok){alert('保存标签失败：'+await rsp.text());return}await loadAccounts()}
// syncAvailAll 按全部账号的启用状态启/禁「全部启用」「全部关闭」两个按钮:
// 全部已启用则禁「全部启用」,全部已停用则禁「全部关闭」,忙碌/无账号时都禁用。
function syncAvailAll(items){const onBtn=document.getElementById('avail-all-on'),offBtn=document.getElementById('avail-all-off');if(!onBtn||!offBtn)return;const total=items.length;const on=items.filter(a=>a.available!==false).length;const allOn=total>0&&on===total,allOff=total>0&&on===0;const busy=batchRunning||!!webLoginId||total===0;onBtn.disabled=busy||allOn;offBtn.disabled=busy||allOff}
function row(a){
  const stats='/stats/tokens?dim=xai_account&id='+a.id+'&name='+encodeURIComponent(a.name||a.email||a.account_id||'');
  const sel=selectedIds.has(String(a.id));
  const loginDisabled=!(a.email&&a.password);
  const copyBtn=a.email?'<button type="button" class="copy-email-btn" data-copy-email="'+esc(a.email)+'" title="复制邮箱"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg></button>':'';
  const mailBtn=a.email?'<a class="mail-link-btn" href="/outlook/mail?email='+encodeURIComponent(a.email)+'" target="_blank" rel="noopener" title="在新标签页查看收件箱"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></a>':'';
  return '<tr'+(a.available===false?' class="off"':'')+'>'+
    '<td class="col-sel"><input type="checkbox" class="row-check" data-select-id="'+a.id+'"'+(sel?' checked':'')+'></td>'+
    '<td>'+esc(a.name||'-')+'</td>'+
    '<td><div class="account-row"><span class="email-text">'+esc(a.email||'-')+'</span>'+copyBtn+mailBtn+'</div></td>'+
    '<td><a class="quota-link" href="'+stats+'" title="点击查看 Token 消耗详情">'+usageText(a)+'</a></td>'+
    '<td>'+tokenText(a)+'</td>'+
    '<td>'+modelCell(a)+'</td>'+
    availableCell(a)+
    degradedCell(a)+
    '<td class="actions-cell"><div class="actions">'+
      '<button class="web-login-btn mini-btn" data-web-login="'+a.id+'" '+(loginDisabled?'disabled title="该行缺少邮箱或 Grok 密码"':'title="用此 XAI 行保存的邮箱和 Grok 密码自动登录"')+'>登录Grok</button>'+
      '<button class="mini-btn" data-refresh="'+a.id+'">额度</button>'+
      '<button class="mini-btn" data-models="'+a.id+'">模型</button>'+
      '<a class="stat-link" href="'+stats+'">统计</a>'+
      '<button class="delete-btn" data-delete="'+a.id+'">删除</button>'+
    '</div></td>'+
    '<td>'+pwCell(a)+'</td>'+
    tagCell(a)+
    '<td>'+esc(a.account_id||'-')+'</td>'+
    '<td>'+esc(a.auth_mode||'-')+'</td>'+
    '<td>'+esc(fmtTime(a.created_at))+'</td>'+
  '</tr>';
}
async function loadAccounts(){const r=await fetch('/api/xai/accounts',{cache:'no-store'});if(!r.ok)throw new Error(await r.text());allAccounts=await r.json()||[];const live=new Set(allAccounts.map(a=>String(a.id)));for(const id of Array.from(selectedIds))if(!live.has(id))selectedIds.delete(id);renderAccounts()}
function showLoginBox(title,msg,url){const box=document.getElementById('login-box'),link=document.getElementById('login-url');box.classList.add('show');document.getElementById('login-title').textContent=title||'Grok 登录';document.getElementById('login-status').textContent=msg||'';link.href=url||'#';link.textContent=url||''}
function hideLoginBox(){document.getElementById('login-box').classList.remove('show')}
async function beginLogin(){const name=prompt('账号名称（可选）','');if(name===null)return;const tab=window.open('about:blank','_blank');const btn=document.getElementById('login-btn');btn.disabled=true;try{const rsp=await fetch('/api/xai/logins',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:name.trim()})});if(!rsp.ok)throw new Error(await rsp.text());const task=await rsp.json();if(task.auth_url){if(tab&&!tab.closed)tab.location.href=task.auth_url;else window.open(task.auth_url,'_blank','noopener')}showLoginBox('等待浏览器登录','请在新标签页完成 Grok/xAI 登录…',task.auth_url||'');pollLogin(task.id)}catch(e){if(tab&&!tab.closed)tab.close();alert('启动登录失败：'+e.message);btn.disabled=false}}
async function pollLogin(id){try{const rsp=await fetch('/api/xai/logins/'+encodeURIComponent(id),{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());const task=await rsp.json();if(task.state==='waiting'){setTimeout(()=>pollLogin(id),1000);return}document.getElementById('login-btn').disabled=false;if(task.state==='completed'){hideLoginBox();await loadAccounts();return}showLoginBox('登录未完成',task.error||task.state,task.auth_url||'')}catch(e){document.getElementById('login-btn').disabled=false;showLoginBox('查询登录状态失败',e.message,'')}}
document.getElementById('login-btn').addEventListener('click',beginLogin);
async function startWebLogin(id){const rsp=await fetch('/api/xai/accounts/'+encodeURIComponent(id)+'/web-login',{method:'POST'});if(!rsp.ok)throw new Error(await rsp.text());const st=await rsp.json();webLoginId=st.id;showLoginBox('登录Grok：'+(st.email||id),st.message||'启动中…',st.auth_url||'');updateSelectUI();return st.id}
async function waitWebLogin(taskId,title){while(true){const rsp=await fetch('/api/grok-login/'+encodeURIComponent(taskId),{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());const st=await rsp.json();showLoginBox(title,st.message||st.error||st.state,st.auth_url||'');if(st.state==='running'){await new Promise(r=>setTimeout(r,1200));continue}if(st.state==='completed'){webLoginId=null;await loadAccounts();hideLoginBox();return st}webLoginId=null;await loadAccounts().catch(()=>{});throw new Error(st.error||st.message||st.state)}}
async function runOneWebLogin(id){const a=allAccounts.find(x=>String(x.id)===String(id));const title='登录Grok：'+(a?labelOf(a):id);const taskId=await startWebLogin(id);return waitWebLogin(taskId,title)}
async function runBatchWebLogin(){if(batchRunning||webLoginId){alert('已有 Grok 登录任务在进行中。');return}const ids=selectedLoginIds();const skipped=selectedInOrder().length-ids.length;if(!ids.length){alert('请选择有邮箱和 Grok 密码的 XAI 账号。');return}if(skipped&&!confirm('有 '+skipped+' 个勾选账号缺少邮箱或密码，将跳过。继续？'))return;batchRunning=true;updateSelectUI();const fails=[];for(let i=0;i<ids.length;i++){const id=ids[i];const a=allAccounts.find(x=>String(x.id)===String(id));const title='批量登录Grok '+(i+1)+'/'+ids.length+'：'+(a?labelOf(a):id);try{const taskId=await startWebLogin(id);await waitWebLogin(taskId,title)}catch(e){fails.push((a?labelOf(a):id)+'：'+e.message)}}batchRunning=false;webLoginId=null;updateSelectUI();await loadAccounts().catch(()=>{});if(fails.length)alert('批量登录完成，失败 '+fails.length+' 个：\n\n'+fails.join('\n'))}
document.getElementById('batch-web-login-btn').addEventListener('click',runBatchWebLogin);
// setAvailAll 把全部账号设为启用(true)或停用(false),两个按钮各调一个方向,停用先确认。
async function setAvailAll(enable){const onBtn=document.getElementById('avail-all-on'),offBtn=document.getElementById('avail-all-off');
  if(!enable&&!confirm('确认停用全部 Grok 账号吗？\n\n停用后它们不会参与 XAI 多账号调度，直到重新启用。'))return;
  if(enable&&!confirm('确认启用全部 Grok 账号吗？\n\n需重新登录或 token 已过期的账号会被自动跳过（无法变是）。'))return;
  onBtn.disabled=true;offBtn.disabled=true;
  try{const r=await fetch('/api/xai/accounts/available/all',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({available:enable})});if(!r.ok)throw new Error(await r.text());const res=await r.json();await loadAccounts();if(enable)alert('已启用：成功 '+(res.updated||0)+' 个，跳过 '+(res.skipped||0)+' 个（需重新登录或 token 已过期）。')}catch(e){alert('切换启用状态失败：'+e.message);syncAvailAll(allAccounts)}}
document.getElementById('avail-all-on').addEventListener('click',()=>setAvailAll(true));
document.getElementById('avail-all-off').addEventListener('click',()=>setAvailAll(false));
function setupBatchButton(opts){const btn=document.getElementById(opts.btnId);if(!btn)return;let timer=null;const setLabel=(text,busy)=>{btn.textContent=text;btn.disabled=!!busy};async function poll(announce){let st;try{const rsp=await fetch(opts.statusURL,{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());st=await rsp.json()}catch(err){timer=null;setLabel(opts.label,false);return}await loadAccounts().catch(()=>{});if(st.running){setLabel(opts.busyLabel+' '+st.done+'/'+st.total+'…',true);timer=setTimeout(()=>poll(announce),2000);return}timer=null;setLabel(opts.label,false);if(announce&&st.total&&st.failed)alert(opts.doneLabel+'：成功 '+st.ok+' 个，失败 '+st.failed+' 个。\n\n'+(st.errors||[]).join('\n'))}btn.addEventListener('click',async()=>{if(timer)return;setLabel('启动中…',true);try{const ids=opts.getIDs?opts.getIDs():[];const init={method:'POST'};if(ids&&ids.length){init.headers={'Content-Type':'application/json'};init.body=JSON.stringify({ids})}const rsp=await fetch(opts.startURL,init);if(!rsp.ok&&rsp.status!==409)throw new Error(await rsp.text());if(rsp.ok){const r=await rsp.json();if(!r.total){setLabel(opts.label,false);alert('暂无 Grok/XAI 账号可操作。');return}}}catch(err){setLabel(opts.label,false);alert('发起失败：'+err.message);return}poll(true)});fetch(opts.statusURL,{cache:'no-store'}).then(r=>r.json()).then(st=>{if(st&&st.running){setLabel(opts.busyLabel+' '+st.done+'/'+st.total+'…',true);timer=setTimeout(()=>poll(false),2000)}}).catch(()=>{})}
setupBatchButton({btnId:'refresh-all-btn',startURL:'/api/xai/accounts/refresh-all',statusURL:'/api/xai/refresh-all',label:'刷新全部额度',busyLabel:'刷新中',doneLabel:'刷新完成'});
setupBatchButton({btnId:'models-all-btn',startURL:'/api/xai/accounts/models-all',statusURL:'/api/xai/models-all',label:'拉取全部模型',busyLabel:'拉取中',doneLabel:'拉取完成',getIDs:selectedInOrder});
// ===== 分页控件事件 =====
document.getElementById('pager').addEventListener('click',event=>{
  const b=event.target.closest('button');if(!b)return;
  const maxPage=Math.max(1,Math.ceil(viewAccounts.length/pageSize));
  const before=currentPage;
  if(b.id==='page-first')currentPage=1;
  else if(b.id==='page-prev')currentPage=Math.max(1,currentPage-1);
  else if(b.id==='page-next')currentPage=Math.min(maxPage,currentPage+1);
  else if(b.id==='page-last')currentPage=maxPage;
  else return;
  if(currentPage!==before)selectedIds.clear();
  renderAccounts();
});
document.getElementById('pager').addEventListener('change',event=>{
  const sel=event.target.closest('#page-size');if(!sel)return;
  pageSize=parseInt(sel.value,10)||50;currentPage=1;selectedIds.clear();saveXAIState();renderAccounts();
});
document.addEventListener('change',e=>{const cb=e.target.closest('.row-check');if(cb){const id=String(cb.dataset.selectId);if(cb.checked)selectedIds.add(id);else selectedIds.delete(id);updateSelectUI();return}if(e.target&&e.target.id==='select-all-page'){const on=e.target.checked;for(const id of currentPageIds()){if(on)selectedIds.add(id);else selectedIds.delete(id)}document.querySelectorAll('.row-check').forEach(x=>x.checked=selectedIds.has(String(x.dataset.selectId)));updateSelectUI();return}if(e.target&&['filter-status','filter-available','filter-degraded','filter-date-from','filter-date-to'].includes(e.target.id)){onFilterChange();return}});
document.addEventListener('input',e=>{if(e.target&&(e.target.id==='filter-email'||e.target.id==='filter-tags'))onFilterChange()});
document.getElementById('filter-clear').addEventListener('click',()=>{document.getElementById('filter-email').value='';document.getElementById('filter-tags').value='';document.getElementById('filter-status').value='';document.getElementById('filter-available').value='';document.getElementById('filter-degraded').value='';document.getElementById('filter-date-from').value='';document.getElementById('filter-date-to').value='';quotaSortOrder='';onFilterChange()});
const thQuota=document.getElementById('th-quota');
if(thQuota){thQuota.addEventListener('click',()=>{if(!quotaSortOrder) quotaSortOrder='desc';else if(quotaSortOrder==='desc') quotaSortOrder='asc';else quotaSortOrder='';renderAccounts()})}
async function copyText(text){try{if(navigator.clipboard&&navigator.clipboard.writeText){await navigator.clipboard.writeText(text);return true}}catch(_){}try{const ta=document.createElement('textarea');ta.value=text;ta.style.position='fixed';ta.style.opacity='0';document.body.appendChild(ta);ta.select();const ok=document.execCommand('copy');document.body.removeChild(ta);return ok}catch(_){return false}}
document.addEventListener('click',async e=>{const copyBtn=e.target.closest('.copy-email-btn');if(copyBtn){e.preventDefault();e.stopPropagation();const email=copyBtn.dataset.copyEmail||'';if(!email)return;const ok=await copyText(email);if(ok){copyBtn.classList.add('copied');copyBtn.setAttribute('title','已复制！');copyBtn.innerHTML='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>';setTimeout(()=>{copyBtn.classList.remove('copied');copyBtn.setAttribute('title','复制邮箱');copyBtn.innerHTML='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>';},1000)}return}const pw=e.target.closest('.pw-copy');if(pw){e.stopPropagation();const v=pw.dataset.pw||'';if(v){const ok=await copyText(v);if(ok){const old=pw.textContent;pw.textContent='已复制';setTimeout(()=>{pw.textContent=old},900)}}return}const b=e.target.closest('button');if(!b)return;if(b.dataset.tagId){e.stopPropagation();editTags(b).catch(err=>alert('保存标签失败：'+err.message));return}if(b.dataset.webLogin){b.disabled=true;try{await runOneWebLogin(b.dataset.webLogin)}catch(err){alert('登录Grok失败：'+err.message)}finally{b.disabled=false;webLoginId=null;updateSelectUI()}return}if(b.dataset.available){b.disabled=true;try{const r=await fetch('/api/xai/accounts/'+b.dataset.available+'/available/toggle',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('切换启用状态失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.refresh){b.disabled=true;try{const r=await fetch('/api/xai/accounts/'+b.dataset.refresh+'/refresh',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('刷新额度失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.models){b.disabled=true;try{const r=await fetch('/api/xai/accounts/'+b.dataset.models+'/models',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('拉取模型失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.delete){if(!confirm('确认删除这个 Grok/XAI 账号吗？'))return;const r=await fetch('/api/xai/accounts/'+b.dataset.delete,{method:'DELETE'});if(!r.ok){alert('删除失败：'+await r.text());return}selectedIds.delete(String(b.dataset.delete));await loadAccounts()}});
loadAccounts().catch(e=>document.getElementById('empty').textContent='加载账号失败：'+e.message);
</script>
</body></html>
{{end}}
`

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
  <meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
  <title>XAI · Grok 账号 · AGENT-GO-PROXY</title><link rel="icon" type="image/jpeg" href="/assets/favicon.jpg">
  <style>
    :root{--bg:#f6f7fb;--panel:#fff;--line:#dfe5ee;--text:#20242c;--muted:#6f7787;--blue:#2f6fed;--green:#139a55;--red:#c94040;--purple:#6750d8}*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,"PingFang SC","Microsoft YaHei",sans-serif}.app{display:flex;min-height:100vh}.sidebar{width:208px;flex-shrink:0;background:#fff;border-right:1px solid var(--line);padding:20px 14px;position:sticky;top:0;height:100vh}.brand-row{display:flex;align-items:center;gap:8px;padding:6px 2px 18px 10px}.brand{font-size:13px;font-weight:700;color:var(--muted);letter-spacing:.06em;flex:1}.sidebar-toggle{width:30px;height:30px;padding:0;border-radius:7px;border:1px solid var(--line);background:#fff;color:#667284;font-weight:800}.nav-item{display:block;padding:10px 12px;border-radius:8px;color:var(--text);font-weight:500;margin-bottom:4px;text-decoration:none}.nav-item:hover{background:#eef2fa}.nav-item.active{background:#eaf1ff;color:var(--blue);font-weight:600}.page{flex:1;min-width:0;padding:22px 28px 56px}.top{display:flex;align-items:center;gap:12px;flex-wrap:wrap}.top h1{font-size:18px;font-weight:600;margin:0;flex:1;min-width:260px}.count{color:var(--muted);font-weight:600}button{height:42px;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;font:inherit;color:var(--text);cursor:pointer}button:disabled{opacity:.6;cursor:not-allowed}.btn-primary{background:var(--blue);border-color:var(--blue);color:#fff;font-weight:600}.batch-login-btn{color:#5a4bc4;border-color:#cfc7f2;background:#f6f4ff;font-weight:600}.batch-login-btn:hover:not(:disabled){background:#efeaff}.delete-btn{height:32px;color:var(--red);border-color:#f0b3b3;background:#fff6f6}.mini-btn,.stat-link{height:32px}.stat-link{display:inline-flex;align-items:center;justify-content:center;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;color:var(--text);text-decoration:none}.web-login-btn{color:#5a4bc4;border-color:#cfc7f2;background:#f6f4ff;font-weight:600}.notice{margin-top:12px;color:var(--muted)}.login-box{display:none;margin-top:18px;padding:18px 22px;border:1px solid var(--line);border-radius:8px;background:#f8fbff}.login-box.show{display:block}.login-title{font-weight:600}.login-url{display:block;margin-top:8px;color:var(--blue);word-break:break-all}.small{font-size:12px;color:var(--muted)}.panel{margin-top:18px;background:var(--panel);border:1px solid var(--line);border-radius:8px;overflow-x:auto}table{width:100%;min-width:1240px;border-collapse:collapse}th,td{padding:14px 18px;border-bottom:1px solid var(--line);text-align:left;vertical-align:middle;white-space:nowrap}th{font-size:12px;color:#606a7a;background:#fbfcfe}tbody tr.row-link{cursor:pointer}tbody tr.row-link:hover{background:#fafcff}.col-sel{width:42px;text-align:center;padding-left:12px;padding-right:8px}.row-check,.select-all{width:16px;height:16px;cursor:pointer}.empty{padding:28px;color:var(--muted);text-align:center}.pill{display:inline-block;border-radius:6px;padding:3px 9px;font-size:13px;font-weight:600;color:var(--purple);background:#f4f1ff;border:1px solid #ddd4ff}.usage{font-size:12px;line-height:1.55;color:#526074}.mini-progress{width:210px;height:7px;background:#edf1f7;border-radius:999px;overflow:hidden;margin:5px 0}.mini-progress span{display:block;height:100%;background:#3b73e6}.token-ok{color:#2f855a}.token-warn{color:#b7791f}.token-bad{color:var(--red);font-weight:600}.actions{display:grid;grid-template-columns:1fr 1fr;gap:6px}.model-list{max-width:260px;white-space:normal}.model-list select{width:230px;height:34px;border:1px solid var(--line);border-radius:7px;padding:0 10px;background:#fff}.err{color:var(--red)}.pw-copy{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;cursor:pointer;color:#3a4658;border-bottom:1px dashed #c2ccda}.pw-copy:hover{color:var(--blue);border-bottom-color:var(--blue)}.master-toggle{display:inline-flex;align-items:center;gap:8px;font-size:13px;font-weight:600;color:var(--muted)}.switch{display:inline-flex;align-items:center;justify-content:center;min-width:52px;height:30px;padding:0 14px;border-radius:16px;border:1px solid var(--line);background:#fff;color:var(--muted);font-weight:700;font-size:12px;cursor:pointer}.switch:hover:not(:disabled){border-color:#b8c7dc}.switch.on{background:var(--green);border-color:var(--green);color:#fff}.switch.on:hover:not(:disabled){background:#0f8548}.switch.mixed{background:#fff6e8;border-color:#f0cf9a;color:#a56b12}.btn-enable-all{color:#0f8548;border-color:#bfe6cf;background:#f1fbf5;font-weight:600}.btn-enable-all:hover:not(:disabled){background:#e3f6ec}.btn-disable-all{color:var(--red);border-color:#f0b3b3;background:#fff6f6;font-weight:600}.btn-disable-all:hover:not(:disabled){background:#ffecec}tbody tr.off td{opacity:.55}tbody tr.off td:last-child,tbody tr.off td.switch-cell{opacity:1}.count-badge{margin-left:10px;font-size:13px;font-weight:600;color:var(--muted);background:#eef1f6;border-radius:999px;padding:3px 11px;vertical-align:2px}.count-badge .cnt-ok{color:var(--green)}.count-badge .cnt-bad{color:var(--red)}.count-badge .cnt-sep{color:#c2c8d4;margin:0 7px}.filter-bar{display:flex;align-items:center;gap:14px;flex-wrap:wrap;padding:12px 16px;border-bottom:1px solid var(--line)}.filter-bar .fi{display:flex;align-items:center;gap:6px}.filter-bar label{font-size:13px;color:var(--muted);font-weight:600}.filter-bar input,.filter-bar select{height:30px;font-size:13px}.filter-bar input[type=text]{width:170px;padding:0 8px}.filter-bar input[type=date]{width:140px;padding:0 8px}.filter-bar .filter-dash{color:var(--muted)}.filter-bar .filter-clear{height:30px;padding:0 10px;font-size:13px}.tag-btn{height:auto;max-width:92px;padding:3px 9px;border-radius:6px;border:1px solid #d8e0eb;background:#f7f9fc;color:#526074;text-align:left;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;box-shadow:none;font-size:13px;font-weight:600}.tag-btn:hover{background:#eef2fa;border-color:#c7d3e4;color:#334155}
  </style>
</head>
<body><div class="app"><aside class="sidebar"><div class="brand-row"><div class="brand">AGENT-GO-PROXY</div><button class="sidebar-toggle" type="button">‹</button></div><nav><a class="nav-item" href="/">Dashboard</a><a class="nav-item" href="/routes">路由</a><a class="nav-item" href="/chains">链式代理</a><a class="nav-item" href="/openai">OPENAI</a><a class="nav-item active" href="/xai">XAI</a><a class="nav-item" href="/gemini">GEMINI</a><a class="nav-item" href="/outlook">OUTLOOK</a><a class="nav-item" href="/api-keys">API Key</a><a class="nav-item" href="/herosms">HeroSMS</a></nav></aside><main class="page">
  <div class="top"><h1>XAI · Grok 账号 <span id="account-count" class="count-badge"></span></h1><button id="login-btn" class="btn-primary" type="button">+ 登录 Grok 账号</button><button id="batch-web-login-btn" class="batch-login-btn" type="button" disabled>批量登录Grok</button><button id="refresh-all-btn" type="button" title="逐个刷新所有 Grok 账号的 token 与额度(后台异步执行)">刷新全部额度</button><button id="models-all-btn" type="button" title="逐个拉取所有 Grok 账号的可用模型目录(后台异步执行)">拉取全部模型</button><button id="avail-all-on" class="btn-enable-all" type="button" title="把全部 Grok 账号设为启用；需重新登录或 token 已过期的账号会被自动跳过（无法变是）" disabled>全部启用</button><button id="avail-all-off" class="btn-disable-all" type="button" title="把全部 Grok 账号设为停用；停用后它们不会参与 XAI 多账号调度" disabled>全部关闭</button></div>
  <div class="notice">模型接口来自 Grok 源码 <code>/v1/models</code>；额度接口来自 <code>/billing?format=credits</code>。邮箱密码登录入口已迁移到本页每行「登录Grok」。</div>
  <div id="login-box" class="login-box"><div id="login-title" class="login-title">等待浏览器登录</div><a id="login-url" class="login-url" target="_blank" rel="noopener"></a><p id="login-status" class="small"></p></div>
  <div class="panel">
    <div class="filter-bar">
      <div class="fi"><label for="filter-email">名称/邮箱</label><input id="filter-email" type="text" placeholder="包含关键字" autocomplete="off"></div>
      <div class="fi"><label for="filter-tags">标签</label><input id="filter-tags" type="text" placeholder="包含关键字" autocomplete="off"></div>
      <div class="fi"><label for="filter-status">状态</label><select id="filter-status"><option value="">全部</option><option value="ok">有效</option><option value="bad">失效</option></select></div>
      <div class="fi"><label for="filter-date-from">创建时间</label><input id="filter-date-from" type="date" title="起始日期(含)"><span class="filter-dash">~</span><input id="filter-date-to" type="date" title="结束日期(含)"></div>
      <button class="filter-clear" id="filter-clear" type="button">清空</button>
    </div>
    <table><thead><tr><th class="col-sel"><input id="select-all" class="select-all" type="checkbox" title="全选当前列表"></th><th>名称</th><th>邮箱</th><th>标签</th><th>密码</th><th>XAI User ID</th><th>Auth Mode</th><th>启用</th><th>降智</th><th>Token 过期</th><th>模型</th><th>创建时间</th><th>操作</th></tr></thead><tbody id="account-rows"></tbody></table><div id="empty" class="empty">暂无 Grok 账号，点击右上角开始登录。</div></div>
</main></div>
<script>
function esc(s){return String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))}
function fmtTime(v){if(!v)return '-';const d=new Date(v);if(!d||isNaN(d.getTime())||d.getFullYear()<2000)return '-';return d.toLocaleString('zh-CN',{hour12:false})}
function modelArray(a){const m=a.models||{};return Array.isArray(m.data)?m.data:(Array.isArray(m.models)?m.models:[])}
function modelCell(a){const arr=modelArray(a);if(!arr.length)return '<span class="small">未拉取，点「模型」</span>';return '<div class="model-list"><select>'+arr.map(x=>{const id=x.id||x.model||x.name||'';return '<option>'+esc(id)+'</option>'}).join('')+'</select><div class="small">共 '+arr.length+' 个 · '+esc(fmtTime(a.models_at))+'</div></div>'}
function tokenText(a){if(a.refresh_error)return '<span class="token-bad" title="'+esc(a.refresh_error)+'">需重新登录</span>';const at=a.token_expires_at?new Date(a.token_expires_at):null;if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return '<span class="small">未知</span>';const left=at.getTime()-Date.now();const cls=left<=0?'token-bad':(left<3600000?'token-warn':'token-ok');return '<span class="'+cls+'">'+esc(fmtTime(a.token_expires_at))+'</span>'}
// availableCell 渲染「启用」开关,与 OPENAI 页「启用」列同款胶囊 switch。
function availableCell(a){const on=a.available!==false;const title=on?'已启用：请求会参与 XAI 多账号调度；遇到 429 会自动切为否':'已停用：不会参与 XAI 多账号调度，点此手动启用';return '<td class="switch-cell"><button class="switch'+(on?' on':'')+'" data-available="'+a.id+'" type="button" title="'+esc(title)+'">'+(on?'是':'否')+'</button></td>'}
// degradedCell 渲染「降智」标记:账号因连续多次响应无思考(reasoning_tokens=0)被自动禁用时显示红色
// 「降智」徽标,否则留空。手动或批量启用、重新登录都会清除这个标记(后端 degraded 置 0)。
function degradedCell(a){if(!a.degraded)return '<td class="small" style="color:#9ca3af">-</td>';return '<td><span class="token-bad" title="连续多次响应 reasoning_tokens=0，疑似模型降智，已自动禁用；点「启用」可清除此标记并重新参与调度">降智</span></td>'}
function pwCell(a){const p=a.password||'';if(!p)return '<span class="small">-</span>';return '<span class="pw-copy" data-pw="'+esc(p)+'" title="点击复制">'+esc(p)+'</span>'}
function labelOf(a){return a.email||a.name||a.account_id||('#'+a.id)}
const shortTag=v=>{v=String(v||'');return v.length>10?v.slice(0,10)+'…':v};
function tagCell(a){return '<td><button class="tag-btn" title="'+esc(a.tags||'')+'" data-tag-id="'+a.id+'" data-tags="'+esc(a.tags||'')+'">'+esc(a.tags?shortTag(a.tags):'+')+'</button></td>'}
// isInvalid 判断账号是否失效:refresh_error(需重新登录)、status_error 报 token 吊销/401、
// 或没有有效的未过期 token(未知或已过期)。有效=登录了且 token 未过期。
function isInvalid(a){if(a.refresh_error)return true;if(a.status_error&&/token_revoked|401/i.test(a.status_error))return true;const at=a.token_expires_at?new Date(a.token_expires_at):null;if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return true;return at.getTime()<=Date.now()}
const filters={email:'',tags:'',status:'',dateFrom:'',dateTo:''};
function ymd(v){const d=v?new Date(v):null;if(!d||isNaN(d.getTime()))return '';const p=n=>String(n).padStart(2,'0');return d.getFullYear()+'-'+p(d.getMonth()+1)+'-'+p(d.getDate())}
function applyFilters(list){const kw=filters.email.trim().toLowerCase();const tag=filters.tags.trim().toLowerCase();return list.filter(a=>{if(kw&&!(String(a.name||'').toLowerCase().includes(kw)||String(a.email||'').toLowerCase().includes(kw)))return false;if(tag&&!String(a.tags||'').toLowerCase().includes(tag))return false;if(filters.status==='ok'&&isInvalid(a))return false;if(filters.status==='bad'&&!isInvalid(a))return false;if(filters.dateFrom||filters.dateTo){const d=ymd(a.created_at);if(!d)return false;if(filters.dateFrom&&d<filters.dateFrom)return false;if(filters.dateTo&&d>filters.dateTo)return false}return true})}
let allAccounts=[];let viewAccounts=[];const selectedIds=new Set();let webLoginId=null;let batchRunning=false;
function selectedInOrder(){return allAccounts.filter(a=>selectedIds.has(String(a.id))).map(a=>String(a.id))}
function selectedLoginIds(){return selectedInOrder().filter(id=>{const a=allAccounts.find(x=>String(x.id)===String(id));return a&&a.email&&a.password})}
function updateSelectUI(){const all=document.getElementById('select-all');const ids=viewAccounts.map(a=>String(a.id));const c=ids.filter(id=>selectedIds.has(id)).length;if(all){all.checked=ids.length>0&&c===ids.length;all.indeterminate=c>0&&c<ids.length}const b=document.getElementById('batch-web-login-btn');const n=selectedLoginIds().length;if(b){b.textContent='批量登录Grok'+(n?'（'+n+'）':'');b.disabled=batchRunning||!!webLoginId||!n}syncAvailAll(allAccounts);const bad=allAccounts.filter(isInvalid).length,ok=allAccounts.length-bad;document.getElementById('account-count').innerHTML=allAccounts.length?('有效：<span class="cnt-ok">'+ok+'</span><span class="cnt-sep">·</span>失效：<span class="cnt-bad">'+bad+'</span>'):''}
// renderAccounts 按当前过滤条件渲染列表(XAI 页不分页,一次性铺全部命中行)。
function renderAccounts(){viewAccounts=applyFilters(allAccounts);document.getElementById('account-rows').innerHTML=viewAccounts.map(row).join('');const empty=document.getElementById('empty');empty.style.display=viewAccounts.length?'none':'block';if(!viewAccounts.length)empty.textContent=allAccounts.length?'没有符合当前过滤条件的账号。':'暂无 Grok 账号，点击右上角开始登录。';updateSelectUI()}
function onFilterChange(){filters.email=document.getElementById('filter-email').value;filters.tags=document.getElementById('filter-tags').value;filters.status=document.getElementById('filter-status').value;filters.dateFrom=document.getElementById('filter-date-from').value;filters.dateTo=document.getElementById('filter-date-to').value;renderAccounts()}
// editTags 编辑单个账号标签(逗号或空格自便,后端只存字符串)。
async function editTags(button){const id=button.dataset.tagId||'';if(!id)return;const next=prompt('标签',button.dataset.tags||'');if(next===null)return;const rsp=await fetch('/api/xai/accounts/'+encodeURIComponent(id)+'/tags',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({tags:next.trim()})});if(!rsp.ok){alert('保存标签失败：'+await rsp.text());return}await loadAccounts()}
// syncAvailAll 按全部账号的启用状态启/禁「全部启用」「全部关闭」两个按钮:
// 全部已启用则禁「全部启用」,全部已停用则禁「全部关闭」,忙碌/无账号时都禁用。
function syncAvailAll(items){const onBtn=document.getElementById('avail-all-on'),offBtn=document.getElementById('avail-all-off');if(!onBtn||!offBtn)return;const total=items.length;const on=items.filter(a=>a.available!==false).length;const allOn=total>0&&on===total,allOff=total>0&&on===0;const busy=batchRunning||!!webLoginId||total===0;onBtn.disabled=busy||allOn;offBtn.disabled=busy||allOff}
function row(a){const stats='/stats/tokens?dim=xai_account&id='+a.id+'&name='+encodeURIComponent(a.name||a.email||a.account_id||'');const sel=selectedIds.has(String(a.id));const loginDisabled=!(a.email&&a.password);return '<tr class="row-link'+(a.available===false?' off':'')+'" data-href="'+stats+'"><td class="col-sel"><input type="checkbox" class="row-check" data-select-id="'+a.id+'"'+(sel?' checked':'')+'></td><td>'+esc(a.name||'-')+'</td><td>'+esc(a.email||'-')+'</td>'+tagCell(a)+'<td>'+pwCell(a)+'</td><td>'+esc(a.account_id||'-')+'</td><td>'+esc(a.auth_mode||'-')+'</td>'+availableCell(a)+degradedCell(a)+'<td>'+tokenText(a)+'</td><td>'+modelCell(a)+'</td><td>'+esc(fmtTime(a.created_at))+'</td><td><div class="actions"><a class="stat-link" href="'+stats+'">统计</a><button class="mini-btn" data-refresh="'+a.id+'">额度</button><button class="mini-btn" data-models="'+a.id+'">模型</button><button class="web-login-btn mini-btn" data-web-login="'+a.id+'" '+(loginDisabled?'disabled title="该行缺少邮箱或 Grok 密码"':'title="用此 XAI 行保存的邮箱和 Grok 密码自动登录"')+'>登录Grok</button><button class="delete-btn" data-delete="'+a.id+'">删除</button></div></td></tr>'}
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
document.addEventListener('change',e=>{const cb=e.target.closest('.row-check');if(cb){const id=String(cb.dataset.selectId);if(cb.checked)selectedIds.add(id);else selectedIds.delete(id);updateSelectUI();return}if(e.target&&e.target.id==='select-all'){const on=e.target.checked;for(const a of viewAccounts){const id=String(a.id);if(on)selectedIds.add(id);else selectedIds.delete(id)}document.querySelectorAll('.row-check').forEach(x=>x.checked=on);updateSelectUI();return}if(e.target&&['filter-status','filter-date-from','filter-date-to'].includes(e.target.id)){onFilterChange();return}});
document.addEventListener('input',e=>{if(e.target&&(e.target.id==='filter-email'||e.target.id==='filter-tags'))onFilterChange()});
document.getElementById('filter-clear').addEventListener('click',()=>{document.getElementById('filter-email').value='';document.getElementById('filter-tags').value='';document.getElementById('filter-status').value='';document.getElementById('filter-date-from').value='';document.getElementById('filter-date-to').value='';onFilterChange()});
document.addEventListener('click',async e=>{const pw=e.target.closest('.pw-copy');if(pw){e.stopPropagation();const v=pw.dataset.pw||'';try{await navigator.clipboard.writeText(v);const old=pw.textContent;pw.textContent='已复制';setTimeout(()=>{pw.textContent=old},900)}catch(_){}return}const b=e.target.closest('button');if(!b){if(e.target.closest('a,input,select,textarea,label,.pw-copy'))return;const tr=e.target.closest('tr.row-link');if(tr&&tr.dataset.href)location.href=tr.dataset.href;return}if(b.dataset.tagId){e.stopPropagation();editTags(b).catch(err=>alert('保存标签失败：'+err.message));return}if(b.dataset.webLogin){b.disabled=true;try{await runOneWebLogin(b.dataset.webLogin)}catch(err){alert('登录Grok失败：'+err.message)}finally{b.disabled=false;webLoginId=null;updateSelectUI()}return}if(b.dataset.available){b.disabled=true;try{const r=await fetch('/api/xai/accounts/'+b.dataset.available+'/available/toggle',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('切换启用状态失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.refresh){b.disabled=true;try{const r=await fetch('/api/xai/accounts/'+b.dataset.refresh+'/refresh',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('刷新额度失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.models){b.disabled=true;try{const r=await fetch('/api/xai/accounts/'+b.dataset.models+'/models',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('拉取模型失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.delete){if(!confirm('确认删除这个 Grok/XAI 账号吗？'))return;const r=await fetch('/api/xai/accounts/'+b.dataset.delete,{method:'DELETE'});if(!r.ok){alert('删除失败：'+await r.text());return}selectedIds.delete(String(b.dataset.delete));await loadAccounts()}});
loadAccounts().catch(e=>document.getElementById('empty').textContent='加载账号失败：'+e.message);
</script>
</body></html>
{{end}}
`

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
	writeJSON(w, map[string]any{"ok": true, "available": available}, nil)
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
    :root{--bg:#f6f7fb;--panel:#fff;--line:#dfe5ee;--text:#20242c;--muted:#6f7787;--blue:#2f6fed;--green:#139a55;--red:#c94040;--purple:#6750d8}*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,"PingFang SC","Microsoft YaHei",sans-serif}.app{display:flex;min-height:100vh}.sidebar{width:208px;flex-shrink:0;background:#fff;border-right:1px solid var(--line);padding:20px 14px;position:sticky;top:0;height:100vh}.brand-row{display:flex;align-items:center;gap:8px;padding:6px 2px 18px 10px}.brand{font-size:13px;font-weight:700;color:var(--muted);letter-spacing:.06em;flex:1}.sidebar-toggle{width:30px;height:30px;padding:0;border-radius:7px;border:1px solid var(--line);background:#fff;color:#667284;font-weight:800}.nav-item{display:block;padding:10px 12px;border-radius:8px;color:var(--text);font-weight:500;margin-bottom:4px;text-decoration:none}.nav-item:hover{background:#eef2fa}.nav-item.active{background:#eaf1ff;color:var(--blue);font-weight:600}.page{flex:1;min-width:0;padding:22px 28px 56px}.top{display:flex;align-items:center;gap:16px}.top h1{font-size:18px;font-weight:600;margin:0;flex:1}.count{color:var(--muted);font-weight:600}button{height:42px;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;font:inherit;color:var(--text);cursor:pointer}button:disabled{opacity:.6;cursor:not-allowed}.btn-primary{background:var(--blue);border-color:var(--blue);color:#fff;font-weight:600}.delete-btn{height:32px;color:var(--red);border-color:#f0b3b3;background:#fff6f6}.mini-btn,.stat-link{height:32px}.stat-link{display:inline-flex;align-items:center;justify-content:center;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;color:var(--text);text-decoration:none}.avail-btn.on{color:#0f8548;border-color:#bfe6cf;background:#f1fbf5;font-weight:600}.avail-btn.off{color:var(--red);border-color:#f0b3b3;background:#fff6f6;font-weight:600}.notice{margin-top:12px;color:var(--muted)}.login-box{display:none;margin-top:18px;padding:18px 22px;border:1px solid var(--line);border-radius:8px;background:#f8fbff}.login-box.show{display:block}.login-title{font-weight:600}.login-url{display:block;margin-top:8px;color:var(--blue);word-break:break-all}.small{font-size:12px;color:var(--muted)}.panel{margin-top:18px;background:var(--panel);border:1px solid var(--line);border-radius:8px;overflow-x:auto}table{width:100%;min-width:1160px;border-collapse:collapse}th,td{padding:14px 18px;border-bottom:1px solid var(--line);text-align:left;vertical-align:middle;white-space:nowrap}th{font-size:12px;color:#606a7a;background:#fbfcfe}tbody tr.row-link{cursor:pointer}tbody tr.row-link:hover{background:#fafcff}.empty{padding:28px;color:var(--muted);text-align:center}.pill{display:inline-block;border-radius:6px;padding:3px 9px;font-size:13px;font-weight:600;color:var(--purple);background:#f4f1ff;border:1px solid #ddd4ff}.usage{font-size:12px;line-height:1.55;color:#526074}.mini-progress{width:210px;height:7px;background:#edf1f7;border-radius:999px;overflow:hidden;margin:5px 0}.mini-progress span{display:block;height:100%;background:#3b73e6}.token-ok{color:#2f855a}.token-warn{color:#b7791f}.token-bad{color:var(--red);font-weight:600}.actions{display:grid;grid-template-columns:1fr 1fr;gap:6px}.model-list{max-width:260px;white-space:normal}.model-list select{width:230px;height:34px;border:1px solid var(--line);border-radius:7px;padding:0 10px;background:#fff}.err{color:var(--red)}.pw-copy{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;cursor:pointer;color:#3a4658;border-bottom:1px dashed #c2ccda}.pw-copy:hover{color:var(--blue);border-bottom-color:var(--blue)}
  </style>
</head>
<body><div class="app"><aside class="sidebar"><div class="brand-row"><div class="brand">AGENT-GO-PROXY</div><button class="sidebar-toggle" type="button">‹</button></div><nav><a class="nav-item" href="/">Dashboard</a><a class="nav-item" href="/routes">路由</a><a class="nav-item" href="/chains">链式代理</a><a class="nav-item" href="/openai">OPENAI</a><a class="nav-item active" href="/xai">XAI</a><a class="nav-item" href="/gemini">GEMINI</a><a class="nav-item" href="/outlook">OUTLOOK</a><a class="nav-item" href="/api-keys">API Key</a><a class="nav-item" href="/herosms">HeroSMS</a></nav></aside><main class="page">
  <div class="top"><h1>XAI · Grok 账号 <span id="account-count" class="count"></span></h1><button id="login-btn" class="btn-primary" type="button">+ 登录 Grok 账号</button><button id="refresh-all-btn" type="button" title="逐个刷新所有 Grok 账号的 token 与额度(后台异步执行)">刷新全部额度</button></div>
  <div class="notice">模型接口来自 Grok 源码 <code>/v1/models</code>；额度接口来自 <code>/billing?format=credits</code>。</div>
  <div id="login-box" class="login-box"><div id="login-title" class="login-title">等待浏览器登录</div><a id="login-url" class="login-url" target="_blank" rel="noopener"></a><p id="login-status" class="small"></p></div>
  <div class="panel"><table><thead><tr><th>名称</th><th>邮箱</th><th>密码</th><th>XAI User ID</th><th>Auth Mode</th><th>可用性</th><th>Token 过期</th><th>模型</th><th>创建时间</th><th>操作</th></tr></thead><tbody id="account-rows"></tbody></table><div id="empty" class="empty">暂无 Grok 账号，点击右上角开始登录。</div></div>
</main></div>
<script>
function esc(s){return String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))}
function fmtTime(v){if(!v)return '-';const d=new Date(v);if(!d||isNaN(d.getTime())||d.getFullYear()<2000)return '-';return d.toLocaleString('zh-CN',{hour12:false})}
function modelArray(a){const m=a.models||{};return Array.isArray(m.data)?m.data:(Array.isArray(m.models)?m.models:[])}
function modelCell(a){const arr=modelArray(a);if(!arr.length)return '<span class="small">未拉取，点「模型」</span>';return '<div class="model-list"><select>'+arr.map(x=>{const id=x.id||x.model||x.name||'';return '<option>'+esc(id)+'</option>'}).join('')+'</select><div class="small">共 '+arr.length+' 个 · '+esc(fmtTime(a.models_at))+'</div></div>'}
function usageCell(a){if(a.refresh_error)return '<span class="err" title="'+esc(a.refresh_error)+'">账号失效</span>';if(a.status_error)return '<span class="err" title="'+esc(a.status_error)+'">查询失败</span>';const st=a.status||{},cfg=st.config||{},period=cfg.currentPeriod||cfg.current_period||{};const raw=cfg.creditUsagePercent??cfg.credit_usage_percent;const pct=raw===undefined?NaN:Number(raw);const tier=st.subscriptionTier||st.subscription_tier||'';if(!Number.isFinite(pct)){if(period&&period.end)return '<span class="small">Free 周额度：未知 · 截至 '+esc(fmtTime(period.end))+'</span>';return '<span class="small">未查询</span>'}const left=Math.max(0,100-pct);return '<div class="usage">'+(tier?'<div><span class="pill">'+esc(tier)+'</span></div>':'')+'<div>已用 '+pct.toFixed(1).replace(/\.0$/,'')+'% · 剩余 '+left.toFixed(1).replace(/\.0$/,'')+'%</div><div class="mini-progress"><span style="width:'+Math.min(100,Math.max(0,pct))+'%"></span></div><div class="small">'+esc(period.end?('截至 '+fmtTime(period.end)):(a.status_at?('拉取于 '+fmtTime(a.status_at)):''))+'</div></div>'}
function tokenText(a){if(a.refresh_error)return '<span class="token-bad" title="'+esc(a.refresh_error)+'">需重新登录</span>';const at=a.token_expires_at?new Date(a.token_expires_at):null;if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return '<span class="small">未知</span>';const left=at.getTime()-Date.now();const cls=left<=0?'token-bad':(left<3600000?'token-warn':'token-ok');return '<span class="'+cls+'">'+esc(fmtTime(a.token_expires_at))+'</span>'}
function availableCell(a){const on=a.available!==false;const title=on?'可用：请求会参与 XAI 多账号调度；遇到 429 会自动切为否':'不可用：不会参与 XAI 多账号调度，点此手动恢复';return '<button class="mini-btn avail-btn '+(on?'on':'off')+'" data-available="'+a.id+'" title="'+esc(title)+'">'+(on?'是':'否')+'</button>'}
function pwCell(a){const p=a.password||'';if(!p)return '<span class="small">-</span>';return '<span class="pw-copy" data-pw="'+esc(p)+'" title="点击复制">'+esc(p)+'</span>'}
function row(a){const stats='/stats/tokens?dim=xai_account&id='+a.id+'&name='+encodeURIComponent(a.name||a.email||a.account_id||'');return '<tr class="row-link" data-href="'+stats+'"><td>'+esc(a.name||'-')+'</td><td>'+esc(a.email||'-')+'</td><td>'+pwCell(a)+'</td><td>'+esc(a.account_id||'-')+'</td><td>'+esc(a.auth_mode||'-')+'</td><td>'+availableCell(a)+'</td><td>'+tokenText(a)+'</td><td>'+modelCell(a)+'</td><td>'+esc(fmtTime(a.created_at))+'</td><td><div class="actions"><a class="stat-link" href="'+stats+'">统计</a><button class="mini-btn" data-refresh="'+a.id+'">额度</button><button class="mini-btn" data-models="'+a.id+'">模型</button><button class="delete-btn" data-delete="'+a.id+'">删除</button></div></td></tr>'}
async function loadAccounts(){const r=await fetch('/api/xai/accounts',{cache:'no-store'});if(!r.ok)throw new Error(await r.text());const list=await r.json()||[];document.getElementById('account-rows').innerHTML=list.map(row).join('');document.getElementById('empty').style.display=list.length?'none':'block';document.getElementById('account-count').textContent=list.length?('有：'+list.length):''}
async function beginLogin(){const name=prompt('账号名称（可选）','');if(name===null)return;const tab=window.open('about:blank','_blank');const btn=document.getElementById('login-btn');btn.disabled=true;try{const rsp=await fetch('/api/xai/logins',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:name.trim()})});if(!rsp.ok)throw new Error(await rsp.text());const task=await rsp.json();if(task.auth_url){if(tab&&!tab.closed)tab.location.href=task.auth_url;else window.open(task.auth_url,'_blank','noopener')}const box=document.getElementById('login-box'),link=document.getElementById('login-url');box.classList.add('show');link.href=task.auth_url||'#';link.textContent=task.auth_url||'';document.getElementById('login-title').textContent='等待浏览器登录';document.getElementById('login-status').textContent='请在新标签页完成 Grok/xAI 登录…';pollLogin(task.id)}catch(e){if(tab&&!tab.closed)tab.close();alert('启动登录失败：'+e.message);btn.disabled=false}}
async function pollLogin(id){try{const rsp=await fetch('/api/xai/logins/'+encodeURIComponent(id),{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());const task=await rsp.json();if(task.state==='waiting'){setTimeout(()=>pollLogin(id),1000);return}document.getElementById('login-btn').disabled=false;if(task.state==='completed'){document.getElementById('login-box').classList.remove('show');await loadAccounts();return}document.getElementById('login-title').textContent='登录未完成';document.getElementById('login-status').textContent=task.error||task.state}catch(e){document.getElementById('login-btn').disabled=false;document.getElementById('login-status').textContent='查询登录状态失败：'+e.message}}
document.getElementById('login-btn').addEventListener('click',beginLogin);
function setupBatchButton(opts){const btn=document.getElementById(opts.btnId);if(!btn)return;let timer=null;const setLabel=(text,busy)=>{btn.textContent=text;btn.disabled=!!busy};async function poll(announce){let st;try{const rsp=await fetch(opts.statusURL,{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());st=await rsp.json()}catch(err){timer=null;setLabel(opts.label,false);return}await loadAccounts().catch(()=>{});if(st.running){setLabel(opts.busyLabel+' '+st.done+'/'+st.total+'…',true);timer=setTimeout(()=>poll(announce),2000);return}timer=null;setLabel(opts.label,false);if(announce&&st.total&&st.failed)alert(opts.doneLabel+'：成功 '+st.ok+' 个，失败 '+st.failed+' 个。\n\n'+(st.errors||[]).join('\n'))}btn.addEventListener('click',async()=>{if(timer)return;setLabel('启动中…',true);try{const rsp=await fetch(opts.startURL,{method:'POST'});if(!rsp.ok&&rsp.status!==409)throw new Error(await rsp.text());if(rsp.ok){const r=await rsp.json();if(!r.total){setLabel(opts.label,false);alert('暂无 Grok/XAI 账号可操作。');return}}}catch(err){setLabel(opts.label,false);alert('发起失败：'+err.message);return}poll(true)});fetch(opts.statusURL,{cache:'no-store'}).then(r=>r.json()).then(st=>{if(st&&st.running){setLabel(opts.busyLabel+' '+st.done+'/'+st.total+'…',true);timer=setTimeout(()=>poll(false),2000)}}).catch(()=>{})}
setupBatchButton({btnId:'refresh-all-btn',startURL:'/api/xai/accounts/refresh-all',statusURL:'/api/xai/refresh-all',label:'刷新全部额度',busyLabel:'刷新中',doneLabel:'刷新完成'});document.addEventListener('click',async e=>{const pw=e.target.closest('.pw-copy');if(pw){e.stopPropagation();const v=pw.dataset.pw||'';try{await navigator.clipboard.writeText(v);const old=pw.textContent;pw.textContent='已复制';setTimeout(()=>{pw.textContent=old},900)}catch(_){}return}const b=e.target.closest('button');if(!b){if(e.target.closest('a,input,select,textarea,label,.pw-copy'))return;const tr=e.target.closest('tr.row-link');if(tr&&tr.dataset.href)location.href=tr.dataset.href;return}if(b.dataset.available){b.disabled=true;try{const r=await fetch('/api/xai/accounts/'+b.dataset.available+'/available/toggle',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('切换可用性失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.refresh){b.disabled=true;try{const r=await fetch('/api/xai/accounts/'+b.dataset.refresh+'/refresh',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('刷新额度失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.models){b.disabled=true;try{const r=await fetch('/api/xai/accounts/'+b.dataset.models+'/models',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('拉取模型失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.delete){if(!confirm('确认删除这个 Grok/XAI 账号吗？'))return;const r=await fetch('/api/xai/accounts/'+b.dataset.delete,{method:'DELETE'});if(!r.ok){alert('删除失败：'+await r.text());return}await loadAccounts()}});loadAccounts().catch(e=>document.getElementById('empty').textContent='加载失败：'+e.message);
</script>
</body></html>
{{end}}
`

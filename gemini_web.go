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
<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>GEMINI · AGENT-GO-PROXY</title><link rel="icon" type="image/jpeg" href="/assets/favicon.jpg"><style>
:root{--bg:#f6f7fb;--panel:#fff;--line:#dfe5ee;--text:#20242c;--muted:#6f7787;--blue:#2f6fed;--red:#c94040;--green:#139a55}*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,"PingFang SC","Microsoft YaHei",sans-serif}.app{display:flex;min-height:100vh}.sidebar{width:208px;flex-shrink:0;background:#fff;border-right:1px solid var(--line);padding:20px 14px;position:sticky;top:0;height:100vh}.brand-row{display:flex;align-items:center;gap:8px;padding:6px 2px 18px 10px}.brand{font-size:13px;font-weight:700;color:var(--muted);letter-spacing:.06em;flex:1}.sidebar-toggle{width:30px;height:30px;padding:0;border-radius:7px;border:1px solid var(--line);background:#fff}.nav-item{display:block;padding:10px 12px;border-radius:8px;color:var(--text);font-weight:500;margin-bottom:4px;text-decoration:none}.nav-item:hover{background:#eef2fa}.nav-item.active{background:#eaf1ff;color:var(--blue);font-weight:600}.page{flex:1;min-width:0;padding:22px 28px 56px}.top{display:flex;align-items:center;gap:16px}.top h1{font-size:18px;margin:0;flex:1}.count{color:var(--muted)}button{height:42px;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;font:inherit;cursor:pointer}.btn-primary{background:var(--blue);border-color:var(--blue);color:#fff;font-weight:600}.notice{margin-top:12px;color:var(--muted)}.login-box{display:none;margin-top:18px;padding:18px 22px;border:1px solid var(--line);border-radius:8px;background:#f8fbff}.login-box.show{display:block}.login-url{display:block;margin-top:8px;color:var(--blue);word-break:break-all}.small{font-size:12px;color:var(--muted)}.panel{margin-top:18px;background:#fff;border:1px solid var(--line);border-radius:8px;overflow-x:auto}table{width:100%;min-width:1380px;border-collapse:collapse}th,td{padding:14px 18px;border-bottom:1px solid var(--line);text-align:left;white-space:nowrap;vertical-align:middle}th{font-size:12px;color:#606a7a;background:#fbfcfe}tbody tr.row-link{cursor:pointer}tbody tr.row-link:hover{background:#fafcff}.empty{padding:28px;color:var(--muted);text-align:center}.mini-btn,.stat-link{height:32px}.stat-link{display:inline-flex;align-items:center;justify-content:center;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;color:var(--text);text-decoration:none}.delete-btn{height:32px;color:var(--red);border-color:#f0b3b3;background:#fff6f6}.token-ok{color:#2f855a}.token-warn{color:#b7791f}.token-bad{color:var(--red);font-weight:600}.actions{display:grid;grid-template-columns:1fr 1fr;gap:6px}.err{color:var(--red)}.model-list{max-width:260px;white-space:normal}.model-list select{width:230px;height:34px;border:1px solid var(--line);border-radius:7px;padding:0 10px;background:#fff}.quota-cell{min-width:460px;max-width:560px;white-space:normal}.quota-groups{display:grid;grid-template-columns:1fr 1fr;gap:10px}.quota-group{border:1px solid var(--line);border-radius:8px;background:#fbfcfe;padding:10px 12px}.quota-title{font-weight:700;margin-bottom:7px}.quota-row{display:grid;grid-template-columns:minmax(72px,1fr) 48px 72px;align-items:center;gap:8px;margin-top:6px}.quota-name{font-size:12px;color:var(--muted);overflow:hidden;text-overflow:ellipsis}.quota-pct{font-weight:700;text-align:right}.quota-bar{display:block;height:7px;border-radius:999px;background:#e7ebf2;overflow:hidden}.quota-fill{display:block;height:100%;background:var(--green);border-radius:999px}.quota-fill.warn{background:#d99b25}.quota-fill.bad{background:var(--red)}
</style></head><body><div class="app"><aside class="sidebar"><div class="brand-row"><div class="brand">AGENT-GO-PROXY</div><button class="sidebar-toggle">‹</button></div><nav><a class="nav-item" href="/">Dashboard</a><a class="nav-item" href="/routes">路由</a><a class="nav-item" href="/chains">链式代理</a><a class="nav-item" href="/openai">OPENAI</a><a class="nav-item" href="/xai">XAI</a><a class="nav-item active" href="/gemini">GEMINI</a><a class="nav-item" href="/outlook">OUTLOOK</a><a class="nav-item" href="/api-keys">API Key</a><a class="nav-item" href="/herosms">HeroSMS</a></nav></aside><main class="page"><div class="top"><h1>GEMINI · Antigravity 账号 <span id="account-count" class="count"></span></h1><button id="login-btn" class="btn-primary">+ 登录 Gemini 账号</button><button id="refresh-all-btn">刷新全部额度</button></div><div class="notice">按 Antigravity OAuth consumer 登录；对话接口走 <code>daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse</code>。</div><div id="login-box" class="login-box"><div id="login-title">等待浏览器登录</div><a id="login-url" class="login-url" target="_blank" rel="noopener"></a><p id="login-status" class="small"></p></div><div class="panel"><table><thead><tr><th>名称</th><th>邮箱</th><th>Google User ID</th><th>Auth Mode</th><th>额度</th><th>Token 过期</th><th>模型</th><th>创建时间</th><th>操作</th></tr></thead><tbody id="account-rows"></tbody></table><div id="empty" class="empty">暂无 Gemini 账号，点击右上角开始登录。</div></div></main></div><script>
function esc(s){return String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]))}function fmtTime(v){if(!v)return '-';const d=new Date(v);if(!d||isNaN(d.getTime())||d.getFullYear()<2000)return '-';return d.toLocaleString('zh-CN',{hour12:false})}function modelArray(a){const m=a.models||{};return Array.isArray(m.data)?m.data:(Array.isArray(m.models)?m.models:[])}function modelLabel(id){id=String(id||'');return id.replace(/-/g,' ').replace(/\b\w/g,c=>c.toUpperCase()).replace(/Gpt Oss/i,'GPT-OSS').replace(/Gemini (\d) /,'Gemini $1.').replace(/(Low|Medium|High)$/,' · $1')}function modelCell(a){const arr=modelArray(a).filter(x=>{const id=String(x.id||x.model||x.name||x||'');return id&&/^(gemini|claude|gpt-oss)/.test(id)&&!/^(chat_|tab_|models\/)/.test(id)});const selected=a.selected_model||'gemini-3.7-flash-medium';const base=['gemini-3.7-flash-medium','gemini-3.7-flash-high','gemini-3.7-flash-low','gemini-3.6-flash-medium','gemini-3.5-flash-low','gemini-3.1-pro-low','claude-sonnet-4-6','claude-opus-4-6-thinking','gpt-oss-120b-medium'];const ids=[];base.concat(arr.map(x=>x.id||x.model||x.name||String(x))).forEach(id=>{id=String(id||'');if(id&&!ids.includes(id))ids.push(id)});return '<div class="model-list"><select data-model-setting="'+a.id+'">'+ids.map(id=>'<option value="'+esc(id)+'"'+(id===selected?' selected':'')+'>'+esc(modelLabel(id))+'</option>').join('')+'</select><div class="small">当前：'+esc(modelLabel(selected))+' · '+(arr.length?('共 '+arr.length+' 个'):'默认列表')+'</div></div>'}function tokenText(a){if(a.refresh_error)return '<span class="token-bad" title="'+esc(a.refresh_error)+'">需重新登录</span>';const at=a.token_expires_at?new Date(a.token_expires_at):null;if(!at||isNaN(at.getTime()))return '<span class="small">未知</span>';const left=at.getTime()-Date.now();const cls=left<=0?'token-bad':(left<3600000?'token-warn':'token-ok');return '<span class="'+cls+'">'+esc(fmtTime(a.token_expires_at))+'</span>'}function bucketLabel(b){const w=String(b.window||'');if(w==='weekly')return '周额度';if(w==='5h')return '5小时';return b.displayName||b.bucketId||'-'}function pctClass(p){return p<=15?'bad':(p<=40?'warn':'')}function quotaCell(a){if(a.status_error)return '<div class="quota-cell"><span class="token-bad">'+esc(a.status_error)+'</span></div>';const groups=Array.isArray(a.status?.groups)?a.status.groups:[];if(!groups.length)return '<div class="quota-cell"><span class="small">未刷新</span></div>';return '<div class="quota-cell"><div class="quota-groups">'+groups.map(g=>{const buckets=Array.isArray(g.buckets)?g.buckets:[];return '<div class="quota-group"><div class="quota-title">'+esc(g.displayName||'-')+'</div>'+buckets.map(b=>{const pct=Math.max(0,Math.min(100,Math.round(Number(b.remainingFraction||0)*100)));return '<div class="quota-row" title="'+esc(b.description||('reset: '+(b.resetTime||'')))+'"><span class="quota-name">'+esc(bucketLabel(b))+'</span><span class="quota-pct">'+pct+'%</span><span class="quota-bar"><span class="quota-fill '+pctClass(pct)+'" style="width:'+pct+'%"></span></span></div>'}).join('')+'</div>'}).join('')+'</div></div>'}function row(a){const stats='/stats/tokens?dim=gemini_account&id='+a.id+'&name='+encodeURIComponent(a.name||a.email||a.account_id||'');return '<tr class="row-link" data-href="'+stats+'"><td>'+esc(a.name||'-')+'</td><td>'+esc(a.email||'-')+'</td><td>'+esc(a.account_id||'-')+'</td><td>'+esc(a.auth_mode||'-')+'</td><td>'+quotaCell(a)+'</td><td>'+tokenText(a)+'</td><td>'+modelCell(a)+'</td><td>'+esc(fmtTime(a.created_at))+'</td><td><div class="actions"><a class="stat-link" href="'+stats+'">统计</a><button class="mini-btn" data-refresh="'+a.id+'">额度</button><button class="mini-btn" data-models="'+a.id+'">模型</button><button class="delete-btn" data-delete="'+a.id+'">删除</button></div></td></tr>'}async function loadAccounts(){const r=await fetch('/api/gemini/accounts',{cache:'no-store'});if(!r.ok)throw new Error(await r.text());const list=await r.json()||[];document.getElementById('account-rows').innerHTML=list.map(row).join('');document.getElementById('empty').style.display=list.length?'none':'block';document.getElementById('account-count').textContent=list.length?('有：'+list.length):''}async function beginLogin(){const name=prompt('账号名称（可选）','');if(name===null)return;const tab=window.open('about:blank','_blank');const btn=document.getElementById('login-btn');btn.disabled=true;try{const rsp=await fetch('/api/gemini/logins',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:name.trim()})});if(!rsp.ok)throw new Error(await rsp.text());const task=await rsp.json();if(task.auth_url){if(tab&&!tab.closed)tab.location.href=task.auth_url;else window.open(task.auth_url,'_blank','noopener')}document.getElementById('login-box').classList.add('show');const link=document.getElementById('login-url');link.href=task.auth_url||'#';link.textContent=task.auth_url||'';document.getElementById('login-status').textContent='请在新标签页完成 Google 授权…';pollLogin(task.id)}catch(e){if(tab&&!tab.closed)tab.close();alert('启动登录失败：'+e.message);btn.disabled=false}}async function pollLogin(id){try{const rsp=await fetch('/api/gemini/logins/'+encodeURIComponent(id),{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());const t=await rsp.json();if(t.state==='waiting'){setTimeout(()=>pollLogin(id),1000);return}document.getElementById('login-btn').disabled=false;if(t.state==='completed'){document.getElementById('login-box').classList.remove('show');await loadAccounts();return}document.getElementById('login-status').textContent=t.error||t.state}catch(e){document.getElementById('login-btn').disabled=false;document.getElementById('login-status').textContent='查询失败：'+e.message}}function setupBatchButton(){const btn=document.getElementById('refresh-all-btn');let timer=null;const set=(t,b)=>{btn.textContent=t;btn.disabled=!!b};async function poll(announce){let st;try{const rsp=await fetch('/api/gemini/refresh-all',{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());st=await rsp.json()}catch(e){timer=null;set('刷新全部额度',false);return}await loadAccounts().catch(()=>{});if(st.running){set('刷新中 '+st.done+'/'+st.total+'…',true);timer=setTimeout(()=>poll(announce),2000);return}timer=null;set('刷新全部额度',false);if(announce&&st.total&&st.failed)alert('刷新完成：成功 '+st.ok+' 个，失败 '+st.failed+' 个。\n\n'+(st.errors||[]).join('\n'))}btn.addEventListener('click',async()=>{if(timer)return;set('启动中…',true);try{const rsp=await fetch('/api/gemini/accounts/refresh-all',{method:'POST'});if(!rsp.ok&&rsp.status!==409)throw new Error(await rsp.text());if(rsp.ok){const r=await rsp.json();if(!r.total){set('刷新全部额度',false);alert('暂无 Gemini 账号可操作。');return}}}catch(e){set('刷新全部额度',false);alert('发起失败：'+e.message);return}poll(true)});fetch('/api/gemini/refresh-all',{cache:'no-store'}).then(r=>r.json()).then(st=>{if(st&&st.running){set('刷新中 '+st.done+'/'+st.total+'…',true);timer=setTimeout(()=>poll(false),2000)}}).catch(()=>{})}setupBatchButton();document.getElementById('login-btn').onclick=beginLogin;document.addEventListener('change',async e=>{const s=e.target.closest('[data-model-setting]');if(!s)return;try{const r=await fetch('/api/gemini/accounts/'+s.dataset.modelSetting+'/settings',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({selected_model:s.value})});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('保存模型失败：'+err.message)}});document.addEventListener('click',async e=>{const b=e.target.closest('button');if(!b){if(e.target.closest('a,input,select,label'))return;const tr=e.target.closest('tr.row-link');if(tr&&tr.dataset.href)location.href=tr.dataset.href;return}if(b.dataset.refresh){b.disabled=true;try{const r=await fetch('/api/gemini/accounts/'+b.dataset.refresh+'/refresh',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('刷新失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.models){b.disabled=true;try{const r=await fetch('/api/gemini/accounts/'+b.dataset.models+'/models',{method:'POST'});if(!r.ok)throw new Error(await r.text());await loadAccounts()}catch(err){alert('拉取模型失败：'+err.message)}finally{b.disabled=false}}if(b.dataset.delete){if(!confirm('确认删除这个 Gemini 账号吗？'))return;const r=await fetch('/api/gemini/accounts/'+b.dataset.delete,{method:'DELETE'});if(!r.ok){alert('删除失败：'+await r.text());return}await loadAccounts()}});loadAccounts().catch(e=>document.getElementById('empty').textContent='加载失败：'+e.message);
</script></body></html>{{end}}`

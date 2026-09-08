package main

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
)

func (p *proxyServer) handleAPIKeysPage(w http.ResponseWriter, r *http.Request) {
	if err := baseTemplate.ExecuteTemplate(w, "apikeys", nil); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (p *proxyServer) handleAPIKeysList(w http.ResponseWriter, r *http.Request) {
	keys, err := p.store.ListAPIKeys(r.Context())
	writeJSON(w, keys, err)
}

func (p *proxyServer) handleAPIKeyCreate(w http.ResponseWriter, r *http.Request) {
	var key APIKey
	if err := json.NewDecoder(r.Body).Decode(&key); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	id, err := p.store.CreateAPIKey(r.Context(), key)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "id": id}, nil)
}

func (p *proxyServer) handleAPIKeyUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad api key id", http.StatusBadRequest)
		return
	}
	var key APIKey
	if err := json.NewDecoder(r.Body).Decode(&key); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := p.store.UpdateAPIKey(r.Context(), id, key); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "api key not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPIKeyToggle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad api key id", http.StatusBadRequest)
		return
	}
	enabled, err := p.store.ToggleAPIKey(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "api key not found", http.StatusNotFound)
			return
		}
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "enabled": enabled}, nil)
}

func (p *proxyServer) handleAPIKeyDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad api key id", http.StatusBadRequest)
		return
	}
	if err := p.store.DeleteAPIKey(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "api key not found", http.StatusNotFound)
			return
		}
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleGetActiveProvider(w http.ResponseWriter, r *http.Request) {
	enabled, err := p.store.GetAPIKeyDirectEnabled(r.Context())
	if err != nil {
		enabled = true
	}
	provider, err := p.store.GetActiveDirectProvider(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "enabled": enabled, "provider": provider}, nil)
}

func (p *proxyServer) handleSetActiveProvider(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Enabled  *bool  `json:"enabled"`
		Provider string `json:"provider"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if input.Enabled != nil {
		if err := p.store.SetAPIKeyDirectEnabled(r.Context(), *input.Enabled); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	if input.Provider != "" {
		if err := p.store.SetActiveDirectProvider(r.Context(), input.Provider); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
	}
	enabled, _ := p.store.GetAPIKeyDirectEnabled(r.Context())
	provider, _ := p.store.GetActiveDirectProvider(r.Context())
	writeJSON(w, map[string]any{"ok": true, "enabled": enabled, "provider": provider}, nil)
}

const apiKeysHTML = `
{{define "apikeys"}}
<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>API Key · AGENT-GO-PROXY</title>
  <link rel="icon" type="image/jpeg" href="/assets/favicon.jpg">
  <style>
    :root{--bg:#f6f7fb;--panel:#fff;--line:#dfe5ee;--text:#20242c;--muted:#6f7787;--blue:#2f6fed;--green:#139a55;--orange:#d46f1e;--red:#c94040;--purple:#6750d8}
    *{box-sizing:border-box} body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,"PingFang SC","Microsoft YaHei",sans-serif}
    .app{display:flex;min-height:100vh}
    .sidebar{width:208px;flex-shrink:0;background:#fff;border-right:1px solid var(--line);padding:20px 14px;position:sticky;top:0;align-self:flex-start;height:100vh;transition:width .16s ease,padding .16s ease}
    .sidebar .brand-row{display:flex;align-items:center;gap:8px;padding:6px 2px 18px 10px}.sidebar .brand{font-size:13px;font-weight:700;color:var(--muted);letter-spacing:.06em;flex:1;white-space:nowrap;overflow:hidden}
    .sidebar-toggle{width:30px;height:30px;padding:0;border-radius:7px;border:1px solid var(--line);background:#fff;color:#667284;font-weight:800}
    .app.sidebar-collapsed .sidebar{width:58px;padding-left:10px;padding-right:10px}.app.sidebar-collapsed .brand{display:none}.app.sidebar-collapsed .nav-item{padding:10px 0;text-align:center;font-size:0}.app.sidebar-collapsed .nav-item::first-letter{font-size:15px}.app.sidebar-collapsed .sidebar-toggle{transform:rotate(180deg)}
    .nav-item{display:block;padding:10px 12px;border-radius:8px;color:var(--text);font-weight:500;margin-bottom:4px;text-decoration:none}
    .nav-item:hover{background:#eef2fa}
    .nav-item.active{background:#eaf1ff;color:var(--blue);font-weight:600}
    .page{flex:1;min-width:0;padding:22px 28px 56px}
    .top{display:flex;align-items:center;gap:16px}.top h1{font-size:18px;font-weight:600;margin:0;flex:1}
    button{cursor:pointer;height:42px;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;font:inherit;color:var(--text)}
    .btn-primary{background:var(--blue);border-color:var(--blue);color:#fff;font-weight:600}
    .btn-primary:hover{background:#265fd0}
    .table{margin-top:18px;background:var(--panel);border:1px solid var(--line);border-radius:8px;box-shadow:0 1px 3px rgba(20,30,50,.05);overflow-x:auto}
    table{width:100%;border-collapse:collapse}
    th,td{padding:16px 18px;border-bottom:1px solid var(--line);text-align:left;vertical-align:middle}
    tbody tr:last-child td{border-bottom:0}
    tbody tr.row-link{cursor:pointer}tbody tr.row-link:hover{background:#fafcff}
    th{font-size:12px;color:#606a7a;font-weight:600;letter-spacing:.04em;background:#fbfcfe}
    .mono{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:13px}
    .muted{color:var(--muted)}
    .action{display:inline-flex;align-items:center;justify-content:center;min-width:44px;height:30px;border:1px solid var(--line);padding:0 12px;border-radius:7px;background:#fff;font-weight:500}
    .action + .action{margin-left:6px}
    .delete-btn{color:var(--red);border-color:#f0b3b3;background:#fff6f6}.delete-btn:hover{background:#fff1f1;border-color:#e07d7d}
    .overlay{display:none;position:fixed;inset:0;background:rgba(22,28,40,.4);align-items:center;justify-content:center;z-index:20}
    .overlay.show{display:flex}
    .modal{width:460px;max-width:calc(100vw - 32px);background:#fff;border-radius:12px;box-shadow:0 12px 40px rgba(20,30,50,.24);padding:24px}
    .modal h2{margin:0 0 18px;font-size:16px}
    .field{margin-bottom:14px}
    .field label{display:block;font-size:12px;font-weight:600;color:var(--muted);margin-bottom:6px}
    .field input,.field select{width:100%;height:40px;border:1px solid var(--line);border-radius:7px;padding:0 12px;font:inherit;color:var(--text);background:#fff}
    .modal-actions{display:flex;justify-content:flex-end;gap:10px;margin-top:22px}
    .empty{padding:38px 16px;text-align:center;color:var(--muted)}
    .err{color:var(--red);font-size:13px;min-height:18px;margin-top:4px}
    .switch{position:relative;display:inline-block;width:42px;height:24px;vertical-align:middle;cursor:pointer}
    .switch input{opacity:0;width:0;height:0;position:absolute}
    .switch .slider{position:absolute;inset:0;background:#cbd3df;border-radius:24px;transition:background .16s ease}
    .switch .slider::before{content:"";position:absolute;height:18px;width:18px;left:3px;top:3px;background:#fff;border-radius:50%;transition:transform .16s ease;box-shadow:0 1px 2px rgba(20,30,50,.25)}
    .switch input:checked + .slider{background:var(--green)}
    .switch input:checked + .slider::before{transform:translateX(18px)}
    .channel-card{margin-top:16px;padding:16px 20px;background:#fff;border:1px solid var(--line);border-radius:8px;box-shadow:0 1px 3px rgba(20,30,50,.04)}
    .channel-head{display:flex;align-items:center;justify-content:space-between;gap:16px}
    .channel-title-box{flex:1}
    .channel-title{font-size:14px;font-weight:700;color:var(--text);display:flex;align-items:center;gap:8px}
    .channel-subtitle{font-size:12px;color:var(--muted);margin-top:3px}
    .channel-badge{font-size:11px;font-weight:600;padding:2px 8px;border-radius:10px;background:#eef7ed;color:var(--green);transition:all .15s ease}
    .channel-body{margin-top:14px;padding-top:14px;border-top:1px dashed var(--line);transition:opacity .15s ease}
    .channel-body.disabled{opacity:.42;pointer-events:none;filter:grayscale(.6)}
    .channel-options{display:flex;flex-wrap:wrap;gap:10px;align-items:center}
    .channel-opt{display:inline-flex;align-items:center;gap:6px;cursor:pointer;padding:6px 14px;border:1px solid var(--line);border-radius:7px;background:#fbfcfe;font-weight:500;font-size:13px;transition:all .15s ease}
    .channel-opt:hover{border-color:#b8c7dc;background:#f3f6fb}
    .channel-opt input{margin:0;cursor:pointer}
    .channel-opt.active{background:#eaf1ff;border-color:var(--blue);color:var(--blue);font-weight:600}
    .channel-desc{margin-top:10px;font-size:12px;color:var(--muted);line-height:1.45}
  </style>
</head>
<body>
<div class="app">
  <aside class="sidebar">
    <div class="brand-row"><div class="brand">AGENT-GO-PROXY</div><button class="sidebar-toggle" id="sidebar-toggle" type="button" title="收起/展开侧栏">‹</button></div>
    <nav>
      <a class="nav-item" href="/">Dashboard</a>
      <a class="nav-item" href="/routes">路由</a>
      <a class="nav-item" href="/chains">链式代理</a>
      <a class="nav-item" href="/openai">OPENAI</a>
      <a class="nav-item" href="/xai">XAI</a>
      <a class="nav-item" href="/gemini">GEMINI</a>
      <a class="nav-item" href="/outlook">OUTLOOK</a>
      <a class="nav-item active" href="/api-keys">API Key</a>
      <a class="nav-item" href="/herosms">HeroSMS</a>
    </nav>
  </aside>
  <main class="page">
    <div class="top"><h1>API Key · 密钥配置</h1><button class="btn-primary" id="add-btn">+ 添加配置</button></div>
    <div class="channel-card">
      <div class="channel-head">
        <div class="channel-title-box">
          <div class="channel-title">
            <span>API Key 直连通道总开关</span>
            <span id="channel-badge" class="channel-badge">已开启直连</span>
          </div>
          <div class="channel-subtitle">开启后拦截客户端带有 Key 的请求走内部账号池；关闭时不走 Key 拦截，请求按优先级直接走【链式代理】/【路由】/【官方默认上游】。</div>
        </div>
        <div>
          <label class="switch" title="开启/关闭 API Key 直连模式"><input type="checkbox" id="direct-enabled-toggle" checked><span class="slider"></span></label>
        </div>
      </div>
      <div class="channel-body" id="channel-body">
        <div style="font-size:12px;font-weight:600;color:var(--muted);margin-bottom:8px">全局通道接管（客户端固定一套 Key 与 Model，在此随时点选生效）：</div>
        <div class="channel-options" id="channel-options">
          <label class="channel-opt"><input type="radio" name="direct-channel" value="by_key"><span>按 Key 原样分流（默认）</span></label>
          <label class="channel-opt"><input type="radio" name="direct-channel" value="openai"><span>统一走 GPT Free 账号池</span></label>
          <label class="channel-opt"><input type="radio" name="direct-channel" value="gemini"><span>统一走 Gemini 账号池</span></label>
          <label class="channel-opt"><input type="radio" name="direct-channel" value="xai"><span>统一走 XAI / Grok 账号池</span></label>
        </div>
        <div class="channel-desc">💡 说明：开启状态下，无论客户端配置哪个已启用的 Key，只要选择对应通道即可动态改写路由并匹配有效模型，无需修改 <code>~/.codex/config.toml</code>。</div>
      </div>
    </div>
    <section class="table">
      <table>
        <thead><tr><th>名称</th><th>API Key</th><th style="width:120px">代理类型</th><th style="width:90px">启用</th><th style="width:150px">操作</th></tr></thead>
        <tbody id="key-rows"></tbody>
      </table>
      <div class="empty" id="empty-tip" style="display:none">还没有配置。点击右上角「添加配置」新建一个。</div>
    </section>
  </main>
</div>

<div class="overlay" id="modal-overlay">
  <div class="modal">
    <h2 id="modal-title">添加配置</h2>
    <div class="field"><label>名称</label><input id="f-name" placeholder="便于识别的名称，可留空"></div>
    <div class="field"><label>API Key</label><input id="f-api-key" placeholder="sk-..." autocomplete="off"></div>
    <div class="field"><label>代理类型</label><select id="f-provider"><option value="openai">OPENAI / GPT</option><option value="xai">XAI / Grok</option><option value="gemini">GEMINI / Antigravity</option></select></div>
    <div class="err" id="modal-err"></div>
    <div class="modal-actions">
      <button id="cancel-btn">取消</button>
      <button class="btn-primary" id="save-btn">保存</button>
    </div>
  </div>
</div>

<script>
const appEl = document.querySelector('.app');
if (localStorage.getItem('sidebarCollapsed') === '1') appEl.classList.add('sidebar-collapsed');
document.getElementById('sidebar-toggle').addEventListener('click', () => {
  appEl.classList.toggle('sidebar-collapsed');
  localStorage.setItem('sidebarCollapsed', appEl.classList.contains('sidebar-collapsed') ? '1' : '0');
});
const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const maskKey = k => {
  k = String(k || '');
  if (!k) return '<span class="muted">—</span>';
  if (k.length <= 8) return esc('••••' + k.slice(-2));
  return esc(k.slice(0, 4) + '••••••' + k.slice(-4));
};
let keys = [];
let editingId = null;
const overlay = document.getElementById('modal-overlay');
const errBox = document.getElementById('modal-err');

// 新增时默认生成一个随机 sk- Key,用户可直接改。
function genApiKey(){
  const bytes = new Uint8Array(40);
  (window.crypto || window.msCrypto).getRandomValues(bytes);
  const chars = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789';
  let s = '';
  for (const b of bytes) s += chars[b % chars.length];
  return 'sk-' + s;
}

function providerLabel(p){p=p||'openai';if(p==='xai')return '<span class="mono">XAI</span>';if(p==='gemini')return '<span class="mono">GEMINI</span>';return '<span class="mono">OPENAI</span>'}
function renderRows(){
  const tbody = document.getElementById('key-rows');
  const empty = document.getElementById('empty-tip');
  if (!keys.length){
    tbody.innerHTML = '';
    empty.style.display = 'block';
    return;
  }
  empty.style.display = 'none';
  tbody.innerHTML = keys.map(k =>
    '<tr class="row-link" data-href="/stats/tokens?dim=api_key&id=' + k.id + '&name=' + encodeURIComponent(k.name || '') + '">' +
      '<td>' + (k.name ? esc(k.name) : '<span class="muted">未命名</span>') + '</td>' +
      '<td class="mono">' + maskKey(k.api_key) + '</td>' +
      '<td>' + providerLabel(k.provider) + '</td>' +
      '<td>' +
        '<label class="switch"><input type="checkbox" data-toggle="' + k.id + '"' + (k.enabled ? ' checked' : '') + '><span class="slider"></span></label>' +
      '</td>' +
      '<td>' +
        '<button class="action" data-edit="' + k.id + '">编辑</button>' +
        '<button class="action delete-btn" data-delete="' + k.id + '">删除</button>' +
      '</td>' +
    '</tr>'
  ).join('');
}

async function loadKeys(){
  const rsp = await fetch('/api/api-keys', {cache:'no-store'});
  if (!rsp.ok) return;
  keys = await rsp.json() || [];
  renderRows();
}

function openModal(key){
  editingId = key ? key.id : null;
  document.getElementById('modal-title').textContent = key ? '编辑配置' : '添加配置';
  document.getElementById('f-name').value = key ? (key.name || '') : '';
  document.getElementById('f-api-key').value = key ? (key.api_key || '') : genApiKey();
  document.getElementById('f-provider').value = key ? (key.provider || 'openai') : 'openai';
  errBox.textContent = '';
  overlay.classList.add('show');
  document.getElementById('f-api-key').focus();
}
function closeModal(){ overlay.classList.remove('show'); editingId = null; }

async function saveKey(){
  const payload = {
    name: document.getElementById('f-name').value.trim(),
    api_key: document.getElementById('f-api-key').value.trim(),
    provider: document.getElementById('f-provider').value
  };
  if (!payload.api_key){ errBox.textContent = 'API Key 不能为空'; return; }
  const url = editingId ? '/api/api-keys/' + editingId : '/api/api-keys';
  const method = editingId ? 'PUT' : 'POST';
  const rsp = await fetch(url, {method, headers:{'Content-Type':'application/json'}, body: JSON.stringify(payload)});
  if (!rsp.ok){ errBox.textContent = '保存失败：' + await rsp.text(); return; }
  closeModal();
  loadKeys().catch(() => {});
}

async function deleteKey(id){
  if (!confirm('确认删除这个配置吗？')) return;
  const rsp = await fetch('/api/api-keys/' + id, {method:'DELETE'});
  if (!rsp.ok){ alert('删除失败：' + await rsp.text()); return; }
  loadKeys().catch(() => {});
}

async function toggleKey(id, checkbox){
  const rsp = await fetch('/api/api-keys/' + id + '/toggle', {method:'POST'});
  if (!rsp.ok){
    alert('切换失败：' + await rsp.text());
    checkbox.checked = !checkbox.checked; // 失败回滚 UI
    return;
  }
  const data = await rsp.json().catch(() => null);
  const k = keys.find(x => String(x.id) === String(id));
  if (k && data) k.enabled = !!data.enabled;
}

async function loadActiveProvider(){
  try {
    const rsp = await fetch('/api/active-provider', {cache:'no-store'});
    if (!rsp.ok) return;
    const data = await rsp.json();
    const enabled = data.enabled !== false;
    const cur = data.provider || 'by_key';

    const toggle = document.getElementById('direct-enabled-toggle');
    const badge = document.getElementById('channel-badge');
    const body = document.getElementById('channel-body');
    if (toggle) toggle.checked = enabled;
    if (badge) {
      badge.textContent = enabled ? '已开启直连' : '已关闭（走路由配置）';
      badge.style.background = enabled ? '#eef7ed' : '#f0f3f6';
      badge.style.color = enabled ? 'var(--green)' : 'var(--muted)';
    }
    if (body) body.classList.toggle('disabled', !enabled);

    const radios = document.querySelectorAll('input[name="direct-channel"]');
    radios.forEach(r => {
      r.checked = (r.value === cur);
      r.closest('.channel-opt')?.classList.toggle('active', r.checked);
    });
  } catch(e){}
}

async function updateDirectSettings(payload){
  try {
    const rsp = await fetch('/api/active-provider', {
      method: 'POST',
      headers: {'Content-Type': 'application/json'},
      body: JSON.stringify(payload)
    });
    if (!rsp.ok) {
      alert('设置更新失败：' + await rsp.text());
      return false;
    }
    return true;
  } catch(e){
    alert('网络异常：' + e);
    return false;
  }
}

document.getElementById('direct-enabled-toggle')?.addEventListener('change', async e => {
  const enabled = e.target.checked;
  const badge = document.getElementById('channel-badge');
  const body = document.getElementById('channel-body');
  if (badge) {
    badge.textContent = enabled ? '已开启直连' : '已关闭（走路由配置）';
    badge.style.background = enabled ? '#eef7ed' : '#f0f3f6';
    badge.style.color = enabled ? 'var(--green)' : 'var(--muted)';
  }
  if (body) body.classList.toggle('disabled', !enabled);

  if (enabled) {
    // 开启时，默认选择下方 ○ 按 Key 原样分流 (默认)
    const radios = document.querySelectorAll('input[name="direct-channel"]');
    radios.forEach(r => {
      const isByKey = (r.value === 'by_key');
      r.checked = isByKey;
      r.closest('.channel-opt')?.classList.toggle('active', isByKey);
    });
    await updateDirectSettings({enabled: true, provider: 'by_key'});
  } else {
    // 关闭时：直接关闭，请求跳过 API Key 拦截走路由
    await updateDirectSettings({enabled: false});
  }
});

document.getElementById('channel-options')?.addEventListener('change', async e => {
  const r = e.target.closest('input[name="direct-channel"]');
  if (!r) return;
  document.querySelectorAll('.channel-opt').forEach(el => el.classList.remove('active'));
  r.closest('.channel-opt')?.classList.add('active');
  await updateDirectSettings({provider: r.value});
});

document.getElementById('add-btn').addEventListener('click', () => openModal(null));
document.getElementById('cancel-btn').addEventListener('click', closeModal);
document.getElementById('save-btn').addEventListener('click', () => saveKey().catch(err => errBox.textContent = String(err)));
overlay.addEventListener('click', e => { if (e.target === overlay) closeModal(); });
document.getElementById('key-rows').addEventListener('change', e => {
  const tgl = e.target.closest('[data-toggle]');
  if (tgl){ toggleKey(tgl.dataset.toggle, tgl).catch(() => {}); }
});
document.getElementById('key-rows').addEventListener('click', e => {
  const editBtn = e.target.closest('[data-edit]');
  if (editBtn){ const k = keys.find(x => String(x.id) === editBtn.dataset.edit); if (k) openModal(k); return; }
  const delBtn = e.target.closest('[data-delete]');
  if (delBtn){ deleteKey(delBtn.dataset.delete).catch(() => {}); return; }
  if (e.target.closest('a,button,input,select,label')) return;
  const row = e.target.closest('tr[data-href]');
  if (row) location.href = row.dataset.href;
});
loadKeys().catch(() => {});
loadActiveProvider().catch(() => {});
</script>
</body>
</html>
{{end}}
`

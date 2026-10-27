package main

const catPoolHTML = `
{{define "catpool"}}
<!doctype html><html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>AGENT-GO-PROXY</title>
  <link rel="icon" type="image/svg+xml" href="/assets/favicon.svg?v=20260912">
  <link rel="icon" type="image/png" sizes="32x32" href="/assets/favicon-32.png?v=20260912">
  <link rel="icon" type="image/png" sizes="16x16" href="/assets/favicon-16.png?v=20260912">
  <link rel="icon" type="image/png" href="/assets/favicon.png?v=20260912">
  <link rel="shortcut icon" href="/favicon.ico?v=20260912"><style>
:root{--bg:#f6f7fb;--panel:#fff;--line:#dfe5ee;--text:#20242c;--muted:#6f7787;--blue:#2f6fed;--green:#139a55;--red:#c94040}*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Helvetica Neue",Arial,"PingFang SC","Microsoft YaHei",sans-serif}.app{display:flex;min-height:100vh}.sidebar{width:fit-content;min-width:220px;flex-shrink:0;background:#fff;border-right:1px solid var(--line);padding:20px 14px;position:sticky;top:0;align-self:flex-start;height:100vh;transition:width .16s ease,padding .16s ease}.sidebar .brand-row,.brand-row{display:flex;align-items:center;justify-content:space-between;gap:8px;padding:4px 0 16px 2px}
.sidebar .brand,.brand{display:flex;align-items:center;gap:7px;text-decoration:none;flex-shrink:0}
.brand-logo{width:22px;height:22px;border-radius:6px;background:linear-gradient(135deg,#2563eb,#7c3aed);display:inline-flex;align-items:center;justify-content:center;box-shadow:0 2px 5px rgba(37,99,235,.25);flex-shrink:0}.brand-logo svg{width:13px;height:13px;display:block}.brand-text{font-size:12.5px;font-weight:800;color:#0f172a;letter-spacing:.04em;white-space:nowrap;font-family:ui-sans-serif,system-ui,-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"Inter","Helvetica Neue",sans-serif;flex-shrink:0}.brand-sub{color:#2563eb;font-weight:850}
.sidebar-toggle{width:26px;height:26px;padding:0;border-radius:6px;border:1px solid var(--line);background:#fff;color:#667284;font-size:15px;font-weight:700;cursor:pointer;flex-shrink:0;display:inline-flex;align-items:center;justify-content:center}
.nav-item{display:flex;align-items:center;gap:10px;padding:9px 12px;border-radius:8px;color:var(--text);font-weight:500;margin-bottom:4px;text-decoration:none;transition:background .15s}.nav-item:hover{background:#eef2fa}.nav-item.active{background:#eaf1ff;color:var(--blue);font-weight:600}.nav-icon{display:inline-flex;align-items:center;justify-content:center;width:18px;height:18px;flex-shrink:0}.nav-icon svg{width:100%;height:100%;display:block}.nav-text{flex:1;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.app.sidebar-collapsed .sidebar{width:58px!important;min-width:58px;max-width:58px;padding-left:10px;padding-right:10px}.app.sidebar-collapsed .brand{display:none}.app.sidebar-collapsed .nav-text{display:none}.app.sidebar-collapsed .nav-item{padding:9px 0;justify-content:center}.app.sidebar-collapsed .sidebar-toggle{transform:rotate(180deg)}.page{flex:1;min-width:0;padding:22px 28px 56px}.top{display:flex;gap:12px;align-items:center;flex-wrap:wrap}.top h1{font-size:18px;margin:0;flex:1}button,input,select,textarea{border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 12px;font:inherit;color:var(--text)}button,input,select{height:40px}textarea{width:100%;min-height:180px;padding:10px;resize:vertical}button{cursor:pointer}.btn-primary{background:var(--blue);color:#fff;border-color:var(--blue);font-weight:600}.btn-danger{color:var(--red);border-color:#f0babb}.panel{margin-top:18px;background:var(--panel);border:1px solid var(--line);border-radius:8px;box-shadow:0 1px 3px #14203a0d;overflow:auto}.panel-head{display:flex;align-items:center;gap:10px;padding:14px 18px;border-bottom:1px solid var(--line)}.panel-head h2{margin:0;font-size:14px;flex:1}.hint{margin:5px 0 0;color:var(--muted);font-size:12px}.small{font-size:12px;color:var(--muted)}.grid{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:12px}.field{display:flex;flex-direction:column;gap:5px}.field label{font-size:12px;color:var(--muted)}.field.full{grid-column:1/-1}table{width:100%;border-collapse:collapse;min-width:760px}th,td{text-align:left;padding:12px 14px;border-bottom:1px solid var(--line);vertical-align:middle}th{font-size:12px;color:var(--muted);font-weight:600;background:#fafbfd}.actions{display:flex;gap:7px;flex-wrap:wrap}.badge{display:inline-block;border-radius:999px;padding:2px 8px;font-size:12px;font-weight:600;background:#e9f7ef;color:var(--green)}.badge.off{background:#f1f3f6;color:#687080}.empty{text-align:center;padding:38px;color:var(--muted)}.modal{position:fixed;inset:0;background:#17203366;display:none;align-items:center;justify-content:center;padding:18px;z-index:5}.modal.show{display:flex}.dialog{width:min(660px,100%);background:#fff;border-radius:10px;box-shadow:0 18px 45px #11182733;padding:20px}.dialog h2{margin:0 0 16px;font-size:17px}.dialog-foot{display:flex;justify-content:flex-end;gap:8px;margin-top:18px}@media(max-width:760px){.sidebar{display:none}.page{padding:16px}.grid{grid-template-columns:1fr}}
.scroll-float-btns{position:fixed;right:24px;bottom:28px;z-index:99;display:flex;flex-direction:column;gap:8px}
.scroll-btn{width:38px;height:38px;padding:0;display:inline-flex;align-items:center;justify-content:center;border-radius:50%;background:#fff;border:1px solid var(--line);color:var(--muted);box-shadow:0 3px 12px rgba(20,30,50,0.12);cursor:pointer;transition:all .18s ease}
.scroll-btn:hover{background:var(--blue);border-color:var(--blue);color:#fff;box-shadow:0 4px 16px rgba(47,111,237,0.35);transform:translateY(-2px)}
.scroll-btn:active{transform:translateY(0)}
.scroll-btn svg{width:16px;height:16px;display:block}
</style></head><body><div class="app" id="app"><aside class="sidebar"><div class="brand-row"><div class="brand"><span class="brand-logo"><svg viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2L2 7l10 5 10-5-10-5Z"/><path d="M2 17l10 5 10-5"/><path d="M2 12l10 5 10-5"/></svg></span><span class="brand-text">AGENT<span class="brand-sub">-GO-</span>PROXY</span></div><button class="sidebar-toggle" id="sidebar-toggle" type="button" title="收起/展开侧栏">‹</button></div><nav>
      <a class="nav-item" href="/dashboard"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#4f46e5" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 15l3.5-3.5"/><circle cx="12" cy="15" r="2" fill="#4f46e5"/><path d="M20.2 15a8.2 8.2 0 1 0-16.4 0" fill="#4f46e5" fill-opacity="0.16"/><path d="M4 19h16"/></svg></span><span class="nav-text">仪表盘</span></a>
      <a class="nav-item" href="/api-keys"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#f59e0b" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="7.5" cy="15.5" r="5.5" fill="#f59e0b" fill-opacity="0.16"/><path d="m21 2-9.6 9.6"/><path d="m15.5 7.5 3 3"/></svg></span><span class="nav-text">API Key</span></a>
      <a class="nav-item" href="/chains"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0891b2" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><line x1="8" x2="16" y1="12" y2="12"/></svg></span><span class="nav-text">链式代理</span></a>
      <a class="nav-item" href="/routes"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#7c3aed" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="19" r="3" fill="#7c3aed" fill-opacity="0.16"/><path d="M9 19h8.5a3.5 3.5 0 0 0 0-7h-11a3.5 3.5 0 0 1 0-7H15"/><circle cx="18" cy="5" r="3" fill="#7c3aed" fill-opacity="0.16"/></svg></span><span class="nav-text">路由</span></a>
      <a class="nav-item" href="/openai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#10a37f"><path fill-rule="evenodd" clip-rule="evenodd" d="M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.8956zm16.0993 3.8558L12.5973 8.3829l2.02-1.1638a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.4018-.6813zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.407 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z"/></svg></span><span class="nav-text">GPT</span></a>
      <a class="nav-item" href="/xai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#000"><path d="M18.244 2.25h3.308l-7.227 8.26 8.502 11.24H16.17l-5.214-6.817L4.99 21.75H1.68l7.73-8.835L1.254 2.25H8.08l4.713 6.231zm-1.161 17.52h1.833L7.084 4.126H5.117z"/></svg></span><span class="nav-text">XAI</span></a>
      <a class="nav-item" href="/gemini"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none"><defs><linearGradient id="geminiNavGrad" x1="0%" y1="0%" x2="100%" y2="100%"><stop offset="0%" stop-color="#1ba1e3"/><stop offset="45%" stop-color="#5b7cf6"/><stop offset="100%" stop-color="#9b51e0"/></linearGradient></defs><path fill="url(#geminiNavGrad)" d="M10.5 22C10.5 15.65 5.35 10.5-1 10.5C5.35 10.5 10.5 5.35 10.5-1C10.5 5.35 15.65 10.5 22 10.5C15.65 10.5 10.5 15.65 10.5 22Z" transform="matrix(0.85 0 0 0.85 2 2)"/><path fill="#5b7cf6" opacity="0.85" d="M19 8C19 5.8 17.2 4 15 4C17.2 4 19 2.2 19 0C19 2.2 20.8 4 23 4C20.8 4 19 5.8 19 8Z" transform="matrix(0.7 0 0 0.7 5.5 0.5)"/></svg></span><span class="nav-text">GEMINI</span></a>
      <a class="nav-item" href="/outlook"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0078d4" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></span><span class="nav-text">OUTLOOK</span></a>
      <a class="nav-item" href="/herosms"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#e056fd" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="14" height="20" x="5" y="2" rx="2" ry="2"/><path d="M12 18h.01"/><path d="M9 7h6"/><path d="M9 11h6"/></svg></span><span class="nav-text">HeroSMS</span></a>
<a class="nav-item active" href="/catpool"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3h7l4 4v13a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a3 3 0 0 1 3-3Z" fill="#dbeafe" stroke="#2563eb" stroke-width="1.8"/><path d="M15 3v4h4" stroke="#2563eb" stroke-width="1.8"/><rect x="8" y="11" width="8" height="6" rx="1" fill="#ccfbf1" stroke="#0d9488" stroke-width="1.5"/><path d="M10 13h4M10 15h4" stroke="#0d9488" stroke-width="1.3"/></svg></span><span class="nav-text">CatPool</span></a>
      <a class="nav-item" href="/conversations"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#2563eb" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" fill="#2563eb" fill-opacity="0.16"/><path d="M8 9h8"/><path d="M8 13h5"/></svg></span><span class="nav-text">对话日志</span></a>
    </nav></aside><main class="page"><div class="top"><h1>CatPool</h1><button class="btn-primary" id="add-device">+ 新增设备</button></div><p class="hint">维护设备连接信息和 SIM 卡槽映射；短信网页请求确认后，会基于此映射读取指定卡槽验证码。</p><section class="panel"><div class="panel-head"><h2>设备列表</h2><select id="device-status-filter"><option value="all">全部</option><option value="enabled" selected>启用</option><option value="disabled">禁用</option></select></div><table><thead><tr><th>名称</th><th>管理地址</th><th>用户名</th><th>状态</th><th>登录会话</th><th>更新时间</th><th>操作</th></tr></thead><tbody id="device-rows"></tbody></table><div class="empty" id="device-empty">正在加载设备…</div></section><section class="panel"><div class="panel-head"><h2>手机号池</h2><button class="btn-primary" id="import-numbers">导入手机号</button></div><div class="small" style="padding:10px 18px">导入格式：每行一条，支持空格、逗号、Tab 分隔；支持卡槽在前（如 <code>4.01 +201154128943</code>）或在后（如 <code>+201154128943 04A</code>）；<code>4.01</code> 自动规范化为 <code>04A</code>。</div><table><thead><tr><th style="width:38px;text-align:center"><input type="checkbox" id="catpool-select-all" title="全选本页" style="cursor:pointer"></th><th>设备</th><th>手机号</th><th>卡槽</th><th>国家</th><th>OTP</th><th>状态</th><th>失败原因</th><th id="th-catpool-updated" style="cursor:pointer;user-select:none;white-space:nowrap" title="点击切换按更新时间排序">更新时间 <span id="sort-updated-arrow" style="font-size:11px;color:var(--blue);margin-left:4px"></span></th><th>操作</th></tr></thead><tbody id="number-rows"></tbody></table><div class="empty" id="number-empty">请选择设备以查看号码映射。</div></section><section class="panel"><div class="panel-head"><h2>测试设备短信预览 <strong id="sms-device-name" style="color:#111827;font-weight:800"></strong></h2><span class="small">点击设备行的“读取短信”后显示；仅读取，不会清空设备短信。</span><button type="button" id="clear-sms-btn" style="display:none;height:30px;padding:0 12px;font-size:12px;font-weight:600;cursor:pointer;white-space:nowrap;margin-left:8px" title="清空当前网页的短信预览列表">清空当前短信</button></div><table><thead><tr><th>端口</th><th>发件人</th><th>时间</th><th>短信内容</th></tr></thead><tbody id="sms-rows"></tbody></table><div class="empty" id="sms-empty">尚未读取短信。</div></section></main><div class="scroll-float-btns" id="scroll-float-btns"><button type="button" class="scroll-btn" id="scroll-to-top" title="回到顶部" aria-label="回到顶部"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><path d="M18 15l-6-6-6 6"/></svg></button><button type="button" class="scroll-btn" id="scroll-to-bottom" title="回到底部" aria-label="回到底部"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><path d="M6 9l6 6 6-6"/></svg></button></div></div><div class="modal" id="device-modal"><form class="dialog" id="device-form"><h2 id="device-title">新增CatPool</h2><div class="grid"><div class="field"><label>设备名称</label><input id="name" required maxlength="128"></div><div class="field"><label>管理地址</label><input id="base-url" required placeholder="http://192.168.0.17"></div><div class="field"><label>后台用户名（可留空）</label><input id="username"></div><div class="field"><label>后台密码（编辑时留空则不改）</label><input id="password" type="password"></div><div class="field full"><label><input id="enabled" type="checkbox" checked style="height:auto"> 启用此设备</label></div></div><div class="dialog-foot"><button type="button" data-close="device-modal">取消</button><button class="btn-primary" type="submit">保存</button></div></form></div><div class="modal" id="import-modal"><form class="dialog" id="import-form"><h2>导入手机号与卡槽</h2><div class="field"><label>导入到设备</label><select id="import-device" required><option value="">请选择设备</option></select></div><div class="field"><label>手机号 与 卡槽（支持 4.01 +201154128943 等格式）</label><textarea id="import-rows" required placeholder="4.01 +201154128943&#10;5.01 +201119120957&#10;或 1117602278,38A"></textarea></div><div class="dialog-foot"><button type="button" data-close="import-modal">取消</button><button class="btn-primary" type="submit">导入</button></div></form></div><div class="modal" id="catpool-batch-status-modal"><form class="dialog" id="catpool-batch-status-form" style="width:420px"><h2>批量编辑状态</h2><div class="field"><label>将勾选的 <strong id="catpool-batch-status-count" style="color:var(--blue)">0</strong> 个号码修改为状态：</label><select id="catpool-batch-status-val" style="margin-top:6px;height:36px"><option value="available">未使用</option><option value="used">已使用</option><option value="unavailable">不可用</option><option value="no_sms">收不到短信</option><option value="disabled">已停用</option></select></div><div class="dialog-foot"><button type="button" data-close="catpool-batch-status-modal">取消</button><button class="btn-primary" type="submit">确认修改</button></div></form></div><script>
document.getElementById('scroll-to-top').addEventListener('click',()=>window.scrollTo({top:0,behavior:'smooth'}));
document.getElementById('scroll-to-bottom').addEventListener('click',()=>window.scrollTo({top:Math.max(document.body.scrollHeight,document.documentElement.scrollHeight),behavior:'smooth'}));
const $=s=>document.querySelector(s),esc=s=>String(s??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])),fmt=v=>v?new Date(v).toLocaleString('zh-CN',{hour12:false}):'-';
const CATPOOL_STATE_KEY='catpool_state_v1';
let savedState={};
try{savedState=JSON.parse(localStorage.getItem(CATPOOL_STATE_KEY)||'{}')}catch(e){}
let devices=[],numbers=[],smsMessages=[],editing=null,deviceStatusFilter=savedState.deviceStatusFilter||'enabled',smsDeviceName='';
const app=$('#app');
if(localStorage.getItem('sidebarCollapsed')==='1')app.classList.add('sidebar-collapsed');
$('#sidebar-toggle').onclick=()=>{app.classList.toggle('sidebar-collapsed');localStorage.setItem('sidebarCollapsed',app.classList.contains('sidebar-collapsed')?'1':'0')};
window.saveCatPoolState=function(){
  try{
    const nd=$('#number-device');
    const state={
      deviceId:nd?nd.value:(savedState.deviceId||''),
      keyword:window._catpoolKeyword||'',
      country:window._catpoolCountry||'',
      status:window._catpoolStatus||'',
      pageSize:window._catpoolPageSize||50,
      sortOrder:window._catpoolSortOrder||'',
      sortOrderManual:!!window._catpoolSortOrderManual,
      deviceStatusFilter:deviceStatusFilter||'enabled'
    };
    savedState=state;
    localStorage.setItem(CATPOOL_STATE_KEY,JSON.stringify(state));
  }catch(e){}
};
async function api(url,opts={}){const r=await fetch(url,{headers:{'Content-Type':'application/json'},...opts});if(!r.ok)throw new Error(await r.text());return r.json()}
function authLabel(d){const t=d.auth_expires_at?new Date(d.auth_expires_at):null;if(t&&!isNaN(t)&&t.getTime()>Date.now())return '<span class="badge">已登录</span><div class="small">至 '+fmt(d.auth_expires_at)+'</div>';return '<span class="badge off">未登录</span>'}
function renderDevices(){
  const rows=$('#device-rows'),empty=$('#device-empty');
  const visible=devices.filter(d=>deviceStatusFilter==='all'||(deviceStatusFilter==='enabled'?d.enabled:!d.enabled));
  rows.innerHTML=visible.map(d=>'<tr><td>'+esc(d.name)+'</td><td><a href="'+esc(d.base_url)+'" target="_blank" rel="noreferrer">'+esc(d.base_url)+'</a></td><td>'+esc(d.username||'-')+'</td><td><span class="badge '+(d.enabled?'':'off')+'">'+(d.enabled?'已启用':'已停用')+'</span></td><td>'+authLabel(d)+'</td><td>'+fmt(d.updated_at)+'</td><td><div class="actions"><button data-login="'+d.id+'">登录</button><button data-test="'+d.id+'">测试连接</button><button data-sms="'+d.id+'">读取短信</button><button data-toggle-device="'+d.id+'">'+(d.enabled?'禁用':'启用')+'</button><button data-edit="'+d.id+'">编辑</button><button class="btn-danger" data-delete-device="'+d.id+'">删除</button></div></td></tr>').join('');
  empty.textContent=devices.length?'没有符合筛选条件的设备。':'正在加载设备…';
  empty.style.display=visible.length?'none':'block';
  const numberDevice=$('#number-device');
  if(numberDevice){
    let selected=numberDevice.value;
    if(!selected&&savedState&&savedState.deviceId!==undefined&&savedState.deviceId!==''){
      selected=String(savedState.deviceId);
    }
    numberDevice.innerHTML='<option value="">请选择设备</option><option value="all">全部设备</option>'+devices.map(d=>'<option value="'+d.id+'">'+esc(d.name)+'</option>').join('');
    if(selected){
      numberDevice.value=selected;
      if(numberDevice.value!==selected&&selected!=='all'){
        numberDevice.value='';
        window.saveCatPoolState();
      }
    }
  }
  const importDevice=$('#import-device');
  if(importDevice){
    const selectedImport=importDevice.value;
    importDevice.innerHTML='<option value="">请选择设备</option>'+devices.map(d=>'<option value="'+d.id+'">'+esc(d.name)+'</option>').join('');
    importDevice.value=selectedImport;
  }
}
function renderSMS(){const rows=$('#sms-rows'),empty=$('#sms-empty'),nameEl=$('#sms-device-name'),clearBtn=$('#clear-sms-btn');if(nameEl)nameEl.textContent=smsDeviceName?'（'+smsDeviceName+'）':'';if(clearBtn)clearBtn.style.display=smsMessages.length?'inline-block':'none';rows.innerHTML=smsMessages.map(m=>'<tr><td>'+esc(m.slot)+'</td><td>'+esc(m.sender||'-')+'</td><td>'+esc(m.received||'-')+'</td><td>'+esc(m.content)+'</td></tr>').join('');empty.style.display=smsMessages.length?'none':'block'}
const clearSMSBtn=$('#clear-sms-btn');if(clearSMSBtn){clearSMSBtn.onclick=()=>{smsMessages=[];smsDeviceName='';renderSMS()}};
function renderNumbers(){
  if(window._catpoolRenderNumbers) return window._catpoolRenderNumbers();
  const rows=$('#number-rows'),empty=$('#number-empty'),deviceID=$('#number-device')?.value||'';
  rows.innerHTML=numbers.map(n=>'<tr><td>'+esc(n.device_name||'-')+'</td><td>'+esc(n.phone)+'</td><td>'+esc(n.slot)+'</td><td>'+esc(n.country||'-')+'</td><td>'+(n.otp?'<strong style="color:var(--blue);font-family:monospace;font-size:13px">'+esc(n.otp)+'</strong>':'-')+'</td><td><span class="badge '+(n.enabled?'':'off')+'">'+(n.enabled?'已启用':'已停用')+'</span></td><td>'+(n.unavailable_reason?'<span class="small catpool-status-note" style="color:var(--red)" title="'+esc(n.unavailable_reason)+'">'+esc(n.unavailable_reason)+'</span>':'-')+'</td><td>'+fmt(n.updated_at)+'</td><td><button class="btn-danger" data-delete-number="'+n.id+'">删除</button></td></tr>').join('');
  empty.textContent=deviceID?(numbers.length?'':'暂无符合条件的手机号。'):'请选择设备以查看号码映射。';
  empty.style.display=numbers.length?'none':'block';
}
async function loadDevices(){
  devices=(await api('/api/catpool/devices')).devices||[];
  renderDevices();
}
async function loadNumbers(){
  if(window._clearCatPoolSelection) window._clearCatPoolSelection();
  const numberDevice=$('#number-device'),id=numberDevice?numberDevice.value:'';
  if(!id){numbers=[];renderNumbers();return}
  numbers=(await api('/api/catpool/numbers'+(id==='all'?'':'?device_id='+id))).numbers||[];
  renderNumbers();
}
function openDevice(d){editing=d||null;$('#device-title').textContent=d?'编辑CatPool':'新增CatPool';$('#name').value=d?.name||'';$('#base-url').value=d?.base_url||'http://192.168.0.17';$('#username').value=d?.username||'';$('#password').value='';$('#enabled').checked=d?d.enabled:true;$('#device-modal').classList.add('show')}
$('#add-device').onclick=()=>openDevice();
const devFilterEl=$('#device-status-filter');
if(devFilterEl){
  devFilterEl.value=deviceStatusFilter;
  devFilterEl.onchange=e=>{deviceStatusFilter=e.target.value;window.saveCatPoolState();renderDevices()};
}
window.bindCatPoolNumberControls=()=>{
  const numberDevice=$('#number-device');
  if(numberDevice){
    numberDevice.onchange=()=>{
      window.saveCatPoolState();
      if(window._resetCatPoolPage) window._resetCatPoolPage();
      loadNumbers();
    };
  }
  const importButton=$('#import-numbers');
  if(importButton){
    importButton.onclick=()=>{
      const currentDevice=$('#number-device'),importDevice=$('#import-device');
      if(importDevice){
        importDevice.innerHTML='<option value="">请选择设备</option>'+devices.map(d=>'<option value="'+d.id+'">'+esc(d.name)+'</option>').join('');
        importDevice.value=(currentDevice&&currentDevice.value&&currentDevice.value!=='all')?currentDevice.value:'';
      }
      $('#import-rows').value='';
      $('#import-modal').classList.add('show');
    };
  }
};
window.bindCatPoolNumberControls();
document.querySelectorAll('[data-close]').forEach(b=>b.onclick=()=>$('#'+b.dataset.close).classList.remove('show'));
$('#device-form').onsubmit=async e=>{e.preventDefault();const b={name:$('#name').value.trim(),base_url:$('#base-url').value.trim(),username:$('#username').value.trim(),password:$('#password').value,enabled:$('#enabled').checked};try{await api(editing?'/api/catpool/devices/'+editing.id:'/api/catpool/devices',{method:editing?'PUT':'POST',body:JSON.stringify(b)});$('#device-modal').classList.remove('show');await loadDevices()}catch(err){alert('保存失败：'+err.message)}};
$('#import-form').onsubmit=async e=>{e.preventDefault();try{const r=await api('/api/catpool/numbers/import',{method:'POST',body:JSON.stringify({device_id:+$('#import-device').value,rows:$('#import-rows').value.split(/\r?\n/)})});$('#import-modal').classList.remove('show');await loadNumbers();alert('已导入 '+r.count+' 条映射')}catch(err){alert('导入失败：'+err.message)}};
document.addEventListener('click',async e=>{
  const id=+(e.target.dataset.login||e.target.dataset.test||e.target.dataset.sms||e.target.dataset.toggleDevice||e.target.dataset.edit||e.target.dataset.deleteDevice||e.target.dataset.deleteNumber||0);
  if(!id)return;
  if(e.target.dataset.login){const button=e.target,old=button.textContent;button.disabled=true;button.textContent='登录中…';try{const result=await api('/api/catpool/devices/'+id+'/login',{method:'POST'});await loadDevices();alert(result.message)}catch(err){alert('登录失败：'+err.message)}finally{button.disabled=false;button.textContent=old}return}
  if(e.target.dataset.sms){const button=e.target,old=button.textContent,device=devices.find(d=>d.id===id);button.disabled=true;button.textContent='读取中…';button.classList.add('is-loading');try{smsDeviceName=device?device.name:'';smsMessages=(await api('/api/catpool/devices/'+id+'/sms')).messages||[];renderSMS();alert('读取完成：共 '+smsMessages.length+' 条有内容的短信')}catch(err){alert('读取失败：'+err.message)}finally{button.disabled=false;button.textContent=old;button.classList.remove('is-loading')}return}
  if(e.target.dataset.toggleDevice){const device=devices.find(d=>d.id===id),button=e.target;if(!device)return;const old=button.textContent;button.disabled=true;button.textContent=device.enabled?'禁用中…':'启用中…';try{await api('/api/catpool/devices/'+id,{method:'PUT',body:JSON.stringify({name:device.name,base_url:device.base_url,username:device.username,enabled:!device.enabled})});await loadDevices();await loadNumbers()}catch(err){alert('切换状态失败：'+err.message)}finally{button.disabled=false;button.textContent=old}return}
  if(e.target.dataset.edit)return openDevice(devices.find(d=>d.id===id));
  if(e.target.dataset.deleteDevice){if(confirm('删除设备也不会删除号码映射，确定继续吗？'))try{await api('/api/catpool/devices/'+id,{method:'DELETE'});await loadDevices();await loadNumbers()}catch(err){alert('删除失败：'+err.message)}return}
  if(e.target.dataset.deleteNumber){if(confirm('删除此手机号映射？'))try{await api('/api/catpool/numbers/'+id,{method:'DELETE'});await loadNumbers()}catch(err){alert('删除失败：'+err.message)}return}
  if(e.target.dataset.test){const button=e.target,old=button.textContent;button.disabled=true;button.textContent='测试中…';button.classList.add('is-loading');try{const r=await api('/api/catpool/devices/'+id+'/test',{method:'POST'});alert(r.message)}catch(err){alert(err.message)}finally{button.disabled=false;button.textContent=old;button.classList.remove('is-loading')}}
});
loadDevices().then(loadNumbers).catch(e=>alert('加载失败：'+e.message));
</script><script>
(()=>{
  const countryOptions='<option value="">请选择国家</option><option value="加纳">加纳（+233）</option><option value="埃及">埃及（+20）</option><option value="喀麦隆">喀麦隆（+237）</option><option value="赞比亚">赞比亚（+260）</option><option value="刚果金">刚果金（+243）</option><option value="坦桑尼亚">坦桑尼亚（+255）</option><option value="贝宁">贝宁（+229）</option>';
  const numberPanel=document.querySelector('#number-rows')?.closest('section');
  
  let numberPage=1;
  let numberPageSize=Number(savedState.pageSize)||50;
  let numberKeyword=(savedState.keyword||'').toLowerCase();
  let numberCountry=savedState.country||'';
  let numberStatus=savedState.status||'';
  let sortOrder=(savedState.sortOrder==='asc'||savedState.sortOrder==='desc')&&savedState.sortOrderManual ? savedState.sortOrder : '';
  window._catpoolSortOrderManual=!!(savedState.sortOrderManual&&sortOrder);

  let selectedNumberIds=new Set();
  window._clearCatPoolSelection=()=>{ selectedNumberIds.clear(); updateCatPoolBatchUI(); };
  function updateCatPoolBatchUI(){
    const n=selectedNumberIds.size;
    const bStatus=$('#catpool-batch-status-btn');
    const bReason=$('#catpool-batch-reason-btn');
    const bDelete=$('#catpool-batch-delete-btn');
    if(bStatus){
      bStatus.textContent='批量编辑状态'+(n?'（'+n+'）':'');
      bStatus.disabled=n===0;
    }
    if(bReason){
      bReason.textContent='批量编辑原因'+(n?'（'+n+'）':'');
      bReason.disabled=n===0;
    }
    if(bDelete){
      bDelete.textContent='批量删除'+(n?'（'+n+'）':'');
      bDelete.disabled=n===0;
    }
    const selectAll=$('#catpool-select-all');
    if(selectAll){
      const rowChecks=document.querySelectorAll('.catpool-row-check');
      if(!rowChecks.length){
        selectAll.checked=false;
        selectAll.indeterminate=false;
      }else{
        const allChecked=Array.from(rowChecks).every(c=>c.checked);
        const someChecked=Array.from(rowChecks).some(c=>c.checked);
        selectAll.checked=allChecked;
        selectAll.indeterminate=someChecked&&!allChecked;
      }
    }
  }

  window._catpoolKeyword=numberKeyword;
  window._catpoolCountry=numberCountry;
  window._catpoolStatus=numberStatus;
  window._catpoolPageSize=numberPageSize;
  window._catpoolSortOrder=sortOrder;
  window._resetCatPoolPage=()=>{ numberPage=1; };

  if(numberPanel){
    const hint=numberPanel.querySelector('.small');
    if(hint)hint.innerHTML='支持空格/逗号/Tab 分隔，卡槽在前在后均可（如 <code>4.01 +201154128943</code>）；手机号带国际区号时可自动识别国家。';
    const filters=document.createElement('div');
    filters.className='catpool-number-filters';
    filters.innerHTML='<select id="number-device"><option value="">请选择设备</option><option value="all">全部设备</option></select><input id="catpool-number-search" placeholder="筛选手机号"><select id="catpool-number-country">'+countryOptions+'</select><select id="catpool-number-status"><option value="">全部状态</option><option value="available">未使用</option><option value="used">已使用</option><option value="unavailable">不可用</option><option value="no_sms">收不到短信</option><option value="disabled">已停用</option></select><button type="button" class="btn-primary" id="catpool-number-btn">查询</button><button type="button" id="catpool-number-clear">清空</button><span id="catpool-number-summary" class="small"></span><div class="catpool-batch-actions"><button type="button" id="catpool-batch-status-btn" disabled>批量编辑状态</button><button type="button" id="catpool-batch-reason-btn" disabled>批量编辑原因</button><button type="button" class="btn-danger" id="catpool-batch-delete-btn" disabled>批量删除</button></div>';
    numberPanel.querySelector('table').insertAdjacentElement('beforebegin',filters);

    if(savedState.keyword) $('#catpool-number-search').value=savedState.keyword;
    if(numberCountry) $('#catpool-number-country').value=numberCountry;
    if(numberStatus) $('#catpool-number-status').value=numberStatus;

    if(window.bindCatPoolNumberControls)window.bindCatPoolNumberControls();
    renderDevices();

    const style=document.createElement('style');
    style.textContent='.catpool-number-filters{display:flex;gap:8px;align-items:center;padding:10px 18px;border-bottom:1px solid var(--line);flex-wrap:wrap}.catpool-number-filters input,.catpool-number-filters select{height:34px;min-width:130px}.catpool-number-filters button{height:34px;padding:0 14px}.catpool-batch-actions{display:inline-flex;align-items:center;gap:6px;margin-left:auto}.catpool-batch-actions button{height:34px;padding:0 12px;font-size:13px;font-weight:600}.catpool-number-pager{display:flex;gap:8px;align-items:center;justify-content:flex-end;padding:10px 18px}.catpool-number-pager button{height:32px;padding:0 10px}.catpool-status-select{height:32px;padding:0 8px;min-width:88px}.catpool-status-note{display:inline-block;max-width:220px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap;vertical-align:middle}.catpool-edit-reason-btn:hover{color:var(--blue)!important;border-bottom-color:var(--blue)!important}#th-catpool-updated:hover{color:var(--blue)}';
    document.head.appendChild(style);

    const doSearch=async()=>{
      numberKeyword=$('#catpool-number-search').value.trim().toLowerCase();
      numberCountry=$('#catpool-number-country').value;
      numberStatus=$('#catpool-number-status').value;
      numberPage=1;
      selectedNumberIds.clear();
      updateCatPoolBatchUI();
      window._catpoolKeyword=numberKeyword;
      window._catpoolCountry=numberCountry;
      window._catpoolStatus=numberStatus;
      window.saveCatPoolState();

      const btn=$('#catpool-number-btn');
      if(btn){btn.disabled=true;btn.textContent='查询中…'}
      try{
        await loadNumbers();
      }catch(e){
        renderNumbers();
      }finally{
        if(btn){btn.disabled=false;btn.textContent='查询'}
      }
    };
    $('#catpool-number-btn').onclick=doSearch;
    $('#catpool-number-search').addEventListener('keydown',e=>{if(e.key==='Enter'){e.preventDefault();doSearch()}});
    $('#catpool-number-country').onchange=doSearch;
    $('#catpool-number-status').onchange=doSearch;
    $('#catpool-number-clear').onclick=()=>{
      numberKeyword=numberCountry=numberStatus='';
      sortOrder='';
      window._catpoolSortOrderManual=false;
      window._catpoolSortOrder='';
      numberPage=1;
      selectedNumberIds.clear();
      updateCatPoolBatchUI();
      window._catpoolKeyword='';
      window._catpoolCountry='';
      window._catpoolStatus='';
      $('#catpool-number-search').value='';
      $('#catpool-number-country').value='';
      $('#catpool-number-status').value='';
      window.saveCatPoolState();
      renderNumbers();
    };
  }

  const thUpdated=$('#th-catpool-updated');
  if(thUpdated){
    thUpdated.onclick=()=>{
      if(!sortOrder) sortOrder='desc';
      else if(sortOrder==='desc') sortOrder='asc';
      else sortOrder='';
      window._catpoolSortOrderManual=!!sortOrder;
      window._catpoolSortOrder = sortOrder;
      numberPage = 1;
      selectedNumberIds.clear();
      updateCatPoolBatchUI();
      window.saveCatPoolState();
      renderNumbers();
    };
  }

  const importRows=$('#import-rows');
  const importField=importRows?.closest('.field');
  if(importField){
    importField.insertAdjacentHTML('beforebegin','<div class="field"><label>国家</label><select id="import-country" required>'+countryOptions+'</select></div>');
    importRows.previousElementSibling.textContent='手机号 与 卡槽（支持 4.01 +201154128943 等格式）';
    importRows.placeholder='4.01 +201154128943\n5.01 +201119120957\n或 1117602278,38A';
  }

  window._catpoolRenderNumbers=window.renderNumbers=function(){
    const rows=$('#number-rows'),empty=$('#number-empty'),deviceID=$('#number-device')?.value||'';
    const hasTime=value=>!!value&&!String(value).startsWith('0001-01-01T00:00:00');
    const stateOf=n=>(!n.enabled?'disabled':(hasTime(n.used_at)?'used':(hasTime(n.unavailable_at)?'unavailable':(hasTime(n.no_sms_at)?'no_sms':(hasTime(n.reserved_at)?'reserved':'available')))));
    
    const filtered=numbers.filter(n=>{
      const state=stateOf(n);
      return (!numberKeyword||String(n.phone).toLowerCase().includes(numberKeyword))&&(!numberCountry||n.country===numberCountry)&&(!numberStatus||state===numberStatus);
    });

    if(sortOrder==='asc'||sortOrder==='desc'){
      filtered.sort((a,b)=>{
        const tA=a.updated_at?new Date(a.updated_at).getTime():0;
        const tB=b.updated_at?new Date(b.updated_at).getTime():0;
        return sortOrder==='asc' ? (tA-tB) : (tB-tA);
      });
    }

    const arrowEl=$('#sort-updated-arrow');
    if(arrowEl){
      arrowEl.textContent=sortOrder==='asc' ? '▲ 升序' : (sortOrder==='desc' ? '▼ 降序' : '');
    }

    const totalPages=Math.max(1,Math.ceil(filtered.length/numberPageSize));
    numberPage=Math.min(numberPage,totalPages);
    if(numberPage<1) numberPage=1;
    const pageItems=filtered.slice((numberPage-1)*numberPageSize,numberPage*numberPageSize);

    rows.innerHTML=pageItems.map(n=>{
      const state=stateOf(n);
      const otpDisplay=n.otp?'<strong style="color:var(--blue);font-family:monospace;font-size:13px;letter-spacing:1px">'+esc(n.otp)+'</strong>':'-';
      const curReason=n.unavailable_reason||'';
      const reasonDisplay=curReason
        ? ('<span class="small catpool-status-note catpool-edit-reason-btn" data-reason-id="'+n.id+'" data-reason="'+esc(curReason)+'" style="color:var(--red);cursor:pointer;border-bottom:1px dashed #f87171" title="点击编辑失败原因">'+esc(curReason)+' <span style="font-size:10px;opacity:0.7">✎</span></span>')
        : ('<span class="catpool-edit-reason-btn" data-reason-id="'+n.id+'" data-reason="" style="cursor:pointer;color:#94a3b8;font-size:12px;border-bottom:1px dashed #cbd5e1;padding:0 4px" title="点击添加失败原因">- <span style="font-size:10px;opacity:0.6">✎</span></span>');
      return '<tr>'
        +'<td style="text-align:center"><input type="checkbox" class="catpool-row-check" data-id="'+n.id+'" '+(selectedNumberIds.has(n.id)?'checked':'')+'></td>'
        +'<td>'+esc(n.device_name||('-'))+'</td>'
        +'<td>'+esc(n.phone)+'</td>'
        +'<td>'+esc(n.slot)+'</td>'
        +'<td>'+esc(n.country||'-')+'</td>'
        +'<td>'+otpDisplay+'</td>'
        +'<td><select class="catpool-status-select" data-number-status="'+n.id+'">'
          +'<option value="available"'+(state==='available'?' selected':'')+'>未使用</option>'
          +'<option value="used"'+(state==='used'?' selected':'')+'>已使用</option>'
          +'<option value="unavailable"'+(state==='unavailable'?' selected':'')+'>不可用</option>'
          +'<option value="no_sms"'+(state==='no_sms'?' selected':'')+'>收不到短信</option>'
          +'<option value="disabled"'+(state==='disabled'?' selected':'')+'>已停用</option>'
          +'<option value="reserved"'+(state==='reserved'?' selected':'')+' disabled>登录中</option>'
        +'</select></td>'
        +'<td>'+reasonDisplay+'</td>'
        +'<td>'+fmt(n.updated_at)+'</td>'
        +'<td><button class="btn-danger" data-delete-number="'+n.id+'">删除</button></td>'
      +'</tr>';
    }).join('');
    updateCatPoolBatchUI();
    empty.textContent=deviceID?(filtered.length?'':'暂无符合条件的手机号。'):'请选择设备以查看号码映射。';
    empty.style.display=filtered.length?'none':'block';

    let pager=numberPanel?.querySelector('.catpool-number-pager');
    if(!pager&&numberPanel){
      pager=document.createElement('div');
      pager.className='catpool-number-pager';
      numberPanel.querySelector('.empty').insertAdjacentElement('beforebegin',pager);
    }
    const pageSizes=[10,20,50,100,200,300];
    const sizeOptions=pageSizes.map(sz=>'<option value="'+sz+'"'+(numberPageSize===sz?' selected':'')+'>'+sz+'</option>').join('');
    if(pager)pager.innerHTML='<span class="small">'+filtered.length+' 条 · 每页</span><select id="catpool-page-size">'+sizeOptions+'</select><button type="button" id="catpool-page-prev" '+(numberPage<=1?'disabled':'')+'>上一页</button><span class="small">'+numberPage+' / '+totalPages+'</span><button type="button" id="catpool-page-next" '+(numberPage>=totalPages?'disabled':'')+'>下一页</button>';
    $('#catpool-number-summary').textContent=filtered.length?'当前显示 '+pageItems.length+' / '+filtered.length+' 条':'';

    $('#catpool-page-size').onchange=e=>{
      numberPageSize=+e.target.value;
      window._catpoolPageSize=numberPageSize;
      numberPage=1;
      selectedNumberIds.clear();
      updateCatPoolBatchUI();
      window.saveCatPoolState();
      renderNumbers();
    };
    $('#catpool-page-prev').onclick=()=>{
      numberPage--;
      selectedNumberIds.clear();
      updateCatPoolBatchUI();
      renderNumbers();
    };
    $('#catpool-page-next').onclick=()=>{
      numberPage++;
      selectedNumberIds.clear();
      updateCatPoolBatchUI();
      renderNumbers();
    };
  };

  $('#import-form').onsubmit=async e=>{
    e.preventDefault();
    try{
      const targetDevId=+$('#import-device').value;
      const r=await api('/api/catpool/numbers/import',{method:'POST',body:JSON.stringify({device_id:targetDevId,country:$('#import-country').value,rows:$('#import-rows').value.split(/\r?\n/)})});
      $('#import-modal').classList.remove('show');
      const numberDevice=$('#number-device');
      if(numberDevice && targetDevId){
        numberDevice.value=targetDevId;
        window.saveCatPoolState();
      }
      await loadNumbers();
      let msg='导入完成：成功 '+r.count+' 条，失败 '+(r.failed||0)+' 条。';
      if(r.failures&&r.failures.length)msg+='\n\n失败详情：\n'+r.failures.map(x=>'· '+x).join('\n');
      alert(msg);
    }catch(err){alert('导入失败：'+err.message)}
  };

  document.addEventListener('change',async e=>{
    if(e.target.id==='catpool-select-all'){
      const checked=e.target.checked;
      document.querySelectorAll('.catpool-row-check').forEach(cb=>{
        const id=+cb.dataset.id;
        cb.checked=checked;
        if(checked) selectedNumberIds.add(id);
        else selectedNumberIds.delete(id);
      });
      updateCatPoolBatchUI();
      return;
    }
    if(e.target.classList.contains('catpool-row-check')){
      const id=+e.target.dataset.id;
      if(e.target.checked) selectedNumberIds.add(id);
      else selectedNumberIds.delete(id);
      updateCatPoolBatchUI();
      return;
    }
    const id=+(e.target.dataset.numberStatus||0);
    if(!id||e.target.value==='reserved')return;
    const select=e.target;
    select.disabled=true;
    try{
      await api('/api/catpool/numbers/'+id+'/status',{method:'PUT',body:JSON.stringify({status:select.value})});
      await loadNumbers();
    }catch(err){
      alert('修改状态失败：'+err.message);
      await loadNumbers().catch(()=>{});
    }finally{
      select.disabled=false;
    }
  });

  const bStatusBtn=$('#catpool-batch-status-btn');
  if(bStatusBtn){
    bStatusBtn.onclick=()=>{
      if(!selectedNumberIds.size)return;
      const cntEl=$('#catpool-batch-status-count');
      if(cntEl)cntEl.textContent=selectedNumberIds.size;
      $('#catpool-batch-status-modal').classList.add('show');
    };
  }
  const bStatusForm=$('#catpool-batch-status-form');
  if(bStatusForm){
    bStatusForm.onsubmit=async e=>{
      e.preventDefault();
      const ids=Array.from(selectedNumberIds);
      if(!ids.length)return;
      const status=$('#catpool-batch-status-val').value;
      const submitBtn=bStatusForm.querySelector('button[type=submit]');
      submitBtn.disabled=true;
      submitBtn.textContent='修改中…';
      try{
        await api('/api/catpool/numbers/batch',{method:'POST',body:JSON.stringify({ids,status})});
        $('#catpool-batch-status-modal').classList.remove('show');
        selectedNumberIds.clear();
        await loadNumbers();
      }catch(err){
        alert('批量修改状态失败：'+err.message);
      }finally{
        submitBtn.disabled=false;
        submitBtn.textContent='确认修改';
      }
    };
  }

  const bReasonBtn=$('#catpool-batch-reason-btn');
  if(bReasonBtn){
    bReasonBtn.onclick=async()=>{
      const ids=Array.from(selectedNumberIds);
      if(!ids.length)return;
      const next=prompt('请输入失败原因（留空并确定将清空勾选的 '+ids.length+' 个号码的失败原因）：');
      if(next===null)return;
      const reason=next.trim();
      if(!reason){
        if(!confirm('确定要清空勾选的 '+ids.length+' 个号码的失败原因吗？'))return;
      }
      bReasonBtn.disabled=true;
      bReasonBtn.textContent='修改中…';
      try{
        await api('/api/catpool/numbers/batch',{method:'POST',body:JSON.stringify({ids,reason})});
        selectedNumberIds.clear();
        await loadNumbers();
      }catch(err){
        alert('批量修改原因失败：'+err.message);
      }finally{
        bReasonBtn.disabled=false;
        updateCatPoolBatchUI();
      }
    };
  }

  const bDeleteBtn=$('#catpool-batch-delete-btn');
  if(bDeleteBtn){
    bDeleteBtn.onclick=async()=>{
      const ids=Array.from(selectedNumberIds);
      if(!ids.length)return;
      if(!confirm('确定要删除勾选的 '+ids.length+' 个手机号映射吗？'))return;
      bDeleteBtn.disabled=true;
      bDeleteBtn.textContent='删除中…';
      try{
        await api('/api/catpool/numbers/batch-delete',{method:'POST',body:JSON.stringify({ids})});
        selectedNumberIds.clear();
        await loadNumbers();
      }catch(err){
        alert('批量删除失败：'+err.message);
      }finally{
        bDeleteBtn.disabled=false;
        updateCatPoolBatchUI();
      }
    };
  }

  document.addEventListener('click',async e=>{
    const reasonBtn=e.target.closest('.catpool-edit-reason-btn');
    if(reasonBtn){
      const id=+reasonBtn.dataset.reasonId;
      if(!id)return;
      const cur=reasonBtn.dataset.reason||'';
      const next=prompt('编辑失败原因（留空确认则清空）：',cur);
      if(next===null)return;
      const reason=next.trim();
      try{
        await api('/api/catpool/numbers/'+id+'/reason',{method:'PUT',body:JSON.stringify({reason})});
        await loadNumbers();
      }catch(err){
        alert('更新失败原因失败：'+err.message);
      }
      return;
    }
  });

  loadNumbers().catch(()=>{});
})();

</script></body></html>{{end}}
`

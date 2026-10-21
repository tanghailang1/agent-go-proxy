#!/usr/bin/env node
'use strict';

const fs = require('fs');
const os = require('os');
const path = require('path');
const http = require('http');
const cp = require('child_process');

function ensureWs() {
  try { return require('ws'); } catch (_) {}
  const dir = __dirname;
  cp.execFileSync('npm', ['install', 'ws@8', '--no-save', '--prefix', dir], {stdio: 'inherit'});
  return require(path.join(dir, 'node_modules/ws'));
}
const WebSocket = ensureWs();

const args = parseArgs(process.argv.slice(2));
if (!args.email) die('missing --email user@outlook.com');
const email = args.email;
const first = args.first || deriveName(email).first;
const last = args.last || deriveName(email).last;
const password = args.password || genPassword();
const timeoutMs = Number(args['timeout-ms'] || 180000);
const headless = String(args.headless || 'false') === 'true';
const proxyServer = args['proxy-server'] || process.env.GROK_SIGNUP_PROXY || '';
const logDir = args['log-dir'] || '';
const fileLogs = !!logDir;
if (fileLogs) fs.mkdirSync(logDir, {recursive: true});
const logPath = fileLogs ? path.join(logDir, 'run.jsonl') : '';
const profileDir = path.join(os.tmpdir(), `grok_signup_profile_${Date.now()}_${Math.random().toString(16).slice(2)}`);
let port = 9240;
let browserPid = null;
let ws = null;
let msgId = 0;
const pending = new Map();
let pageSessionId = null;
let closed = false;
let verificationSentAt = null;
let profileSubmittedAt = null;
let accountRedirectSeenAt = null;
let accountRedirectNavigated = false;

for (const sig of ['SIGINT', 'SIGTERM']) {
  process.once(sig, async () => {
    log('signal', {sig});
    await cleanup();
    process.exit(sig === 'SIGINT' ? 130 : 143);
  });
}

main().catch(async e => { log('fatal', {error: String(e.stack || e)}); process.exitCode = 1; }).finally(cleanup);

async function main() {
  log('start', {email, first, last, password, logDir, profileDir});
  port = await findPort(port);
  launchChrome();
  const version = await waitForCdp(port, 30000);
  log('cdp.version', version);
  await connect(version.webSocketDebuggerUrl);
  await attachPage();
  const deadline = Date.now() + timeoutMs;
  let lastState = null;
  while (Date.now() < deadline) {
    const state = await detectState();
    if (state.name !== lastState) { log('state', state); lastState = state.name; }
    switch (state.name) {
      case 'existing_account':
        log('existing_account.accept', {email, first, last, logDir, finalUrl: state.url});
        console.log(JSON.stringify({ok:true, email, first, last, password:'', existing:true, logDir, finalUrl: state.url, state: state.name}, null, 2));
        return;
      case 'blank_or_loading':
        // Chrome can expose the target while it is still about:blank or while
        // the accounts.x.ai React bundle has not hydrated yet. Treat this as
        // loading, not as an unknown/captcha state, and give it time.
        if (!/accounts\.x\.ai|grok\.com/.test(state.url || '')) await navigate('https://grok.com/');
        await sleep(1500); break;
      case 'grok_home_guest':
        if (profileSubmittedAt) {
          if (Date.now() - profileSubmittedAt < 60000) {
            log('post_submit.grok_guest.wait', {url: state.url, ms: Date.now() - profileSubmittedAt});
            await sleep(2000);
            break;
          }
          log('post_submit.grok_guest_accept', {url: state.url, waitedMs: Date.now() - profileSubmittedAt});
          console.log(JSON.stringify({ok:true, email, first, last, password, logDir, finalUrl: state.url, state:'post_submit_grok_guest'}, null, 2));
          return;
        }
        await navigate('https://grok.com/sign-up?return_to=%2F');
        await sleep(1500); break;
      case 'accounts_signup_choice':
        if (profileSubmittedAt) {
          if (Date.now() - profileSubmittedAt < 30000) {
            log('post_submit.choice.wait', {url: state.url, ms: Date.now() - profileSubmittedAt});
            await sleep(2000);
            break;
          }
          log('post_submit.choice_accept', {url: state.url, waitedMs: Date.now() - profileSubmittedAt});
          console.log(JSON.stringify({ok:true, email, first, last, password, logDir, finalUrl: state.url, state:'post_submit_choice'}, null, 2));
          return;
        }
        await clickElement(state.emailButton, 'email signup option');
        // The email form can take ~2s to animate/hydrate after the auth-method
        // button is pressed. Waiting a bit longer avoids a harmless but noisy
        // second click when the state loop observes the old choice page again.
        await sleep(2500); break;
      case 'email_entry':
        if (profileSubmittedAt) {
          if (Date.now() - profileSubmittedAt < 30000) {
            log('post_submit.email_entry.wait', {url: state.url, ms: Date.now() - profileSubmittedAt});
            await sleep(2000);
            break;
          }
          log('post_submit.email_entry_accept', {url: state.url, waitedMs: Date.now() - profileSubmittedAt});
          console.log(JSON.stringify({ok:true, email, first, last, password, logDir, finalUrl: state.url, state:'post_submit_email_entry'}, null, 2));
          return;
        }
        if (state.emailInput?.codeLike) throw new Error('refusing to type email into code/OTP input');
        await clickAndType(state.emailInput, email, 'email input');
        await assertFocusedValue(state.emailInput, email, 'email input');
        if (!state.submitButton || isBackLike(state.submitButton)) throw new Error(`refusing to click non-submit/back-like email button: ${JSON.stringify(state.submitButton)}`);
        verificationSentAt = Date.now();
        await clickElement(state.submitButton, 'submit email');
        await sleep(1500); break;
      case 'email_code': {
        if (!verificationSentAt) verificationSentAt = Date.now() - 5000;
        const code = await pollCode(email, verificationSentAt, 30000);
        log('verification.code.accepted', {code});
        await clickAndType(state.codeInputs[0], code, 'verification code');
        await sleep(500);
        const s2 = await detectState();
        await clickElement(s2.submitButton || state.submitButton, 'submit code');
        await sleep(2000); break;
      }
      case 'profile_completion':
        // If the final submit was already pressed and the page is still showing
        // the same form/loading overlay, do not type/click again. The old logic
        // could duplicate given/family names while the post-submit request was
        // still in flight.
        if (profileSubmittedAt) {
          if (Date.now() - profileSubmittedAt < 90000) {
            log('post_submit.profile.wait', {url: state.url, ms: Date.now() - profileSubmittedAt});
            await sleep(2000);
            break;
          }
          log('post_submit.profile_accept', {url: state.url, waitedMs: Date.now() - profileSubmittedAt});
          console.log(JSON.stringify({ok:true, email, first, last, password, logDir, finalUrl: state.url, state:'post_submit_profile'}, null, 2));
          return;
        }
        await clickAndTypeIfNeeded(state.firstInput, first, 'first name');
        await clickAndTypeIfNeeded(state.lastInput, last, 'last name');
        await clickAndTypeIfNeeded(state.passwordInput, password, 'password');
        await waitTurnstileReady(90000);
        await sleep(500);
        const readyState = await detectState();
        await clickElement(readyState.submitButton || state.submitButton, 'complete signup');
        profileSubmittedAt = Date.now();
        await sleep(3000); break;
      case 'accounts_account':
        // Some successful signups land on accounts.x.ai/account first and show
        // the account-management shell with a "redirecting/return" affordance
        // before moving to grok.com. Do not close Chrome while the page still
        // says it is redirecting; keep waiting so the UI can finish loading.
        if (state.redirecting) {
          if (!accountRedirectSeenAt) accountRedirectSeenAt = Date.now();
          if (Date.now() - accountRedirectSeenAt < 60000) {
            log('account.redirect.wait', {url: state.url, ms: Date.now() - accountRedirectSeenAt});
            if (!accountRedirectNavigated && Date.now() - accountRedirectSeenAt > 6000) {
              accountRedirectNavigated = true;
              log('account.redirect.navigate_grok', {url:'https://grok.com/'});
              await navigate('https://grok.com/');
            }
            await sleep(2000);
            break;
          }
          log('account.redirect.timeout_accept', {url: state.url, waitedMs: Date.now() - accountRedirectSeenAt});
        }
        log('success', {email, first, last, password, logDir, finalUrl: state.url, state: state.name});
        console.log(JSON.stringify({ok:true, email, first, last, password, logDir, finalUrl: state.url, state: state.name}, null, 2));
        return;
      case 'grok_logged_in':
        log('success', {email, first, last, password, logDir});
        console.log(JSON.stringify({ok:true, email, first, last, password, logDir}, null, 2));
        return;
      case 'captcha_or_unknown':
      default:
        await saveSnapshot('unknown');
        throw new Error(`unhandled page state: ${state.name}`);
    }
  }
  await saveSnapshot('timeout');
  throw new Error('timeout waiting for signup completion');
}

function parseArgs(argv) {
  const out = {};
  for (let i=0; i<argv.length; i++) {
    const a = argv[i];
    if (a.startsWith('--')) out[a.slice(2)] = argv[i+1] && !argv[i+1].startsWith('--') ? argv[++i] : true;
  }
  return out;
}
function tsFile(){ return new Date().toISOString().replace(/[:.]/g,'').replace('T','_').replace('Z',''); }
function log(kind, data={}) { const o = {ts:new Date().toISOString(), kind, ...data}; if (fileLogs) fs.appendFileSync(logPath, JSON.stringify(o)+'\n'); console.log(`[${o.ts}] ${kind} ${JSON.stringify(data).slice(0,500)}`); }
function die(msg){ console.error(msg); process.exit(2); }
function sleep(ms){ return new Promise(r=>setTimeout(r, ms)); }
function deriveName(email){
  const local = email.split('@')[0].replace(/\d+/g, ' ').replace(/[._-]+/g, ' ').trim();
  const m = local.match(/[a-zA-Z]+/g) || [];
  return {first: cap(m[0] || 'Jay'), last: cap(m[1] || 'Chou')};
}
function cap(s){ return s ? s[0].toUpperCase()+s.slice(1).toLowerCase() : s; }
function genPassword(){ return `Grok${Math.random().toString(36).slice(2,8)}!${Math.floor(100000+Math.random()*899999)}`; }

async function findPort(start){ for(let p=start;p<start+80;p++){ if(await portFree(p)) return p; } throw new Error('no free port'); }
function portFree(p){ return new Promise(res=>{ const s=require('net').createServer(); s.once('error',()=>res(false)); s.once('listening',()=>s.close(()=>res(true))); s.listen(p,'127.0.0.1'); }); }
function launchChrome(){
  fs.mkdirSync(profileDir, {recursive:true});
  writeChromeAutomationPrefs(profileDir);
  const chrome = process.env.CHROME_PATH || (process.platform === 'darwin' ? '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' : 'google-chrome');
  const argv = [`--user-data-dir=${profileDir}`, `--remote-debugging-port=${port}`, '--no-first-run', '--no-default-browser-check', '--disable-save-password-bubble', '--disable-features=Translate,PasswordManagerOnboarding,PasswordLeakDetection,AutofillEnableAccountWalletStorage,AutofillServerCommunication'];
  if (proxyServer && proxyServer !== 'direct' && proxyServer !== 'none') argv.push(`--proxy-server=${proxyServer}`);
  if (headless) argv.push('--headless=new');
  argv.push('--new-window', 'https://grok.com/');
  const child = cp.spawn(chrome, argv, {detached:true, stdio:['ignore', fileLogs ? fs.openSync(path.join(logDir,'chrome.out'),'a') : 'ignore', fileLogs ? fs.openSync(path.join(logDir,'chrome.err'),'a') : 'ignore']});
  browserPid = child.pid;
  child.unref();
  log('chrome.launched', {pid:browserPid, port, profileDir, proxyServer});
}
function writeChromeAutomationPrefs(profileDir){
  const defaultDir = path.join(profileDir, 'Default');
  fs.mkdirSync(defaultDir, {recursive:true});
  const prefs = {
    credentials_enable_service: false,
    credentials_enable_autosignin: false,
    profile: {
      password_manager_enabled: false,
      password_manager_leak_detection: false
    },
    autofill: {
      profile_enabled: false,
      credit_card_enabled: false
    },
    password_manager: {
      account_storage_notice_shown: true
    },
    safebrowsing: {
      enabled: false
    }
  };
  fs.writeFileSync(path.join(defaultDir, 'Preferences'), JSON.stringify(prefs, null, 2));
}
function getJson(url){ return new Promise((resolve,reject)=>{ http.get(url, res=>{let d=''; res.on('data',c=>d+=c); res.on('end',()=>{try{resolve(JSON.parse(d))}catch(e){reject(new Error(`${e}: ${d.slice(0,200)}`))}});}).on('error',reject); }); }
async function waitForCdp(port, ms){ const end=Date.now()+ms; while(Date.now()<end){ try { return await getJson(`http://127.0.0.1:${port}/json/version`); } catch(e){ await sleep(500); } } throw new Error('CDP not ready'); }
async function connect(browserWs){
  ws = new WebSocket(browserWs);
  ws.on('message', data=>{ let msg; try{msg=JSON.parse(data)}catch{return;} if(msg.id && pending.has(msg.id)){ const p=pending.get(msg.id); pending.delete(msg.id); msg.error ? p.reject(new Error(JSON.stringify(msg.error))) : p.resolve(msg.result); } });
  await new Promise((res,rej)=>{ ws.once('open',res); ws.once('error',rej); });
  await send('Target.setDiscoverTargets',{discover:true});
}
function send(method, params={}, sessionId){
  const id=++msgId; const msg={id, method, params}; if(sessionId) msg.sessionId=sessionId;
  ws.send(JSON.stringify(msg));
  return new Promise((resolve,reject)=>{ pending.set(id,{resolve,reject}); setTimeout(()=>{ if(pending.has(id)){ pending.delete(id); reject(new Error(`CDP timeout ${method}`)); } }, 10000); });
}
async function attachPage(){
  for(let i=0;i<30;i++){
    const list = await getJson(`http://127.0.0.1:${port}/json/list`);
    const page = list.find(t=>t.type==='page' && /grok\.com|accounts\.x\.ai/.test(t.url)) || list.find(t=>t.type==='page');
    if (page) {
      const r = await send('Target.attachToTarget', {targetId: page.id, flatten:true});
      pageSessionId = r.sessionId;
      await send('Runtime.enable', {}, pageSessionId); await send('Page.enable', {}, pageSessionId); await send('DOM.enable', {}, pageSessionId);
      log('page.attached', {target:page, sessionId:pageSessionId}); return;
    }
    await sleep(500);
  }
  throw new Error('no page target');
}
async function navigate(url){ await send('Page.navigate',{url},pageSessionId); }
async function evalPage(expression){
  try {
    const r=await send('Runtime.evaluate',{expression, returnByValue:true, awaitPromise:false},pageSessionId);
    return r.result?.value;
  } catch (e) {
    const msg = String(e);
    if (/Session with given id not found|No target with given id|Target closed/i.test(msg)) {
      log('page.reattach', {reason:msg.slice(0,300)});
      await attachPage();
      const r=await send('Runtime.evaluate',{expression, returnByValue:true, awaitPromise:false},pageSessionId);
      return r.result?.value;
    }
    if (/CDP timeout Runtime\.evaluate/i.test(msg)) {
      // Right after final registration submit, accounts.x.ai can keep the main
      // world busy while it validates/redirects. Treat that as a loading state
      // instead of killing the task; the outer state machine will keep waiting.
      log('eval.timeout', {profileSubmitted:!!profileSubmittedAt, reason:msg.slice(0,300)});
      return null;
    }
    throw e;
  }
}

const inspectExpr = `(() => {
 const vp={w:innerWidth,h:innerHeight};
 const vis=e=>{ const r=e.getBoundingClientRect(); const s=getComputedStyle(e); return r.width>2&&r.height>2&&r.bottom>0&&r.right>0&&r.top<innerHeight&&r.left<innerWidth&&s.visibility!=='hidden'&&s.display!=='none'&&Number(s.opacity||1)>0.05; };
 const txt=e=>(e.innerText||e.textContent||e.value||e.getAttribute('aria-label')||e.getAttribute('placeholder')||'').replace(/\s+/g,' ').trim();
 const meta=e=>{ const r=e.getBoundingClientRect(); return {tag:e.tagName.toLowerCase(), id:e.id||'', name:e.getAttribute('name')||'', type:e.getAttribute('type')||'', autocomplete:e.getAttribute('autocomplete')||'', inputmode:e.getAttribute('inputmode')||'', maxLength:e.maxLength||0, role:e.getAttribute('role')||'', aria:e.getAttribute('aria-label')||'', placeholder:e.getAttribute('placeholder')||'', href:e.href||e.getAttribute('href')||'', disabled:!!e.disabled||e.getAttribute('aria-disabled')==='true', text:txt(e).slice(0,120), box:{x:r.x,y:r.y,w:r.width,h:r.height,cx:r.x+r.width/2,cy:r.y+r.height/2}, brand:txt(e).match(/\b(X|Apple|Google)\b/i)?.[1]||''}; };
 const inputs=[...document.querySelectorAll('input,textarea,[contenteditable=true]')].filter(vis).map(meta);
 const clickables=[...document.querySelectorAll('button,a,[role=button],input[type=button],input[type=submit]')].filter(vis).map(meta);
 const forms=[...document.querySelectorAll('form')].filter(vis).map(meta);
 return {url:location.href, host:location.host, path:location.pathname, title:document.title, text:document.body?.innerText?.slice(0,2500)||'', vp, inputs, clickables, forms, cf:{iframes:[...document.querySelectorAll('iframe')].map(f=>f.src).filter(s=>/turnstile|cloudflare/i.test(s)), tokens:[...document.querySelectorAll('input[name*=turnstile],input[name*=cf]')].map(i=>({name:i.name,valueLen:(i.value||'').length}))}};
})()`;

async function detectState(){
  const d = await evalPage(inspectExpr);
  if (!d) return {name:'blank_or_loading', url:'', evalTimeout:true};
  if (fileLogs) fs.writeFileSync(path.join(logDir,'last_inspect.json'), JSON.stringify(d,null,2));
  const host=d.host||'', pathn=d.path||'', text=d.text||'';
  if (!host && /^about:blank$/i.test(d.url || '')) return {name:'blank_or_loading', url:d.url};
  if (/accounts\.x\.ai$/.test(host) && !text && d.inputs.length===0 && d.clickables.length===0) return {name:'blank_or_loading', url:d.url};
  if (/accounts\.x\.ai$/.test(host) && d.inputs.length===0 && d.clickables.length===0 && /loading|redirecting|please wait|加载|重定向|请稍候/i.test(text)) return {name:'blank_or_loading', url:d.url};
  const visibleInputs = d.inputs.filter(e=>!/^hidden$/i.test(e.type));
  const isCodeLike = e => /numeric|one-time-code|tel/i.test(`${e.inputmode} ${e.autocomplete} ${e.type} ${e.name}`)
    || e.maxLength===1
    || /code|otp|verification/i.test(`${e.name} ${e.autocomplete} ${e.placeholder} ${e.aria}`);
  for (const e of visibleInputs) e.codeLike = isCodeLike(e);
  const emailInput = visibleInputs.find(e=>!e.codeLike && /email/i.test(`${e.type} ${e.name} ${e.autocomplete} ${e.placeholder} ${e.aria}`))
    || visibleInputs.find(e=>!e.codeLike && /text|search|^$/i.test(e.type));
  const passInput = visibleInputs.find(e=>/password/i.test(e.type));
  const codeInputs = visibleInputs.filter(isCodeLike).sort((a,b)=>a.box.x-b.box.x || a.box.y-b.box.y);
  const wideClicks = d.clickables.filter(e=>!e.disabled && e.box.w>220 && e.box.h>32).sort((a,b)=>a.box.y-b.box.y);
  if (/grok\.com$/.test(host)) {
    const guest = d.clickables.some(e=>/sign-up|login|signin|register/i.test(`${e.href} ${e.text} ${e.aria}`));
    if (!guest && (d.inputs.some(e=>/contenteditable|textarea/i.test(`${e.tag} ${e.type}`)) || /Plugins|SuperGrok|Grok Bot/i.test(text))) return {name:'grok_logged_in', url:d.url};
    return {name:'grok_home_guest', url:d.url};
  }
  if (/accounts\.x\.ai$/.test(host)) {
    // When the signup flow reports that this email already has an account,
    // treat it as a successful/registered Grok account. The caller will mark
    // Outlook registered_grok_account=1 and end the task instead of retrying.
    if (/found existing account|existing account|account already exists|already associated|找到现有账户|现有账户|已存在与此邮箱地址关联的账户|已经存在/i.test(text)) {
      return {name:'existing_account', url:d.url};
    }
    if (/^\/account\/?$/.test(pathn)) {
      const hasAccountShell = d.clickables.some(e=>/\/account|\/security|\/sessions|\/data|grok\.com\//i.test(`${e.href} ${e.text} ${e.aria}`));
      const looksWelcomed = /welcome|manage your account|redirecting|欢迎|管理您的账户|正在重定向/i.test(text);
      const redirecting = /redirecting|正在重定向|请稍候/i.test(text);
      if (hasAccountShell || looksWelcomed) return {name:'accounts_account', url:d.url, redirecting};
    }
    if (passInput && visibleInputs.filter(e=>!/password|hidden/i.test(e.type)).length>=2) {
      const nonPass = visibleInputs.filter(e=>!/password|hidden/i.test(e.type)).sort((a,b)=>a.box.y-b.box.y || a.box.x-b.box.x);
      return {name:'profile_completion', url:d.url, firstInput:nonPass[0], lastInput:nonPass[1], passwordInput:passInput, submitButton:findSubmitBelow(wideClicks, passInput, {preferSubmit:false})};
    }
    // Current UI may render either six 1-char boxes or one wide OTP input
    // with name=code/autocomplete=one-time-code/inputmode=numeric. Detect the
    // OTP state before email_entry so mailbox polling happens before typing.
    if (codeInputs.length>=4 || (codeInputs.length>=1 && /one-time-code|numeric|code|otp/i.test(`${codeInputs[0].autocomplete} ${codeInputs[0].inputmode} ${codeInputs[0].name}`) && (codeInputs[0].maxLength>=4 || codeInputs[0].box.w>120))) return {name:'email_code', url:d.url, codeInputs, submitButton:findSubmitBelow(wideClicks, codeInputs[0], {preferSubmit:true})};
    if ((emailInput && !/sign-up\/?$/.test(pathn)) || (emailInput && visibleInputs.length<=2 && !passInput)) return {name:'email_entry', url:d.url, emailInput, submitButton:findSubmitBelow(wideClicks, emailInput, {preferSubmit:true})};
    if (/sign-up/.test(pathn)) {
      const centerButtons = wideClicks.filter(e=>e.box.cx>d.vp.w*0.25 && e.box.cx<d.vp.w*0.75 && e.box.cy>d.vp.h*0.25 && e.box.cy<d.vp.h*0.75);
      const emailBtn = centerButtons.find(e=>!/\b(X|Apple|Google)\b/i.test(`${e.text} ${e.aria}`)) || centerButtons[Math.min(1, centerButtons.length-1)];
      if (emailBtn) return {name:'accounts_signup_choice', url:d.url, emailButton:emailBtn};
    }
  }
  if (/captcha|challenge|verify you are human|turnstile/i.test(text)) return {name:'captcha_or_unknown', url:d.url, reason:'challenge text'};
  return {name:'captcha_or_unknown', url:d.url, reason:'no classifier', inspect:d};
}
function isBackLike(e){ return /\b(back|return|cancel|previous)\b|返回|取消|上一步|后退/i.test(`${e?.text||''} ${e?.aria||''} ${e?.href||''}`); }
function findSubmitBelow(clicks, anchor, opts={}){
  const preferSubmit = opts.preferSubmit !== false;
  const below = (anchor ? clicks.filter(e=>e.box.cy>anchor.box.cy+20) : clicks.slice())
    .filter(e=>!isBackLike(e))
    .sort((a,b)=>(anchor ? (a.box.cy-anchor.box.cy)-(b.box.cy-anchor.box.cy) : a.box.cy-b.box.cy));
  if (!below.length) return null;
  if (preferSubmit) {
    const typed = below.find(e=>/^submit$/i.test(e.type));
    if (typed) return typed;
    const primaryText = below.find(e=>/continue|next|sign\s*up|register|submit|verify|confirm|确认|注册|继续|下一步|提交|验证/i.test(`${e.text} ${e.aria}`));
    if (primaryText) return primaryText;
  }
  return below[0];
}

async function clickElement(el, label){
  if (!el) throw new Error(`missing element ${label}`);
  const x = el.box.cx + (Math.random()-0.5)*Math.min(8, el.box.w*0.2);
  const y = el.box.cy + (Math.random()-0.5)*Math.min(6, el.box.h*0.2);
  log('action.click', {label, element:el, x, y});
  await send('Input.dispatchMouseEvent',{type:'mouseMoved', x, y},pageSessionId); await sleep(rand(80,180));
  await send('Input.dispatchMouseEvent',{type:'mousePressed', x, y, button:'left', buttons:1, clickCount:1},pageSessionId); await sleep(rand(60,160));
  await send('Input.dispatchMouseEvent',{type:'mouseReleased', x, y, button:'left', buttons:0, clickCount:1},pageSessionId); await sleep(rand(120,300));
}
async function clickAndType(el, text, label){ await clickElement(el,label); await sleep(rand(150,350)); await selectAllMaybe(); for (const ch of String(text)) { await typeChar(ch); await sleep(rand(25,95)); } }
async function clickAndTypeIfNeeded(el, text, label){
  if (!el) throw new Error(`missing element ${label}`);
  const current = String(el.text || '');
  const expected = String(text);
  // Password bullets are not exposed in our metadata; always refill password.
  if (el.type !== 'password' && current === expected) { log('input.skip_filled', {label, valueLen: current.length}); return; }
  await clickAndType(el, text, label);
}
async function clickTurnstileIfVisible(){
  const p = await evalPage(`(()=>{
    const vis=e=>{
      if(!e)return false;
      const r=e.getBoundingClientRect(),s=getComputedStyle(e);
      return r.width>20&&r.height>20&&r.bottom>0&&r.right>0&&r.top<innerHeight&&r.left<innerWidth&&s.visibility!=='hidden'&&s.display!=='none'&&Number(s.opacity||1)>0.05;
    };
    const candidates=[...document.querySelectorAll('iframe[src*="challenges.cloudflare.com"],iframe[src*="turnstile"],.cf-turnstile,[data-sitekey]')].filter(vis);
    if(!candidates.length)return {ok:false};
    candidates.sort((a,b)=>{const ra=a.getBoundingClientRect(),rb=b.getBoundingClientRect();return (rb.width*rb.height)-(ra.width*ra.height)});
    const e=candidates[0],r=e.getBoundingClientRect();
    return {ok:true,source:e.tagName.toLowerCase(),x:r.left+Math.min(42,Math.max(24,r.width*0.08)),y:r.top+r.height/2,rect:{x:r.x,y:r.y,w:r.width,h:r.height}};
  })()`);
  if (!p?.ok) { log('turnstile.click.skip', {reason:'not_visible'}); return false; }
  log('turnstile.click', p);
  await send('Input.dispatchMouseEvent',{type:'mouseMoved', x:p.x, y:p.y},pageSessionId); await sleep(rand(80,180));
  await send('Input.dispatchMouseEvent',{type:'mousePressed', x:p.x, y:p.y, button:'left', buttons:1, clickCount:1},pageSessionId); await sleep(rand(60,160));
  await send('Input.dispatchMouseEvent',{type:'mouseReleased', x:p.x, y:p.y, button:'left', buttons:0, clickCount:1},pageSessionId); await sleep(rand(120,300));
  return true;
}
async function selectAllMaybe(){
  const mod = process.platform === 'darwin' ? 'Meta' : 'Control';
  await send('Input.dispatchKeyEvent',{type:'keyDown', key:mod, code:mod+'Left', modifiers: process.platform === 'darwin' ? 4 : 2},pageSessionId);
  await send('Input.dispatchKeyEvent',{type:'keyDown', key:'a', code:'KeyA', modifiers: process.platform === 'darwin' ? 4 : 2},pageSessionId);
  await send('Input.dispatchKeyEvent',{type:'keyUp', key:'a', code:'KeyA', modifiers: process.platform === 'darwin' ? 4 : 2},pageSessionId);
  await send('Input.dispatchKeyEvent',{type:'keyUp', key:mod, code:mod+'Left'},pageSessionId);
}
async function typeChar(ch){
  if (ch === '\n') return send('Input.dispatchKeyEvent',{type:'keyDown',key:'Enter',code:'Enter',windowsVirtualKeyCode:13},pageSessionId).then(()=>send('Input.dispatchKeyEvent',{type:'keyUp',key:'Enter',code:'Enter',windowsVirtualKeyCode:13},pageSessionId));
  const d = keyDescriptor(ch);
  await send('Input.dispatchKeyEvent',{type:'keyDown', ...d},pageSessionId);
  await send('Input.dispatchKeyEvent',{type:'keyUp', key:d.key, code:d.code, windowsVirtualKeyCode:d.windowsVirtualKeyCode, nativeVirtualKeyCode:d.nativeVirtualKeyCode || d.windowsVirtualKeyCode, modifiers:d.modifiers || 0},pageSessionId);
}
function keyDescriptor(ch){
  const shift = 8;
  if (/^[a-z]$/.test(ch)) return {text:ch, unmodifiedText:ch, key:ch, code:`Key${ch.toUpperCase()}`, windowsVirtualKeyCode:ch.toUpperCase().charCodeAt(0), nativeVirtualKeyCode:ch.toUpperCase().charCodeAt(0)};
  if (/^[A-Z]$/.test(ch)) return {text:ch, unmodifiedText:ch.toLowerCase(), key:ch, code:`Key${ch}`, windowsVirtualKeyCode:ch.charCodeAt(0), nativeVirtualKeyCode:ch.charCodeAt(0), modifiers:shift};
  if (/^[0-9]$/.test(ch)) return {text:ch, unmodifiedText:ch, key:ch, code:`Digit${ch}`, windowsVirtualKeyCode:ch.charCodeAt(0), nativeVirtualKeyCode:ch.charCodeAt(0)};
  const map = {
    '.': ['Period',190,'.',0], ',':['Comma',188,',',0], '-':['Minus',189,'-',0], '_':['Minus',189,'-',shift],
    '@':['Digit2',50,'2',shift], '!':['Digit1',49,'1',shift], '#':['Digit3',51,'3',shift], '$':['Digit4',52,'4',shift],
    '%':['Digit5',53,'5',shift], '^':['Digit6',54,'6',shift], '&':['Digit7',55,'7',shift], '*':['Digit8',56,'8',shift],
    '(':['Digit9',57,'9',shift], ')':['Digit0',48,'0',shift], '+':['Equal',187,'=',shift], '=':['Equal',187,'=',0],
    '/':['Slash',191,'/',0], '?':['Slash',191,'/',shift], ':':['Semicolon',186,';',shift], ';':['Semicolon',186,';',0],
    "'":['Quote',222,"'",0], '"':['Quote',222,"'",shift], ' ':['Space',32,' ',0]
  };
  const m = map[ch];
  if (m) return {text:ch, unmodifiedText:m[2], key:ch, code:m[0], windowsVirtualKeyCode:m[1], nativeVirtualKeyCode:m[1], modifiers:m[3]};
  return {text:ch, unmodifiedText:ch, key:ch, code:'', windowsVirtualKeyCode:0, nativeVirtualKeyCode:0};
}
async function assertFocusedValue(el, expected, label){
  const got = await evalPage(`document.activeElement && ('value' in document.activeElement ? document.activeElement.value : document.activeElement.innerText || '')`);
  log('input.value.check', {label, expected, got});
  if (String(got) !== String(expected)) throw new Error(`${label} typed value mismatch: expected=${expected} got=${got}`);
}
function rand(a,b){ return Math.floor(a+Math.random()*(b-a)); }

async function pollCode(email, sentAt, maxMs){
  const deadline=Date.now()+maxMs; let last=null;
  while(Date.now()<deadline){
    try{
      const url=`http://127.0.0.1:8080/api/outlook/mail/code?email=${encodeURIComponent(email)}`;
      const r=await getJson(url); last=r; log('mail.poll', {ok:r.ok, received:r.received, from:r.from, subject:r.subject, scanned:r.scanned});
      const rec=Date.parse(r.received||'');
      if(r.ok && /noreply@x\.ai/i.test(r.from||'') && r.code && Number.isFinite(rec) && rec >= sentAt-5000) return String(r.code).replace(/\D/g,'');
    }catch(e){ log('mail.poll.error',{error:String(e)}); }
    await sleep(1000);
  }
  throw new Error(`verification code not received within ${maxMs}ms; last=${JSON.stringify(last)}`);
}
async function waitTurnstileReady(maxMs){
  const end=Date.now()+maxMs;
  let cfSeenAt = 0;
  let lastClickAt = 0;
  while(Date.now()<end){
    const d=await evalPage(inspectExpr);
    if (!d) { await sleep(1000); continue; }
    const tokens=d.cf?.tokens||[];
    const hasCf = tokens.length>0 || (d.cf?.iframes||[]).length>0;
    const tokenOk=tokens.some(t=>t.valueLen>20);
    const submitOk=d.clickables.some(e=>!e.disabled && e.box.w>220 && e.box.h>32 && e.box.cy>d.vp.h*0.55);
    log('turnstile.wait',{hasCf, tokenOk, submitOk, tokens, cfSeenMs:cfSeenAt ? Date.now()-cfSeenAt : 0});
    // If Cloudflare/Turnstile exists, wait for its hidden response token.
    // An enabled-looking submit button is not enough; clicking before token
    // generation leaves the form on the same page and caused premature failure.
    if(hasCf ? tokenOk : submitOk) return true;
    if (hasCf) {
      if (!cfSeenAt) cfSeenAt = Date.now();
      // 先等 Turnstile 加载/自动通过；只有一直没有 token 时才点击一次
      // checkbox 区域，并做节流，避免刚出现就误点或重复点。
      if (Date.now() - cfSeenAt >= 3500 && Date.now() - lastClickAt >= 10000) {
        if (await clickTurnstileIfVisible()) lastClickAt = Date.now();
      }
    } else {
      cfSeenAt = 0;
      lastClickAt = 0;
    }
    await sleep(1000);
  }
  await saveSnapshot('turnstile-timeout');
  throw new Error('Turnstile did not become ready');
}
async function saveSnapshot(name){
  if (!fileLogs) { log('snapshot.skip', {name, reason:'file_logs_disabled'}); return; }
  try { const d=await evalPage(`({url:location.href,title:document.title,text:document.body?.innerText||'',html:document.documentElement.outerHTML})`); fs.writeFileSync(path.join(logDir,`${name}_snapshot.json`), JSON.stringify(d,null,2)); } catch(e){ log('snapshot.error',{error:String(e)}); }
}
async function cleanup(){
  if (closed) return; closed=true;
  try { if (ws) ws.close(); } catch {}
  try {
    const out = cp.execFileSync('ps', ['ax','-o','pid=,command='], {encoding:'utf8'});
    for (const line of out.split('\n')) if (line.includes(profileDir)) { const pid=line.trim().split(/\s+/)[0]; try { process.kill(Number(pid), 'SIGTERM'); log('chrome.kill',{pid}); } catch {} }
  } catch(e){ log('cleanup.ps.error',{error:String(e)}); }
  await sleep(800);
  try {
    const out = cp.execFileSync('ps', ['ax','-o','pid=,command='], {encoding:'utf8'});
    for (const line of out.split('\n')) if (line.includes(profileDir)) { const pid=line.trim().split(/\s+/)[0]; try { process.kill(Number(pid), 'SIGKILL'); log('chrome.kill9',{pid}); } catch {} }
  } catch {}
  log('end', {logDir, profileDir});
}

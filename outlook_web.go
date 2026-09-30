package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (p *proxyServer) handleOutlook(w http.ResponseWriter, r *http.Request) {
	if err := baseTemplate.ExecuteTemplate(w, "outlook", nil); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (p *proxyServer) handleAPIOutlookAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := p.store.ListOutlookAccounts(r.Context())
	writeJSON(w, accounts, err)
}

// handleAPIOutlookValidEmails 返回「有 access token 且未过期」的所有账号邮箱。
// 过期时间由驱动按 loc=Asia/Shanghai 解析成中国时区时刻,在 Go 里与 time.Now() 比较(避开 MySQL NOW() 的 UTC 时区坑)。
func (p *proxyServer) handleAPIOutlookValidEmails(w http.ResponseWriter, r *http.Request) {
	accounts, err := p.store.ListOutlookAccounts(r.Context())
	if err != nil {
		writeJSON(w, nil, err)
		return
	}
	now := time.Now()
	emails := make([]string, 0, len(accounts))
	for _, a := range accounts {
		if a.AccessTokenLen > 0 && !a.AccessTokenExpiresAt.IsZero() && a.AccessTokenExpiresAt.After(now) {
			emails = append(emails, a.Email)
		}
	}
	writeJSON(w, map[string]any{"ok": true, "count": len(emails), "emails": emails}, nil)
}

// handleAPIOutlookUnregisteredEmails 返回「还没注册 GPT 账号」的邮箱列表(registered_gpt_account=0),
// 供批量注册流程挑下一个可用邮箱。Codex 已登录的邮箱也视为已注册,不会出现在这里。
// 可选 ?valid=1 只保留 access token 未过期的邮箱(判定同 valid-emails)。
// 同一邮箱可能有多行(唯一键是 email+client_id+scope),这里按邮箱去重,保留最近创建的那条。
func (p *proxyServer) handleAPIOutlookUnregisteredEmails(w http.ResponseWriter, r *http.Request) {
	accounts, err := p.store.ListOutlookAccounts(r.Context())
	if err != nil {
		writeJSON(w, nil, err)
		return
	}
	onlyValid := r.URL.Query().Get("valid") == "1"
	now := time.Now()
	seen := make(map[string]bool, len(accounts))
	emails := make([]string, 0, len(accounts))
	for _, a := range accounts {
		if a.RegisteredGPTAccount || a.HasCodexAccount || a.Email == "" || seen[a.Email] {
			continue
		}
		if onlyValid && !(a.AccessTokenLen > 0 && !a.AccessTokenExpiresAt.IsZero() && a.AccessTokenExpiresAt.After(now)) {
			continue
		}
		seen[a.Email] = true
		emails = append(emails, a.Email)
	}
	writeJSON(w, map[string]any{"ok": true, "count": len(emails), "emails": emails}, nil)
}

type outlookCredentialInput struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

// handleAPIOutlookAccountCreate 手动新增账号:只收邮箱 + 密码,建一条待登录记录。
func (p *proxyServer) handleAPIOutlookAccountCreate(w http.ResponseWriter, r *http.Request) {
	var in outlookCredentialInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	id, err := p.store.CreateOutlookAccount(r.Context(), in.Email, in.Password)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "id": id}, nil)
}

type outlookImportInput struct {
	Text     string `json:"text"`
	Protocol string `json:"protocol"` // auto / graph / imap
}

// handleAPIOutlookImport 批量导入 IMAP/Graph 账号。每行 邮箱----密码----client_id----refresh_token。
// protocol=auto 时用 refresh_token 试换 token 自动判定(优先 Graph,失败退 IMAP);
// 换到的首个 access token 一并入库。逐行处理,返回每行结果。
func (p *proxyServer) handleAPIOutlookImport(w http.ResponseWriter, r *http.Request) {
	var in outlookImportInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 8<<20)).Decode(&in); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	forced := normalizeOutlookProtocol(in.Protocol)
	auto := in.Protocol == "" || in.Protocol == "auto"

	results := []map[string]any{}
	okCount := 0
	total := 0
	for _, line := range strings.Split(in.Text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		total++
		parts := strings.Split(line, "----")
		if len(parts) < 4 {
			results = append(results, map[string]any{"ok": false, "email": firstField(parts), "error": "格式应为 邮箱----密码----client_id----refresh_token"})
			continue
		}
		email := strings.TrimSpace(parts[0])
		password := strings.TrimSpace(parts[1])
		clientID := strings.TrimSpace(parts[2])
		refreshToken := strings.TrimSpace(parts[3])

		proto, tj, err := p.importDetectAndMint(r.Context(), clientID, refreshToken, forced, auto)
		if err != nil {
			results = append(results, map[string]any{"ok": false, "email": email, "error": err.Error()})
			continue
		}
		upd := outlookTokenUpdateFromGrant(tj, refreshToken)
		_, created, serr := p.store.UpsertOutlookImport(r.Context(), email, password, clientID, proto, upd)
		if serr != nil {
			results = append(results, map[string]any{"ok": false, "email": email, "error": serr.Error()})
			continue
		}
		okCount++
		results = append(results, map[string]any{"ok": true, "email": email, "protocol": proto, "created": created})
	}
	writeJSON(w, map[string]any{"ok": true, "total": total, "ok_count": okCount, "results": results, "count": len(results)}, nil)
}

// importDetectAndMint 换取首个 token,并在 auto 模式下判定协议。
func (p *proxyServer) importDetectAndMint(ctx context.Context, clientID, refreshToken, forced string, auto bool) (string, map[string]any, error) {
	try := func(proto string) (map[string]any, error) {
		return mintOutlookTokenByRefresh(ctx, p.proxiedTransport, clientID, outlookProtocolScope(proto), refreshToken)
	}
	if !auto {
		tj, err := try(forced)
		return forced, tj, err
	}
	// 自动:优先 Graph,失败退 IMAP。
	if tj, err := try(protoGraph); err == nil {
		return protoGraph, tj, nil
	}
	tj, err := try(protoIMAP)
	if err != nil {
		return "", nil, fmt.Errorf("Graph/IMAP 均换取失败: %v", err)
	}
	return protoIMAP, tj, nil
}

func firstField(parts []string) string {
	if len(parts) > 0 {
		return strings.TrimSpace(parts[0])
	}
	return ""
}

// handleAPIOutlookAccountCredentials 返回某行的邮箱 + 密码,供编辑弹窗回填。
func (p *proxyServer) handleAPIOutlookAccountCredentials(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	email, password, err := p.store.GetOutlookCredentials(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"email": email, "password": password}, nil)
}

// handleAPIOutlookAccountUpdate 修改某行的邮箱 + 密码。

func (p *proxyServer) handleAPIOutlookAccountTags(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	var payload struct {
		Tags string `json:"tags"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := p.store.SetOutlookAccountTags(r.Context(), id, payload.Tags); err != nil {
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPIOutlookAccountUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	var in outlookCredentialInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := p.store.UpdateOutlookCredentials(r.Context(), id, in.Email, in.Password); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPIOutlookAccountDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	if err := p.store.DeleteOutlookAccount(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

// handleAPIOutlookAccountLogout 登出单个 Outlook 账号:清掉 token 与会话 cookie,
// 账号回到「需重新登录」状态(access_token_len=0),页面上「登录」按钮随即重新出现。
func (p *proxyServer) handleAPIOutlookAccountLogout(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	if err := p.store.ClearOutlookTokens(r.Context(), id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

// handleAPIOutlookAccountRefresh 同步刷新单个 Outlook 账号的 access_token + refresh_token:
// 用库里保存的登录会话 cookie 走 authorize?prompt=none 的 PKCE 静默授权换取新 token,
// 并把续期后的 cookie 一并写回 outlook_login_tokens,完成后回读该行返回给前端。
// 纯 Go 实现(见 refreshOutlookToken),不打开 Chrome、不调用任何外部脚本、不需要重新登录。
func (p *proxyServer) handleAPIOutlookAccountRefresh(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	account, err := p.refreshOutlookToken(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "account": account}, nil)
}

// handleAPIOutlookRefreshAll 一键刷新全部:立即返回,刷新在后台并发跑(等价于逐行点「刷新 Token」),
// 前端轮询 GET /api/outlook/refresh-all 看进度。已有任务在跑时返回 409。
func (p *proxyServer) handleAPIOutlookRefreshAll(w http.ResponseWriter, r *http.Request) {
	ids, err := parseOptionalBatchIDs(r)
	if err != nil {
		http.Error(w, "invalid json body", http.StatusBadRequest)
		return
	}
	total, started, err := p.startRefreshAllOutlookTokens(r.Context(), ids)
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

func (p *proxyServer) handleAPIOutlookRefreshAllStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, p.outlookJob.snapshot(), nil)
}

const outlookHTML = `
{{define "outlook"}}
<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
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
    .page{flex:1;min-width:0;padding:22px 28px 56px}.top{display:flex;align-items:center;flex-wrap:wrap;gap:16px}.top h1{font-size:18px;font-weight:600;margin:0;flex:1}
    .top-actions{display:flex;align-items:center;gap:10px;flex-wrap:wrap}
    button,input{height:42px;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;font:inherit;color:var(--text)}button{cursor:pointer;transition:transform .06s ease,box-shadow .12s ease,background .12s ease}button:active:not(:disabled){transform:translateY(1px) scale(.985);box-shadow:inset 0 2px 7px rgba(20,30,50,.16)}button:disabled{opacity:.6;cursor:not-allowed}
    button.busy::before{content:'';display:inline-block;width:11px;height:11px;margin-right:7px;vertical-align:-1px;border:2px solid currentColor;border-top-color:transparent;border-radius:50%;animation:spin .7s linear infinite}@keyframes spin{to{transform:rotate(360deg)}}
    .btn-primary{background:var(--blue);border-color:var(--blue);color:#fff;font-weight:600}.btn-primary:hover{background:#265fd0}
    .panel{margin-top:18px;background:var(--panel);border:1px solid var(--line);border-radius:8px;box-shadow:0 1px 3px rgba(20,30,50,.05);overflow-x:auto}
    table{width:100%;min-width:1420px;border-collapse:collapse}th,td{padding:14px 16px;border-bottom:1px solid var(--line);text-align:left;vertical-align:middle;white-space:nowrap}tbody tr:last-child td{border-bottom:0}th{font-size:12px;color:#606a7a;font-weight:600;background:#fbfcfe}
    tbody tr:hover{background:#fafcff}
    td.actions{min-width:320px;white-space:normal}
    .act-grid{display:flex;flex-wrap:wrap;gap:6px;max-width:360px}
    .act-grid>button{display:inline-flex;align-items:center;justify-content:center;height:30px;margin:0;padding:0 10px;font-size:12px;white-space:nowrap;border-radius:6px;width:auto}
    .login-btn{color:var(--green);border-color:#bfe6cf;background:#f1fbf5}.login-btn:hover:not(:disabled){background:#e6f7ee}
    .refresh-btn{color:var(--blue);border-color:#b9ccf5;background:#f4f8ff}.refresh-btn:hover{background:#e9f1ff}.edit-btn{color:#5a4bc4;border-color:#cfc7f2;background:#f6f4ff}.edit-btn:hover{background:#efeaff}.delete-btn{color:var(--red);border-color:#f0b3b3;background:#fff6f6}.delete-btn:hover{background:#fff1f1}
    .logout-btn{color:#a5650f;border-color:#e6cfa0;background:#fff9ef}.logout-btn:hover{background:#fdf1dc}
    .send-btn{color:#b06d12;border-color:#f0d9ab;background:#fffaf0}.send-btn:hover:not(:disabled){background:#fff4e2}
    .signup-btn{color:#0f8548;border-color:#bfe6cf;background:#f1fbf5}.signup-btn:hover:not(:disabled){background:#e6f7ee}
    .gptlogin-btn{color:#5a4bc4;border-color:#cfc7f2;background:#f6f4ff}.gptlogin-btn:hover:not(:disabled){background:#efeaff}.gptcatpool-btn{color:#087f8c;border-color:#a9dfe2;background:#effcfc}.gptcatpool-btn:hover:not(:disabled){background:#e0f8f8}
    .tag-btn{height:auto;max-width:92px;padding:3px 9px;border-radius:6px;border:1px solid #d8e0eb;background:#f7f9fc;color:#526074;text-align:left;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;box-shadow:none;font-size:13px;font-weight:600}
    .tag-btn:hover{background:#eef2fa;border-color:#c7d3e4;color:#334155}
    .empty{padding:28px;color:var(--muted);text-align:center}
    .btn-primary{background:var(--blue);border-color:var(--blue);color:#fff;font-weight:600}.btn-primary:hover{background:#265fd0}
    .modal-mask{display:none;position:fixed;inset:0;background:rgba(20,28,45,.42);align-items:center;justify-content:center;z-index:50}.modal-mask.show{display:flex}
    .modal{background:#fff;border-radius:10px;width:400px;max-width:92vw;padding:22px 24px;box-shadow:0 12px 40px rgba(20,30,50,.25)}.modal h2{margin:0 0 4px;font-size:16px}.modal .sub{margin-bottom:16px}
    .field{display:grid;gap:6px;margin-bottom:14px}.field label{font-size:12px;color:#4b5563;font-weight:600}.field input{width:100%}
    .modal.send-modal{width:560px}.field textarea{width:100%;font:inherit;padding:8px 10px;border:1px solid var(--line);border-radius:7px;resize:vertical;min-height:120px}
    .modal-actions{display:flex;justify-content:flex-end;gap:10px;margin-top:6px}
    .login-box{display:none;padding:16px 20px;border-bottom:1px solid var(--line);background:#f8fbff}.login-box.show{display:block}
    .count-badge{margin-left:10px;font-size:13px;font-weight:600;color:var(--muted);background:#eef1f6;border-radius:999px;padding:3px 11px;vertical-align:2px;display:inline-flex;align-items:center;white-space:nowrap}
    .count-badge:empty{display:none}
    .count-badge .cnt-ok{color:var(--green)}.count-badge .cnt-bad{color:var(--red)}.count-badge .cnt-sep{color:#c2c8d4;margin:0 7px}
    .master-toggle{display:inline-flex;align-items:center;gap:8px;font-size:13px;font-weight:600;color:var(--muted)}
    .switch{display:inline-flex;align-items:center;justify-content:center;min-width:52px;height:30px;padding:0 14px;border-radius:16px;border:1px solid var(--line);background:#fff;color:var(--muted);font-weight:700;font-size:12px;cursor:pointer}
    .switch:hover{border-color:#b8c7dc}.switch.on{background:var(--green);border-color:var(--green);color:#fff}.switch.on:hover{background:#0f8548}
    .login-title{font-weight:600}.login-detail{margin-top:4px}.login-box .modal-actions{justify-content:flex-start;margin-top:10px}.login-box button{height:32px;padding:0 12px;font-size:13px}
    /* 勾选列 + 批量按钮 + 分页条 */
    th.col-sel,td.col-sel{width:34px;text-align:center;padding-left:12px;padding-right:6px}
    .row-check,#select-all-page{width:16px;height:16px;cursor:pointer;margin:0;vertical-align:middle}
    .batch-signup-btn{color:#0f8548;border-color:#bfe6cf;background:#f1fbf5;font-weight:600}.batch-signup-btn:hover:not(:disabled){background:#e6f7ee}
    .batch-login-btn{color:#5a4bc4;border-color:#cfc7f2;background:#f6f4ff;font-weight:600}.batch-login-btn:hover:not(:disabled){background:#efeaff}.batch-grok-login-btn{color:#5a4bc4;border-color:#cfc7f2;background:#f6f4ff;font-weight:600}.batch-grok-login-btn:hover:not(:disabled){background:#efeaff}
    .batch-delete-btn{color:var(--red);border-color:#f0b3b3;background:#fff6f6;font-weight:600}.batch-delete-btn:hover:not(:disabled){background:#fff1f1}
    .batch-outlook-login-btn{color:#0f8548;border-color:#bfe6cf;background:#f1fbf5;font-weight:600}.batch-outlook-login-btn:hover:not(:disabled){background:#e6f7ee}
    /* 概览统计条 */
    .stats-summary{display:flex;align-items:center;gap:14px;flex-wrap:wrap;padding:10px 16px;background:#fbfcfe;border-bottom:1px solid var(--line);font-size:13px}
    .stats-group{display:flex;align-items:center;gap:8px;flex-wrap:wrap}
    .stats-label{font-weight:700;color:#475569;font-size:12px;margin-right:2px}
    .stats-pill{display:inline-flex;align-items:center;padding:3px 10px;border-radius:6px;font-size:12px;user-select:none;transition:all .15s ease}
    .stats-pill.clickable{cursor:pointer}
    .stats-pill.clickable:hover{filter:brightness(.95);transform:translateY(-1px);box-shadow:0 1px 3px rgba(0,0,0,.08)}
    .stats-pill b{margin:0 2px;font-weight:700}
    .stats-pill-blue{color:#0369a1;background:#e0f2fe;border:1px solid #bae6fd}
    .stats-pill-yellow{color:#92400e;background:#fef3c7;border:1px solid #fde68a}
    .stats-pill-green{color:#15803d;background:#dcfce7;border:1px solid #bbf7d0}
    .stats-pill-gray{color:#64748b;background:#f1f5f9;border:1px solid #e2e8f0}
    .stats-divider{width:1px;height:18px;background:#cbd5e1;margin:0 4px}
    /* 过滤栏 */
    .filter-bar{display:flex;align-items:center;gap:14px;flex-wrap:wrap;padding:12px 16px;border-bottom:1px solid var(--line)}
    .filter-bar .fi{display:flex;align-items:center;gap:6px}
    .filter-bar label{font-size:13px;color:var(--muted);font-weight:600}
    .filter-bar input,.filter-bar select{height:30px;font-size:13px}
    .filter-bar input[type=text]{width:150px;padding:0 8px}
    .filter-bar input[type=date]{width:140px;padding:0 8px}
    .filter-bar .filter-dash{color:var(--muted)}
    .filter-bar .filter-clear{height:30px;padding:0 10px;font-size:13px}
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
    .account-cell{display:flex;flex-direction:column;gap:2px}
    .account-row{display:inline-flex;align-items:center;gap:6px}
    .account-link{color:var(--blue);text-decoration:none;font-weight:600}
    .account-link:hover{text-decoration:underline}
    .copy-email-btn{display:inline-flex;align-items:center;justify-content:center;width:20px;height:20px;min-width:20px;padding:0;margin:0;border-radius:4px;border:1px solid var(--line);background:#fff;color:var(--muted);cursor:pointer;transition:all .15s ease}
    .copy-email-btn:hover{color:var(--blue);border-color:#93c5fd;background:#eff6ff}
    .copy-email-btn:active{transform:scale(.92)}
    .copy-email-btn.copied{color:var(--green);border-color:#86efac;background:#f0fdf4}
    .copy-email-btn svg{width:12px;height:12px;display:block}
  </style>
</head>
<body>
<div class="app">
  <aside class="sidebar">
    <div class="brand-row"><div class="brand"><span class="brand-logo"><svg viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2L2 7l10 5 10-5-10-5Z"/><path d="M2 17l10 5 10-5"/><path d="M2 12l10 5 10-5"/></svg></span><span class="brand-text">AGENT<span class="brand-sub">-GO-</span>PROXY</span></div><button class="sidebar-toggle" id="sidebar-toggle" type="button" title="收起/展开侧栏">‹</button></div>
    <nav>
      <a class="nav-item" href="/dashboard"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#4f46e5" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 15l3.5-3.5"/><circle cx="12" cy="15" r="2" fill="#4f46e5"/><path d="M20.2 15a8.2 8.2 0 1 0-16.4 0" fill="#4f46e5" fill-opacity="0.16"/><path d="M4 19h16"/></svg></span><span class="nav-text">仪表盘</span></a>
      <a class="nav-item" href="/api-keys"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#f59e0b" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="7.5" cy="15.5" r="5.5" fill="#f59e0b" fill-opacity="0.16"/><path d="m21 2-9.6 9.6"/><path d="m15.5 7.5 3 3"/></svg></span><span class="nav-text">API Key</span></a>
      <a class="nav-item" href="/chains"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0891b2" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><line x1="8" x2="16" y1="12" y2="12"/></svg></span><span class="nav-text">链式代理</span></a>
      <a class="nav-item" href="/routes"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#7c3aed" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="19" r="3" fill="#7c3aed" fill-opacity="0.16"/><path d="M9 19h8.5a3.5 3.5 0 0 0 0-7h-11a3.5 3.5 0 0 1 0-7H15"/><circle cx="18" cy="5" r="3" fill="#7c3aed" fill-opacity="0.16"/></svg></span><span class="nav-text">路由</span></a>
      <a class="nav-item" href="/openai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#10a37f"><path fill-rule="evenodd" clip-rule="evenodd" d="M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.8956zm16.0993 3.8558L12.5973 8.3829l2.02-1.1638a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.4018-.6813zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.407 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z"/></svg></span><span class="nav-text">GPT</span></a>
      <a class="nav-item" href="/xai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#000"><path d="M18.244 2.25h3.308l-7.227 8.26 8.502 11.24H16.17l-5.214-6.817L4.99 21.75H1.68l7.73-8.835L1.254 2.25H8.08l4.713 6.231zm-1.161 17.52h1.833L7.084 4.126H5.117z"/></svg></span><span class="nav-text">XAI</span></a>
      <a class="nav-item" href="/gemini"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none"><defs><linearGradient id="geminiNavGrad" x1="0%" y1="0%" x2="100%" y2="100%"><stop offset="0%" stop-color="#1ba1e3"/><stop offset="45%" stop-color="#5b7cf6"/><stop offset="100%" stop-color="#9b51e0"/></linearGradient></defs><path fill="url(#geminiNavGrad)" d="M10.5 22C10.5 15.65 5.35 10.5-1 10.5C5.35 10.5 10.5 5.35 10.5-1C10.5 5.35 15.65 10.5 22 10.5C15.65 10.5 10.5 15.65 10.5 22Z" transform="matrix(0.85 0 0 0.85 2 2)"/><path fill="#5b7cf6" opacity="0.85" d="M19 8C19 5.8 17.2 4 15 4C17.2 4 19 2.2 19 0C19 2.2 20.8 4 23 4C20.8 4 19 5.8 19 8Z" transform="matrix(0.7 0 0 0.7 5.5 0.5)"/></svg></span><span class="nav-text">GEMINI</span></a>
      <a class="nav-item active" href="/outlook"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0078d4" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></span><span class="nav-text">OUTLOOK</span></a>
      <a class="nav-item" href="/herosms"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#e056fd" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="14" height="20" x="5" y="2" rx="2" ry="2"/><path d="M12 18h.01"/><path d="M9 7h6"/><path d="M9 11h6"/></svg></span><span class="nav-text">HeroSMS</span></a>
<a class="nav-item" href="/catpool"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3h7l4 4v13a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a3 3 0 0 1 3-3Z" fill="#dbeafe" stroke="#2563eb" stroke-width="1.8"/><path d="M15 3v4h4" stroke="#2563eb" stroke-width="1.8"/><rect x="8" y="11" width="8" height="6" rx="1" fill="#ccfbf1" stroke="#0d9488" stroke-width="1.5"/><path d="M10 13h4M10 15h4" stroke="#0d9488" stroke-width="1.3"/></svg></span><span class="nav-text">CatPool</span></a>
      <a class="nav-item" href="/conversations"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#2563eb" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" fill="#2563eb" fill-opacity="0.16"/><path d="M8 9h8"/><path d="M8 13h5"/></svg></span><span class="nav-text">对话日志</span></a>
    </nav>
  </aside>
  <main class="page">
    <div class="top"><h1>OUTLOOK · 已登录账号<span class="count-badge" id="account-count"></span></h1><span class="master-toggle" title="每 10 分钟自动刷新一次全部账号的 token,让登录态在过期前被续上">定时刷新<button class="switch" id="auto-refresh-toggle" type="button" disabled>-</button></span><button class="btn-primary" id="login-btn" type="button">+ 登录OUTLOOK</button><button id="add-btn" type="button">+ 新增OUTLOOK</button><button id="import-btn" type="button" title="粘贴 邮箱----密码----client_id----refresh_token 批量导入 IMAP/Graph 账号">批量导入OUTLOOK</button><button id="refresh-all-btn" type="button" title="逐个刷新所有有 token 的账号(后台异步执行)">刷新全部 Token</button><button class="batch-outlook-login-btn" id="batch-outlook-login-btn" type="button" title="对下方勾选、且保存了密码的账号,按顺序逐个自动登录 Outlook" disabled>登录OUTLOOK</button><button class="batch-signup-btn" id="batch-signup-btn" type="button" title="对下方勾选的账号,按顺序逐个自动注册 GPT" disabled>注册GPT</button><button class="batch-login-btn" id="batch-login-btn" type="button" title="对下方勾选、且尚未登录 GPT 的账号，按顺序逐个登录 GPT (Codex)" disabled>登录GPT</button><button class="gptcatpool-btn" id="batch-catpool-login-btn" type="button" title="对下方勾选、且尚未登录 GPT 的账号，按顺序逐个使用未使用的猫池号码登录" disabled>登录GPT(CatPool)</button><button class="batch-signup-btn" id="batch-grok-signup-btn" type="button" title="对下方勾选、且未注册 Grok 的账号,按顺序逐个自动注册 Grok" disabled>注册Grok</button><button class="batch-grok-login-btn" id="batch-grok-login-btn" type="button" title="对下方勾选、且保存了密码的账号,按顺序逐个自动登录 Grok/xAI" disabled>登录Grok</button><button class="batch-delete-btn" id="batch-delete-btn" type="button" title="删除下方勾选的账号(含 token 与 cookie)" disabled>批量删除</button></div>
    <div class="notice">点「+ 登录OUTLOOK」会弹出一个独立 profile 的 Chrome 窗口，你手动登录完成后自动抓取 cookie 与 token 入库（不会用你日常的 Chrome，也不会碰它的 cookie）。数据存在 <span class="mono">outlook_login_tokens</span> 表，与 outlook-login-automation skill 共用。点「刷新 Token」用库里 cookie 走 authorize?prompt=none 静默流程同时刷新 access / refresh token，无需重新登录。</div>
    <section class="panel">
      <div class="login-box" id="login-box">
        <div class="login-title" id="login-title-text">正在等待登录…</div>
        <div class="small login-detail" id="login-status"></div>
        <div class="modal-actions"><button id="login-cancel" type="button">取消登录</button></div>
      </div>
      <div class="login-box" id="gpt-box">
        <div class="login-title" id="gpt-title">GPT 任务</div>
        <div class="small login-detail" id="gpt-status"></div>
        <div class="modal-actions"><button id="gpt-cancel" type="button">取消任务</button></div>
      </div>
      <div class="stats-summary" id="stats-summary">
        <div class="stats-group">
          <span class="stats-label">GPT 账号：</span>
          <span class="stats-pill stats-pill-blue clickable" id="st-gpt-login-btn" title="点击筛选：已登录进 GPT/Codex 账号池的账号">已登录GPT（<b id="st-gpt-login">0</b> 个）</span>
          <span class="stats-pill stats-pill-yellow clickable" id="st-gpt-pending-btn" title="点击筛选：已注册 GPT 但尚未登录 GPT 的账号">已注册待登录（<b id="st-gpt-pending">0</b> 个）</span>
          <span class="stats-pill stats-pill-green clickable" id="st-gpt-reg-btn" title="点击筛选：已完成注册的 GPT 账号总数">已注册总数（<b id="st-gpt-reg">0</b> 个）</span>
          <span class="stats-pill stats-pill-gray clickable" id="st-gpt-unreg-btn" title="点击筛选：未注册 GPT 的账号">未注册（<b id="st-gpt-unreg">0</b> 个）</span>
        </div>
        <div class="stats-divider"></div>
        <div class="stats-group">
          <span class="stats-label">Grok 账号：</span>
          <span class="stats-pill stats-pill-blue clickable" id="st-grok-login-btn" title="点击筛选：已登录进 XAI 账号池的账号">已登录Grok（<b id="st-grok-login">0</b> 个）</span>
          <span class="stats-pill stats-pill-yellow clickable" id="st-grok-pending-btn" title="点击筛选：已注册 Grok 但尚未登录的账号">已注册待登录（<b id="st-grok-pending">0</b> 个）</span>
          <span class="stats-pill stats-pill-green clickable" id="st-grok-reg-btn" title="点击筛选：已完成注册的 Grok 账号总数">已注册总数（<b id="st-grok-reg">0</b> 个）</span>
          <span class="stats-pill stats-pill-gray clickable" id="st-grok-unreg-btn" title="点击筛选：未注册 Grok 的账号">未注册（<b id="st-grok-unreg">0</b> 个）</span>
        </div>
      </div>
      <div class="filter-bar">
        <div class="fi"><label for="filter-email">邮箱</label><input id="filter-email" type="text" placeholder="包含关键字" autocomplete="off"></div>
        <div class="fi"><label for="filter-tags">标签</label><input id="filter-tags" type="text" placeholder="包含关键字" autocomplete="off"></div>
        <div class="fi"><label for="filter-gpt">注册GPT</label><select id="filter-gpt"><option value="">全部</option><option value="yes">是</option><option value="no">否</option></select></div>
        <div class="fi"><label for="filter-gpt-login">登录GPT</label><select id="filter-gpt-login"><option value="">全部</option><option value="yes">是</option><option value="no">否</option></select></div>
        <div class="fi"><label for="filter-grok-signup">注册Grok</label><select id="filter-grok-signup"><option value="">全部</option><option value="yes">是</option><option value="no">否</option></select></div>
        <div class="fi"><label for="filter-grok-login">登录Grok</label><select id="filter-grok-login"><option value="">全部</option><option value="yes">是</option><option value="no">否</option></select></div>
        <div class="fi"><label for="filter-status">刷新状态</label><select id="filter-status"><option value="">全部</option><option value="ok">正常</option><option value="bad">失败</option><option value="none">未刷新</option></select></div>
        <div class="fi"><label for="filter-protocol">协议</label><select id="filter-protocol"><option value="">全部</option><option value="owa">OWA</option><option value="imap">IMAP</option><option value="graph">Graph</option></select></div>
        <div class="fi"><label for="filter-date-from">创建时间</label><input id="filter-date-from" type="date" title="起始日期(含)"><span class="filter-dash">~</span><input id="filter-date-to" type="date" title="结束日期(含)"></div>
        <button class="filter-clear" id="filter-clear" type="button">清空</button>
      </div>
      <table>
        <thead><tr><th class="col-sel"><input type="checkbox" id="select-all-page" title="全选/取消本页"></th><th>账号</th><th>注册GPT</th><th>登录GPT</th><th>注册Grok</th><th>登录Grok</th><th>协议</th><th>Access Token 过期</th><th>刷新状态</th><th>操作</th><th>标签</th><th>Cookie</th><th>创建时间</th></tr></thead>
        <tbody id="account-rows"></tbody>
      </table>
      <div class="pager" id="pager"></div>
      <div class="empty" id="empty">暂无已登录的 Outlook 账号。点右上角「+ 登录OUTLOOK」开始。</div>
    </section>
  </main>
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
</div>
<div class="modal-mask" id="modal-mask">
  <div class="modal">
    <h2 id="modal-title">新增账号</h2>
    <div class="sub small" id="modal-sub">输入邮箱与密码。密码以明文保存在数据库,供后续自动登录复用。</div>
    <div class="field"><label for="f-email">邮箱</label><input id="f-email" type="text" placeholder="user@outlook.com" autocomplete="off"></div>
    <div class="field"><label for="f-password">密码</label><input id="f-password" type="text" placeholder="登录密码" autocomplete="off"></div>
    <div class="modal-actions"><button id="modal-cancel" type="button">取消</button><button class="btn-primary" id="modal-save" type="button">保存</button></div>
  </div>
</div>
<div class="modal-mask" id="send-mask">
  <div class="modal send-modal">
    <h2>发邮件</h2>
    <div class="sub small" id="send-from"></div>
    <div class="field"><label for="s-to">收件人</label><input id="s-to" type="text" placeholder="多个地址用逗号分隔" autocomplete="off"></div>
    <div class="field"><label for="s-subject">主题</label><input id="s-subject" type="text" autocomplete="off"></div>
    <div class="field"><label for="s-body">正文</label><textarea id="s-body" placeholder="纯文本正文"></textarea></div>
    <div class="modal-actions"><button id="send-cancel" type="button">取消</button><button class="btn-primary" id="send-submit" type="button">发送</button></div>
  </div>
</div>
<div class="modal-mask" id="import-mask">
  <div class="modal">
    <h2>批量导入账号</h2>
    <div class="sub small">每行一个账号,格式:<span class="mono">邮箱----密码----client_id----refresh_token</span>。导入时会用 refresh_token 试换 token 自动判定协议(优先 Graph,失败退 IMAP),并把首个 access token 一并入库。</div>
    <div class="field"><label for="imp-proto">协议</label><select id="imp-proto"><option value="auto">自动判定(推荐)</option><option value="graph">强制 Graph</option><option value="imap">强制 IMAP</option></select></div>
    <div class="field"><label for="imp-text">账号数据</label><textarea id="imp-text" placeholder="user@outlook.com----password----9e5f94bc-...----M.C5..." style="min-height:180px;font-family:ui-monospace,Menlo,Consolas,monospace;font-size:12px"></textarea></div>
    <div class="small" id="imp-result" style="max-height:160px;overflow:auto"></div>
    <div class="modal-actions"><button id="import-cancel" type="button">取消</button><button class="btn-primary" id="import-submit" type="button">开始导入</button></div>
  </div>
</div>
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
async function copyText(text){try{if(navigator.clipboard&&navigator.clipboard.writeText){await navigator.clipboard.writeText(text);return true}}catch(_){}try{const ta=document.createElement('textarea');ta.value=text;ta.style.position='fixed';ta.style.opacity='0';document.body.appendChild(ta);ta.select();const ok=document.execCommand('copy');document.body.removeChild(ta);return ok}catch(_){return false}}
const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const short=v=>{v=String(v||'');return v.length>22?v.slice(0,12)+'…'+v.slice(-6):v};
const fmtTime=v=>v?new Date(v).toLocaleString('zh-CN',{timeZone:'Asia/Shanghai',hour12:false}):'';
// tokenText 按过期时间着色:已过期红、1 小时内到期黄、其余绿;时间未知(零值/空)显示「未知」。
function tokenText(v){
  const at=v?new Date(v):null;
  if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return '<span class="small">未知</span>';
  const left=at.getTime()-Date.now();
  const cls=left<=0?'token-bad':(left<3600000?'token-warn':'token-ok');
  const tip=left<=0?'（已过期）':'';
  return '<span class="'+cls+'">'+esc(fmtTime(v))+tip+'</span>';
}
// protocolBadge 渲染协议标签:owa(浏览器私有端点)/imap/graph。
function protocolBadge(p){
  const v=(p||'owa').toLowerCase();
  const label={owa:'OWA',imap:'IMAP',graph:'Graph'}[v]||v.toUpperCase();
  return '<span class="proto-badge proto-'+esc(v)+'">'+esc(label)+'</span>';
}
// needsLogin 判断这行是否还需要重新登录。重新登录只在静默刷新救不回来时才有意义,
// 所以「有 token + 没过期 + 最近一次刷新没失败」的健康账号不显示「登录」按钮。
// 刷新失败会写 last_refresh_error,所以刷失败的行会自动冒出登录按钮,正好接上。
function tagCell(item){
  return '<td><button class="tag-btn" title="'+esc(item.tags||'')+'" data-tag-id="'+item.id+'" data-tags="'+esc(item.tags||'')+'">'+esc(item.tags?short(item.tags,10):'+')+'</button></td>';
}
async function editTags(button){
  const id=button.dataset.tagId||'';if(!id)return;
  const next=prompt('标签',button.dataset.tags||'');if(next===null)return;
  const rsp=await fetch('/api/outlook/accounts/'+encodeURIComponent(id)+'/tags',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({tags:next.trim()})});
  if(!rsp.ok){alert('保存标签失败：'+await rsp.text());return}
  await loadAccounts();
}
function needsLogin(item){
  if(item.last_refresh_error)return true;
  if(!item.access_token_len)return true;
  const at=item.access_token_expires_at?new Date(item.access_token_expires_at):null;
  if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return true;
  return at.getTime()<=Date.now();
}
function statusPill(item){
  if(item.last_refresh_error)return '<span class="pill st-bad" title="'+esc(item.last_refresh_error)+'">失败</span>';
  const s=item.last_refresh_status||'';
  if(!s)return '<span class="pill st-none">-</span>';
  return '<span class="pill st-ok">'+esc(s)+'</span>';
}
// ===== 分页 + 过滤 + 勾选状态(排序沿用后端返回顺序,不改)=====
const OUTLOOK_STATE_KEY='outlook_state_v1';
let savedOutlookState={};
try{savedOutlookState=JSON.parse(localStorage.getItem(OUTLOOK_STATE_KEY)||'{}')}catch(e){}
let allAccounts=[];            // 当前完整列表(后端顺序)
let viewAccounts=[];           // 过滤后的列表(分页/渲染都基于它)
let currentPage=1;            // 1 基页码
let pageSize=parseInt(savedOutlookState.pageSize,10)||50; // 每页条数
let batchRunning=false;       // 批量任务进行中(禁用单账号/批量按钮,避免并发)
const selectedIds=new Set();  // 已勾选账号 id(字符串),仅当前页有效:翻页/改每页条数即清空
// 过滤条件:标签(子串)/注册GPT/登录GPT/注册Grok/登录Grok/刷新状态等,由过滤栏控件驱动。
const filters=Object.assign({email:'',tags:'',gpt:'',gptLogin:'',grokSignup:'',grokLogin:'',status:'',protocol:'',dateFrom:'',dateTo:''},savedOutlookState.filters||{});
const urlParams=new URLSearchParams(window.location.search);
if(urlParams.get('email'))filters.email=urlParams.get('email');
else if(urlParams.get('q'))filters.email=urlParams.get('q');
function saveOutlookState(){
  try{
    localStorage.setItem(OUTLOOK_STATE_KEY,JSON.stringify({filters:filters,pageSize:pageSize}));
  }catch(e){}
}
function initOutlookFilterInputs(){
  const setV=(id,v)=>{const el=document.getElementById(id);if(el&&v!==undefined)el.value=v};
  setV('filter-email',filters.email);
  setV('filter-tags',filters.tags);
  setV('filter-gpt',filters.gpt);
  setV('filter-gpt-login',filters.gptLogin);
  setV('filter-grok-signup',filters.grokSignup);
  setV('filter-grok-login',filters.grokLogin);
  setV('filter-status',filters.status);
  setV('filter-protocol',filters.protocol);
  setV('filter-date-from',filters.dateFrom);
  setV('filter-date-to',filters.dateTo);
}
initOutlookFilterInputs();
function isGptLoginYes(a){return !!(a.has_codex_account||a.has_gpt_account)}
const isCodexYes=isGptLoginYes;
function isGptYes(a){return !!(a.registered_gpt_account||a.has_gpt_account)}
function isGrokLoginYes(a){return !!a.has_grok_account}
const isGrokYes=isGrokLoginYes;
function isGrokRegistered(a){return !!(a.registered_grok_account||a.has_grok_account)}
function statusKind(a){if(a.last_refresh_error)return 'bad';if(a.last_refresh_status)return 'ok';return 'none'}
// 把创建时间归一成本地 yyyy-mm-dd,便于和日期选择器的值直接字符串比较(精确到天)。
function ymd(v){const d=v?new Date(v):null;if(!d||isNaN(d.getTime()))return '';const p=n=>String(n).padStart(2,'0');return d.getFullYear()+'-'+p(d.getMonth()+1)+'-'+p(d.getDate())}
function applyFilters(list){
  const tag=filters.tags.trim().toLowerCase();
  const email=filters.email.trim().toLowerCase();
  return list.filter(a=>{
    if(email&&!String(a.email||'').toLowerCase().includes(email))return false;
    if(tag&&!String(a.tags||'').toLowerCase().includes(tag))return false;
    if(filters.gpt==='yes'&&!isGptYes(a))return false;
    if(filters.gpt==='no'&&isGptYes(a))return false;
    if(filters.gptLogin==='yes'&&!isGptLoginYes(a))return false;
    if(filters.gptLogin==='no'&&isGptLoginYes(a))return false;
    if(filters.grokSignup==='yes'&&!isGrokRegistered(a))return false;
    if(filters.grokSignup==='no'&&isGrokRegistered(a))return false;
    if(filters.grokLogin==='yes'&&!isGrokLoginYes(a))return false;
    if(filters.grokLogin==='no'&&isGrokLoginYes(a))return false;
    if(filters.status&&statusKind(a)!==filters.status)return false;
    if(filters.protocol&&(a.protocol||'owa').toLowerCase()!==filters.protocol)return false;
    if(filters.dateFrom||filters.dateTo){
      const d=ymd(a.created_at);
      if(!d)return false;
      if(filters.dateFrom&&d<filters.dateFrom)return false;
      if(filters.dateTo&&d>filters.dateTo)return false;
    }
    return true;
  });
}
function selectedInOrder(){return allAccounts.filter(a=>selectedIds.has(String(a.id))).map(a=>String(a.id))}
function emailOf(id){const a=allAccounts.find(x=>String(x.id)===String(id));return a?(a.email||('#'+id)):('#'+id)}
function currentPageIds(){const start=(currentPage-1)*pageSize;return viewAccounts.slice(start,start+pageSize).map(a=>String(a.id))}
function selectedWithPassword(){return selectedInOrder().filter(id=>{const a=allAccounts.find(x=>String(x.id)===String(id));return a&&a.has_password})}
function updateBatchButtons(){
  const n=selectedInOrder().length,running=batchRunning||!!gptId||!!grokId||!!grokLoginId||!!currentLoginId;
  const su=document.getElementById('batch-signup-btn'),gsu=document.getElementById('batch-grok-signup-btn'),gl=document.getElementById('batch-grok-login-btn'),lg=document.getElementById('batch-login-btn'),cl=document.getElementById('batch-catpool-login-btn'),ol=document.getElementById('batch-outlook-login-btn');
  if(su){su.textContent='注册GPT'+(n?'（'+n+'）':'');su.disabled=running||!n}
  if(gsu){const gn=selectedInOrder().filter(id=>{const a=allAccounts.find(x=>String(x.id)===String(id));return a&&!isGrokRegistered(a)}).length;gsu.textContent='注册Grok'+(gn?'（'+gn+'）':'');gsu.disabled=running||!gn}
  if(gl){const gm=selectedWithPassword().length;gl.textContent='登录Grok'+(gm?'（'+gm+'）':'');gl.disabled=running||!gm}
  if(lg){lg.textContent='登录GPT'+(n?'（'+n+'）':'');lg.disabled=running||!n}
  if(cl){cl.textContent='登录GPT(CatPool)'+(n?'（'+n+'）':'');cl.disabled=running||!n}
  if(ol){const m=selectedWithPassword().length;ol.textContent='登录OUTLOOK'+(m?'（'+m+'）':'');ol.disabled=running||!m}
  const del=document.getElementById('batch-delete-btn');
  if(del){del.textContent='批量删除'+(n?'（'+n+'）':'');del.disabled=running||!n}
}
async function loadAccounts(){
  const rsp=await fetch('/api/outlook/accounts',{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());
  allAccounts=(await rsp.json())||[];
  // 账号可能被删除:清掉已不存在的勾选,避免批量误跑
  const live=new Set(allAccounts.map(a=>String(a.id)));
  for(const id of Array.from(selectedIds))if(!live.has(id))selectedIds.delete(id);
  renderPage();
}
function rowHtml(item){
  const sel=selectedIds.has(String(item.id));
  const copyBtn=item.email?'<button type="button" class="copy-email-btn" data-copy-email="'+esc(item.email)+'" title="复制邮箱"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg></button>':'';
  return '<tr>'+
    '<td class="col-sel"><input type="checkbox" class="row-check" data-select-id="'+item.id+'"'+(sel?' checked':'')+'></td>'+
    '<td><div class="account-cell"><div class="account-row"><a class="account-link" href="/outlook/accounts/'+item.id+'" title="点击查看邮件与详情">'+esc(item.email||'-')+'</a>'+copyBtn+'</div>'+(item.display_name?'<div class="sub">'+esc(item.display_name)+'</div>':'')+'</div></td>'+
    '<td>'+(isGptYes(item)?'<span class="pill gpt-yes">是</span>':'<span class="pill gpt-no">否</span>')+'</td>'+
    '<td>'+(isGptLoginYes(item)?'<span class="pill gpt-yes">是</span>':'<span class="pill gpt-no">否</span>')+'</td>'+
    '<td>'+(isGrokRegistered(item)?'<span class="pill gpt-yes">是</span>':'<span class="pill gpt-no">否</span>')+'</td>'+
    '<td>'+(isGrokLoginYes(item)?'<span class="pill gpt-yes">是</span>':'<span class="pill gpt-no">否</span>')+'</td>'+
    '<td>'+protocolBadge(item.protocol)+'</td>'+
    '<td>'+tokenText(item.access_token_expires_at)+'</td>'+
    '<td>'+statusPill(item)+'</td>'+
    '<td class="actions"><div class="act-grid">'+
      (needsLogin(item)?'<button class="login-btn" data-login-id="'+item.id+'" type="button"'+(item.has_password?' title="用这行保存的邮箱+密码自动登录"':' disabled title="没有保存密码，请先用「修改」填写密码"')+'>登录</button>':'')+
      '<button class="send-btn" data-send-id="'+item.id+'" data-email="'+esc(item.email||'')+'" type="button"'+(item.access_token_len?' title="用这个邮箱发一封邮件"':' disabled title="没有 access token，先登录或刷新 Token"')+'>发邮件</button>'+
      ((item.registered_gpt_account||item.has_codex_account||item.has_gpt_account)?'':'<button class="signup-btn" data-signup-id="'+item.id+'" type="button" title="用这个邮箱自动注册 ChatGPT 账号(CDP 自动化)">注册GPT</button>')+
      (isGrokRegistered(item)?'':'<button class="grok-signup-btn signup-btn" data-grok-signup-id="'+item.id+'" type="button" title="用这个邮箱自动注册 Grok 账号">注册Grok</button>')+
      (isGptLoginYes(item)?'':'<button class="gptlogin-btn" data-gptlogin-id="'+item.id+'" type="button" title="把这个邮箱的 GPT 账号登进 Codex(含 HeroSMS 手机验证)">登录GPT</button>'+
      '<button class="gptcatpool-btn" data-gptcatpool-id="'+item.id+'" type="button" title="使用未使用的猫池号码登录 GPT；仅读取该卡槽短信">登录GPT(CatPool)</button>')+
      '<button class="refresh-btn" data-refresh-id="'+item.id+'" type="button" title="刷新 access + refresh token">刷新 Token</button>'+
      ((item.access_token_len||item.cookie_count)?'<button class="logout-btn" data-logout-id="'+item.id+'" type="button" title="登出：清掉 token 与会话 cookie，之后可重新点「登录」">登出</button>':'')+
      '<button class="edit-btn" data-edit-id="'+item.id+'" type="button" title="修改邮箱/密码">修改</button>'+
      '<button class="delete-btn" data-id="'+item.id+'" type="button">删除</button>'+
    '</div></td>'+
    tagCell(item)+
    '<td class="sub">'+esc(item.cookie_count||0)+'</td>'+
    '<td class="sub">'+esc(fmtTime(item.created_at))+'</td>'+
    '</tr>';
}
function updateStatsSummary(){
  const list=allAccounts||[];
  const gptReg=list.filter(isGptYes).length;
  const gptLogin=list.filter(isGptLoginYes).length;
  const gptPending=list.filter(a=>isGptYes(a)&&!isGptLoginYes(a)).length;
  const gptUnreg=list.length-gptReg;

  const grokReg=list.filter(isGrokRegistered).length;
  const grokLogin=list.filter(isGrokLoginYes).length;
  const grokPending=list.filter(a=>isGrokRegistered(a)&&!isGrokLoginYes(a)).length;
  const grokUnreg=list.length-grokReg;

  const setT=(id,v)=>{const e=document.getElementById(id);if(e)e.textContent=v};
  setT('st-gpt-login', gptLogin);
  setT('st-gpt-pending', gptPending);
  setT('st-gpt-reg', gptReg);
  setT('st-gpt-unreg', gptUnreg);

  setT('st-grok-login', grokLogin);
  setT('st-grok-pending', grokPending);
  setT('st-grok-reg', grokReg);
  setT('st-grok-unreg', grokUnreg);
}
function renderPage(){
  updateStatsSummary();
  viewAccounts=applyFilters(allAccounts);
  const total=viewAccounts.length;
  const maxPage=Math.max(1,Math.ceil(total/pageSize));
  if(currentPage<1)currentPage=1;if(currentPage>maxPage)currentPage=maxPage;
  const start=(currentPage-1)*pageSize;
  const pageItems=viewAccounts.slice(start,start+pageSize);
  document.getElementById('account-rows').innerHTML=pageItems.map(rowHtml).join('');
  const emptyEl=document.getElementById('empty');
  emptyEl.style.display=total?'none':'block';
  if(!total)emptyEl.textContent=allAccounts.length?'没有符合当前过滤条件的账号。':'暂无已登录的 Outlook 账号。点右上角「+ 登录OUTLOOK」开始。';
  renderPager(total,maxPage,start,pageItems.length);
  updateSelectAll();
  // 有效/失效计数基于全量数据集,不随过滤变化
  const bad=allAccounts.filter(needsLogin).length,ok=allAccounts.length-bad;
  document.getElementById('account-count').innerHTML=total?('有效：<span class="cnt-ok">'+ok+'</span><span class="cnt-sep">·</span>失效：<span class="cnt-bad">'+bad+'</span>'):'';
  updateBatchButtons();
  updateStickyHScrollbar();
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
// 更新本页全选框(勾满=选中、部分=半选)与分页条「已选」计数,不重排行
function updateSelectAll(){
  const pageIds=currentPageIds();
  const selAll=document.getElementById('select-all-page');
  if(selAll){const c=pageIds.filter(id=>selectedIds.has(id)).length;selAll.checked=pageIds.length>0&&c===pageIds.length;selAll.indeterminate=c>0&&c<pageIds.length}
  const info=document.querySelector('#pager .pager-info');
  if(info){const total=viewAccounts.length,start=(currentPage-1)*pageSize,to=Math.min(start+pageSize,total);info.textContent='共 '+total+' 条，第 '+(total?start+1:0)+'–'+to+' 条 · 已选 '+selectedInOrder().length}
  updateBatchButtons();
}
// ===== 刷新全部 Token(后台异步 + 轮询进度,页面不卡住)=====
const refreshAllBtn=document.getElementById('refresh-all-btn');
let refreshAllTimer=null;
function setRefreshAllLabel(text,busy){
  refreshAllBtn.textContent=text;
  refreshAllBtn.disabled=!!busy;
  refreshAllBtn.classList.toggle('busy',!!busy);
}
// pollRefreshAll 每 2s 拉一次进度,同时重载列表让过期时间边刷边更新;跑完提示结果。
async function pollRefreshAll(announce){
  let st;
  try{
    const rsp=await fetch('/api/outlook/refresh-all',{cache:'no-store'});
    if(!rsp.ok)throw new Error(await rsp.text());
    st=await rsp.json();
  }catch(err){setRefreshAllLabel('刷新全部 Token',false);return}
  await loadAccounts().catch(()=>{});
  if(st.running){
    setRefreshAllLabel('刷新中 '+st.done+'/'+st.total+'…',true);
    refreshAllTimer=setTimeout(()=>pollRefreshAll(announce),2000);
    return;
  }
  refreshAllTimer=null;
  setRefreshAllLabel('刷新全部 Token',false);
  if(announce&&st.total){
    const msg='刷新完成：成功 '+st.ok+' 个，失败 '+st.failed+' 个。';
    if(st.failed)alert(msg+'\n\n'+(st.errors||[]).join('\n'));
  }
}
refreshAllBtn.addEventListener('click',async()=>{
  if(refreshAllTimer)return;
  setRefreshAllLabel('启动中…',true);
  try{
    const ids=selectedInOrder();
    const init={method:'POST'};
    if(ids&&ids.length){init.headers={'Content-Type':'application/json'};init.body=JSON.stringify({ids})}
    const rsp=await fetch('/api/outlook/accounts/refresh-all',init);
    if(!rsp.ok&&rsp.status!==409)throw new Error(await rsp.text());
    if(rsp.ok){
      const r=await rsp.json();
      if(!r.total){setRefreshAllLabel('刷新全部 Token',false);alert('没有可刷新的账号（都还没有 access token）。');return}
    }
  }catch(err){setRefreshAllLabel('刷新全部 Token',false);alert('发起刷新失败：'+err.message);return}
  pollRefreshAll(true);
});
// 定时刷新 token 开关:读当前状态渲染,点一下即切并持久化。
const autoRefreshBtn=document.getElementById('auto-refresh-toggle');
function renderAutoRefresh(on){
  autoRefreshBtn.disabled=false;
  autoRefreshBtn.textContent=on?'开':'关';
  autoRefreshBtn.classList.toggle('on',on);
  autoRefreshBtn.dataset.next=on?'0':'1';
}
fetch('/api/outlook/token-auto-refresh',{cache:'no-store'}).then(r=>r.json()).then(s=>renderAutoRefresh(!!s.enabled)).catch(()=>{});
autoRefreshBtn.addEventListener('click',async()=>{
  const enable=autoRefreshBtn.dataset.next==='1';
  autoRefreshBtn.disabled=true;
  try{
    const rsp=await fetch('/api/outlook/token-auto-refresh',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({enabled:enable})});
    if(!rsp.ok)throw new Error(await rsp.text());
    const s=await rsp.json();renderAutoRefresh(!!s.enabled);
  }catch(err){alert('切换定时刷新失败：'+err.message);autoRefreshBtn.disabled=false}
});
// 页面打开时若已有任务在跑(比如刚刷新过页面),接上进度继续轮询。
fetch('/api/outlook/refresh-all',{cache:'no-store'}).then(r=>r.json()).then(st=>{
  if(st&&st.running){setRefreshAllLabel('刷新中 '+st.done+'/'+st.total+'…',true);refreshAllTimer=setTimeout(()=>pollRefreshAll(false),2000)}
}).catch(()=>{});
document.getElementById('account-rows').addEventListener('click',async event=>{const btn=event.target.closest('.copy-email-btn');if(!btn)return;event.preventDefault();event.stopPropagation();const email=btn.dataset.copyEmail||'';if(!email)return;const ok=await copyText(email);if(ok){btn.classList.add('copied');btn.setAttribute('title','已复制！');btn.innerHTML='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>';setTimeout(()=>{btn.classList.remove('copied');btn.setAttribute('title','复制邮箱');btn.innerHTML='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>';},1000)}});
document.getElementById('account-rows').addEventListener('click',event=>{const button=event.target.closest('.tag-btn');if(button){event.preventDefault();editTags(button).catch(err=>alert('保存标签失败：'+err.message));}});
// 刷新 Token:同步等静默刷新跑完(内部 90s 超时)。**无论成败都重载列表**:
// 失败时后端已把 last_refresh_status='error'/last_refresh_error 落库了,重载后状态栏
// 才会变「失败」、needsLogin 才会把「登录」按钮亮出来。只在成功时重载会让失败行一直
// 停在旧状态,用户既看不出刷失败、也等不到登录按钮。
document.getElementById('account-rows').addEventListener('click',async event=>{
  const button=event.target.closest('.refresh-btn');if(!button)return;
  const label=button.textContent;button.disabled=true;button.classList.add('busy');button.textContent='刷新中…';
  try{
    const rsp=await fetch('/api/outlook/accounts/'+button.dataset.refreshId+'/refresh',{method:'POST'});
    if(!rsp.ok)throw new Error(await rsp.text());
  }catch(err){alert('刷新 Token 失败：'+err.message)}
  finally{
    button.disabled=false;button.classList.remove('busy');button.textContent=label;
    await loadAccounts().catch(()=>{});
  }
});
document.getElementById('account-rows').addEventListener('click',async event=>{
  const button=event.target.closest('.delete-btn');if(!button||!confirm('确认删除这条 Outlook 登录记录（含 token 与 cookie）吗？'))return;
  const rsp=await fetch('/api/outlook/accounts/'+button.dataset.id,{method:'DELETE'});
  if(!rsp.ok){alert('删除失败：'+await rsp.text());return}
  loadAccounts().catch(()=>{});
});
// 登出:清掉 token 与会话 cookie(保留邮箱/密码/标签),之后「登录」按钮会重新出现。
document.getElementById('account-rows').addEventListener('click',async event=>{
  const button=event.target.closest('.logout-btn');if(!button||!confirm('确认登出这个账号吗？\n\n会清掉 access / refresh token 与会话 cookie（邮箱、密码、标签保留）。登出后需重新「登录」或「刷新 Token」才能再用。'))return;
  button.disabled=true;
  const rsp=await fetch('/api/outlook/accounts/'+button.dataset.logoutId+'/logout',{method:'POST'});
  if(!rsp.ok){alert('登出失败：'+await rsp.text());button.disabled=false;return}
  loadAccounts().catch(()=>{});
});
// ===== 发邮件弹窗(用该行账号的 token 发,后端遇 401 会自动刷一次)=====
const sendMask=document.getElementById('send-mask');
const sTo=document.getElementById('s-to'),sSubject=document.getElementById('s-subject'),sBody=document.getElementById('s-body');
let sendingId=null;
function closeSend(){sendMask.classList.remove('show');sendingId=null}
document.getElementById('account-rows').addEventListener('click',event=>{
  const button=event.target.closest('.send-btn');if(!button||button.disabled)return;
  sendingId=button.dataset.sendId;
  document.getElementById('send-from').textContent='以 '+(button.dataset.email||'该账号')+' 的身份发送，会保存到「已发送邮件」。';
  sTo.value='';sSubject.value='';sBody.value='';
  sendMask.classList.add('show');sTo.focus();
});
document.getElementById('send-cancel').addEventListener('click',closeSend);
sendMask.addEventListener('click',e=>{if(e.target===sendMask)closeSend()});
document.addEventListener('keydown',e=>{if(e.key==='Escape'&&sendMask.classList.contains('show'))closeSend()});
document.getElementById('send-submit').addEventListener('click',async()=>{
  if(!sendingId)return;
  const to=sTo.value.trim();
  if(!to){alert('请填写收件人');sTo.focus();return}
  const button=document.getElementById('send-submit');const label=button.textContent;
  button.disabled=true;button.classList.add('busy');button.textContent='发送中…';
  try{
    const rsp=await fetch('/api/outlook/accounts/'+sendingId+'/send',{method:'POST',headers:{'Content-Type':'application/json'},
      body:JSON.stringify({to,subject:sSubject.value,body:sBody.value})});
    if(!rsp.ok)throw new Error(await rsp.text());
    const r=await rsp.json();
    closeSend();
    alert('已发送给：'+((r.to||[]).join('、')||to));
  }catch(err){alert('发送失败：'+err.message)}
  finally{button.disabled=false;button.classList.remove('busy');button.textContent=label}
});
// ===== 新增 / 修改 / 登录 弹窗(三种模式共用一个框)=====
let editingId=null;  // null=新增,否则=修改的行 id
let modalMode='add'; // add / edit / login
const MODAL_TEXT={
  add:{title:'新增账号',sub:'输入邮箱与密码。密码以明文保存在数据库,供后续自动登录复用。',save:'保存',email:'邮箱',password:'密码'},
  edit:{title:'修改账号',sub:'修改邮箱与密码,保存后立即生效。',save:'保存',email:'邮箱',password:'密码'},
  login:{title:'登录 Outlook 账号',sub:'会弹出一个独立 profile 的 Chrome 窗口,请在里面手动完成登录。两项都可留空:邮箱留空则登录后从 id_token 自动识别,密码填了会一并保存供后续复用。',save:'开始登录',email:'邮箱(可选)',password:'密码(可选)'},
};
const mask=document.getElementById('modal-mask');
const fEmail=document.getElementById('f-email'),fPassword=document.getElementById('f-password');
function openModal(mode,id){
  modalMode=mode||'add';
  editingId=id||null;
  const t=MODAL_TEXT[modalMode]||MODAL_TEXT.add;
  document.getElementById('modal-title').textContent=t.title;
  document.getElementById('modal-sub').textContent=t.sub;
  document.getElementById('modal-save').textContent=t.save;
  document.querySelector('label[for="f-email"]').textContent=t.email;
  document.querySelector('label[for="f-password"]').textContent=t.password;
  mask.classList.add('show');fEmail.focus();
}
function closeModal(){mask.classList.remove('show');fEmail.value='';fPassword.value='';editingId=null;modalMode='add'}
document.getElementById('add-btn').addEventListener('click',()=>{fEmail.value='';fPassword.value='';openModal('add',null)});
document.getElementById('login-btn').addEventListener('click',()=>{fEmail.value='';fPassword.value='';openModal('login',null)});
// ===== 批量导入 IMAP/Graph 账号 =====
const importMask=document.getElementById('import-mask');
function closeImport(){importMask.classList.remove('show')}
document.getElementById('import-btn').addEventListener('click',()=>{document.getElementById('imp-result').innerHTML='';importMask.classList.add('show');document.getElementById('imp-text').focus()});
document.getElementById('import-cancel').addEventListener('click',closeImport);
importMask.addEventListener('click',e=>{if(e.target===importMask)closeImport()});
document.getElementById('import-submit').addEventListener('click',async()=>{
  const btn=document.getElementById('import-submit');
  const text=document.getElementById('imp-text').value.trim();
  const proto=document.getElementById('imp-proto').value;
  const box=document.getElementById('imp-result');
  if(!text){box.innerHTML='<span class="token-bad">请粘贴账号数据</span>';return}
  btn.disabled=true;btn.textContent='导入中…';box.innerHTML='正在逐个换取 token 并入库,请稍候…';
  try{
    const rsp=await fetch('/api/outlook/import',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({text,protocol:proto})});
    const data=await rsp.json();
    if(!rsp.ok)throw new Error(data.error||await rsp.text());
    const rows=(data.results||[]).map(r=>'<div>'+(r.ok?'<span class="token-ok">✓</span>':'<span class="token-bad">✗</span>')+' '+esc(r.email||'-')+(r.ok?(' · '+esc(r.protocol)+(r.created?' · 新增':' · 更新')):(' · '+esc(r.error||'失败')))+'</div>').join('');
    box.innerHTML='<div style="margin-bottom:6px">成功 '+data.ok+' / 共 '+data.total+'</div>'+rows;
    await loadAccounts();
  }catch(err){box.innerHTML='<span class="token-bad">导入失败：'+esc(err.message)+'</span>'}
  finally{btn.disabled=false;btn.textContent='开始导入'}
});
document.getElementById('modal-cancel').addEventListener('click',closeModal);
mask.addEventListener('click',e=>{if(e.target===mask)closeModal()});
document.addEventListener('keydown',e=>{if(e.key==='Escape'&&mask.classList.contains('show'))closeModal()});
// 点「修改」:先拉当前邮箱/密码回填,再打开弹窗
document.getElementById('account-rows').addEventListener('click',async event=>{
  const button=event.target.closest('.edit-btn');if(!button)return;
  try{
    const rsp=await fetch('/api/outlook/accounts/'+button.dataset.editId+'/credentials',{cache:'no-store'});
    if(!rsp.ok)throw new Error(await rsp.text());
    const c=await rsp.json();
    fEmail.value=c.email||'';fPassword.value=c.password||'';
    openModal('edit',button.dataset.editId);
  }catch(err){alert('读取账号信息失败：'+err.message)}
});
document.getElementById('modal-save').addEventListener('click',async()=>{
  const email=fEmail.value.trim(),password=fPassword.value;
  if(modalMode==='login'){
    const btn=document.getElementById('modal-save');btn.disabled=true;btn.textContent='启动中…';
    try{closeModal();await startLogin(email,password)}
    catch(err){alert('启动登录失败：'+err.message)}
    finally{btn.disabled=false;btn.textContent='开始登录'}
    return;
  }
  if(!email){alert('请输入邮箱');fEmail.focus();return}
  const save=document.getElementById('modal-save');const label=save.textContent;save.disabled=true;save.textContent='保存中…';
  try{
    const url=editingId?'/api/outlook/accounts/'+editingId:'/api/outlook/accounts';
    const method=editingId?'PUT':'POST';
    const rsp=await fetch(url,{method,headers:{'Content-Type':'application/json'},body:JSON.stringify({email,password})});
    if(!rsp.ok)throw new Error(await rsp.text());
    closeModal();await loadAccounts();
  }catch(err){alert('保存失败：'+err.message)}
  finally{save.disabled=false;save.textContent=label}
});
// ===== 手动登录:拉起独立 Chrome 窗口,登完自动抓 cookie+token =====
const loginBox=document.getElementById('login-box');
let loginPollTimer=null,currentLoginId=null;
// 先写内容、最后才让框可见。反过来的话,中间任何一步抛异常都会在页面上
// 留下一个「有边框但没字」的空壳,反而看不出发生了什么。
function showLoginBox(title,detail,busy){
  const t=document.getElementById('login-title-text');
  const s=document.getElementById('login-status');
  const c=document.getElementById('login-cancel');
  if(t)t.textContent=title||'登录';
  if(s)s.textContent=detail||'';
  if(c)c.style.display=busy?'':'none';
  loginBox.classList.add('show');
}
function hideLoginBox(){loginBox.classList.remove('show')}
// 手动登录:顶部「+ 登录账号」,自己在窗口里从头登。
async function startLogin(email,password){
  const rsp=await fetch('/api/outlook/logins',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({email,password})});
  if(!rsp.ok)throw new Error(await rsp.text());
  trackLogin(await rsp.json(),'正在等待登录…');
}
// 自动登录:行内「登录」,用该行存的邮箱+密码自动填表;卡住(验证码/两步验证)会转人工,
// 窗口留着不关,状态框里显示原因,你接管完成后照样自动抓 token。
async function startAutoLogin(id){
  const rsp=await fetch('/api/outlook/accounts/'+id+'/login',{method:'POST'});
  if(!rsp.ok)throw new Error(await rsp.text());
  trackLogin(await rsp.json(),'正在自动登录…');
}
function trackLogin(st,title){
  currentLoginId=st.id;
  showLoginBox(title,st.message||'',true);
  pollLogin();
}
// 轮询后端任务状态:waiting(等你在窗口里登录)→ capturing(抓 cookie 换 token)→ 终态
function pollLogin(delay){
  clearTimeout(loginPollTimer);
  loginPollTimer=setTimeout(async()=>{
    if(!currentLoginId)return;
    try{
      const rsp=await fetch('/api/outlook/logins/'+currentLoginId,{cache:'no-store'});
      if(!rsp.ok)throw new Error(await rsp.text());
      const st=await rsp.json();
      if(st.state==='waiting'||st.state==='capturing'){
        // 进行中的具体进度全在 message 里(正在填写邮箱 / 遇到验证码请接管 …),标题只分两段。
        showLoginBox(st.state==='waiting'?'登录进行中…':'登录成功，正在抓取 token…',st.message||'',true);
        pollLogin();return;
      }
      currentLoginId=null;
      if(st.state==='completed'){
        showLoginBox('登录成功','已保存 '+(st.email||'该账号')+' 的 cookie 与 token。',false);
        await loadAccounts();
        setTimeout(hideLoginBox,5000);
      }else if(st.state==='cancelled'){hideLoginBox()}
      else{
        // 兜底到 message、再兜底到状态码,保证这一行永远不会是空的。
        showLoginBox('登录失败',st.error||st.message||('后端返回状态 '+(st.state||'未知')+'，未给出原因'),false);
      }
    }catch(err){currentLoginId=null;showLoginBox('登录状态查询失败',(err&&err.message)||String(err),false)}
  },delay==null?600:delay);
}
document.getElementById('account-rows').addEventListener('click',async event=>{
  const button=event.target.closest('.login-btn');if(!button||button.disabled)return;
  if(batchRunning){alert('批量登录进行中，先等它结束。');return}
  const label=button.textContent;button.disabled=true;button.classList.add('busy');button.textContent='启动中…';
  try{await startAutoLogin(button.dataset.loginId)}
  catch(err){alert('启动自动登录失败：'+err.message)}
  finally{button.disabled=false;button.classList.remove('busy');button.textContent=label}
});
document.getElementById('login-cancel').addEventListener('click',async()=>{
  // 批量登录时:取消当前账号的登录任务并跳到下一个,不终止整个批量,框也不关。
  if(batchLoginTaskId){
    const bid=batchLoginTaskId;batchLoginTaskId=null;
    await fetch('/api/outlook/logins/'+bid+'/cancel',{method:'POST'}).catch(()=>{});
    return;
  }
  const id=currentLoginId;currentLoginId=null;clearTimeout(loginPollTimer);
  if(id)await fetch('/api/outlook/logins/'+id+'/cancel',{method:'POST'}).catch(()=>{});
  hideLoginBox();
});
// ===== GPT 注册 / 登录任务(CDP 自动化,后台跑,轮询状态)=====
const gptBox=document.getElementById('gpt-box');
let gptTimer=null,gptId=null,gptKind=null;
function showGptBox(title,detail){document.getElementById('gpt-title').textContent=title;document.getElementById('gpt-status').textContent=detail||'';gptBox.classList.add('show')}
function hideGptBox(){gptBox.classList.remove('show')}
const GPT_LABEL={signup:'注册 GPT',login:'登录 GPT',catpool:'登录GPT(CatPool)'};
const GPT_DONE={completed:'完成',failed:'失败',human_verification:'需人工(人机验证)',cancelled:'已取消'};
async function startGptTask(kind,id){
  const url=kind==='signup'?('/api/outlook/accounts/'+id+'/gpt-signup'):(kind==='catpool'?('/api/outlook/accounts/'+id+'/gpt-login-catpool'):('/api/outlook/accounts/'+id+'/gpt-login'));
  const rsp=await fetch(url,{method:'POST'});
  if(!rsp.ok)throw new Error(await rsp.text());
  const st=await rsp.json();
  gptId=st.id;gptKind=kind;
  showGptBox(GPT_LABEL[kind]+'…',st.message||'启动中…');
  pollGpt();
}
function pollGpt(){
  clearTimeout(gptTimer);
  gptTimer=setTimeout(async()=>{
    if(!gptId)return;
    try{
      const rsp=await fetch('/api/'+(gptKind==='signup'?'gpt-signup':'gpt-login')+'/'+gptId,{cache:'no-store'});
      if(!rsp.ok)throw new Error(await rsp.text());
      const st=await rsp.json();
      if(st.state==='running'){showGptBox(GPT_LABEL[gptKind]+'进行中…',st.message||'');pollGpt();return}
      gptId=null;
      const label=GPT_DONE[st.state]||st.state;
      showGptBox(GPT_LABEL[gptKind]+'：'+label, st.error||st.message||st.final_url||'');
      await loadAccounts().catch(()=>{});
      if(st.state==='completed')setTimeout(hideGptBox,6000);
    }catch(err){gptId=null;showGptBox('任务状态查询失败',(err&&err.message)||String(err))}
  },1500);
}
document.getElementById('account-rows').addEventListener('click',async event=>{
  const s=event.target.closest('.signup-btn:not(.grok-signup-btn)'),l=event.target.closest('.gptlogin-btn:not(.groklogin-btn)'),c=event.target.closest('.gptcatpool-btn');
  const btn=s||l||c;if(!btn||btn.disabled)return;
  if(gptId||grokId||grokLoginId||batchRunning){alert('已有注册/登录任务在进行中，先等它结束。');return}
  const label=btn.textContent;btn.disabled=true;btn.classList.add('busy');btn.textContent='启动中…';
  try{await startGptTask(s?'signup':(c?'catpool':'login'),btn.dataset.signupId||btn.dataset.gptloginId||btn.dataset.gptcatpoolId)}
  catch(err){alert((s?'注册':'登录')+'启动失败：'+err.message)}
  finally{btn.disabled=false;btn.classList.remove('busy');btn.textContent=label}
});
document.getElementById('gpt-cancel').addEventListener('click',async()=>{
  if(batchRunning){
    batchGptCancelled=true;
    const id=batchGptTaskId,kind=batchGptKind;
    if(id)await fetch('/api/'+(kind==='signup'?'gpt-signup':'gpt-login')+'/'+id+'/cancel',{method:'POST'}).catch(()=>{});
    showGptBox('正在取消批量任务…','当前任务已请求取消，不会启动下一个邮箱。');
    return;
  }
  const glid=grokLoginId;grokLoginId=null;clearTimeout(grokLoginTimer);
  if(glid){await fetch('/api/grok-login/'+glid+'/cancel',{method:'POST'}).catch(()=>{});hideGptBox();return}
  const gid=grokId;grokId=null;clearTimeout(grokTimer);
  if(gid){await fetch('/api/grok-signup/'+gid+'/cancel',{method:'POST'}).catch(()=>{});hideGptBox();return}
  const id=gptId,kind=gptKind;gptId=null;clearTimeout(gptTimer);
  if(id)await fetch('/api/'+(kind==='signup'?'gpt-signup':'gpt-login')+'/'+id+'/cancel',{method:'POST'}).catch(()=>{});
  hideGptBox();
});


// ===== Grok 登录任务：启动 XAI OAuth + 隔离 Chrome 自动完成邮箱登录与授权 =====
let grokLoginTimer=null,grokLoginId=null;
async function startGrokLoginTask(id){
  const rsp=await fetch('/api/outlook/accounts/'+id+'/grok-login',{method:'POST'});
  if(!rsp.ok)throw new Error(await rsp.text());
  const st=await rsp.json();
  grokLoginId=st.id;
  showGptBox('登录 Grok…',st.message||'启动中…');
  pollGrokLogin();
}
function pollGrokLogin(){
  clearTimeout(grokLoginTimer);
  grokLoginTimer=setTimeout(async()=>{
    if(!grokLoginId)return;
    try{
      const rsp=await fetch('/api/grok-login/'+grokLoginId,{cache:'no-store'});
      if(!rsp.ok)throw new Error(await rsp.text());
      const st=await rsp.json();
      if(st.state==='running'){showGptBox('登录 Grok 进行中…',st.message||'');pollGrokLogin();return}
      grokLoginId=null;
      showGptBox('登录 Grok：'+(st.state==='completed'?'完成':(st.state==='cancelled'?'已取消':'失败')), st.error||st.message||'');
      await loadAccounts().catch(()=>{});
      if(st.state==='completed')setTimeout(hideGptBox,6000);
    }catch(err){grokLoginId=null;showGptBox('Grok 登录状态查询失败',(err&&err.message)||String(err))}
  },1500);
}
document.getElementById('account-rows').addEventListener('click',async event=>{
  const btn=event.target.closest('.groklogin-btn');
  if(!btn||btn.disabled)return;
  if(gptId||grokId||grokLoginId||batchRunning){alert('已有注册/登录任务在进行中，先等它结束。');return}
  const label=btn.textContent;btn.disabled=true;btn.classList.add('busy');btn.textContent='启动中…';
  try{await startGrokLoginTask(btn.dataset.grokloginId)}
  catch(err){alert('Grok 登录启动失败：'+err.message)}
  finally{btn.disabled=false;btn.classList.remove('busy');btn.textContent=label}
});

// ===== Grok 注册任务：调用 grok-signup-automation 脚本，成功后写入 XAI 菜单账号 =====
let grokTimer=null,grokId=null;
async function startGrokSignupTask(id){
  const rsp=await fetch('/api/outlook/accounts/'+id+'/grok-signup',{method:'POST'});
  if(!rsp.ok)throw new Error(await rsp.text());
  const st=await rsp.json();
  grokId=st.id;
  showGptBox('注册 Grok…',st.message||'启动中…');
  pollGrokSignup(0);
}
function pollGrokSignup(delay){
  clearTimeout(grokTimer);
  grokTimer=setTimeout(async()=>{
    if(!grokId)return;
    try{
      const rsp=await fetch('/api/grok-signup/'+grokId,{cache:'no-store'});
      if(!rsp.ok)throw new Error(await rsp.text());
      const st=await rsp.json();
      if(st.state==='running'){showGptBox('注册 Grok 进行中…',st.message||'');pollGrokSignup(600);return}
      grokId=null;
      showGptBox('注册 Grok：'+(st.state==='completed'?'完成':(st.state==='cancelled'?'已取消':'失败')), st.error||st.message||(st.password?('密码：'+st.password):''));
      await loadAccounts().catch(()=>{});
      if(st.state==='completed')setTimeout(hideGptBox,6000);
    }catch(err){grokId=null;showGptBox('Grok 注册状态查询失败',(err&&err.message)||String(err))}
  },delay==null?600:delay);
}
document.getElementById('account-rows').addEventListener('click',async event=>{
  const btn=event.target.closest('.grok-signup-btn');
  if(!btn||btn.disabled)return;
  if(gptId||grokId||grokLoginId||batchRunning){alert('已有注册/登录任务在进行中，先等它结束。');return}
  const label=btn.textContent;btn.disabled=true;btn.classList.add('busy');btn.textContent='启动中…';
  try{await startGrokSignupTask(btn.dataset.grokSignupId)}
  catch(err){alert('Grok 注册启动失败：'+err.message)}
  finally{btn.disabled=false;btn.classList.remove('busy');btn.textContent=label}
});

// ===== 勾选 / 全选 / 分页 交互 =====
// 行内复选框(委托):勾选态存进 selectedIds,跨页/重载保持
document.getElementById('account-rows').addEventListener('change',event=>{
  const cb=event.target.closest('.row-check');if(!cb)return;
  const id=String(cb.dataset.selectId);
  if(cb.checked)selectedIds.add(id);else selectedIds.delete(id);
  updateSelectAll();
});
// 本页全选/取消
document.getElementById('select-all-page').addEventListener('change',event=>{
  const on=event.target.checked;
  for(const id of currentPageIds()){if(on)selectedIds.add(id);else selectedIds.delete(id)}
  document.querySelectorAll('.row-check').forEach(cb=>{cb.checked=selectedIds.has(String(cb.dataset.selectId))});
  updateSelectAll();
});
// 分页按钮(委托,分页条每次重绘)
document.getElementById('pager').addEventListener('click',event=>{
  const b=event.target.closest('button');if(!b)return;
  const maxPage=Math.max(1,Math.ceil(viewAccounts.length/pageSize));
  const before=currentPage;
  if(b.id==='page-first')currentPage=1;
  else if(b.id==='page-prev')currentPage=Math.max(1,currentPage-1);
  else if(b.id==='page-next')currentPage=Math.min(maxPage,currentPage+1);
  else if(b.id==='page-last')currentPage=maxPage;
  else return;
  if(currentPage!==before)selectedIds.clear(); // 翻页即清空勾选,避免跨页残留计数
  renderPage();
});
document.getElementById('pager').addEventListener('change',event=>{
  const sel=event.target.closest('#page-size');if(!sel)return;
  pageSize=parseInt(sel.value,10)||50;currentPage=1;selectedIds.clear();saveOutlookState();renderPage();
});
// ===== 过滤栏:标签/注册GPT/登录GPT/刷新状态等,改动即回到第 1 页重渲染 =====
function onFilterChange(){
  filters.email=document.getElementById('filter-email').value;
  filters.tags=document.getElementById('filter-tags').value;
  filters.gpt=document.getElementById('filter-gpt').value;
  filters.gptLogin=document.getElementById('filter-gpt-login').value;
  filters.grokSignup=document.getElementById('filter-grok-signup').value;
  filters.grokLogin=document.getElementById('filter-grok-login').value;
  filters.status=document.getElementById('filter-status').value;
  filters.protocol=document.getElementById('filter-protocol').value;
  filters.dateFrom=document.getElementById('filter-date-from').value;
  filters.dateTo=document.getElementById('filter-date-to').value;
  currentPage=1;saveOutlookState();renderPage();
}
document.getElementById('filter-email').addEventListener('input',onFilterChange);
document.getElementById('filter-tags').addEventListener('input',onFilterChange);
document.getElementById('filter-gpt').addEventListener('change',onFilterChange);
document.getElementById('filter-gpt-login').addEventListener('change',onFilterChange);
document.getElementById('filter-grok-signup').addEventListener('change',onFilterChange);
document.getElementById('filter-grok-login').addEventListener('change',onFilterChange);
document.getElementById('filter-status').addEventListener('change',onFilterChange);
document.getElementById('filter-protocol').addEventListener('change',onFilterChange);
document.getElementById('filter-date-from').addEventListener('change',onFilterChange);
document.getElementById('filter-date-to').addEventListener('change',onFilterChange);
document.getElementById('filter-clear').addEventListener('click',()=>{
  document.getElementById('filter-email').value='';
  document.getElementById('filter-tags').value='';
  document.getElementById('filter-gpt').value='';
  document.getElementById('filter-gpt-login').value='';
  document.getElementById('filter-grok-signup').value='';
  document.getElementById('filter-grok-login').value='';
  document.getElementById('filter-status').value='';
  document.getElementById('filter-protocol').value='';
  document.getElementById('filter-date-from').value='';
  document.getElementById('filter-date-to').value='';
  onFilterChange();
});

// ===== 概览统计徽章点击快速筛选 =====
function quickFilter(gpt, gptLogin, grokSignup, grokLogin){
  document.getElementById('filter-gpt').value = gpt !== undefined ? gpt : '';
  document.getElementById('filter-gpt-login').value = gptLogin !== undefined ? gptLogin : '';
  document.getElementById('filter-grok-signup').value = grokSignup !== undefined ? grokSignup : '';
  document.getElementById('filter-grok-login').value = grokLogin !== undefined ? grokLogin : '';
  onFilterChange();
}
document.getElementById('st-gpt-login-btn')?.addEventListener('click', ()=>quickFilter('', 'yes', '', ''));
document.getElementById('st-gpt-pending-btn')?.addEventListener('click', ()=>quickFilter('yes', 'no', '', ''));
document.getElementById('st-gpt-reg-btn')?.addEventListener('click', ()=>quickFilter('yes', '', '', ''));
document.getElementById('st-gpt-unreg-btn')?.addEventListener('click', ()=>quickFilter('no', '', '', ''));
document.getElementById('st-grok-login-btn')?.addEventListener('click', ()=>quickFilter('', '', '', 'yes'));
document.getElementById('st-grok-pending-btn')?.addEventListener('click', ()=>quickFilter('', '', 'yes', 'no'));
document.getElementById('st-grok-reg-btn')?.addEventListener('click', ()=>quickFilter('', '', 'yes', ''));
document.getElementById('st-grok-unreg-btn')?.addEventListener('click', ()=>quickFilter('', '', 'no', ''));


// ===== 批量注册GPT / 登录Codex:对勾选账号按顺序逐个跑,复用单账号接口 =====
const sleep=ms=>new Promise(r=>setTimeout(r,ms));
let batchTitle='',batchGptTaskId=null,batchGptKind=null,batchGptCancelled=false;
// awaitGptTask 起一个任务并轮询到终态返回(自带 taskId,不占用交互态 gptId)
async function awaitGptTask(kind,id){
  const url=kind==='signup'?('/api/outlook/accounts/'+id+'/gpt-signup'):(kind==='catpool'?('/api/outlook/accounts/'+id+'/gpt-login-catpool'):('/api/outlook/accounts/'+id+'/gpt-login'));
  const rsp=await fetch(url,{method:'POST'});
  if(!rsp.ok)throw new Error(await rsp.text());
  const taskId=(await rsp.json()).id;
  batchGptTaskId=taskId;batchGptKind=kind;
  try{
    while(true){
      await sleep(1500);
      const r=await fetch('/api/'+(kind==='signup'?'gpt-signup':'gpt-login')+'/'+taskId,{cache:'no-store'});
      if(!r.ok)throw new Error(await r.text());
      const st=await r.json();
      if(st.state==='running'){showGptBox(batchTitle,st.message||'');await sleep(600);continue}
      return st;
    }
  }finally{
    if(batchGptTaskId===taskId){batchGptTaskId=null;batchGptKind=null}
  }
}
async function runGptBatch(kind){
  if(batchRunning||gptId||grokId||grokLoginId){alert('已有注册/登录任务在进行中，先等它结束。');return}
  const ids=selectedInOrder().filter(id=>{const a=allAccounts.find(x=>String(x.id)===String(id));return a&&!isGptLoginYes(a)});
  if(!ids.length){alert('请先在左侧勾选要处理的账号。');return}
  const label=GPT_LABEL[kind];
  if(!confirm('将对勾选的 '+ids.length+' 个账号按顺序逐个「'+label+'」。\n遇到需人工(人机验证)或失败的账号会记录并继续下一个。\n确认开始？'))return;
  batchRunning=true;batchGptCancelled=false;updateBatchButtons();
  const results=[];let stoppedByNoCatPoolNumber=false;
  for(let i=0;i<ids.length;i++){
    if(batchGptCancelled)break;
    const id=ids[i];batchTitle='批量'+label+' '+(i+1)+'/'+ids.length+'：'+emailOf(id);
    showGptBox(batchTitle,'启动中…');
    try{const st=await awaitGptTask(kind,id);const result={email:emailOf(id),state:st.state,error:st.error||st.message||''};results.push(result);if(kind==='catpool'&&/CatPool.*没有可用.*号码|没有可用.*CatPool.*手机号|猫池.*没有可用.*号码|没有可用.*猫池.*手机号/.test(result.error)){stoppedByNoCatPoolNumber=true}}
    catch(err){const result={email:emailOf(id),state:'error',error:(err&&err.message)||String(err)};results.push(result);if(kind==='catpool'&&/CatPool.*没有可用.*号码|没有可用.*CatPool.*手机号|猫池.*没有可用.*号码|没有可用.*猫池.*手机号/.test(result.error)){stoppedByNoCatPoolNumber=true}}
    await loadAccounts().catch(()=>{}); // 刷新「是/否」等状态,勾选保留
    if(stoppedByNoCatPoolNumber||batchGptCancelled)break;
  }
  const wasCancelled=batchGptCancelled;batchRunning=false;batchGptCancelled=false;updateBatchButtons();
  const ok=results.filter(r=>r.state==='completed').length;
  const hv=results.filter(r=>r.state==='human_verification');
  const bad=results.filter(r=>r.state!=='completed'&&r.state!=='human_verification');
  const stoppedText=wasCancelled?' · 已取消':(stoppedByNoCatPoolNumber?' · CatPool 号码已耗尽，已提前结束':'');
  showGptBox('批量'+label+'完成','成功 '+ok+' · 需人工 '+hv.length+' · 失败 '+bad.length+stoppedText);
  let msg='批量'+label+'完成：\n成功 '+ok+' 个，需人工 '+hv.length+' 个，失败 '+bad.length+' 个。'+(wasCancelled?'\n\n任务已取消，剩余 '+(ids.length-results.length)+' 个邮箱未再执行。':(stoppedByNoCatPoolNumber?'\n\nCatPool 未使用号码已耗尽，剩余 '+(ids.length-results.length)+' 个邮箱未再执行。':''));
  const probs=[...hv,...bad];
  if(probs.length)msg+='\n\n未完成：\n'+probs.map(r=>'· '+r.email+'：'+(GPT_DONE[r.state]||r.state)+(r.error?'（'+r.error+'）':'')).join('\n');
  alert(msg);setTimeout(hideGptBox,4000);
}
document.getElementById('batch-signup-btn').addEventListener('click',()=>runGptBatch('signup'));
document.getElementById('batch-login-btn').addEventListener('click',()=>runGptBatch('login'));
document.getElementById('batch-catpool-login-btn').addEventListener('click',()=>runGptBatch('catpool'));

async function awaitGrokSignupTask(id){
  const rsp=await fetch('/api/outlook/accounts/'+id+'/grok-signup',{method:'POST'});
  if(!rsp.ok)throw new Error(await rsp.text());
  const taskId=(await rsp.json()).id;
  while(true){
    const r=await fetch('/api/grok-signup/'+taskId,{cache:'no-store'});
    if(!r.ok)throw new Error(await r.text());
    const st=await r.json();
    if(st.state==='running'){showGptBox(batchTitle,st.message||'');await sleep(600);continue}
    return st;
  }
}
async function runGrokSignupBatch(){
  if(batchRunning||gptId||grokId||grokLoginId){alert('已有注册/登录任务在进行中，先等它结束。');return}
  const ids=selectedInOrder().filter(id=>{const a=allAccounts.find(x=>String(x.id)===String(id));return a&&!isGrokRegistered(a)});
  if(!ids.length){alert('勾选账号里没有需要注册 Grok 的邮箱（已注册的会自动跳过）。');return}
  if(!confirm('将对勾选中未注册 Grok 的 '+ids.length+' 个账号按顺序逐个「注册 Grok」。\n已注册 Grok 的账号会跳过。\n确认开始？'))return;
  batchRunning=true;updateBatchButtons();
  const results=[];
  for(let i=0;i<ids.length;i++){
    const id=ids[i];batchTitle='批量注册 Grok '+(i+1)+'/'+ids.length+'：'+emailOf(id);
    showGptBox(batchTitle,'启动中…');
    try{const st=await awaitGrokSignupTask(id);results.push({email:emailOf(id),state:st.state,error:st.error||st.message||''})}
    catch(err){results.push({email:emailOf(id),state:'error',error:(err&&err.message)||String(err)})}
    await loadAccounts().catch(()=>{});
  }
  batchRunning=false;updateBatchButtons();
  const ok=results.filter(r=>r.state==='completed').length;
  const bad=results.filter(r=>r.state!=='completed');
  showGptBox('批量注册 Grok 完成','成功 '+ok+' · 失败 '+bad.length);
  let msg='批量注册 Grok 完成：\n成功 '+ok+' 个，失败 '+bad.length+' 个。';
  if(bad.length)msg+='\n\n失败：\n'+bad.map(r=>'· '+r.email+'：'+(r.error||r.state)).join('\n');
  alert(msg);setTimeout(hideGptBox,4000);
}
document.getElementById('batch-grok-signup-btn').addEventListener('click',()=>runGrokSignupBatch());

async function awaitGrokLoginTask(id){
  const rsp=await fetch('/api/outlook/accounts/'+id+'/grok-login',{method:'POST'});
  if(!rsp.ok)throw new Error(await rsp.text());
  const taskId=(await rsp.json()).id;
  while(true){
    await sleep(1500);
    const r=await fetch('/api/grok-login/'+taskId,{cache:'no-store'});
    if(!r.ok)throw new Error(await r.text());
    const st=await r.json();
    if(st.state==='running'){showGptBox(batchTitle,st.message||'');await sleep(600);continue}
    return st;
  }
}
async function runGrokLoginBatch(){
  if(batchRunning||gptId||grokId||grokLoginId){alert('已有注册/登录任务在进行中，先等它结束。');return}
  const ids=selectedWithPassword();
  const skipped=selectedInOrder().length-ids.length;
  if(!ids.length){alert('勾选的账号里没有保存了密码、可自动登录 Grok 的账号。');return}
  let tip='将对勾选中保存了密码的 '+ids.length+' 个账号,按顺序逐个自动登录 Grok/xAI。';
  if(skipped)tip+='\n(另有 '+skipped+' 个没保存密码,已跳过)';
  tip+='\n每个账号都会打开新的隔离 Chrome；失败会记录并继续下一个。\n确认开始？';
  if(!confirm(tip))return;
  batchRunning=true;updateBatchButtons();
  const results=[];
  for(let i=0;i<ids.length;i++){
    const id=ids[i];batchTitle='批量登录 Grok '+(i+1)+'/'+ids.length+'：'+emailOf(id);
    showGptBox(batchTitle,'启动中…');
    try{const st=await awaitGrokLoginTask(id);results.push({email:emailOf(id),state:st.state,error:st.error||st.message||''})}
    catch(err){results.push({email:emailOf(id),state:'error',error:(err&&err.message)||String(err)})}
    await loadAccounts().catch(()=>{});
  }
  batchRunning=false;updateBatchButtons();
  const ok=results.filter(r=>r.state==='completed').length;
  const bad=results.filter(r=>r.state!=='completed');
  showGptBox('批量登录 Grok 完成','成功 '+ok+' · 失败 '+bad.length);
  let msg='批量登录 Grok 完成：\n成功 '+ok+' 个，失败 '+bad.length+' 个。';
  if(bad.length)msg+='\n\n失败：\n'+bad.map(r=>'· '+r.email+'：'+(r.error||r.state)).join('\n');
  alert(msg);setTimeout(hideGptBox,4000);
}
const batchGrokLoginBtn=document.getElementById('batch-grok-login-btn');if(batchGrokLoginBtn)batchGrokLoginBtn.addEventListener('click',()=>runGrokLoginBatch());


// ===== 批量删除:对勾选账号逐个调 DELETE(含 token 与 cookie)=====
document.getElementById('batch-delete-btn').addEventListener('click',async()=>{
  if(batchRunning||gptId||grokId||grokLoginId||currentLoginId){alert('已有登录或批量任务在进行中，先等它结束。');return}
  const ids=selectedInOrder();if(!ids.length)return;
  if(!confirm('确认删除勾选的 '+ids.length+' 个账号（含 token 与 cookie）吗？此操作不可撤销。'))return;
  const del=document.getElementById('batch-delete-btn');
  batchRunning=true;updateBatchButtons();del.textContent='删除中…';del.disabled=true;
  const fails=[];
  for(const id of ids){
    try{
      const rsp=await fetch('/api/outlook/accounts/'+encodeURIComponent(id),{method:'DELETE'});
      if(rsp.ok)selectedIds.delete(String(id));else fails.push(emailOf(id)+'：'+await rsp.text());
    }catch(err){fails.push(emailOf(id)+'：'+err.message)}
  }
  batchRunning=false;
  await loadAccounts().catch(()=>{});
  if(fails.length)alert('部分删除失败（共 '+fails.length+' 个）：\n'+fails.join('\n'));
});
// ===== 批量登录 Outlook:对勾选且有密码的账号,按顺序逐个自动登录(复用行内登录接口)=====
let batchLoginTaskId=null;    // 批量登录当前账号的任务 id(供「取消登录」跳过当前账号)
let batchLoginTitle='';
// awaitOutlookLogin 起一次自动登录并轮询到终态返回;被取消时返回 {state:'cancelled'} 继续下一个。
async function awaitOutlookLogin(id){
  const rsp=await fetch('/api/outlook/accounts/'+id+'/login',{method:'POST'});
  if(!rsp.ok)throw new Error(await rsp.text());
  const taskId=(await rsp.json()).id;
  batchLoginTaskId=taskId;
  try{
    while(true){
      await sleep(1500);
      if(batchLoginTaskId!==taskId)return {state:'cancelled'}; // 被「取消登录」跳过
      const r=await fetch('/api/outlook/logins/'+taskId,{cache:'no-store'});
      if(!r.ok)throw new Error(await r.text());
      const st=await r.json();
      if(st.state==='waiting'||st.state==='capturing'){showLoginBox(batchLoginTitle,st.message||'',true);continue}
      return st;
    }
  }finally{if(batchLoginTaskId===taskId)batchLoginTaskId=null}
}
async function runLoginBatch(){
  if(batchRunning||gptId||grokId||grokLoginId||currentLoginId){alert('已有登录或批量任务在进行中，先等它结束。');return}
  const ids=selectedWithPassword();
  const skipped=selectedInOrder().length-ids.length;
  if(!ids.length){alert('勾选的账号里没有保存了密码、可自动登录的账号。');return}
  let tip='将对勾选中保存了密码的 '+ids.length+' 个账号,按顺序逐个自动登录 Outlook。';
  if(skipped)tip+='\n(另有 '+skipped+' 个没保存密码,已跳过)';
  tip+='\n每个会弹出独立 Chrome 窗口;某个卡住(验证码/两步验证)时点「取消登录」可跳过它继续下一个。\n确认开始？';
  if(!confirm(tip))return;
  batchRunning=true;updateBatchButtons();
  const results=[];
  for(let i=0;i<ids.length;i++){
    const id=ids[i];batchLoginTitle='批量登录 '+(i+1)+'/'+ids.length+'：'+emailOf(id);
    showLoginBox(batchLoginTitle,'启动中…',true);
    try{const st=await awaitOutlookLogin(id);results.push({email:emailOf(id),state:st.state,error:st.error||st.message||''})}
    catch(err){results.push({email:emailOf(id),state:'error',error:(err&&err.message)||String(err)})}
    await loadAccounts().catch(()=>{}); // 刷新状态,勾选保留
  }
  batchRunning=false;batchLoginTaskId=null;updateBatchButtons();
  const ok=results.filter(r=>r.state==='completed').length;
  const bad=results.filter(r=>r.state!=='completed');
  showLoginBox('批量登录完成','成功 '+ok+' · 未完成 '+bad.length,false);
  let msg='批量登录完成：\n成功 '+ok+' 个，未完成 '+bad.length+' 个。';
  if(bad.length)msg+='\n\n未完成：\n'+bad.map(r=>'· '+r.email+'：'+(r.state||'未知')+(r.error?'（'+r.error+'）':'')).join('\n');
  alert(msg);
  setTimeout(hideLoginBox,4000);
}
document.getElementById('batch-outlook-login-btn').addEventListener('click',()=>runLoginBatch().catch(err=>alert('批量登录失败：'+err.message)));
loadAccounts().catch(err=>alert('加载账号失败：'+err.message));
</script>
</body>
</html>
{{end}}
`

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

func (p *proxyServer) handleOpenAI(w http.ResponseWriter, r *http.Request) {
	if err := baseTemplate.ExecuteTemplate(w, "openai", nil); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (p *proxyServer) handleOpenAIAccount(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	account, err := p.store.GetOpenAIAccount(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := baseTemplate.ExecuteTemplate(w, "openai-account", account); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func (p *proxyServer) handleAPIOpenAIAccounts(w http.ResponseWriter, r *http.Request) {
	accounts, err := p.store.ListOpenAIAccounts(r.Context())
	writeJSON(w, accounts, err)
}

func (p *proxyServer) handleAPIOpenAIAccountDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	// 默认只删 GPT 账号,保留 OUTLOOK 邮箱记录;带 ?outlook=1 才级联删同邮箱的邮箱记录。
	deleteOutlook := r.URL.Query().Get("outlook") == "1"
	outlookDeleted, err := p.store.DeleteOpenAIAccount(r.Context(), id, deleteOutlook)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "outlook_deleted": outlookDeleted}, nil)
}

func (p *proxyServer) handleAPIOpenAIAccountRefresh(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	// 同步刷新(补齐 Token 过期时间→按需刷新凭证→查额度),等完成再返回,
	// 让前端能像「模型」按钮那样显示加载态、拿到结果后再重载列表。Refresh 内部自带 30s 超时。
	_ = p.openaiLogins.Refresh(id)
	writeJSON(w, map[string]any{"ok": true}, nil)
}

// openaiQuotaRefreshConcurrency 是批量刷额度的并发账号数。每个账号要过 Bridge 打一次
// /wham/usage,并发太高容易触发上游限流,和 OUTLOOK 那边一样取 3。
const openaiQuotaRefreshConcurrency = 3

// startRefreshAllQuota 列出全部账号并在后台并发刷新它们的额度(等价于逐行点「额度」)。
// 手动「刷新全部额度」和定时轮询共用这一份;同一时刻只跑一个任务(p.openaiJob 互斥),
// 重叠触发时 started=false,调用方按需处理(手动→409,定时→跳过本次)。
func (p *proxyServer) startRefreshAllQuota(ctx context.Context, onlyIDs []int64) (total int, started bool, err error) {
	accounts, err := p.store.ListOpenAIAccounts(ctx)
	if err != nil {
		return 0, false, err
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
		if isOpenAIAccountBanned(a.Tags) {
			continue
		}
		ids = append(ids, a.ID)
		labels[a.ID] = firstNonEmpty(a.Name, a.Email, a.AccountID)
	}
	// Refresh 内部自带 30s 超时,这里给 60s 兜底(含按需刷凭证 + 查额度两步)。
	total, started = startBatchRefresh(p.openaiJob, ids, openaiQuotaRefreshConcurrency, 60*time.Second,
		func(ctx context.Context, id int64) error {
			// 若账号已标记为封了，自动跳过不请求上游，直接执行下一个
			acc, err := p.store.GetOpenAIAccount(ctx, id)
			if err == nil && isOpenAIAccountBanned(acc.Tags) {
				return nil
			}
			if err := p.openaiLogins.Refresh(id); err != nil {
				return fmt.Errorf("%s：%w", orDefaultStr(labels[id], "?"), err)
			}
			return nil
		})
	return total, started, nil
}

// quotaAutoRefreshInterval 是定时刷新全部账号额度的间隔。让 100% 用满的账号能被及时标记,
// 进而在账号选择时被剔除(见 accountPlansForRequest)。
const quotaAutoRefreshInterval = 5 * time.Minute

// settingQuotaAutoRefresh 是「定时刷新额度是否开启」的 app_settings 键("1"/"0")。
const settingQuotaAutoRefresh = "quota_auto_refresh"

// runQuotaAutoRefresh 后台每 quotaAutoRefreshInterval 刷新一次全部账号额度,直到 ctx 取消。
// goroutine 常驻,每次 tick 先看开关(p.quotaAutoRefresh):关着就跳过本次、只保留心跳,
// 这样开关一点就生效、不用重启。开着时启动后也立即先刷一次。
// 与手动「刷新全部额度」共用一个任务实例,撞上手动任务在跑就跳过本次(started=false)。
func (p *proxyServer) runQuotaAutoRefresh(ctx context.Context) {
	ticker := time.NewTicker(quotaAutoRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if p.quotaAutoRefresh.Load() {
			if _, started, err := p.startRefreshAllQuota(ctx, nil); err != nil {
				log.Printf("定时刷新额度失败: %v", err)
			} else if !started {
				log.Printf("定时刷新额度: 已有刷新任务在进行中，跳过本次")
			}
		}
	}
}

// handleAPIOpenAIQuotaAutoRefresh 返回定时刷新开关的当前状态。
func (p *proxyServer) handleAPIOpenAIQuotaAutoRefresh(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"enabled": p.quotaAutoRefresh.Load()}, nil)
}

// handleAPIOpenAIQuotaAutoRefreshToggle 设置定时刷新开关(body {enabled:bool}),持久化到 app_settings。
func (p *proxyServer) handleAPIOpenAIQuotaAutoRefreshToggle(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		http.Error(w, "invalid json body", http.StatusBadRequest)
		return
	}
	p.quotaAutoRefresh.Store(in.Enabled)
	val := "0"
	if in.Enabled {
		val = "1"
	}
	if err := p.store.SetSetting(r.Context(), settingQuotaAutoRefresh, val); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "enabled": in.Enabled}, nil)
}

// handleAPIOpenAIRefreshAllQuota 一键刷新全部账号的额度:立即返回,刷新在后台并发跑
// (等价于逐行点「额度」),前端轮询 GET /api/openai/refresh-all 看进度。已有任务在跑返回 409。
func (p *proxyServer) handleAPIOpenAIRefreshAllQuota(w http.ResponseWriter, r *http.Request) {
	ids, err := parseOptionalBatchIDs(r)
	if err != nil {
		http.Error(w, "invalid json body", http.StatusBadRequest)
		return
	}
	total, started, err := p.startRefreshAllQuota(r.Context(), ids)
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

func (p *proxyServer) handleAPIOpenAIRefreshAllQuotaStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, p.openaiJob.snapshot(), nil)
}

// handleAPIOpenAIModelsAll 一键拉取全部账号的模型目录:立即返回,拉取在后台并发跑
// (等价于逐行点「模型」),前端轮询 GET /api/openai/models-all 看进度。已有任务在跑返回 409。
func (p *proxyServer) handleAPIOpenAIModelsAll(w http.ResponseWriter, r *http.Request) {
	onlyIDs, err := parseOptionalBatchIDs(r)
	if err != nil {
		http.Error(w, "invalid json body", http.StatusBadRequest)
		return
	}
	accounts, err := p.store.ListOpenAIAccounts(r.Context())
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
		if isOpenAIAccountBanned(a.Tags) {
			continue
		}
		ids = append(ids, a.ID)
		labels[a.ID] = firstNonEmpty(a.Name, a.Email, a.AccountID)
	}
	// RefreshModels 内部会按需刷凭证再打 Bridge modelsList,给 60s 上限。
	total, started := startBatchRefresh(p.openaiModelsJob, ids, openaiQuotaRefreshConcurrency, 60*time.Second,
		func(ctx context.Context, id int64) error {
			// 若账号已标记为封了，自动跳过不请求上游，直接执行下一个
			acc, err := p.store.GetOpenAIAccount(ctx, id)
			if err == nil && isOpenAIAccountBanned(acc.Tags) {
				return nil
			}
			if err := p.openaiLogins.RefreshModels(ctx, id); err != nil {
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

func (p *proxyServer) handleAPIOpenAIModelsAllStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, p.openaiModelsJob.snapshot(), nil)
}

// handleAPIOpenAIAccountModels 同步拉取模型目录:调用方要立刻拿到结果填下拉框,
// 所以这里不像额度刷新那样异步。
func (p *proxyServer) handleAPIOpenAIAccountModels(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	if err := p.openaiLogins.RefreshModels(r.Context(), id); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	account, err := p.store.GetOpenAIAccount(r.Context(), id)
	if err != nil {
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "models": account.Models, "models_at": account.ModelsAt}, nil)
}

// handleAPIOpenAIAccountToggle 切换账号的启用状态。停用后该账号不再进入转发时的候选集。

func (p *proxyServer) handleAPIOpenAIAccountTags(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	var payload struct {
		Tags   string `json:"tags"`
		Append bool   `json:"append"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	var saveErr error
	if payload.Append {
		saveErr = p.store.AppendOpenAIAccountTags(r.Context(), id, payload.Tags)
	} else {
		saveErr = p.store.SetOpenAIAccountTags(r.Context(), id, payload.Tags)
	}
	if saveErr != nil {
		writeJSON(w, nil, saveErr)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPIOpenAIAccountToggle(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	enabled, err := p.store.ToggleOpenAIAccount(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "enabled": enabled}, nil)
}

// handleAPIOpenAIAccountsToggleAll 顶部的总开关:一次把所有账号设成启用或停用。
func (p *proxyServer) handleAPIOpenAIAccountsToggleAll(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	affected, err := p.store.SetAllOpenAIAccountsEnabled(r.Context(), input.Enabled)
	if err != nil {
		writeJSON(w, nil, err)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "enabled": input.Enabled, "affected": affected}, nil)
}

// handleAPIOpenAIAccountSettings 保存页面选择的模型 / 推理强度 / 速度档位。
func (p *proxyServer) handleAPIOpenAIAccountSettings(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	var input struct {
		Model           string `json:"selected_model"`
		ReasoningEffort string `json:"selected_reasoning_effort"`
		ServiceTier     string `json:"selected_service_tier"`
	}
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := p.store.UpdateOpenAIAccountSettings(r.Context(), id, input.Model, input.ReasoningEffort, input.ServiceTier); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "account not found", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

func (p *proxyServer) handleAPIOpenAILoginStart(w http.ResponseWriter, r *http.Request) {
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
	status, err := p.openaiLogins.Start(input.Name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, status, nil)
}

func (p *proxyServer) handleAPIOpenAILoginStatus(w http.ResponseWriter, r *http.Request) {
	status, ok := p.openaiLogins.Status(chi.URLParam(r, "id"))
	if !ok {
		http.Error(w, "login not found", http.StatusNotFound)
		return
	}
	writeJSON(w, status, nil)
}

func (p *proxyServer) handleAPIOpenAILoginCancel(w http.ResponseWriter, r *http.Request) {
	if err := p.openaiLogins.Cancel(chi.URLParam(r, "id")); err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	writeJSON(w, map[string]any{"ok": true}, nil)
}

const openAIHTML = `
{{define "openai"}}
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
    .page{flex:1;min-width:0;padding:22px 26px 56px}
    .top{display:flex;align-items:center;justify-content:space-between;gap:16px;flex-wrap:nowrap;min-width:0;position:relative}
    .top-left{display:inline-flex;align-items:center;gap:10px;flex-shrink:0}
    .top-actions{display:inline-flex;align-items:center;gap:8px;margin-left:auto;flex-shrink:0}
    .top h1{font-size:17px;font-weight:700;margin:0;white-space:nowrap;display:inline-flex;align-items:center;gap:8px;flex-shrink:0}
    .top button,.top .btn-primary{height:34px;padding:0 10px;font-size:13px;border-radius:6px;white-space:nowrap;flex-shrink:0}
    .top .master-toggle{display:inline-flex;align-items:center;gap:5px;font-size:13px;font-weight:600;color:var(--muted);white-space:nowrap;flex-shrink:0}
    .top .switch{min-width:44px;height:26px;padding:0 8px;font-size:12px;font-weight:700;border-radius:13px;flex-shrink:0}
    .top .global-model{display:inline-flex;align-items:center;gap:5px;font-size:13px;font-weight:600;color:var(--muted);white-space:nowrap;flex-shrink:0}
    .top .global-model select{height:34px;font-size:13px;max-width:115px;padding:0 6px;border-radius:6px;color:var(--text)}
    .total-quota-wrap{position:relative;display:inline-flex;align-items:center;cursor:pointer;flex-shrink:0}
    .total-quota-wrap .mini-quota{min-width:130px;user-select:none}
    .total-quota-wrap .mini-progress{margin:4px 0 0;max-width:130px;height:6px}
    .total-quota-wrap .mini-line{font-size:12px}
    .total-quota-popover{position:absolute;top:calc(100% + 10px);left:0;z-index:1000;width:290px;background:#fff;border:1px solid var(--line);border-radius:9px;padding:12px 14px;box-shadow:0 10px 25px -3px rgba(15,23,42,0.12),0 4px 6px -2px rgba(15,23,42,0.05);opacity:0;visibility:hidden;transform:translateY(-4px);transition:opacity .16s ease,transform .16s ease,visibility .16s ease;pointer-events:none;white-space:normal;text-align:left}
    .total-quota-popover::before{content:'';position:absolute;top:-12px;left:0;right:0;height:12px;background:transparent}
    .total-quota-wrap:hover .total-quota-popover,.total-quota-wrap.active .total-quota-popover{opacity:1;visibility:visible;transform:translateY(0);pointer-events:auto}
    .pop-header{display:flex;align-items:center;justify-content:space-between;margin-bottom:10px;padding-bottom:6px;border-bottom:1px solid #edf2f7}
    .pop-title{font-size:13px;font-weight:700;color:var(--text)}
    .pop-badge{font-size:11px;font-weight:600;color:var(--blue);background:#eff6ff;border:1px solid #bfdbfe;padding:1px 6px;border-radius:4px}
    .pop-stats-grid{display:grid;grid-template-columns:repeat(2,1fr);gap:8px;margin-bottom:10px}
    .pop-stat-item{display:flex;flex-direction:column;background:#f8fafc;padding:6px 8px;border-radius:6px}
    .pop-stat-label{font-size:11px;color:var(--muted)}
    .pop-stat-val{font-size:14px;font-weight:700;color:var(--text);margin-top:2px}
    .pop-stat-val.good{color:var(--green)}
    .pop-stat-val.warn{color:var(--red)}
    .pop-dist{border-top:1px solid #edf2f7;padding-top:8px;display:flex;flex-direction:column;gap:5px;font-size:11px;color:#526074}
    .pop-dist-item{display:flex;align-items:center;justify-content:space-between}
    .pop-dist-tag{display:inline-flex;align-items:center;gap:5px}
    .pop-dot{width:7px;height:7px;border-radius:50%;display:inline-block}
    .pop-dot.idle{background:var(--green)}
    .pop-dot.normal{background:var(--blue)}
    .pop-dot.warn{background:var(--red)}
    button,input{height:42px;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 14px;font:inherit;color:var(--text)}button{cursor:pointer;transition:transform .06s ease,box-shadow .12s ease,background .12s ease}button:active:not(:disabled){transform:translateY(1px) scale(.985);box-shadow:inset 0 2px 7px rgba(20,30,50,.16)}button:disabled{opacity:.6;cursor:not-allowed}button.busy::before{content:'';display:inline-block;width:11px;height:11px;margin-right:7px;vertical-align:-1px;border:2px solid currentColor;border-top-color:transparent;border-radius:50%;animation:spin .7s linear infinite}@keyframes spin{to{transform:rotate(360deg)}}.btn-primary{background:var(--blue);border-color:var(--blue);color:#fff;font-weight:600}.btn-primary:hover{background:#265fd0}.panel{margin-top:18px;background:var(--panel);border:1px solid var(--line);border-radius:8px;box-shadow:0 1px 3px rgba(20,30,50,.05);overflow-x:auto}
    tbody tr:hover{background:#fafcff}
    .email-link{color:var(--blue);text-decoration:none;font-weight:600}
    .email-link:hover{text-decoration:underline;color:#1e52b7}
    .account-row{display:inline-flex;align-items:center;gap:6px}
    .copy-email-btn,.mail-link-btn{display:inline-flex;align-items:center;justify-content:center;width:20px;height:20px;min-width:20px;padding:0;margin:0;border-radius:4px;border:1px solid var(--line);background:#fff;color:var(--muted);cursor:pointer;text-decoration:none;box-sizing:border-box;transition:all .15s ease}
    .copy-email-btn:hover,.mail-link-btn:hover{color:var(--blue);border-color:#93c5fd;background:#eff6ff}
    .copy-email-btn:active,.mail-link-btn:active{transform:scale(.92)}
    .copy-email-btn.copied{color:var(--green);border-color:#86efac;background:#f0fdf4}
    .copy-email-btn svg,.mail-link-btn svg{width:12px;height:12px;display:block}
    .login-box{display:none;padding:18px 22px;border-bottom:1px solid var(--line);background:#f8fbff}.login-box.show{display:block}.login-title{font-weight:600}.login-url{display:block;margin-top:8px;color:var(--blue);word-break:break-all}.small{font-size:12px;color:var(--muted)}table{width:100%;min-width:1260px;border-collapse:collapse}th,td{padding:16px 18px;border-bottom:1px solid var(--line);text-align:left;vertical-align:middle;white-space:nowrap}tbody tr:last-child td{border-bottom:0}th{font-size:12px;color:#606a7a;font-weight:600;background:#fbfcfe}.pill{display:inline-block;border-radius:6px;padding:3px 9px;font-size:13px;font-weight:600}.plan{color:var(--purple);background:#f4f1ff;border:1px solid #ddd4ff}.account-id{font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;color:#526074;line-height:1.7}.delete-btn{height:32px;color:var(--red);border-color:#f0b3b3;background:#fff6f6}.refresh-btn{height:32px;margin-right:6px}.usage{font-size:12px;line-height:1.5;color:#526074}.usage-link{display:block;color:inherit;text-decoration:none;cursor:pointer;border-radius:7px;padding:4px 6px;margin:-4px -6px;transition:background .15s}.usage-link:hover{background:#edf3fc}.tag-btn{display:inline-flex;align-items:center;justify-content:center;height:24px;min-width:38px;max-width:120px;padding:0 8px;border-radius:5px;border:1px solid #d8e0eb;background:#f7f9fc;color:#526074;font-size:12px;font-weight:600;white-space:nowrap;overflow:hidden;text-overflow:ellipsis;box-shadow:none;cursor:pointer;transition:all .15s ease}.tag-btn:hover{background:#eef2fa;border-color:#c7d3e4;color:#334155}.tag-btn.tag-banned{background:#fff1f1;border-color:#fecaca;color:#dc2626}.tag-btn.tag-banned:hover{background:#fee2e2;border-color:#f87171}.empty{padding:28px;color:var(--muted);text-align:center}.notice{margin-top:12px;color:var(--muted)}
    /* 操作列:4 个按钮排成 2×2 等宽网格,比一字排开窄得多,也不会参差换行 */
    td.actions{white-space:nowrap;width:140px;min-width:140px}
    .act-grid{display:grid;grid-template-columns:repeat(2,1fr);gap:6px;width:128px}
    .act-grid>a,.act-grid>button{display:inline-flex;align-items:center;justify-content:center;
      width:100%;height:30px;margin:0;padding:0 6px;border:1px solid var(--line);border-radius:7px;
      background:#fff;color:var(--text);text-decoration:none;font:inherit;font-size:13px;
      white-space:nowrap}
    .act-grid>a:hover,.act-grid>button:hover{border-color:#b8c7dc;background:#f7f9fc}
    .act-grid>.delete-btn{color:var(--red);border-color:#f0b3b3;background:#fff6f6}
    .act-grid>.delete-btn:hover{background:#fff1f1;border-color:#e07d7d}
    .cfg-stack{display:grid;gap:6px;min-width:210px}
    .cfg-row{display:flex;gap:8px}
    .cfg-item{display:grid;gap:2px;font-size:11px;color:var(--muted);font-weight:600}
    .cfg-select{height:30px;width:100%;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 6px;font:inherit;font-size:12px;color:var(--text)}
    .cfg-stack>.cfg-select{font-size:13px;height:32px}
    .cfg-select:hover{border-color:#b8c7dc}
    .token-ok{color:#137a4d}.token-warn{color:#b06d12;font-weight:600}.token-bad{color:var(--red);font-weight:600}
    .count-badge{margin-left:0;font-size:12.5px;font-weight:600;color:var(--muted);background:#eef1f6;border-radius:999px;padding:3px 9px;vertical-align:baseline;display:inline-flex;align-items:center}
    .count-badge .cnt-ok{color:var(--green)}.count-badge .cnt-bad{color:var(--red)}.count-badge .cnt-sep{color:#c2c8d4;margin:0 6px}.count-badge .cnt-banned{color:#dc2626;font-size:12px;font-weight:600;margin-left:1px}
    .master-toggle{display:inline-flex;align-items:center;gap:8px;font-size:13px;font-weight:600;color:var(--muted)}
    .switch.mixed{background:#fff6e8;border-color:#f0cf9a;color:#a56b12}
    /* 启用开关,与路由/链式代理页同款 */
    .switch{display:inline-flex;align-items:center;justify-content:center;min-width:52px;height:30px;padding:0 14px;border-radius:16px;border:1px solid var(--line);background:#fff;color:var(--muted);font-weight:700;font-size:12px;cursor:pointer}
    .switch:hover{border-color:#b8c7dc}.switch.on{background:var(--green);border-color:var(--green);color:#fff}.switch.on:hover{background:#0f8548}
    tbody tr.off td{opacity:.55}tbody tr.off td.actions,tbody tr.off td.switch-cell{opacity:1}
    .mini-quota{min-width:200px}.mini-line{font-size:12px;font-weight:600;white-space:nowrap}.mini-label{display:inline-block;color:#4b5563;font-weight:600;font-size:11px;padding:1px 8px;margin-right:6px;border-radius:999px;background:#eef1f6}.mini-progress{height:7px;border-radius:5px;background:#e8edf5;overflow:hidden;margin:8px 0 0;max-width:200px}.mini-progress:last-child{margin-bottom:0}.mini-progress span{display:block;height:100%;background:var(--blue)}.mini-reset{font-size:11px;color:var(--muted);margin-top:4px}.mini-line+.mini-progress+.mini-reset+.mini-line{margin-top:10px}.detail-btn{display:inline-flex;height:32px;align-items:center;padding:0 12px;margin-right:6px;border:1px solid var(--line);border-radius:7px;color:var(--text);text-decoration:none;background:#fff}
    /* 过滤栏 / 分页 / 勾选 / 批量删除 / 全局模型切换,与 OUTLOOK 页对齐 */
    .filter-bar{display:flex;align-items:center;gap:14px;flex-wrap:wrap;padding:12px 16px;border-bottom:1px solid var(--line)}
    .filter-bar .fi{display:flex;align-items:center;gap:6px}
    .filter-bar label{font-size:13px;color:var(--muted);font-weight:600}
    .filter-bar input,.filter-bar select{height:30px;font-size:13px}
    .filter-bar input[type=text]{width:170px;padding:0 8px}
    .filter-bar input[type=date]{width:140px;padding:0 8px}
    .filter-bar .filter-dash{color:var(--muted)}
    .filter-bar .filter-clear{height:30px;padding:0 10px;font-size:13px}
    th.col-sel,td.col-sel{width:34px;text-align:center;padding-left:12px;padding-right:6px}
    .row-check,#select-all-page{width:16px;height:16px;cursor:pointer;margin:0;vertical-align:middle}
    .pager{display:flex;align-items:center;justify-content:space-between;gap:12px;padding:12px 16px;border-top:1px solid var(--line);flex-wrap:wrap}
    .pager-info{font-size:13px;color:var(--muted)}
    .pager-nav{display:flex;align-items:center;gap:6px}
    .pager-nav button{height:30px;padding:0 10px;font-size:13px}
    .pager-cur{font-size:13px;color:#4b5563;font-weight:600;padding:0 6px}
    .pager-nav select{height:30px}
    .batch-delete-btn{color:var(--red);border-color:#f0b3b3;background:#fff6f6;font-weight:600}.batch-delete-btn:hover:not(:disabled){background:#fff1f1}
    .global-model{display:inline-flex;align-items:center;gap:6px;font-size:13px;font-weight:600;color:var(--muted)}
    .global-model select{height:34px;font-size:13px;max-width:220px;color:var(--text)}
    #th-quota:hover{color:var(--blue)}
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
<body>
<div class="app">
  <aside class="sidebar">
    <div class="brand-row"><div class="brand"><span class="brand-logo"><svg viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2L2 7l10 5 10-5-10-5Z"/><path d="M2 17l10 5 10-5"/><path d="M2 12l10 5 10-5"/></svg></span><span class="brand-text">AGENT<span class="brand-sub">-GO-</span>PROXY</span></div><button class="sidebar-toggle" id="sidebar-toggle" type="button" title="收起/展开侧栏">‹</button></div>
    <nav>
      <a class="nav-item" href="/dashboard"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#4f46e5" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 15l3.5-3.5"/><circle cx="12" cy="15" r="2" fill="#4f46e5"/><path d="M20.2 15a8.2 8.2 0 1 0-16.4 0" fill="#4f46e5" fill-opacity="0.16"/><path d="M4 19h16"/></svg></span><span class="nav-text">仪表盘</span></a>
      <a class="nav-item" href="/api-keys"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#f59e0b" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="7.5" cy="15.5" r="5.5" fill="#f59e0b" fill-opacity="0.16"/><path d="m21 2-9.6 9.6"/><path d="m15.5 7.5 3 3"/></svg></span><span class="nav-text">API Key</span></a>
      <a class="nav-item" href="/chains"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0891b2" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><line x1="8" x2="16" y1="12" y2="12"/></svg></span><span class="nav-text">链式代理</span></a>
      <a class="nav-item" href="/routes"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#7c3aed" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="19" r="3" fill="#7c3aed" fill-opacity="0.16"/><path d="M9 19h8.5a3.5 3.5 0 0 0 0-7h-11a3.5 3.5 0 0 1 0-7H15"/><circle cx="18" cy="5" r="3" fill="#7c3aed" fill-opacity="0.16"/></svg></span><span class="nav-text">路由</span></a>
      <a class="nav-item active" href="/openai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#10a37f"><path fill-rule="evenodd" clip-rule="evenodd" d="M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.8956zm16.0993 3.8558L12.5973 8.3829l2.02-1.1638a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.4018-.6813zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.407 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z"/></svg></span><span class="nav-text">GPT</span></a>
      <a class="nav-item" href="/xai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#000"><path d="M18.244 2.25h3.308l-7.227 8.26 8.502 11.24H16.17l-5.214-6.817L4.99 21.75H1.68l7.73-8.835L1.254 2.25H8.08l4.713 6.231zm-1.161 17.52h1.833L7.084 4.126H5.117z"/></svg></span><span class="nav-text">XAI</span></a>
      <a class="nav-item" href="/gemini"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none"><defs><linearGradient id="geminiNavGrad" x1="0%" y1="0%" x2="100%" y2="100%"><stop offset="0%" stop-color="#1ba1e3"/><stop offset="45%" stop-color="#5b7cf6"/><stop offset="100%" stop-color="#9b51e0"/></linearGradient></defs><path fill="url(#geminiNavGrad)" d="M10.5 22C10.5 15.65 5.35 10.5-1 10.5C5.35 10.5 10.5 5.35 10.5-1C10.5 5.35 15.65 10.5 22 10.5C15.65 10.5 10.5 15.65 10.5 22Z" transform="matrix(0.85 0 0 0.85 2 2)"/><path fill="#5b7cf6" opacity="0.85" d="M19 8C19 5.8 17.2 4 15 4C17.2 4 19 2.2 19 0C19 2.2 20.8 4 23 4C20.8 4 19 5.8 19 8Z" transform="matrix(0.7 0 0 0.7 5.5 0.5)"/></svg></span><span class="nav-text">GEMINI</span></a>
      <a class="nav-item" href="/outlook"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0078d4" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></span><span class="nav-text">OUTLOOK</span></a>
      <a class="nav-item" href="/herosms"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#e056fd" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="14" height="20" x="5" y="2" rx="2" ry="2"/><path d="M12 18h.01"/><path d="M9 7h6"/><path d="M9 11h6"/></svg></span><span class="nav-text">HeroSMS</span></a>
<a class="nav-item" href="/catpool"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3h7l4 4v13a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a3 3 0 0 1 3-3Z" fill="#dbeafe" stroke="#2563eb" stroke-width="1.8"/><path d="M15 3v4h4" stroke="#2563eb" stroke-width="1.8"/><rect x="8" y="11" width="8" height="6" rx="1" fill="#ccfbf1" stroke="#0d9488" stroke-width="1.5"/><path d="M10 13h4M10 15h4" stroke="#0d9488" stroke-width="1.3"/></svg></span><span class="nav-text">CatPool</span></a>
      <a class="nav-item" href="/conversations"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#2563eb" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" fill="#2563eb" fill-opacity="0.16"/><path d="M8 9h8"/><path d="M8 13h5"/></svg></span><span class="nav-text">对话日志</span></a>
    </nav>
  </aside>
  <main class="page">
    <div class="top"><div class="top-left"><h1>OPENAI · GPT 账号<span class="count-badge" id="account-count"></span></h1><div class="total-quota-wrap" id="total-quota-wrap"></div></div><div class="top-actions"><button class="btn-primary" id="login-btn" type="button">+ 登录 GPT 账号</button><span class="master-toggle" title="每 5 分钟自动刷新一次全部账号额度；关掉后只在请求返回 429 时才补刷">定时刷额度<button class="switch" id="auto-refresh-toggle" type="button" disabled>-</button></span><span class="master-toggle">全部启用<button class="switch" id="toggle-all" type="button" disabled>-</button></span><button id="refresh-all-btn" type="button" title="逐个刷新未封禁账号的额度(后台异步执行，已标记为封了的自动跳过)">刷新全部额度</button><button id="models-all-btn" type="button" title="逐个拉取所有未封禁账号的可用模型目录(后台异步执行，已标记为封了的自动跳过)">拉取全部模型</button><span class="global-model" title="把下面所有账号(不分启用与否)的模型统一切换成所选模型;账号目录里没有该模型的会自动跳过"><label for="global-model">全局模型</label><select id="global-model"><option value="">切换…</option></select></span><span class="global-model" title="把下面所有账号(不分启用与否)当前模型的推理强度统一切换成所选等级;当前模型不支持该推理等级的账号会自动跳过"><label for="global-reasoning">全局推理</label><select id="global-reasoning"><option value="">切换…</option></select></span><button id="batch-tag-btn" type="button" title="给下方勾选的 GPT 账号统一打标签" disabled>批量标签</button><button class="batch-delete-btn" id="batch-delete-btn" type="button" title="删除下方勾选的 GPT 账号" disabled>批量删除</button></div></div>
    <div class="notice">登录由 Codex Bridge 发起。鉴权信息直接保存到 MySQL，页面和列表 API 不返回 token。右上角「刷新全部额度」「拉取全部模型」等于对每个未封禁账号各点一次「额度」「模型」（已标记为「封」的账号自动跳过），后台异步执行、互不影响，页面可继续操作。</div>
    <section class="panel">
      <div class="login-box" id="login-box">
        <div class="login-title" id="login-title">等待浏览器登录</div>
        <a class="login-url" id="login-url" target="_blank" rel="noreferrer"></a>
        <div class="small" id="login-status"></div>
      </div>
      <div class="filter-bar">
        <div class="fi"><label for="filter-email">名称/邮箱</label><input id="filter-email" type="text" placeholder="包含关键字" autocomplete="off"></div>
        <div class="fi"><label for="filter-tags">标签</label><input id="filter-tags" type="text" placeholder="包含关键字" autocomplete="off"></div>
        <div class="fi"><label for="filter-status">状态</label><select id="filter-status"><option value="">全部</option><option value="ok">有效</option><option value="bad">失效</option></select></div>
        <div class="fi"><label for="filter-enabled">启用</label><select id="filter-enabled"><option value="">全部</option><option value="on">启用</option><option value="off">禁用</option></select></div>
        <div class="fi"><label for="filter-date-from">创建时间</label><input id="filter-date-from" type="date" title="起始日期(含)"><span class="filter-dash">~</span><input id="filter-date-to" type="date" title="结束日期(含)"></div>
        <button class="filter-clear" id="filter-clear" type="button">清空</button>
      </div>
      <table>
        <thead><tr><th class="col-sel"><input type="checkbox" id="select-all-page" title="全选/取消本页"></th><th>名称</th><th>邮箱</th><th id="th-quota" style="cursor:pointer;user-select:none;white-space:nowrap" title="点击切换按额度排序">额度使用 <span id="sort-quota-arrow" style="font-size:11px;color:var(--blue);margin-left:4px"></span></th><th>Token 过期</th><th>模型配置</th><th>启用</th><th>操作</th><th>标签</th><th>套餐</th><th>ChatGPT Account ID</th><th>创建时间</th></tr></thead>
        <tbody id="account-rows"></tbody>
      </table>
      <div class="pager" id="pager"></div>
      <div class="empty" id="empty">暂无 GPT 账号，点击右上角开始登录。</div>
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
const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
async function copyText(text){try{if(navigator.clipboard&&navigator.clipboard.writeText){await navigator.clipboard.writeText(text);return true}}catch(_){}try{const ta=document.createElement('textarea');ta.value=text;ta.style.position='fixed';ta.style.opacity='0';document.body.appendChild(ta);ta.select();const ok=document.execCommand('copy');document.body.removeChild(ta);return ok}catch(_){return false}}
const short=v=>{v=String(v||'');return v.length>22?v.slice(0,12)+'…'+v.slice(-6):v};
const fmtTime=v=>v?new Date(v).toLocaleString('zh-CN',{timeZone:'Asia/Shanghai',hour12:false}):'';
const OPENAI_STATE_KEY='openai_state_v1';
let savedOpenAIState={};
try{savedOpenAIState=JSON.parse(localStorage.getItem(OPENAI_STATE_KEY)||'{}')}catch(e){}
let allAccounts=[];            // 当前完整列表(后端顺序)
let viewAccounts=[];           // 过滤后的列表(分页/渲染都基于它)
let currentPage=1;             // 1 基页码
let pageSize=parseInt(savedOpenAIState.pageSize,10)||50; // 每页条数
let quotaSortOrder='';         // 额度排序: ''(默认不排序) | 'desc' | 'asc'
let batchRunning=false;        // 批量删除/全局切换进行中,禁用相关按钮避免并发
const selectedIds=new Set();   // 已勾选账号 id(字符串),仅当前页有效:翻页/改每页条数即清空
const filters=Object.assign({email:'',tags:'',status:'',enabled:'',dateFrom:'',dateTo:''},savedOpenAIState.filters||{});
const urlParams=new URLSearchParams(location.search);
if(urlParams.has('status'))filters.status=urlParams.get('status')||'';
if(urlParams.has('enabled'))filters.enabled=urlParams.get('enabled')||'';
if(urlParams.has('tags'))filters.tags=urlParams.get('tags')||'';
if(urlParams.has('email'))filters.email=urlParams.get('email')||'';
function saveOpenAIState(){
  try{
    localStorage.setItem(OPENAI_STATE_KEY,JSON.stringify({filters:filters,pageSize:pageSize}));
  }catch(e){}
}
function getAccountUsedPercent(item){
  if(item.status_error) return null;
  const status=item.status||{};const usage=status.usage||status;const rate=usage.rate_limit||usage.rate_limits||status.rate_limit||status.rate_limits||{};
  const primary=rate.primary_window||rate.primaryWindow||{};
  const secondary=rate.secondary_window||rate.secondaryWindow;
  if(primary&&primary.used_percent!==undefined&&primary.used_percent!==null)return Number(primary.used_percent);
  if(secondary&&secondary.used_percent!==undefined&&secondary.used_percent!==null)return Number(secondary.used_percent);
  return null;
}
function initOpenAIFilterInputs(){
  const setV=(id,v)=>{const el=document.getElementById(id);if(el&&v!==undefined)el.value=v};
  setV('filter-email',filters.email);
  setV('filter-tags',filters.tags);
  setV('filter-status',filters.status);
  setV('filter-enabled',filters.enabled);
  setV('filter-date-from',filters.dateFrom);
  setV('filter-date-to',filters.dateTo);
}
initOpenAIFilterInputs();
// 把创建时间归一成本地 yyyy-mm-dd,便于和日期选择器的值直接字符串比较(精确到天)。
function ymd(v){const d=v?new Date(v):null;if(!d||isNaN(d.getTime()))return '';const p=n=>String(n).padStart(2,'0');return d.getFullYear()+'-'+p(d.getMonth()+1)+'-'+p(d.getDate())}
function applyFilters(list){
  const kw=filters.email.trim().toLowerCase();
  const tag=filters.tags.trim().toLowerCase();
  return list.filter(a=>{
    if(kw&&!(String(a.name||'').toLowerCase().includes(kw)||String(a.email||'').toLowerCase().includes(kw)))return false;
    if(tag&&!String(a.tags||'').toLowerCase().includes(tag))return false;
    if(filters.status==='ok'&&isInvalid(a))return false;
    if(filters.status==='bad'&&!isInvalid(a))return false;
    if(filters.enabled==='on'&&a.enabled===false)return false;
    if(filters.enabled==='off'&&a.enabled!==false)return false;
    if(filters.dateFrom||filters.dateTo){
      const d=ymd(a.created_at);if(!d)return false;
      if(filters.dateFrom&&d<filters.dateFrom)return false;
      if(filters.dateTo&&d>filters.dateTo)return false;
    }
    return true;
  });
}
function selectedInOrder(){return allAccounts.filter(a=>selectedIds.has(String(a.id))).map(a=>String(a.id))}
function labelOf(id){const a=allAccounts.find(x=>String(x.id)===String(id));return a?(a.email||a.name||('#'+id)):('#'+id)}
function currentPageIds(){const start=(currentPage-1)*pageSize;return viewAccounts.slice(start,start+pageSize).map(a=>String(a.id))}
function updateBatchButtons(){
  const n=selectedInOrder().length;
  const del=document.getElementById('batch-delete-btn');
  if(del){del.textContent='批量删除'+(n?'（'+n+'）':'');del.disabled=batchRunning||!n}
  const tag=document.getElementById('batch-tag-btn');
  if(tag){tag.textContent='批量标签'+(n?'（'+n+'）':'');tag.disabled=batchRunning||!n}
  const gm=document.getElementById('global-model');
  if(gm){gm.disabled=batchRunning}
  const gr=document.getElementById('global-reasoning');
  if(gr){gr.disabled=batchRunning}
}
function rowHtml(item){
  const sel=selectedIds.has(String(item.id));
  const statsUrl='/stats/tokens?dim=account&id='+item.id+'&name='+encodeURIComponent(item.name||item.email||item.account_id||'');
  const copyBtn=item.email?'<button type="button" class="copy-email-btn" data-copy-email="'+esc(item.email)+'" title="复制邮箱"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg></button>':'';
  const mailBtn=item.email?'<a class="mail-link-btn" href="/outlook/mail?email='+encodeURIComponent(item.email)+'" target="_blank" rel="noopener" title="在新标签页查看收件箱"><svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></a>':'';
  return '<tr'+(item.enabled===false?' class="off"':'')+'>'+
    '<td class="col-sel"><input type="checkbox" class="row-check" data-select-id="'+item.id+'"'+(sel?' checked':'')+'></td>'+
    '<td>'+esc(item.name||'-')+'</td>'+
    '<td><div class="account-row"><a class="email-link" href="/openai/accounts/'+item.id+'" title="点击查看账号详情">'+esc(item.email||'-')+'</a>'+copyBtn+mailBtn+'</div></td>'+
    '<td class="usage"><a class="usage-link" href="'+statsUrl+'" title="点击查看 Token 消耗详情">'+usageText(item)+'</a></td><td>'+tokenText(item)+'</td>'+settingsCells(item)+
    enabledCell(item)+
    '<td class="actions"><div class="act-grid"><a class="detail-btn" href="/openai/accounts/'+item.id+'">详情</a><button class="refresh-btn" data-refresh-id="'+item.id+'" type="button" title="刷新额度与 Token">额度</button><button class="models-btn" data-models-id="'+item.id+'" type="button" title="重新拉取可用模型">模型</button><button class="delete-btn" data-id="'+item.id+'" type="button">删除</button></div></td>'+
    tagCell(item)+
    '<td><span class="pill plan">'+esc(item.plan_type||'unknown')+'</span></td>'+
    '<td><span class="account-id" title="'+esc(item.account_id)+'">'+esc(short(item.account_id))+'</span></td>'+
    '<td class="small">'+esc(fmtTime(item.created_at))+'</td>'+
    '</tr>';
}
async function loadAccounts(){
  const rsp=await fetch('/api/openai/accounts',{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());
  allAccounts=(await rsp.json())||[];
  // 账号可能被删除:清掉已不存在的勾选,避免批量误删
  const live=new Set(allAccounts.map(a=>String(a.id)));
  for(const id of Array.from(selectedIds))if(!live.has(id))selectedIds.delete(id);
  renderPage();
}
function renderPage(){
  viewAccounts=applyFilters(allAccounts);
  if(quotaSortOrder==='asc'||quotaSortOrder==='desc'){
    viewAccounts.sort((a,b)=>{
      const pA=getAccountUsedPercent(a);
      const pB=getAccountUsedPercent(b);
      if(pA===null&&pB===null)return 0;
      if(pA===null)return 1;
      if(pB===null)return -1;
      return quotaSortOrder==='asc'?(pA-pB):(pB-pA);
    });
  }
  const arrowEl=document.getElementById('sort-quota-arrow');
  if(arrowEl){
    arrowEl.textContent=quotaSortOrder==='asc'?'▲ 升序':(quotaSortOrder==='desc'?'▼ 降序':'');
  }
  const total=viewAccounts.length;
  const maxPage=Math.max(1,Math.ceil(total/pageSize));
  if(currentPage<1)currentPage=1;if(currentPage>maxPage)currentPage=maxPage;
  const start=(currentPage-1)*pageSize;
  const pageItems=viewAccounts.slice(start,start+pageSize);
  document.getElementById('account-rows').innerHTML=pageItems.map(rowHtml).join('');
  const emptyEl=document.getElementById('empty');
  emptyEl.style.display=total?'none':'block';
  if(!total)emptyEl.textContent=allAccounts.length?'没有符合当前过滤条件的账号。':'暂无 GPT 账号，点击右上角开始登录。';
  renderPager(total,maxPage,start,pageItems.length);
  updateSelectAll();
  // 有效/失效计数基于全量数据集,不随过滤变化
  const bad=allAccounts.filter(isInvalid).length,ok=allAccounts.length-bad;
  const banned=allAccounts.filter(a=>String(a.tags||'').includes('封')).length;
  const bannedHtml=banned?('<span class="cnt-banned" title="已标记为封禁：'+banned+' 个">（封：'+banned+'）</span>'):'';
  document.getElementById('account-count').innerHTML=allAccounts.length?('有效：<span class="cnt-ok">'+ok+'</span><span class="cnt-sep">·</span>失效：<span class="cnt-bad">'+bad+'</span>'+bannedHtml):'';
  renderTopTotalQuota();
  syncMasterToggle(allAccounts);
  populateGlobalModel();
  populateGlobalReasoning();
  updateBatchButtons();
  updateStickyHScrollbar();
}
// renderTopTotalQuota: 在顶栏展示所有有效账号的总额度使用情况(图二样式: [ 月 ] 已用 X% · 剩余 Y% + 进度条 + 即时悬停详情浮窗)
function renderTopTotalQuota(){
  const el=document.getElementById('total-quota-wrap');
  if(!el)return;
  if(!allAccounts.length){el.innerHTML='';return}
  const valids=allAccounts.filter(a=>!isInvalid(a));
  if(!valids.length){
    el.innerHTML='<div class="mini-quota"><div class="mini-line"><span class="mini-label">月</span><span class="small" style="color:var(--muted)">无有效账号</span></div><div class="mini-progress"><span style="width:0%"></span></div></div><div class="total-quota-popover"><div class="pop-header"><span class="pop-title">有效账号总额度详情</span><span class="pop-badge">实时统计</span></div><div style="font-size:12px;color:var(--muted)">当前没有状态有效的 GPT 账号。</div></div>';
    return;
  }
  let sumUsed=0,count=0,label='月';
  let idleCount=0,normalUsedCount=0,highUsedCount=0,fullCount=0;
  for(const a of valids){
    if(a.status_error)continue;
    const status=a.status||{};const usage=status.usage||status;const rate=usage.rate_limit||usage.rate_limits||status.rate_limit||status.rate_limits||{};
    const primary=rate.primary_window||rate.primaryWindow;
    const secondary=rate.secondary_window||rate.secondaryWindow;
    const win=(primary&&primary.used_percent!==undefined&&primary.used_percent!==null)?primary:((secondary&&secondary.used_percent!==undefined&&secondary.used_percent!==null)?secondary:null);
    if(win){
      const u=Number(win.used_percent??0);
      sumUsed+=u;
      count++;
      if(win.limit_window_seconds)label=windowLabel(win);
      if(u>=100)fullCount++;
      else if(u>80)highUsedCount++;
      else if(u>20)normalUsedCount++;
      else idleCount++;
    }
  }
  if(count===0){
    el.innerHTML='<div class="mini-quota"><div class="mini-line"><span class="mini-label">'+esc(label)+'</span><span class="small" style="color:var(--muted)">额度未查询</span></div><div class="mini-progress"><span style="width:0%"></span></div></div><div class="total-quota-popover"><div class="pop-header"><span class="pop-title">有效账号总额度详情</span><span class="pop-badge">实时统计</span></div><div style="font-size:12px;color:var(--muted);line-height:1.6">当前共有 <strong>'+valids.length+'</strong> 个有效账号，尚未拉取到额度数据。<br>请点击右上角「刷新全部额度」进行查询。</div></div>';
    return;
  }
  const avgUsed=sumUsed/count;
  const usedRound=Math.round(avgUsed*10)/10;
  const restRound=Math.max(0,Math.round((100-avgUsed)*10)/10);
  const barWidth=Math.min(100,Math.max(0,avgUsed));
  const unfetched=valids.length-count;
  el.innerHTML=
    '<div class="mini-quota">'+
      '<div class="mini-line"><span class="mini-label">'+esc(label)+'</span><span>已用 '+usedRound+'% · 剩余 '+restRound+'%</span></div>'+
      '<div class="mini-progress"><span style="width:'+barWidth+'%"></span></div>'+
    '</div>'+
    '<div class="total-quota-popover">'+
      '<div class="pop-header"><span class="pop-title">有效账号总额度详情</span><span class="pop-badge">实时统计</span></div>'+
      '<div class="pop-stats-grid">'+
        '<div class="pop-stat-item"><span class="pop-stat-label">有效账号总数</span><span class="pop-stat-val">'+valids.length+' 个</span></div>'+
        '<div class="pop-stat-item"><span class="pop-stat-label">已查询额度</span><span class="pop-stat-val">'+count+' 个</span></div>'+
        '<div class="pop-stat-item"><span class="pop-stat-label">平均已用</span><span class="pop-stat-val '+(usedRound>80?'warn':'')+'">'+usedRound+'%</span></div>'+
        '<div class="pop-stat-item"><span class="pop-stat-label">平均剩余</span><span class="pop-stat-val good">'+restRound+'%</span></div>'+
      '</div>'+
      '<div class="pop-dist">'+
        '<div class="pop-dist-item"><span class="pop-dist-tag"><span class="pop-dot idle"></span>充足闲置 (已用≤20%)</span><strong>'+idleCount+' 个</strong></div>'+
        '<div class="pop-dist-item"><span class="pop-dist-tag"><span class="pop-dot normal"></span>适度使用 (21%~80%)</span><strong>'+normalUsedCount+' 个</strong></div>'+
        '<div class="pop-dist-item"><span class="pop-dist-tag"><span class="pop-dot warn"></span>额度紧张/耗尽 (>80%)</span><strong>'+(highUsedCount+fullCount)+' 个</strong></div>'+
        (unfetched?'<div class="pop-dist-item" style="color:var(--muted)"><span class="pop-dist-tag"><span class="pop-dot" style="background:#cbd5e1"></span>尚未拉取额度</span><strong>'+unfetched+' 个</strong></div>':'')+
      '</div>'+
    '</div>';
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
// 全局模型下拉:并集所有账号 picker 里可见的模型(value=model,label=显示名)
function populateGlobalModel(){
  const sel=document.getElementById('global-model');if(!sel)return;
  const seen=new Map();
  allAccounts.forEach(a=>modelList(a).forEach(m=>{if(m&&m.model&&!seen.has(m.model))seen.set(m.model,m.display_name||m.model)}));
  sel.innerHTML='<option value="">切换…</option>'+Array.from(seen.entries()).map(([v,l])=>'<option value="'+esc(v)+'">'+esc(l)+'</option>').join('');
  sel.value='';
}
// syncMasterToggle 让顶部总开关跟随当前列表:全开显示「是」、全关显示「否」、
// 混合显示「部分」。点击时全开就全关,否则一律全开——三态里只有这一种映射不会有歧义。
function tagCell(item){
  const t=(item.tags||'').trim();
  const isBanned=t.includes('封');
  const cls='tag-btn'+(isBanned?' tag-banned':'');
  return '<td><button class="'+cls+'" title="'+esc(t)+'" data-tag-id="'+item.id+'" data-tags="'+esc(t)+'">'+esc(t||'+')+'</button></td>';
}
async function editTags(button){
  const id=button.dataset.tagId||'';if(!id)return;
  const next=prompt('标签',button.dataset.tags||'');if(next===null)return;
  const rsp=await fetch('/api/openai/accounts/'+encodeURIComponent(id)+'/tags',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({tags:next.trim()})});
  if(!rsp.ok){alert('保存标签失败：'+await rsp.text());return}
  await loadAccounts();
}
function syncMasterToggle(items){
  const button=document.getElementById('toggle-all');
  const total=items.length;
  const on=items.filter(i=>i.enabled!==false).length;
  const allOn=total>0&&on===total, allOff=total>0&&on===0;
  button.disabled=total===0;
  button.textContent=total?(allOn?'是':allOff?'否':'部分'):'-';
  button.classList.toggle('on',allOn);
  button.classList.toggle('mixed',total>0&&!allOn&&!allOff);
  button.dataset.next=allOn?'0':'1';
  button.title=total?(allOn?'点击停用全部账号':'点击启用全部账号（当前 '+on+'/'+total+' 启用）'):'暂无账号';
}
// enabledCell 渲染「启用」开关。关掉的账号不参与转发时的账号选择(后端在
// OpenAIAccountsForModel 里就过滤掉了),页面上整行淡化提示。
function enabledCell(item){
  const on=item.enabled!==false;
  const tip=on?'点击停用：停用后该账号不再被请求选中':'点击启用';
  return '<td class="switch-cell"><button class="switch'+(on?' on':'')+'" data-toggle-id="'+item.id+'" type="button" title="'+esc(tip)+'">'+(on?'是':'否')+'</button></td>';
}
// isInvalid 判断这个账号是否登录状态失效(需重新登录):刷新被上游永久拒绝(refresh_error)、
// 额度查询报 token 吊销/401(status_error)、或 access token 已过期。
// 过期时间未知(零值)时不算失效,和 tokenText 的「未知」口径一致。
function isInvalid(item){
  if(String(item.tags||'').includes('封'))return true;
  if(item.refresh_error)return true;
  // 额度查询报 token 被吊销/401,说明这号在上游已经失效(哪怕本地 token 名义没过期)。
  // 其它查询失败(限流 429、网络错误、5xx)不算失效,避免误伤。
  if(item.status_error&&/token_revoked|401/i.test(item.status_error))return true;
  const at=item.token_expires_at?new Date(item.token_expires_at):null;
  if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return false;
  return at.getTime()<=Date.now();
}
// tokenText 展示 access_token 过期时间:已过期/即将过期(1小时内)标红或标黄;
// refresh_error 非空说明刷新被上游永久拒绝,必须重新登录。
function tokenText(item){
  if(item.refresh_error)return '<span class="token-bad" title="'+esc(item.refresh_error)+'">需重新登录</span>';
  // Go 的 time.Time 零值会被序列化成 0001-01-01,omitempty 对结构体不生效,
  // 所以这里按年份兜底判断「未知」,不能只判空。
  const at=item.token_expires_at?new Date(item.token_expires_at):null;
  if(!at||isNaN(at.getTime())||at.getFullYear()<2000)return '<span class="small">未知</span>';
  const left=at.getTime()-Date.now();
  const cls=left<=0?'token-bad':(left<3600000?'token-warn':'token-ok');
  return '<span class="'+cls+'">'+esc(fmtTime(item.token_expires_at))+'</span>';
}
// modelList 取缓存的模型目录,只保留 picker 里可见的(与 CLI /model 一致)。
function modelList(item){
  const models=(item.models&&item.models.models)||[];
  return models.filter(m=>m&&m.show_in_picker!==false);
}
function currentModel(item){
  const models=modelList(item);
  if(!models.length)return null;
  return models.find(m=>m.model===item.selected_model)
    ||models.find(m=>m.is_default)
    ||models[0];
}
const EFFORT_LABEL={none:'无',minimal:'极低',low:'低',medium:'中',high:'高',xhigh:'极高',max:'最大',ultra:'Ultra'};
// 全局推理下拉:并集所有账号当前模型支持的推理等级(value=effort,label=显示名)
function populateGlobalReasoning(){
  const sel=document.getElementById('global-reasoning');if(!sel)return;
  const seen=new Set();
  allAccounts.forEach(a=>{
    const m=currentModel(a);
    if(m&&m.supported_reasoning_efforts){
      m.supported_reasoning_efforts.forEach(e=>{if(e&&e.effort)seen.add(e.effort)});
    }
  });
  const order=['none','minimal','low','medium','high','xhigh','max','ultra'];
  const available=order.filter(k=>seen.has(k)).concat(Array.from(seen).filter(k=>!order.includes(k)));
  sel.innerHTML='<option value="">切换…</option>'+available.map(v=>'<option value="'+esc(v)+'">'+esc(EFFORT_LABEL[v]||v)+'</option>').join('');
  sel.value='';
}
// 速度档位:目录里的 service_tiers 之外,总有一个 "default"(标准)。
// 该账号/模型没有额外档位时就只有标准一项。
function tierOptions(model){
  const tiers=[{id:'default',name:'标准'}];
  (model&&model.service_tiers||[]).forEach(t=>{if(t&&t.id&&t.id!=='default')tiers.push({id:t.id,name:t.name||t.id})});
  return tiers;
}
function selectHTML(id,field,options,selected,disabled){
  if(disabled)return '<span class="small">未拉取</span>';
  if(!options.length)return '<span class="small">-</span>';
  return '<select class="cfg-select" data-account-id="'+id+'" data-field="'+field+'">'+
    options.map(o=>'<option value="'+esc(o.value)+'"'+(o.value===selected?' selected':'')+'>'+esc(o.label)+'</option>').join('')+'</select>';
}
// settingsCells 渲染「模型配置」单元格:模型在上,推理强度与速度并排在下。
// 后两者的可选项取决于当前选中的模型,所以换模型后要重新渲染整行。
function settingsCells(item){
  const models=modelList(item);
  if(!models.length)return '<td><span class="small">未拉取，点「拉取模型」</span></td>';
  const model=currentModel(item);
  const modelOpts=models.map(m=>({value:m.model,label:m.display_name||m.model}));
  // 库里存的模型不在该账号的目录里(换过套餐、或早期拉到过别的目录)时,currentModel 会
  // 静默回落到目录默认模型,下拉就显示成了另一个模型——而转发仍按库里那个值匹配,
  // 结果是「页面看着配好了、实际永远选不中这个账号」。这里把陈旧值原样列出来暴露掉。
  const staleModel=item.selected_model&&!models.some(m=>m.model===item.selected_model)?item.selected_model:'';
  if(staleModel)modelOpts.unshift({value:staleModel,label:'⚠ '+staleModel+'（该账号无此模型，不会被选中）'});
  const effortOpts=((model&&model.supported_reasoning_efforts)||[]).map(e=>({value:e.effort,label:EFFORT_LABEL[e.effort]||e.effort}));
  const tierOpts=tierOptions(model).map(t=>({value:t.id,label:t.name}));
  const effort=item.selected_reasoning_effort||(model&&model.default_reasoning_effort)||'';
  const tier=item.selected_service_tier||(model&&model.default_service_tier)||'default';
  return '<td><div class="cfg-stack">'+
    selectHTML(item.id,'selected_model',modelOpts,staleModel||(model?model.model:''),false)+
    '<div class="cfg-row">'+
      '<label class="cfg-item"><span>推理</span>'+selectHTML(item.id,'selected_reasoning_effort',effortOpts,effort,false)+'</label>'+
      '<label class="cfg-item"><span>速度</span>'+selectHTML(item.id,'selected_service_tier',tierOpts,tier,false)+'</label>'+
    '</div>'+
  '</div></td>';
}
function usageText(item){
  if(item.status_error)return '<span title="'+esc(item.status_error)+'">查询失败</span>';
  const status=item.status||{};const usage=status.usage||status;const rate=usage.rate_limit||usage.rate_limits||status.rate_limit||status.rate_limits||{};const primary=rate.primary_window||rate.primaryWindow||{};
  const secondary=rate.secondary_window||rate.secondaryWindow;const windows=[primary,secondary].filter(window=>window&&window.used_percent!==undefined);
  if(!windows.length)return '<span class="small">未查询</span>';
  const tip=item.status_at?'额度数据拉取于 '+fmtTime(item.status_at):'';
  return '<div class="mini-quota"'+(tip?' title="'+esc(tip)+'"':'')+'>'+windows.map(window=>{
    const used=Number(window.used_percent??0);
    return '<div class="mini-line"><span class="mini-label">'+esc(windowLabel(window))+'</span><span>已用 '+esc(used)+'% · 剩余 '+esc(Math.max(0,100-used))+'%</span></div>'+
      '<div class="mini-progress"><span style="width:'+Math.min(100,Math.max(0,used))+'%"></span></div>'+
      resetLine(window,item.status_at);
  }).join('')+'</div>';
}
// resetLine 显示该额度窗口的重置日期,例如「8月28日 17:58 重置 · 29 天后」。
// 优先用上游给的绝对时间 reset_at(秒);没有就用「拉取额度的时刻 + reset_after_seconds」推算。
function resetLine(window,statusAt){
  let at=null;
  if(window.reset_at)at=new Date(Number(window.reset_at)*1000);
  else if(window.reset_after_seconds){const base=statusAt?new Date(statusAt):new Date();at=new Date(base.getTime()+Number(window.reset_after_seconds)*1000)}
  if(!at||isNaN(at.getTime()))return '';
  const pad=n=>String(n).padStart(2,'0');
  const when=new Intl.DateTimeFormat('zh-CN',{timeZone:'Asia/Shanghai',month:'numeric',day:'numeric',hour:'2-digit',minute:'2-digit',hour12:false}).format(at);
  const left=at.getTime()-Date.now();
  const rest=left<=0?'可重置':(left>=86400000?Math.round(left/86400000)+' 天后':(left>=3600000?Math.round(left/3600000)+' 小时后':Math.max(1,Math.round(left/60000))+' 分钟后'));
  return '<div class="mini-reset">'+esc(when)+' 重置 · '+esc(rest)+'</div>';
}
function windowLabel(window){const seconds=Number(window.limit_window_seconds);if(seconds>=2419200&&seconds<=2764800)return '月';if(seconds>=518400&&seconds<=691200)return '周';if(seconds>=14400&&seconds<=21600)return '5小时';if(seconds>=3600&&seconds%3600===0)return seconds/3600+'小时';if(seconds>=86400&&seconds%86400===0)return seconds/86400+'天';return seconds?Math.round(seconds/3600)+'小时':'-'}
async function beginLogin(){
  const name=prompt('账号名称（可选）','');if(name===null)return;
  // 必须在用户点击事件链路里先打开空白页；等 fetch 返回后再改 location，避免被浏览器拦截弹窗。
  const loginTab=window.open('about:blank','_blank');
  const button=document.getElementById('login-btn');button.disabled=true;
  try{
    const rsp=await fetch('/api/openai/logins',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({name:name.trim()})});
    if(!rsp.ok)throw new Error(await rsp.text());const task=await rsp.json();
    if(task.auth_url){
      if(loginTab&&!loginTab.closed)loginTab.location.href=task.auth_url;
      else window.open(task.auth_url,'_blank','noopener');
    }
    const box=document.getElementById('login-box');const link=document.getElementById('login-url');box.classList.add('show');link.href=task.auth_url||'#';link.textContent=task.auth_url||'';document.getElementById('login-title').textContent='等待浏览器登录';document.getElementById('login-status').textContent='请在新标签页完成 ChatGPT 登录…';
    pollLogin(task.id);
  }catch(err){if(loginTab&&!loginTab.closed)loginTab.close();alert('启动登录失败：'+err.message);button.disabled=false}
}
async function pollLogin(id){
  try{
    const rsp=await fetch('/api/openai/logins/'+encodeURIComponent(id),{cache:'no-store'});if(!rsp.ok)throw new Error(await rsp.text());const task=await rsp.json();
    if(task.state==='waiting'){setTimeout(()=>pollLogin(id),1000);return}
    document.getElementById('login-btn').disabled=false;
    if(task.state==='completed'){const box=document.getElementById('login-box');const link=document.getElementById('login-url');box.classList.remove('show');link.removeAttribute('href');link.textContent='';document.getElementById('login-status').textContent='';await loadAccounts();return}
    document.getElementById('login-title').textContent='登录未完成';document.getElementById('login-status').textContent=task.error||task.state;
  }catch(err){document.getElementById('login-btn').disabled=false;document.getElementById('login-status').textContent='查询登录状态失败：'+err.message}
}
document.getElementById('login-btn').addEventListener('click',beginLogin);
// ===== 顶部批量按钮(刷新全部额度 / 拉取全部模型):后台异步 + 轮询进度,页面不卡住 =====
// 两个按钮后端各是一个独立任务,可以同时跑,所以这里做成工厂,各持各的定时器。
function setupBatchButton(opts){
  const btn=document.getElementById(opts.btnId);
  if(!btn)return;
  let timer=null;
  const setLabel=(text,busy)=>{btn.textContent=text;btn.disabled=!!busy;btn.classList.toggle('busy',!!busy)};
  // 每 2s 拉一次进度,同时重载列表让数据边刷边更新;跑完只在有失败时弹清单。
  async function poll(announce){
    let st;
    try{
      const rsp=await fetch(opts.statusURL,{cache:'no-store'});
      if(!rsp.ok)throw new Error(await rsp.text());
      st=await rsp.json();
    }catch(err){timer=null;setLabel(opts.label,false);return}
    await loadAccounts().catch(()=>{});
    if(st.running){
      setLabel(opts.busyLabel+' '+st.done+'/'+st.total+'…',true);
      timer=setTimeout(()=>poll(announce),2000);
      return;
    }
    timer=null;
    setLabel(opts.label,false);
    if(announce&&st.total&&st.failed)alert(opts.doneLabel+'：成功 '+st.ok+' 个，失败 '+st.failed+' 个。\n\n'+(st.errors||[]).join('\n'));
  }
  btn.addEventListener('click',async()=>{
    if(timer)return;
    setLabel('启动中…',true);
    try{
      const ids=opts.getIDs?opts.getIDs():[];
      const init={method:'POST'};
      if(ids&&ids.length){init.headers={'Content-Type':'application/json'};init.body=JSON.stringify({ids})}
      const rsp=await fetch(opts.startURL,init);
      if(!rsp.ok&&rsp.status!==409)throw new Error(await rsp.text());
      if(rsp.ok){
        const r=await rsp.json();
        if(!r.total){setLabel(opts.label,false);alert('暂无有效 GPT 账号可操作（已自动跳过标记为封禁的账号）。');return}
      }
    }catch(err){setLabel(opts.label,false);alert('发起失败：'+err.message);return}
    poll(true);
  });
  // 页面打开时若已有任务在跑(比如刚刷新过页面),接上进度继续轮询。
  fetch(opts.statusURL,{cache:'no-store'}).then(r=>r.json()).then(st=>{
    if(st&&st.running){setLabel(opts.busyLabel+' '+st.done+'/'+st.total+'…',true);timer=setTimeout(()=>poll(false),2000)}
  }).catch(()=>{});
}
setupBatchButton({btnId:'refresh-all-btn',startURL:'/api/openai/accounts/refresh-all',statusURL:'/api/openai/refresh-all',label:'刷新全部额度',busyLabel:'刷新中',doneLabel:'刷新完成',getIDs:selectedInOrder});
setupBatchButton({btnId:'models-all-btn',startURL:'/api/openai/accounts/models-all',statusURL:'/api/openai/models-all',label:'拉取全部模型',busyLabel:'拉取中',doneLabel:'拉取完成',getIDs:selectedInOrder});
document.getElementById('account-rows').addEventListener('click',async event=>{
  const btn=event.target.closest('.copy-email-btn');
  if(!btn)return;
  event.preventDefault();
  event.stopPropagation();
  const email=btn.dataset.copyEmail||'';
  if(!email)return;
  const ok=await copyText(email);
  if(ok){
    btn.classList.add('copied');
    btn.setAttribute('title','已复制！');
    btn.innerHTML='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" stroke-linejoin="round"><polyline points="20 6 9 17 4 12"/></svg>';
    setTimeout(()=>{
      btn.classList.remove('copied');
      btn.setAttribute('title','复制邮箱');
      btn.innerHTML='<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="9" y="9" width="13" height="13" rx="2" ry="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>';
    },1000);
  }
});
document.getElementById('account-rows').addEventListener('click',async event=>{
  const button=event.target.closest('.delete-btn');
  if(!button||!confirm('确认删除这个 GPT 账号吗？\n\n默认只删除该 GPT 账号的数据库鉴权信息，OUTLOOK 里的同邮箱邮箱记录会保留。'))return;
  const alsoOutlook=confirm('是否同时删除 OUTLOOK 里同邮箱的邮箱记录（含 token 与 cookie）？\n\n确定 = 一并删除邮箱\n取消 = 只删 GPT 账号，保留邮箱');
  const rsp=await fetch('/api/openai/accounts/'+button.dataset.id+(alsoOutlook?'?outlook=1':''),{method:'DELETE'});
  if(!rsp.ok){alert('删除失败：'+await rsp.text());return}
  const result=await rsp.json().catch(()=>({}));
  if(result.outlook_deleted)alert('已删除，同时清掉了 '+result.outlook_deleted+' 条同邮箱的 OUTLOOK 记录。');
  loadAccounts();
});
document.getElementById('account-rows').addEventListener('click',event=>{const button=event.target.closest('.tag-btn');if(button){event.preventDefault();editTags(button).catch(err=>alert('保存标签失败：'+err.message));}});
// 顶部总开关:全开→全关要确认(会让所有请求都失败),其余方向直接全开。
document.getElementById('toggle-all').addEventListener('click',async()=>{
  const button=document.getElementById('toggle-all');
  const enable=button.dataset.next==='1';
  if(!enable&&!confirm('确认停用全部 GPT 账号吗？\n\n停用后所有走 API Key 直连的请求都会因为「没有已启用的账号」而失败，直到重新启用。'))return;
  button.disabled=true;
  try{
    const rsp=await fetch('/api/openai/accounts/toggle-all',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({enabled:enable})});
    if(!rsp.ok)throw new Error(await rsp.text());
    await loadAccounts();
  }catch(err){alert('批量切换启用状态失败：'+err.message);button.disabled=false}
});
// 定时刷额度开关:读当前状态渲染,点一下即切并持久化。
const autoRefreshBtn=document.getElementById('auto-refresh-toggle');
function renderAutoRefresh(on){
  autoRefreshBtn.disabled=false;
  autoRefreshBtn.textContent=on?'开':'关';
  autoRefreshBtn.classList.toggle('on',on);
  autoRefreshBtn.dataset.next=on?'0':'1';
}
fetch('/api/openai/quota-auto-refresh',{cache:'no-store'}).then(r=>r.json()).then(s=>renderAutoRefresh(!!s.enabled)).catch(()=>{});
autoRefreshBtn.addEventListener('click',async()=>{
  const enable=autoRefreshBtn.dataset.next==='1';
  autoRefreshBtn.disabled=true;
  try{
    const rsp=await fetch('/api/openai/quota-auto-refresh',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({enabled:enable})});
    if(!rsp.ok)throw new Error(await rsp.text());
    const s=await rsp.json();renderAutoRefresh(!!s.enabled);
  }catch(err){alert('切换定时刷新失败：'+err.message);autoRefreshBtn.disabled=false}
});
// 启用开关:点一下即切,无二次确认(和路由页一致)
document.getElementById('account-rows').addEventListener('click',async event=>{
  const button=event.target.closest('.switch');if(!button)return;
  button.disabled=true;
  try{
    const rsp=await fetch('/api/openai/accounts/'+button.dataset.toggleId+'/toggle',{method:'POST'});
    if(!rsp.ok)throw new Error(await rsp.text());
    await loadAccounts();
  }catch(err){alert('切换启用状态失败：'+err.message)}
  finally{button.disabled=false}
});
document.getElementById('account-rows').addEventListener('click',async event=>{
  const button=event.target.closest('.refresh-btn');if(!button)return;
  const label=button.textContent;button.disabled=true;button.textContent='…';
  try{
    const rsp=await fetch('/api/openai/accounts/'+button.dataset.refreshId+'/refresh',{method:'POST'});
    if(!rsp.ok)throw new Error(await rsp.text());
    await loadAccounts();
  }catch(err){alert('刷新额度失败：'+err.message)}
  finally{button.disabled=false;button.textContent=label}
});
// 拉取模型目录:同步等结果,拿到后重渲染以填充三个下拉。
document.getElementById('account-rows').addEventListener('click',async event=>{
  const button=event.target.closest('.models-btn');if(!button)return;
  const label=button.textContent;button.disabled=true;button.textContent='…';
  try{
    const rsp=await fetch('/api/openai/accounts/'+button.dataset.modelsId+'/models',{method:'POST'});
    if(!rsp.ok)throw new Error(await rsp.text());
    await loadAccounts();
  }catch(err){alert('拉取模型失败：'+err.message)}
  finally{button.disabled=false;button.textContent=label}
});
// 三个下拉改动即保存。换模型会让推理强度/速度的可选项变化,所以保存后重新加载整行。
document.getElementById('account-rows').addEventListener('change',async event=>{
  const select=event.target.closest('.cfg-select');if(!select)return;
  const row=select.closest('tr');
  const value=field=>{const el=row.querySelector('.cfg-select[data-field="'+field+'"]');return el?el.value:''};
  const payload={
    selected_model:value('selected_model'),
    selected_reasoning_effort:value('selected_reasoning_effort'),
    selected_service_tier:value('selected_service_tier')
  };
  // 换模型时清空另两项,让页面回落到新模型自己的默认值。
  if(select.dataset.field==='selected_model'){payload.selected_reasoning_effort='';payload.selected_service_tier=''}
  const rsp=await fetch('/api/openai/accounts/'+select.dataset.accountId+'/settings',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(payload)});
  if(!rsp.ok){alert('保存失败：'+await rsp.text());return}
  loadAccounts().catch(()=>{});
});
// ===== 分页控件:翻页即清空勾选,避免跨页残留计数 =====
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
  renderPage();
});
document.getElementById('pager').addEventListener('change',event=>{
  const sel=event.target.closest('#page-size');if(!sel)return;
  pageSize=parseInt(sel.value,10)||50;currentPage=1;selectedIds.clear();saveOpenAIState();renderPage();
});
// ===== 勾选:行内复选框 + 本页全选 =====
document.getElementById('account-rows').addEventListener('change',event=>{
  const cb=event.target.closest('.row-check');if(!cb)return;
  const id=String(cb.dataset.selectId);
  if(cb.checked)selectedIds.add(id);else selectedIds.delete(id);
  updateSelectAll();
});
document.getElementById('select-all-page').addEventListener('change',event=>{
  const on=event.target.checked;
  for(const id of currentPageIds()){if(on)selectedIds.add(id);else selectedIds.delete(id)}
  document.querySelectorAll('.row-check').forEach(cb=>{cb.checked=selectedIds.has(String(cb.dataset.selectId))});
  updateSelectAll();
});
// ===== 过滤栏:改动即回到第 1 页重渲染 =====
function onFilterChange(){
  filters.email=document.getElementById('filter-email').value;
  filters.tags=document.getElementById('filter-tags').value;
  filters.status=document.getElementById('filter-status').value;
  filters.enabled=document.getElementById('filter-enabled').value;
  filters.dateFrom=document.getElementById('filter-date-from').value;
  filters.dateTo=document.getElementById('filter-date-to').value;
  currentPage=1;saveOpenAIState();renderPage();
}
document.getElementById('filter-email').addEventListener('input',onFilterChange);
document.getElementById('filter-tags').addEventListener('input',onFilterChange);
document.getElementById('filter-status').addEventListener('change',onFilterChange);
document.getElementById('filter-enabled').addEventListener('change',onFilterChange);
document.getElementById('filter-date-from').addEventListener('change',onFilterChange);
document.getElementById('filter-date-to').addEventListener('change',onFilterChange);
document.getElementById('filter-clear').addEventListener('click',()=>{
  filters.email='';filters.tags='';filters.status='';filters.enabled='';filters.dateFrom='';filters.dateTo='';
  quotaSortOrder='';
  ['filter-email','filter-tags','filter-status','filter-enabled','filter-date-from','filter-date-to'].forEach(id=>{document.getElementById(id).value=''});
  currentPage=1;saveOpenAIState();renderPage();
});
const thQuota=document.getElementById('th-quota');
if(thQuota){
  thQuota.addEventListener('click',()=>{
    if(!quotaSortOrder) quotaSortOrder='desc';
    else if(quotaSortOrder==='desc') quotaSortOrder='asc';
    else quotaSortOrder='';
    currentPage=1;saveOpenAIState();renderPage();
  });
}
// ===== 批量删除:一次性问是否连带删 OUTLOOK,本次全部按此执行 =====
document.getElementById('batch-delete-btn').addEventListener('click',async()=>{
  if(batchRunning)return;
  const ids=selectedInOrder();if(!ids.length)return;
  if(!confirm('确认删除勾选的 '+ids.length+' 个 GPT 账号吗？此操作不可撤销。'))return;
  // 只问这一次:是否同时删除同邮箱的 OUTLOOK 记录,本次批量全部按此回答执行。
  const alsoOutlook=confirm('是否同时删除这些账号在 OUTLOOK 里同邮箱的邮箱记录（含 token 与 cookie）？\n\n确定 = 一并删除邮箱\n取消 = 只删 GPT 账号，保留邮箱\n\n（只问这一次，本次批量全部按此执行）');
  const del=document.getElementById('batch-delete-btn');
  batchRunning=true;updateBatchButtons();del.textContent='删除中…';del.disabled=true;
  const fails=[];let outlookDeleted=0;
  for(const id of ids){
    try{
      const rsp=await fetch('/api/openai/accounts/'+encodeURIComponent(id)+(alsoOutlook?'?outlook=1':''),{method:'DELETE'});
      if(rsp.ok){selectedIds.delete(String(id));const r=await rsp.json().catch(()=>({}));if(r.outlook_deleted)outlookDeleted+=r.outlook_deleted}
      else fails.push(labelOf(id)+'：'+await rsp.text());
    }catch(err){fails.push(labelOf(id)+'：'+err.message)}
  }
  batchRunning=false;
  await loadAccounts().catch(()=>{});
  let msg='';
  if(outlookDeleted)msg+='同时清掉了 '+outlookDeleted+' 条同邮箱的 OUTLOOK 记录。\n';
  if(fails.length)msg+='\n失败 '+fails.length+' 个：\n'+fails.join('\n');
  if(msg)alert(msg.trim());
});
// ===== 批量标签:给勾选账号设置标签（覆盖已有标签） =====
document.getElementById('batch-tag-btn').addEventListener('click',async()=>{
  if(batchRunning)return;
  const ids=selectedInOrder();if(!ids.length)return;
  const next=prompt('给勾选的 '+ids.length+' 个账号设置标签（将覆盖已有标签）：');
  if(next===null)return;
  const tags=next.trim();
  if(!tags){
    if(!confirm('确定要清空勾选的 '+ids.length+' 个账号的标签吗？'))return;
  }
  const tag=document.getElementById('batch-tag-btn');
  batchRunning=true;updateBatchButtons();tag.textContent='保存中…';tag.disabled=true;
  const fails=[];
  for(const id of ids){
    try{
      const rsp=await fetch('/api/openai/accounts/'+encodeURIComponent(id)+'/tags',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({tags:tags})});
      if(!rsp.ok)fails.push(labelOf(id)+'：'+await rsp.text());
    }catch(err){fails.push(labelOf(id)+'：'+err.message)}
  }
  batchRunning=false;
  await loadAccounts().catch(()=>{});
  if(fails.length)alert('失败 '+fails.length+' 个：\n'+fails.join('\n'));
});
// ===== 全局模型切换:把所有拥有该模型的账号(不分启用与否)统一切成所选模型 =====
document.getElementById('global-model').addEventListener('change',async event=>{
  const sel=event.target;const model=sel.value;sel.value='';if(!model||batchRunning)return;
  const targets=allAccounts.filter(a=>modelList(a).some(m=>m.model===model));
  const skipped=allAccounts.length-targets.length;
  let label=model;for(const a of allAccounts){const m=modelList(a).find(x=>x.model===model);if(m){label=m.display_name||m.model;break}}
  if(!targets.length){alert('没有拥有「'+label+'」的账号可切换。');return}
  if(!confirm('把 '+targets.length+' 个账号的模型统一切换成「'+label+'」吗？'+(skipped?'\n（另有 '+skipped+' 个账号目录里没有该模型，将跳过）':'')))return;
  batchRunning=true;updateBatchButtons();
  const fails=[];
  for(const a of targets){
    try{
      const rsp=await fetch('/api/openai/accounts/'+encodeURIComponent(a.id)+'/settings',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({selected_model:model,selected_reasoning_effort:'',selected_service_tier:''})});
      if(!rsp.ok)fails.push((a.email||a.name||a.id)+'：'+await rsp.text());
    }catch(err){fails.push((a.email||a.name||a.id)+'：'+err.message)}
  }
  batchRunning=false;
  await loadAccounts().catch(()=>{});
  if(fails.length)alert('部分切换失败（'+fails.length+'）：\n'+fails.join('\n'));
  else alert('已把 '+targets.length+' 个账号的模型切换为「'+label+'」'+(skipped?'，跳过 '+skipped+' 个无此模型的账号。':'。'));
});
// ===== 全局推理切换:把所有当前模型支持该推理等级的账号统一切成所选推理等级 =====
document.getElementById('global-reasoning').addEventListener('change',async event=>{
  const sel=event.target;const effort=sel.value;sel.value='';if(!effort||batchRunning)return;
  const label=EFFORT_LABEL[effort]||effort;
  const targets=allAccounts.filter(a=>{
    const m=currentModel(a);
    return m&&m.supported_reasoning_efforts&&m.supported_reasoning_efforts.some(e=>e.effort===effort);
  });
  const skipped=allAccounts.length-targets.length;
  if(!targets.length){alert('没有当前模型支持「'+label+'」推理强度的账号。');return}
  if(!confirm('把 '+targets.length+' 个账号当前模型的推理强度统一切换成「'+label+'」吗？'+(skipped?'\n（另有 '+skipped+' 个账号当前模型不支持该推理，将跳过）':'')))return;
  batchRunning=true;updateBatchButtons();
  const fails=[];
  for(const a of targets){
    const m=currentModel(a);
    const model=a.selected_model||(m?m.model:'');
    const tier=a.selected_service_tier||(m&&m.default_service_tier)||'default';
    try{
      const rsp=await fetch('/api/openai/accounts/'+encodeURIComponent(a.id)+'/settings',{
        method:'POST',
        headers:{'Content-Type':'application/json'},
        body:JSON.stringify({
          selected_model:model,
          selected_reasoning_effort:effort,
          selected_service_tier:tier
        })
      });
      if(!rsp.ok)fails.push((a.email||a.name||a.id)+'：'+await rsp.text());
    }catch(err){fails.push((a.email||a.name||a.id)+'：'+err.message)}
  }
  batchRunning=false;
  await loadAccounts().catch(()=>{});
  if(fails.length)alert('部分切换失败（'+fails.length+'）：\n'+fails.join('\n'));
  else alert('已把 '+targets.length+' 个账号的推理强度切换为「'+label+'」'+(skipped?'，跳过 '+skipped+' 个无此推理的账号。':'。'));
});
const quotaWrap=document.getElementById('total-quota-wrap');
if(quotaWrap){
  quotaWrap.addEventListener('click',e=>{
    e.stopPropagation();
    quotaWrap.classList.toggle('active');
  });
  document.addEventListener('click',()=>quotaWrap.classList.remove('active'));
}
loadAccounts().catch(err=>alert('加载账号失败：'+err.message));
</script>
</body>
</html>
{{end}}
`

const openAIAccountHTML = `
{{define "openai-account"}}
<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
  <title>AGENT-GO-PROXY</title>
  <link rel="icon" type="image/svg+xml" href="/assets/favicon.svg?v=20260912">
  <link rel="icon" type="image/png" sizes="32x32" href="/assets/favicon-32.png?v=20260912">
  <link rel="icon" type="image/png" sizes="16x16" href="/assets/favicon-16.png?v=20260912">
  <link rel="icon" type="image/png" href="/assets/favicon.png?v=20260912">
  <link rel="shortcut icon" href="/favicon.ico?v=20260912">
  <style>
    :root{--bg:#f6f7fb;--panel:#fff;--line:#dfe5ee;--text:#20242c;--muted:#6f7787;--blue:#2f6fed;--red:#c94040;--purple:#6750d8}*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"PingFang SC","Microsoft YaHei",sans-serif}.app{display:flex;min-height:100vh}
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
    .page{flex:1;min-width:0;padding:22px 28px 56px}.top{display:flex;align-items:center;gap:14px}.top h1{font-size:18px;margin:0;flex:1}.back{color:var(--blue);text-decoration:none}.account-summary{margin-top:18px;padding:16px 18px;background:#fff;border:1px solid var(--line);border-radius:8px;display:flex;gap:28px;flex-wrap:wrap}.summary-item span{display:block;font-size:12px;color:var(--muted)}.summary-item strong{display:block;margin-top:3px}.quota-grid{display:grid;grid-template-columns:repeat(auto-fit,minmax(280px,1fr));gap:14px;margin-top:16px}.quota-card{border:1px solid var(--line);border-radius:8px;padding:15px 17px;background:#fff;min-width:0}.quota-card h2{font-size:14px;margin:0 0 10px}.kv{display:grid;grid-template-columns:minmax(105px,auto) minmax(0,1fr);gap:6px 12px;font-size:12px}.kv .key{color:var(--muted)}.kv div:nth-child(even){overflow-wrap:anywhere}.progress{height:9px;border-radius:6px;background:#e5eaf3;overflow:hidden;margin:10px 0}.progress span{display:block;height:100%;background:var(--blue)}.window-title{font-size:17px;font-weight:700}.window-label{float:right;font-size:12px;color:var(--muted);font-weight:600}.credit{padding:10px 0;border-top:1px solid #e8ebf1}.credit:first-of-type{border-top:0}.raw-status{margin-top:16px;background:#fff;border:1px solid var(--line);border-radius:8px;padding:14px 16px}.raw-status summary{cursor:pointer;color:var(--blue);font-weight:600}.raw-status pre{white-space:pre-wrap;word-break:break-word;max-height:520px;overflow:auto;background:#111827;color:#d7e0ee;padding:14px;border-radius:7px;font-size:11px}.error{color:var(--red)}
  </style>
</head>
<body><div class="app"><aside class="sidebar"><div class="brand-row"><div class="brand"><span class="brand-logo"><svg viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2L2 7l10 5 10-5-10-5Z"/><path d="M2 17l10 5 10-5"/><path d="M2 12l10 5 10-5"/></svg></span><span class="brand-text">AGENT<span class="brand-sub">-GO-</span>PROXY</span></div><button class="sidebar-toggle" id="sidebar-toggle" type="button" title="收起/展开侧栏">‹</button></div><nav>
  <a class="nav-item" href="/dashboard"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#4f46e5" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 15l3.5-3.5"/><circle cx="12" cy="15" r="2" fill="#4f46e5"/><path d="M20.2 15a8.2 8.2 0 1 0-16.4 0" fill="#4f46e5" fill-opacity="0.16"/><path d="M4 19h16"/></svg></span><span class="nav-text">仪表盘</span></a>
  <a class="nav-item" href="/api-keys"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#f59e0b" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="7.5" cy="15.5" r="5.5" fill="#f59e0b" fill-opacity="0.16"/><path d="m21 2-9.6 9.6"/><path d="m15.5 7.5 3 3"/></svg></span><span class="nav-text">API Key</span></a>
  <a class="nav-item" href="/chains"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0891b2" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><line x1="8" x2="16" y1="12" y2="12"/></svg></span><span class="nav-text">链式代理</span></a>
  <a class="nav-item" href="/routes"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#7c3aed" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="19" r="3" fill="#7c3aed" fill-opacity="0.16"/><path d="M9 19h8.5a3.5 3.5 0 0 0 0-7h-11a3.5 3.5 0 0 1 0-7H15"/><circle cx="18" cy="5" r="3" fill="#7c3aed" fill-opacity="0.16"/></svg></span><span class="nav-text">路由</span></a>
  <a class="nav-item active" href="/openai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#10a37f"><path fill-rule="evenodd" clip-rule="evenodd" d="M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.8956zm16.0993 3.8558L12.5973 8.3829l2.02-1.1638a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.4018-.6813zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.407 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z"/></svg></span><span class="nav-text">GPT</span></a>
  <a class="nav-item" href="/xai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#000"><path d="M18.244 2.25h3.308l-7.227 8.26 8.502 11.24H16.17l-5.214-6.817L4.99 21.75H1.68l7.73-8.835L1.254 2.25H8.08l4.713 6.231zm-1.161 17.52h1.833L7.084 4.126H5.117z"/></svg></span><span class="nav-text">XAI</span></a>
  <a class="nav-item" href="/gemini"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none"><defs><linearGradient id="geminiNavGrad" x1="0%" y1="0%" x2="100%" y2="100%"><stop offset="0%" stop-color="#1ba1e3"/><stop offset="45%" stop-color="#5b7cf6"/><stop offset="100%" stop-color="#9b51e0"/></linearGradient></defs><path fill="url(#geminiNavGrad)" d="M10.5 22C10.5 15.65 5.35 10.5-1 10.5C5.35 10.5 10.5 5.35 10.5-1C10.5 5.35 15.65 10.5 22 10.5C15.65 10.5 10.5 15.65 10.5 22Z" transform="matrix(0.85 0 0 0.85 2 2)"/><path fill="#5b7cf6" opacity="0.85" d="M19 8C19 5.8 17.2 4 15 4C17.2 4 19 2.2 19 0C19 2.2 20.8 4 23 4C20.8 4 19 5.8 19 8Z" transform="matrix(0.7 0 0 0.7 5.5 0.5)"/></svg></span><span class="nav-text">GEMINI</span></a>
  <a class="nav-item" href="/outlook"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0078d4" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></span><span class="nav-text">OUTLOOK</span></a>
  <a class="nav-item" href="/herosms"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#e056fd" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="14" height="20" x="5" y="2" rx="2" ry="2"/><path d="M12 18h.01"/><path d="M9 7h6"/><path d="M9 11h6"/></svg></span><span class="nav-text">HeroSMS</span></a>
<a class="nav-item" href="/catpool"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3h7l4 4v13a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a3 3 0 0 1 3-3Z" fill="#dbeafe" stroke="#2563eb" stroke-width="1.8"/><path d="M15 3v4h4" stroke="#2563eb" stroke-width="1.8"/><rect x="8" y="11" width="8" height="6" rx="1" fill="#ccfbf1" stroke="#0d9488" stroke-width="1.5"/><path d="M10 13h4M10 15h4" stroke="#0d9488" stroke-width="1.3"/></svg></span><span class="nav-text">CatPool</span></a>
  <a class="nav-item" href="/conversations"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#2563eb" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" fill="#2563eb" fill-opacity="0.16"/><path d="M8 9h8"/><path d="M8 13h5"/></svg></span><span class="nav-text">对话日志</span></a>
</nav></aside><main class="page"><div class="top"><a class="back" href="/openai">← 返回账号列表</a><h1>GPT 账号额度详情</h1></div><div id="content"></div></main></div>
<script>
const account={{toJSON .}};
const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const yesNo=value=>value===true?'是':value===false?'否':value??'-';
const valueText=value=>value===null||value===undefined?'-':typeof value==='object'?JSON.stringify(value):String(value);
const kv=entries=>'<div class="kv">'+entries.map(([key,value])=>'<div class="key">'+esc(key)+'</div><div>'+esc(valueText(value))+'</div>').join('')+'</div>';
const durationText=seconds=>{seconds=Number(seconds);if(!Number.isFinite(seconds))return '-';const days=Math.floor(seconds/86400),hours=Math.floor(seconds%86400/3600),minutes=Math.floor(seconds%3600/60);return (days?days+'天 ':'')+(hours?hours+'小时 ':'')+minutes+'分钟'};
const fmtTime=value=>value?new Date(value).toLocaleString('zh-CN',{timeZone:'Asia/Shanghai',hour12:false}):'-';
function windowLabel(window){const seconds=Number(window.limit_window_seconds);if(seconds>=2419200&&seconds<=2764800)return '月';if(seconds>=518400&&seconds<=691200)return '周';if(seconds>=14400&&seconds<=21600)return '5小时';if(seconds>=3600&&seconds%3600===0)return seconds/3600+'小时';if(seconds>=86400&&seconds%86400===0)return seconds/86400+'天';return seconds?Math.round(seconds/3600)+'小时':'-'}
function windowCard(title,window){if(!window)return '<section class="quota-card"><h2>'+esc(title)+'</h2><span style="color:var(--muted)">无此额度窗口</span></section>';const used=Number(window.used_percent??0),resetAt=window.reset_at?new Date(Number(window.reset_at)*1000).toLocaleString('zh-CN',{timeZone:'Asia/Shanghai',hour12:false}):'-';return '<section class="quota-card"><h2>'+esc(title)+'</h2><div class="window-title">已用 '+esc(used)+'% · 剩余 '+esc(Math.max(0,100-used))+'% <span class="window-label">'+esc(windowLabel(window))+'</span></div><div class="progress"><span style="width:'+Math.min(100,Math.max(0,used))+'%"></span></div>'+kv([['周期',durationText(window.limit_window_seconds)],['距离重置',durationText(window.reset_after_seconds)],['重置时间',resetAt],['窗口秒数',window.limit_window_seconds],['剩余秒数',window.reset_after_seconds]])+'</section>'}
function render(){const status=account.status||{},usage=status.usage||{},rate=usage.rate_limit||{},credits=usage.credits||{},resets=usage.rate_limit_reset_credits||{},spend=usage.spend_control||{},detail=status.rate_limit_reset_credit_details||{};if(account.status_error){document.getElementById('content').innerHTML='<div class="account-summary error">额度查询失败：'+esc(account.status_error)+'</div>';return}const resetList=(detail.credits||[]).map((credit,index)=>'<div class="credit"><strong>'+esc(credit.title||('重置额度 '+(index+1)))+'</strong>'+kv([['状态',credit.status],['类型',credit.reset_type],['支持当前套餐',yesNo(credit.is_supported_by_plan)],['授予时间',fmtTime(credit.granted_at)],['到期时间',fmtTime(credit.expires_at)],['兑换开始',fmtTime(credit.redeem_started_at)],['兑换完成',fmtTime(credit.redeemed_at)],['说明',credit.description],['来源',credit.profile_user_id],['ID',credit.id]])+'</div>').join('');document.getElementById('content').innerHTML='<div class="account-summary"><div class="summary-item"><span>名称</span><strong>'+esc(account.name||'-')+'</strong></div><div class="summary-item"><span>邮箱</span><strong>'+esc(account.email||usage.email||'-')+'</strong></div><div class="summary-item"><span>套餐</span><strong>'+esc(account.plan_type||usage.plan_type||'-')+'</strong></div><div class="summary-item"><span>ChatGPT Account ID</span><strong>'+esc(account.account_id||'-')+'</strong></div><div class="summary-item"><span>额度更新时间</span><strong>'+esc(fmtTime(account.status_at))+'</strong></div></div><div class="quota-grid">'+windowCard('主额度窗口',rate.primary_window)+windowCard('次额度窗口',rate.secondary_window)+'<section class="quota-card"><h2>额度状态</h2>'+kv([['允许调用',yesNo(rate.allowed)],['是否耗尽',yesNo(rate.limit_reached)],['耗尽类型',usage.rate_limit_reached_type],['可用重置次数',resets.available_count],['当前套餐可用重置',resets.applicable_available_count],['额外额度',usage.additional_rate_limits],['Code Review 额度',usage.code_review_rate_limit]])+'</section><section class="quota-card"><h2>Credits / 余额</h2>'+kv([['有余额',yesNo(credits.has_credits)],['余额',credits.balance],['无限额度',yesNo(credits.unlimited)],['超额限制已触发',yesNo(credits.overage_limit_reached)],['预估云端消息',credits.approx_cloud_messages],['预估本地消息',credits.approx_local_messages]])+'</section><section class="quota-card"><h2>消费控制与活动</h2>'+kv([['消费上限已触发',yesNo(spend.reached)],['个人上限',spend.individual_limit],['促销信息',usage.promo]])+'</section><section class="quota-card"><h2>后端账号信息</h2>'+kv([['邮箱',usage.email],['套餐',usage.plan_type],['Account ID',usage.account_id],['User ID',usage.user_id]])+'</section><section class="quota-card"><h2>可用重置额度（'+esc(detail.available_count??0)+'）</h2>'+(resetList||'<span style="color:var(--muted)">无可用重置额度</span>')+kv([['累计获得',detail.total_earned_count]])+'</section></div><details class="raw-status"><summary>查看 Bridge /status 完整原始数据</summary><pre>'+esc(JSON.stringify(status,null,2))+'</pre></details>'}
render();
const appEl=document.querySelector('.app');if(localStorage.getItem('sidebarCollapsed')==='1')appEl.classList.add('sidebar-collapsed');const stBtn=document.getElementById('sidebar-toggle');if(stBtn)stBtn.addEventListener('click',()=>{appEl.classList.toggle('sidebar-collapsed');localStorage.setItem('sidebarCollapsed',appEl.classList.contains('sidebar-collapsed')?'1':'0')});
</script></body></html>
{{end}}
`

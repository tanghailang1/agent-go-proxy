package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"time"
)

// OverviewData 汇总大屏的所有业务数据结构
type OverviewData struct {
	Now         time.Time          `json:"now"`
	Summary     OverviewSummary    `json:"summary"`
	GPT         OverviewGPT        `json:"gpt"`
	XAI         OverviewXAI        `json:"xai"`
	Gemini      OverviewGemini     `json:"gemini"`
	Outlook     OverviewOutlook    `json:"outlook"`
	TokenTrend  []OverviewTrendDay `json:"token_trend"`
}

type OverviewSummary struct {
	TotalAIAccounts   int   `json:"total_ai_accounts"`
	ValidAIAccounts   int   `json:"valid_ai_accounts"`
	InvalidAIAccounts int   `json:"invalid_ai_accounts"`
	TotalOutlook      int   `json:"total_outlook"`
	ValidOutlook      int   `json:"valid_outlook"`
	InvalidOutlook    int   `json:"invalid_outlook"`
	TotalTokens       int64 `json:"total_tokens"`
	TotalRequests     int64 `json:"total_requests"`
	TotalConversations int  `json:"total_conversations"`
}

type OverviewGPT struct {
	Total            int              `json:"total"`
	Valid            int              `json:"valid"`
	Invalid          int              `json:"invalid"`
	Enabled          int              `json:"enabled"`
	Plans            map[string]int   `json:"plans"`
	AvgQuotaUsed     float64          `json:"avg_quota_used"`
	QuotaStatusCount int              `json:"quota_status_count"`
	TotalTokens      int64            `json:"total_tokens"`
	InputTokens      int64            `json:"input_tokens"`
	OutputTokens     int64            `json:"output_tokens"`
	Requests         int64            `json:"requests"`
}

type OverviewXAI struct {
	Total        int     `json:"total"`
	Enabled      int     `json:"enabled"`
	Disabled     int     `json:"disabled"`
	Degraded     int     `json:"degraded"`
	AvgQuotaUsed float64 `json:"avg_quota_used"`
	TotalTokens  int64   `json:"total_tokens"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	Requests     int64   `json:"requests"`
}

type OverviewGemini struct {
	Total        int            `json:"total"`
	Valid        int            `json:"valid"`
	Invalid      int            `json:"invalid"`
	Enabled      int            `json:"enabled"`
	Modes        map[string]int `json:"modes"`
	TotalTokens  int64          `json:"total_tokens"`
	InputTokens  int64          `json:"input_tokens"`
	OutputTokens int64          `json:"output_tokens"`
	Requests     int64          `json:"requests"`
}

type OverviewOutlook struct {
	Total        int                       `json:"total"`
	Valid        int                       `json:"valid"`
	Invalid      int                       `json:"invalid"`
	Protocols    map[string]int            `json:"protocols"`
	GPTFunnel    OverviewConversionFunnel  `json:"gpt_funnel"`
	GrokFunnel   OverviewConversionFunnel  `json:"grok_funnel"`
}

type OverviewConversionFunnel struct {
	LoggedIn        int `json:"logged_in"`
	PendingLogin    int `json:"pending_login"`
	TotalRegistered int `json:"total_registered"`
	Unregistered    int `json:"unregistered"`
}

type OverviewTrendDay struct {
	Date         string `json:"date"`
	GPTTokens    int64  `json:"gpt_tokens"`
	GeminiTokens int64  `json:"gemini_tokens"`
	XAITokens    int64  `json:"xai_tokens"`
	TotalTokens  int64  `json:"total_tokens"`
	Requests     int64  `json:"requests"`
}

func (s *Store) FetchOverviewData(ctx context.Context) (OverviewData, error) {
	data := OverviewData{
		Now: time.Now(),
		GPT: OverviewGPT{Plans: make(map[string]int)},
		Gemini: OverviewGemini{Modes: make(map[string]int)},
		Outlook: OverviewOutlook{
			Protocols: make(map[string]int),
		},
		TokenTrend: make([]OverviewTrendDay, 0),
	}

	// 1. GPT (OpenAI) 统计
	rowsGPT, err := s.db.QueryContext(ctx, `SELECT plan_type, status_json, status_error, token_expires_at, enabled FROM openai_accounts`)
	if err == nil {
		defer rowsGPT.Close()
		var sumQuota float64
		for rowsGPT.Next() {
			var plan, statusJSON, statusErr string
			var tokenExpires sql.NullTime
			var enabled bool
			if err := rowsGPT.Scan(&plan, &statusJSON, &statusErr, &tokenExpires, &enabled); err != nil {
				continue
			}
			data.GPT.Total++
			if enabled {
				data.GPT.Enabled++
			}
			isBad := strings.TrimSpace(statusErr) != "" || (tokenExpires.Valid && tokenExpires.Time.Before(time.Now()))
			if isBad {
				data.GPT.Invalid++
			} else {
				data.GPT.Valid++
			}
			planKey := strings.ToLower(strings.TrimSpace(plan))
			if planKey == "" {
				planKey = "free"
			}
			data.GPT.Plans[planKey]++

			// 解析配额
			if statusJSON != "" && !isBad {
				var st map[string]any
				if err := json.Unmarshal([]byte(statusJSON), &st); err == nil {
					u := extractUsedPercent(st)
					if u >= 0 {
						sumQuota += u
						data.GPT.QuotaStatusCount++
					}
				}
			}
		}
		if data.GPT.QuotaStatusCount > 0 {
			data.GPT.AvgQuotaUsed = sumQuota / float64(data.GPT.QuotaStatusCount)
		}
	}

	// 2. XAI (Grok) 统计
	rowsXAI, err := s.db.QueryContext(ctx, `SELECT available, degraded, enabled, status_json, status_error, token_expires_at FROM xai_accounts`)
	if err == nil {
		defer rowsXAI.Close()
		var sumQuota float64
		var quotaCnt int
		for rowsXAI.Next() {
			var available, degraded, enabled bool
			var statusJSON, statusErr string
			var tokenExpires sql.NullTime
			if err := rowsXAI.Scan(&available, &degraded, &enabled, &statusJSON, &statusErr, &tokenExpires); err != nil {
				continue
			}
			data.XAI.Total++
			if available && enabled {
				data.XAI.Enabled++
			} else {
				data.XAI.Disabled++
			}
			if degraded {
				data.XAI.Degraded++
			}
			if statusJSON != "" {
				var st map[string]any
				if err := json.Unmarshal([]byte(statusJSON), &st); err == nil {
					u := extractUsedPercent(st)
					if u >= 0 {
						sumQuota += u
						quotaCnt++
					}
				}
			}
		}
		if quotaCnt > 0 {
			data.XAI.AvgQuotaUsed = sumQuota / float64(quotaCnt)
		}
	}

	// 3. GEMINI 统计
	rowsGemini, err := s.db.QueryContext(ctx, `SELECT auth_mode, available, enabled, status_error, token_expires_at, COALESCE(refresh_error,''), COALESCE(models_error,'') FROM gemini_accounts`)
	if err == nil {
		defer rowsGemini.Close()
		for rowsGemini.Next() {
			var authMode, statusErr, refreshErr, modelsErr string
			var available, enabled bool
			var tokenExpires sql.NullTime
			if err := rowsGemini.Scan(&authMode, &available, &enabled, &statusErr, &tokenExpires, &refreshErr, &modelsErr); err != nil {
				continue
			}
			data.Gemini.Total++
			if enabled && available {
				data.Gemini.Enabled++
			}
			isBad := strings.TrimSpace(statusErr) != "" || strings.TrimSpace(refreshErr) != "" || strings.TrimSpace(modelsErr) != "" || !tokenExpires.Valid || tokenExpires.Time.Before(time.Now())
			if isBad {
				data.Gemini.Invalid++
			} else {
				data.Gemini.Valid++
			}
			m := strings.ToLower(strings.TrimSpace(authMode))
			if m == "" {
				m = "consumer"
			}
			data.Gemini.Modes[m]++
		}
	}

	// 4. OUTLOOK 统计
	rowOutlook := s.db.QueryRowContext(ctx, `SELECT 
		COUNT(*),
		SUM(CASE WHEN access_token_expires_at > NOW() THEN 1 ELSE 0 END),
		SUM(CASE WHEN protocol = 'owa' THEN 1 ELSE 0 END),
		SUM(CASE WHEN protocol = 'imap' THEN 1 ELSE 0 END),
		SUM(CASE WHEN protocol = 'graph' THEN 1 ELSE 0 END),
		SUM(CASE WHEN has_gpt_account=1 OR EXISTS(SELECT 1 FROM openai_accounts oa WHERE oa.email = t.email AND oa.email <> '') THEN 1 ELSE 0 END),
		SUM(CASE WHEN registered_gpt_account=1 OR has_gpt_account=1 OR EXISTS(SELECT 1 FROM openai_accounts oa WHERE oa.email = t.email AND oa.email <> '') THEN 1 ELSE 0 END),
		SUM(CASE WHEN EXISTS(SELECT 1 FROM xai_accounts xa WHERE xa.email = t.email AND xa.email <> '' AND xa.auth_mode <> 'email_signup') THEN 1 ELSE 0 END),
		SUM(CASE WHEN registered_grok_account=1 OR EXISTS(SELECT 1 FROM xai_accounts xa WHERE xa.email = t.email AND xa.email <> '' AND xa.auth_mode <> 'email_signup') THEN 1 ELSE 0 END)
	FROM outlook_login_tokens t`)
	var oTotal, oValid, oOWA, oIMAP, oGraph sql.NullInt64
	var gptLogin, gptReg, grokLogin, grokReg sql.NullInt64
	if err := rowOutlook.Scan(&oTotal, &oValid, &oOWA, &oIMAP, &oGraph, &gptLogin, &gptReg, &grokLogin, &grokReg); err == nil {
		data.Outlook.Total = int(oTotal.Int64)
		data.Outlook.Valid = int(oValid.Int64)
		data.Outlook.Invalid = data.Outlook.Total - data.Outlook.Valid
		data.Outlook.Protocols["owa"] = int(oOWA.Int64)
		data.Outlook.Protocols["imap"] = int(oIMAP.Int64)
		data.Outlook.Protocols["graph"] = int(oGraph.Int64)

		data.Outlook.GPTFunnel.LoggedIn = int(gptLogin.Int64)
		data.Outlook.GPTFunnel.TotalRegistered = int(gptReg.Int64)
		data.Outlook.GPTFunnel.PendingLogin = data.Outlook.GPTFunnel.TotalRegistered - data.Outlook.GPTFunnel.LoggedIn
		if data.Outlook.GPTFunnel.PendingLogin < 0 {
			data.Outlook.GPTFunnel.PendingLogin = 0
		}
		data.Outlook.GPTFunnel.Unregistered = data.Outlook.Total - data.Outlook.GPTFunnel.TotalRegistered
		if data.Outlook.GPTFunnel.Unregistered < 0 {
			data.Outlook.GPTFunnel.Unregistered = 0
		}

		data.Outlook.GrokFunnel.LoggedIn = int(grokLogin.Int64)
		data.Outlook.GrokFunnel.TotalRegistered = int(grokReg.Int64)
		data.Outlook.GrokFunnel.PendingLogin = data.Outlook.GrokFunnel.TotalRegistered - data.Outlook.GrokFunnel.LoggedIn
		if data.Outlook.GrokFunnel.PendingLogin < 0 {
			data.Outlook.GrokFunnel.PendingLogin = 0
		}
		data.Outlook.GrokFunnel.Unregistered = data.Outlook.Total - data.Outlook.GrokFunnel.TotalRegistered
		if data.Outlook.GrokFunnel.Unregistered < 0 {
			data.Outlook.GrokFunnel.Unregistered = 0
		}
	}

	// 5. Token 消耗统计 (按 provider 分组)
	rowsTokens, err := s.db.QueryContext(ctx, `SELECT provider, COUNT(*), COALESCE(SUM(total_tokens),0), COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0)
		FROM token_usages GROUP BY provider`)
	if err == nil {
		defer rowsTokens.Close()
		for rowsTokens.Next() {
			var provider string
			var reqCount, totalTok, inTok, outTok int64
			if err := rowsTokens.Scan(&provider, &reqCount, &totalTok, &inTok, &outTok); err != nil {
				continue
			}
			p := strings.ToLower(strings.TrimSpace(provider))
			data.Summary.TotalTokens += totalTok
			data.Summary.TotalRequests += reqCount

			switch p {
			case "codex", "openai":
				data.GPT.TotalTokens += totalTok
				data.GPT.InputTokens += inTok
				data.GPT.OutputTokens += outTok
				data.GPT.Requests += reqCount
			case "gemini":
				data.Gemini.TotalTokens += totalTok
				data.Gemini.InputTokens += inTok
				data.Gemini.OutputTokens += outTok
				data.Gemini.Requests += reqCount
			case "xai", "grok":
				data.XAI.TotalTokens += totalTok
				data.XAI.InputTokens += inTok
				data.XAI.OutputTokens += outTok
				data.XAI.Requests += reqCount
			}
		}
	}

	// 6. 会话总数
	_ = s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM conversations`).Scan(&data.Summary.TotalConversations)

	// 7. 近 7 天消耗趋势
	rowsTrend, err := s.db.QueryContext(ctx, `SELECT date,
		COALESCE(SUM(CASE WHEN provider IN ('codex','openai') THEN total_tokens ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN provider='gemini' THEN total_tokens ELSE 0 END),0),
		COALESCE(SUM(CASE WHEN provider IN ('xai','grok') THEN total_tokens ELSE 0 END),0),
		COALESCE(SUM(total_tokens),0),
		COUNT(*)
	FROM token_usages
	WHERE created_at >= DATE_SUB(NOW(), INTERVAL 7 DAY) AND date <> ''
	GROUP BY date ORDER BY date ASC`)
	if err == nil {
		defer rowsTrend.Close()
		for rowsTrend.Next() {
			var d OverviewTrendDay
			if err := rowsTrend.Scan(&d.Date, &d.GPTTokens, &d.GeminiTokens, &d.XAITokens, &d.TotalTokens, &d.Requests); err == nil {
				data.TokenTrend = append(data.TokenTrend, d)
			}
		}
	}

	// 8. 汇总计算
	data.Summary.TotalAIAccounts = data.GPT.Total + data.XAI.Total + data.Gemini.Total
	data.Summary.ValidAIAccounts = data.GPT.Valid + (data.XAI.Total - data.XAI.Disabled) + data.Gemini.Valid
	data.Summary.InvalidAIAccounts = data.Summary.TotalAIAccounts - data.Summary.ValidAIAccounts
	data.Summary.TotalOutlook = data.Outlook.Total
	data.Summary.ValidOutlook = data.Outlook.Valid
	data.Summary.InvalidOutlook = data.Outlook.Invalid

	return data, nil
}

func extractUsedPercent(st map[string]any) float64 {
	usage, _ := st["usage"].(map[string]any)
	if usage == nil {
		usage = st
	}
	rate, _ := usage["rate_limit"].(map[string]any)
	if rate == nil {
		rate, _ = usage["rate_limits"].(map[string]any)
	}
	if rate == nil {
		rate, _ = st["rate_limit"].(map[string]any)
	}
	if rate == nil {
		return -1
	}
	win, _ := rate["primary_window"].(map[string]any)
	if win == nil {
		win, _ = rate["primaryWindow"].(map[string]any)
	}
	if win == nil {
		win, _ = rate["secondary_window"].(map[string]any)
	}
	if win == nil {
		return -1
	}
	if up, ok := win["used_percent"].(float64); ok {
		return up
	}
	return -1
}

func (p *proxyServer) handleAPIOverview(w http.ResponseWriter, r *http.Request) {
	data, err := p.store.FetchOverviewData(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, data, nil)
}

func (p *proxyServer) handleOverview(w http.ResponseWriter, r *http.Request) {
	data, err := p.store.FetchOverviewData(r.Context())
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	var buf bytes.Buffer
	if err := overviewTpl.Execute(&buf, data); err != nil {
		http.Error(w, "template error: "+err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(buf.Bytes())
}

var overviewFuncMap = template.FuncMap{
	"fmtInt": func(v any) string {
		var n int64
		switch t := v.(type) {
		case int:
			n = int64(t)
		case int64:
			n = t
		default:
			return fmt.Sprint(v)
		}
		in := fmt.Sprintf("%d", n)
		if len(in) <= 3 {
			return in
		}
		var out []byte
		rem := len(in) % 3
		if rem > 0 {
			out = append(out, in[:rem]...)
			if len(in) > rem {
				out = append(out, ',')
			}
		}
		for i := rem; i < len(in); i += 3 {
			out = append(out, in[i:i+3]...)
			if i+3 < len(in) {
				out = append(out, ',')
			}
		}
		return string(out)
	},
	"fmtWan": func(v int64) string {
		if v >= 100000000 {
			return fmt.Sprintf("%.2f 亿", float64(v)/100000000.0)
		}
		if v >= 10000 {
			return fmt.Sprintf("%.1f 万", float64(v)/10000.0)
		}
		return fmt.Sprintf("%d", v)
	},
	"pct": func(part, total any) string {
		var p, t float64
		switch v := part.(type) {
		case int:
			p = float64(v)
		case int64:
			p = float64(v)
		case float64:
			p = v
		}
		switch v := total.(type) {
		case int:
			t = float64(v)
		case int64:
			t = float64(v)
		case float64:
			t = v
		}
		if t <= 0 {
			return "0.0%"
		}
		return fmt.Sprintf("%.1f%%", p*100.0/t)
	},
	"pctFloat": func(f float64) string {
		return fmt.Sprintf("%.1f%%", f)
	},
	"fmtTime": func(t time.Time) string {
		return t.Format("2006-01-02 15:04:05")
	},
}

var overviewTpl = template.Must(template.New("overview").Funcs(overviewFuncMap).Parse(overviewHTML))

const overviewHTML = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>仪表盘 · AGENT-GO-PROXY</title>
  <link rel="icon" type="image/svg+xml" href="/assets/favicon.svg?v=20260912">
  <link rel="icon" type="image/png" sizes="32x32" href="/assets/favicon-32.png?v=20260912">
  <link rel="icon" type="image/png" sizes="16x16" href="/assets/favicon-16.png?v=20260912">
  <link rel="shortcut icon" href="/favicon.ico?v=20260912">
  <style>
    :root {
      --bg: #f8fafc;
      --panel: #ffffff;
      --line: #e2e8f0;
      --line-subtle: #f1f5f9;
      --text: #0f172a;
      --muted: #64748b;
      --blue: #2563eb;
      --indigo: #4f46e5;
      --green: #10b981;
      --green-bg: #ecfdf5;
      --green-border: #a7f3d0;
      --yellow: #f59e0b;
      --yellow-bg: #fffbeb;
      --yellow-border: #fde68a;
      --red: #ef4444;
      --red-bg: #fef2f2;
      --red-border: #fecaca;
      --purple: #8b5cf6;
      --purple-bg: #f5f3ff;
      --gray-bg: #f1f5f9;
    }
    * { box-sizing: border-box; }
    body {
      margin: 0;
      background: var(--bg);
      color: var(--text);
      font: 14px/1.55 -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Helvetica Neue", Arial, "PingFang SC", "Microsoft YaHei", sans-serif;
    }
    .app { display: flex; min-height: 100vh; }
    .sidebar {
      width: fit-content; min-width: 220px; flex-shrink: 0; background: #fff;
      border-right: 1px solid var(--line); padding: 20px 14px; position: sticky; top: 0;
      align-self: flex-start; height: 100vh; transition: width .16s ease, padding .16s ease;
      z-index: 10;
    }
    .sidebar .brand-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; padding: 4px 0 16px 2px; }
    .sidebar .brand { display: flex; align-items: center; gap: 7px; text-decoration: none; flex-shrink: 0; }
    .brand-logo { width: 22px; height: 22px; border-radius: 6px; background: linear-gradient(135deg, #2563eb, #7c3aed); display: inline-flex; align-items: center; justify-content: center; box-shadow: 0 2px 5px rgba(37,99,235,.25); flex-shrink: 0; }
    .brand-logo svg { width: 13px; height: 13px; display: block; }
    .brand-text { font-size: 12.5px; font-weight: 800; color: #0f172a; letter-spacing: .04em; white-space: nowrap; font-family: ui-sans-serif, system-ui, -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, "Inter", "Helvetica Neue", sans-serif; flex-shrink: 0; }
    .brand-sub { color: #2563eb; font-weight: 850; }
    .sidebar-toggle { width: 26px; height: 26px; padding: 0; border-radius: 6px; border: 1px solid var(--line); background: #fff; color: #667284; font-size: 15px; font-weight: 700; cursor: pointer; flex-shrink: 0; display: inline-flex; align-items: center; justify-content: center; }
    .app.sidebar-collapsed .sidebar { width: 58px !important; min-width: 58px; max-width: 58px; padding-left: 10px; padding-right: 10px; }
    .app.sidebar-collapsed .brand { display: none; }
    .app.sidebar-collapsed .nav-text, .app.sidebar-collapsed .nav-prio { display: none; }
    .app.sidebar-collapsed .nav-item { padding: 9px 0; justify-content: center; }
    .app.sidebar-collapsed .sidebar-toggle { transform: rotate(180deg); }

    .nav-item { display: flex; align-items: center; gap: 10px; padding: 9px 12px; border-radius: 8px; color: var(--text); font-weight: 500; margin-bottom: 4px; line-height: 1.55; text-decoration: none; transition: background .15s; }
    .nav-item:hover { background: #eef2fa; }
    .nav-item.active { background: #eaf1ff; color: var(--blue); font-weight: 600; }
    .nav-icon { display: inline-flex; align-items: center; justify-content: center; width: 18px; height: 18px; flex-shrink: 0; }
    .nav-icon svg { width: 100%; height: 100%; display: block; }
    .nav-text { flex: 1; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
    .nav-prio { display: inline-flex; align-items: center; justify-content: center; min-width: 16px; height: 16px; padding: 0 4px; font-size: 10px; line-height: 1; margin-left: auto; border-radius: 999px; background: #eef1f6; color: #6b7280; font-weight: 700; }
    .nav-item.active .nav-prio { background: #dbe8ff; color: var(--blue); }

    .page { flex: 1; min-width: 0; padding: 18px 24px 48px; }
    .top-header { display: flex; align-items: center; justify-content: space-between; gap: 12px; margin-bottom: 16px; flex-wrap: wrap; }
    .header-left { display: flex; align-items: center; gap: 10px; }
    .header-title { font-size: 19px; font-weight: 750; margin: 0; color: #0f172a; letter-spacing: -0.01em; display: flex; align-items: center; gap: 8px; }
    .header-badge { font-size: 11px; font-weight: 600; padding: 2px 7px; border-radius: 20px; background: #e0e7ff; color: #4338ca; }
    .header-actions { display: flex; align-items: center; gap: 10px; }
    .refresh-btn {
      display: inline-flex; align-items: center; gap: 5px; height: 30px; padding: 0 12px;
      border: 1px solid var(--line); background: #fff; border-radius: 6px; font-size: 12px; font-weight: 550;
      color: var(--text); cursor: pointer; transition: all .15s ease; box-shadow: 0 1px 2px rgba(0,0,0,0.03);
    }
    .refresh-btn:hover { background: #f8fafc; border-color: #cbd5e1; }
    .refresh-btn svg { width: 13px; height: 13px; }
    .refresh-btn.loading svg { animation: spin 0.8s linear infinite; }
    @keyframes spin { 100% { transform: rotate(360deg); } }
    .update-time { font-size: 11px; color: var(--muted); }

    /* Top KPI Cards */
    .kpi-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(220px, 1fr)); gap: 14px; margin-bottom: 20px; }
    .kpi-card {
      background: #fff; border: 1px solid var(--line); border-radius: 14px; padding: 16px 18px;
      position: relative; overflow: hidden; box-shadow: 0 1px 3px rgba(15, 23, 42, 0.03), 0 4px 12px rgba(15, 23, 42, 0.02);
      transition: transform .15s ease, box-shadow .15s ease;
    }
    .kpi-card:hover { transform: translateY(-2px); box-shadow: 0 8px 20px rgba(15, 23, 42, 0.06); }
    .kpi-header { display: flex; align-items: center; justify-content: space-between; margin-bottom: 6px; }
    .kpi-label { font-size: 12.5px; font-weight: 650; color: var(--muted); }
    .kpi-icon { width: 32px; height: 32px; border-radius: 8px; display: inline-flex; align-items: center; justify-content: center; }
    .kpi-icon svg { width: 17px; height: 17px; }
    .kpi-icon.indigo { background: #e0e7ff; color: #4f46e5; }
    .kpi-icon.blue { background: #dbeafe; color: #2563eb; }
    .kpi-icon.emerald { background: #d1fae5; color: #059669; }
    .kpi-icon.purple { background: #ede9fe; color: #7c3aed; }
    .kpi-val { font-size: 26px; font-weight: 850; color: #0f172a; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; line-height: 1.15; margin-bottom: 4px; }
    .kpi-sub { font-size: 11.5px; color: var(--muted); display: flex; align-items: center; gap: 5px; flex-wrap: wrap; }
    .kpi-tag { display: inline-flex; align-items: center; padding: 2px 6px; border-radius: 5px; font-size: 10.5px; font-weight: 600; }
    .kpi-tag.green { background: var(--green-bg); color: #065f46; border: 1px solid var(--green-border); }
    .kpi-tag.red { background: var(--red-bg); color: #991b1b; border: 1px solid var(--red-border); }
    .kpi-tag.blue { background: #eff6ff; color: #1e40af; border: 1px solid #bfdbfe; }

    /* 4 Major Modules Grid */
    .module-section-title {
      font-size: 15px; font-weight: 750; margin: 0 0 14px 2px; color: #0f172a;
      display: flex; align-items: center; gap: 8px; letter-spacing: -0.01em;
    }
    .modules-grid { display: grid; grid-template-columns: repeat(2, 1fr); gap: 18px; margin-bottom: 22px; }
    @media (max-width: 1100px) { .modules-grid { grid-template-columns: 1fr; } }

    .module-card {
      background: #fff; border: 1px solid #e2e8f0; border-radius: 14px; padding: 18px 20px;
      box-shadow: 0 1px 3px rgba(15, 23, 42, 0.03), 0 6px 18px -2px rgba(15, 23, 42, 0.03);
      display: flex; flex-direction: column; gap: 12px; position: relative; overflow: hidden;
      transition: transform .15s ease, box-shadow .15s ease;
    }
    .module-card:hover { transform: translateY(-2px); box-shadow: 0 10px 24px -3px rgba(15, 23, 42, 0.07); }
    .module-card::before { content: ""; position: absolute; top: 0; left: 0; right: 0; height: 3.5px; }
    .module-card.gpt::before { background: #10a37f; }
    .module-card.xai::before { background: #0f172a; }
    .module-card.gemini::before { background: linear-gradient(90deg, #1ba1e3, #6366f1); }
    .module-card.outlook::before { background: #0078d4; }

    .mod-head { display: flex; align-items: center; justify-content: space-between; gap: 10px; }
    .mod-brand { display: flex; align-items: center; gap: 10px; }
    .mod-logo { width: 30px; height: 30px; border-radius: 7px; display: inline-flex; align-items: center; justify-content: center; flex-shrink: 0; }
    .mod-logo svg { width: 17px; height: 17px; }
    .mod-title { font-size: 14.5px; font-weight: 750; color: #0f172a; line-height: 1.25; }
    .mod-sub { font-size: 11.5px; color: var(--muted); margin-top: 1px; }
    .mod-badge {
      display: inline-flex; align-items: center; gap: 5px; font-size: 11px; font-weight: 600;
      padding: 2.5px 8px; border-radius: 999px;
    }
    .mod-badge .dot { width: 6px; height: 6px; border-radius: 50%; display: inline-block; }
    .mod-badge.ok { background: #ecfdf5; color: #065f46; border: 1px solid #a7f3d0; }
    .mod-badge.ok .dot { background: #10b981; }
    .mod-badge.warn { background: #fffbeb; color: #92400e; border: 1px solid #fde68a; }
    .mod-badge.warn .dot { background: #f59e0b; }

    /* Modern Two-Column Layout inside Card */
    .mod-body {
      display: grid; grid-template-columns: 1.15fr 0.85fr; gap: 16px; align-items: stretch;
      padding: 4px 0 2px;
    }
    @media (max-width: 600px) { .mod-body { grid-template-columns: 1fr; } }

    /* Left Main Section */
    .mod-col-main { display: flex; flex-direction: column; justify-content: space-between; gap: 8px; }
    .main-metric-box { display: flex; flex-direction: column; gap: 2px; }
    .main-metric-lbl { font-size: 11.5px; font-weight: 600; color: var(--muted); letter-spacing: 0.01em; }
    .main-metric-val {
      font-size: 28px; font-weight: 850; color: #0f172a; line-height: 1.1;
      font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
      display: flex; align-items: baseline; gap: 4px;
    }
    .main-metric-unit { font-size: 12.5px; font-weight: 600; color: var(--muted); }

    .pills-bar { display: flex; align-items: center; gap: 5px; flex-wrap: wrap; }
    .badge-pill {
      display: inline-flex; align-items: center; gap: 3px; font-size: 11px; font-weight: 600;
      padding: 2.5px 7px; border-radius: 5px; line-height: 1.3;
    }
    .badge-pill.green { background: #ecfdf5; color: #065f46; border: 1px solid #a7f3d0; }
    .badge-pill.red { background: #fef2f2; color: #991b1b; border: 1px solid #fecaca; }
    .badge-pill.blue { background: #eff6ff; color: #1e40af; border: 1px solid #bfdbfe; }
    .badge-pill.yellow { background: #fffbeb; color: #92400e; border: 1px solid #fde68a; }
    .badge-pill.gray { background: #f8fafc; color: #475569; border: 1px solid #e2e8f0; }

    /* Right Sub Panel */
    .mod-col-sub {
      background: #f8fafc; border: 1px solid #edf2f7; border-radius: 10px;
      padding: 10px 12px; display: flex; flex-direction: column; justify-content: center; gap: 8px;
    }
    .sub-row { display: flex; flex-direction: column; gap: 3px; }
    .sub-head { display: flex; align-items: center; justify-content: space-between; font-size: 11px; color: #475569; }
    .sub-head-val { font-weight: 700; color: #0f172a; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
    .sub-progress-bar { height: 6px; background: #e2e8f0; border-radius: 999px; overflow: hidden; position: relative; }
    .sub-fill { height: 100%; border-radius: 999px; transition: width .3s ease; }
    .sub-fill.green { background: #10b981; }
    .sub-fill.blue { background: #3b82f6; }
    .sub-fill.purple { background: #8b5cf6; }

    .token-stat-box { display: flex; flex-direction: column; gap: 1px; }
    .token-stat-lbl { font-size: 11px; color: var(--muted); font-weight: 600; }
    .token-stat-val { font-size: 15px; font-weight: 800; color: #0f172a; font-family: ui-monospace, SFMono-Regular, Menlo, monospace; }
    .token-stat-sub { font-size: 10.5px; color: #94a3b8; }

    /* Footer Action */
    .mod-foot {
      display: flex; align-items: center; justify-content: space-between; gap: 10px;
      padding-top: 10px; border-top: 1px solid #f1f5f9; font-size: 11.5px; color: var(--muted);
    }
    .mod-foot-info { display: flex; align-items: center; gap: 5px; flex-wrap: wrap; }
    .mod-link {
      color: var(--blue); text-decoration: none; font-weight: 600; font-size: 12px;
      display: inline-flex; align-items: center; gap: 3px; transition: gap .15s ease;
      white-space: nowrap; margin-left: auto;
    }
    .mod-link:hover { gap: 6px; }

    /* Outlook Funnel specific in right col */
    .funnel-panel { display: flex; flex-direction: column; gap: 7px; }
    .funnel-item { display: flex; flex-direction: column; gap: 3px; }
    .funnel-item-head { display: flex; align-items: center; justify-content: space-between; font-size: 11px; }
    .funnel-item-head b { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; color: #0284c7; }
    .funnel-multi-bar { display: flex; height: 6px; border-radius: 999px; overflow: hidden; background: #e2e8f0; }
    .f-seg { height: 100%; transition: width .3s ease; }
    .f-blue { background: #0284c7; }
    .f-yellow { background: #f59e0b; }
    .f-gray { background: #cbd5e1; }
    .funnel-desc { font-size: 10px; color: var(--muted); display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
    .funnel-desc span { display: inline-flex; align-items: center; gap: 3px; }
    .f-dot { width: 5px; height: 5px; border-radius: 50%; display: inline-block; }

    /* Bottom Charts / Distribution */
    .bottom-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 14px; }
    @media (max-width: 960px) { .bottom-grid { grid-template-columns: 1fr; } }
    .chart-panel { background: #fff; border: 1px solid var(--line); border-radius: 14px; padding: 16px 18px; box-shadow: 0 1px 3px rgba(15,23,42,0.03); }
    .chart-title { font-size: 14px; font-weight: 750; margin: 0 0 2px; color: #0f172a; }
    .chart-sub { font-size: 11.5px; color: var(--muted); margin-bottom: 12px; }

    .token-dist-bar { display: flex; height: 10px; border-radius: 999px; overflow: hidden; background: #e2e8f0; margin-bottom: 12px; }
    .td-seg { height: 100%; }
    .td-gpt { background: #10a37f; }
    .td-gemini { background: #5b7cf6; }
    .td-xai { background: #0f172a; }

    .dist-table { width: 100%; border-collapse: collapse; font-size: 11px; }
    .dist-table th { text-align: left; padding: 6px 4px; color: var(--muted); border-bottom: 1px solid var(--line); font-weight: 600; font-size: 10.5px; }
    .dist-table td { padding: 6px 4px; border-bottom: 1px solid var(--line-subtle); color: #334155; }
    .dist-table tr:last-child td { border-bottom: none; }
    .provider-dot { display: inline-flex; align-items: center; gap: 5px; font-weight: 600; }
    .dot { width: 6px; height: 6px; border-radius: 50%; display: inline-block; }

    /* Trend SVG & Tooltip */
    .trend-svg-box { width: 100%; height: 140px; position: relative; }
    .trend-svg { width: 100%; height: 100%; overflow: visible; display: block; }
    .trend-col-bg { transition: fill-opacity 0.15s ease; }
    .trend-col:hover .trend-col-bg { fill-opacity: 0.08; }
    .trend-tooltip {
      position: absolute;
      pointer-events: none;
      background: rgba(15, 23, 42, 0.95);
      color: #fff;
      padding: 9px 13px;
      border-radius: 8px;
      font-size: 11px;
      line-height: 1.45;
      box-shadow: 0 10px 25px -5px rgba(0, 0, 0, 0.35), 0 8px 10px -6px rgba(0, 0, 0, 0.2);
      backdrop-filter: blur(8px);
      -webkit-backdrop-filter: blur(8px);
      border: 1px solid rgba(255, 255, 255, 0.14);
      display: none;
      z-index: 100;
      white-space: nowrap;
      transition: opacity 0.12s ease, left 0.08s ease, top 0.08s ease;
    }
    .trend-tooltip-title {
      font-weight: 700;
      font-size: 11.5px;
      margin-bottom: 6px;
      color: #f8fafc;
      border-bottom: 1px solid rgba(255, 255, 255, 0.12);
      padding-bottom: 4px;
      display: flex;
      justify-content: space-between;
      align-items: center;
      gap: 12px;
    }
    .trend-tooltip-row {
      display: flex;
      align-items: center;
      justify-content: space-between;
      gap: 16px;
      margin: 3.5px 0;
      font-size: 11px;
    }
    .trend-tooltip-label {
      display: flex;
      align-items: center;
      gap: 6px;
      color: #cbd5e1;
    }
    .trend-tooltip-dot {
      width: 7px;
      height: 7px;
      border-radius: 50%;
      display: inline-block;
    }
    .trend-tooltip-val {
      font-weight: 600;
      color: #f1f5f9;
      font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
    }
    .trend-tooltip-total {
      margin-top: 6px;
      padding-top: 5px;
      border-top: 1px dashed rgba(255, 255, 255, 0.18);
    }
  </style>
</head>
<body>
<div class="app">
  <aside class="sidebar">
    <div class="brand-row">
      <div class="brand">
        <span class="brand-logo"><svg viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2L2 7l10 5 10-5-10-5Z"/><path d="M2 17l10 5 10-5"/><path d="M2 12l10 5 10-5"/></svg></span>
        <span class="brand-text">AGENT<span class="brand-sub">-GO-</span>PROXY</span>
      </div>
      <button class="sidebar-toggle" id="sidebar-toggle" type="button" title="收起/展开侧栏">‹</button>
    </div>
    <nav>
      <a class="nav-item active" href="/dashboard"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#4f46e5" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M12 15l3.5-3.5"/><circle cx="12" cy="15" r="2" fill="#4f46e5"/><path d="M20.2 15a8.2 8.2 0 1 0-16.4 0" fill="#4f46e5" fill-opacity="0.16"/><path d="M4 19h16"/></svg></span><span class="nav-text">仪表盘</span></a>
      <a class="nav-item" href="/api-keys"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#f59e0b" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="7.5" cy="15.5" r="5.5" fill="#f59e0b" fill-opacity="0.16"/><path d="m21 2-9.6 9.6"/><path d="m15.5 7.5 3 3"/></svg></span><span class="nav-text">API Key</span></a>
      <a class="nav-item" href="/chains"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0891b2" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M9 17H7A5 5 0 0 1 7 7h2"/><path d="M15 7h2a5 5 0 1 1 0 10h-2"/><line x1="8" x2="16" y1="12" y2="12"/></svg></span><span class="nav-text">链式代理</span></a>
      <a class="nav-item" href="/routes"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#7c3aed" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><circle cx="6" cy="19" r="3" fill="#7c3aed" fill-opacity="0.16"/><path d="M9 19h8.5a3.5 3.5 0 0 0 0-7h-11a3.5 3.5 0 0 1 0-7H15"/><circle cx="18" cy="5" r="3" fill="#7c3aed" fill-opacity="0.16"/></svg></span><span class="nav-text">路由</span></a>
      <a class="nav-item" href="/openai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#10a37f"><path fill-rule="evenodd" clip-rule="evenodd" d="M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.8956zm16.0993 3.8558L12.5973 8.3829l2.02-1.1638a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.4018-.6813zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.407 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z"/></svg></span><span class="nav-text">GPT</span></a>
      <a class="nav-item" href="/xai"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="currentColor" style="color:#000"><path d="M18.244 2.25h3.308l-7.227 8.26 8.502 11.24H16.17l-5.214-6.817L4.99 21.75H1.68l7.73-8.835L1.254 2.25H8.08l4.713 6.231zm-1.161 17.52h1.833L7.084 4.126H5.117z"/></svg></span><span class="nav-text">XAI</span></a>
      <a class="nav-item" href="/gemini"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none"><defs><linearGradient id="geminiNavGrad" x1="0%" y1="0%" x2="100%" y2="100%"><stop offset="0%" stop-color="#1ba1e3"/><stop offset="45%" stop-color="#5b7cf6"/><stop offset="100%" stop-color="#9b51e0"/></linearGradient></defs><path fill="url(#geminiNavGrad)" d="M10.5 22C10.5 15.65 5.35 10.5-1 10.5C5.35 10.5 10.5 5.35 10.5-1C10.5 5.35 15.65 10.5 22 10.5C15.65 10.5 10.5 15.65 10.5 22Z" transform="matrix(0.85 0 0 0.85 2 2)"/><path fill="#5b7cf6" opacity="0.85" d="M19 8C19 5.8 17.2 4 15 4C17.2 4 19 2.2 19 0C19 2.2 20.8 4 23 4C20.8 4 19 5.8 19 8Z" transform="matrix(0.7 0 0 0.7 5.5 0.5)"/></svg></span><span class="nav-text">GEMINI</span></a>
      <a class="nav-item" href="/outlook"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#0078d4" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></span><span class="nav-text">OUTLOOK</span></a>
      <a class="nav-item" href="/herosms"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#e056fd" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="14" height="20" x="5" y="2" rx="2" ry="2"/><path d="M12 18h.01"/><path d="M9 7h6"/><path d="M9 11h6"/></svg></span><span class="nav-text">HeroSMS</span></a>
      <a class="nav-item" href="/catpool"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke-linecap="round" stroke-linejoin="round"><path d="M8 3h7l4 4v13a1 1 0 0 1-1 1H6a1 1 0 0 1-1-1V6a3 3 0 0 1 3-3Z" fill="#dbeafe" stroke="#2563eb" stroke-width="1.8"/><path d="M15 3v4h4" stroke="#2563eb" stroke-width="1.8"/><rect x="8" y="11" width="8" height="6" rx="1" fill="#ccfbf1" stroke="#0d9488" stroke-width="1.5"/><path d="M10 13h4M10 15h4" stroke="#0d9488" stroke-width="1.3"/></svg></span><span class="nav-text">CatPool</span></a>
      <a class="nav-item" href="/conversations"><span class="nav-icon"><svg viewBox="0 0 24 24" fill="none" stroke="#2563eb" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z" fill="#2563eb" fill-opacity="0.16"/><path d="M8 9h8"/><path d="M8 13h5"/></svg></span><span class="nav-text">对话日志</span></a>
    </nav>
  </aside>

  <main class="page">
    <div class="top-header">
      <div class="header-left">
        <h1 class="header-title">
          仪表盘
          <span class="header-badge">全平台资产与用量总览</span>
        </h1>
      </div>
      <div class="header-actions">
        <span class="update-time" id="update-time">更新时间：{{fmtTime .Now}}</span>
        <button class="refresh-btn" id="refresh-btn" type="button" title="重新获取数据">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 12a9 9 0 0 0-9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"/><path d="M3 3v5h5"/><path d="M3 12a9 9 0 0 0 9 9 9.75 9.75 0 0 0 6.74-2.74L21 16"/><path d="M16 21h5v-5"/></svg>
          刷新数据
        </button>
      </div>
    </div>

    <!-- 1. Top KPI Summary Grid -->
    <div class="kpi-grid">
      <div class="kpi-card">
        <div class="kpi-header">
          <span class="kpi-label">AI 账号资产池</span>
          <span class="kpi-icon indigo"><svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect x="4" y="4" width="16" height="16" rx="2"/><rect x="9" y="9" width="6" height="6"/><line x1="9" x2="9" y1="1" y2="4"/><line x1="15" x2="15" y1="1" y2="4"/><line x1="9" x2="9" y1="20" y2="23"/><line x1="15" x2="15" y1="20" y2="23"/><line x1="20" x2="23" y1="9" y2="9"/><line x1="20" x2="23" y1="14" y2="14"/><line x1="1" x2="4" y1="9" y2="9"/><line x1="1" x2="4" y1="14" y2="14"/></svg></span>
        </div>
        <div class="kpi-val" id="kpi-ai-total">{{.Summary.TotalAIAccounts}}</div>
        <div class="kpi-sub">
          <span>有效：<strong style="color:var(--green)">{{.Summary.ValidAIAccounts}}</strong></span>
          <span>·</span>
          <span>失效：<strong style="color:var(--red)">{{.Summary.InvalidAIAccounts}}</strong></span>
          <span class="kpi-tag green">{{pct .Summary.ValidAIAccounts .Summary.TotalAIAccounts}} 可用</span>
        </div>
      </div>

      <div class="kpi-card">
        <div class="kpi-header">
          <span class="kpi-label">Outlook 邮箱资产</span>
          <span class="kpi-icon blue"><svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></span>
        </div>
        <div class="kpi-val" id="kpi-outlook-total">{{.Summary.TotalOutlook}}</div>
        <div class="kpi-sub">
          <span>有效：<strong style="color:var(--green)">{{.Summary.ValidOutlook}}</strong></span>
          <span>·</span>
          <span>失效：<strong style="color:var(--red)">{{.Summary.InvalidOutlook}}</strong></span>
          <span class="kpi-tag blue">{{pct .Summary.ValidOutlook .Summary.TotalOutlook}} 有效</span>
        </div>
      </div>

      <div class="kpi-card">
        <div class="kpi-header">
          <span class="kpi-label">全站 Token 吞吐</span>
          <span class="kpi-icon emerald"><svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="22 12 18 12 15 21 9 3 6 12 2 12"/></svg></span>
        </div>
        <div class="kpi-val" id="kpi-token-total">{{fmtWan .Summary.TotalTokens}}</div>
        <div class="kpi-sub">
          <span>累计消耗：<strong>{{fmtInt .Summary.TotalTokens}}</strong></span>
          <span>·</span>
          <span>请求：<strong>{{fmtInt .Summary.TotalRequests}}</strong> 次</span>
        </div>
      </div>

      <div class="kpi-card">
        <div class="kpi-header">
          <span class="kpi-label">对话会话总数</span>
          <span class="kpi-icon purple"><svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><path d="M21 15a2 2 0 0 1-2 2H7l-4 4V5a2 2 0 0 1 2-2h14a2 2 0 0 1 2 2z"/></svg></span>
        </div>
        <div class="kpi-val" id="kpi-conv-total">{{.Summary.TotalConversations}}</div>
        <div class="kpi-sub">
          <span>已归档会话记录</span>
          <a href="/conversations" style="color:var(--blue);text-decoration:none;margin-left:auto;font-weight:600">查看明细 →</a>
        </div>
      </div>
    </div>

    <!-- 2. Four Platform Cards (GPT / XAI / GEMINI / OUTLOOK) -->
    <h2 class="module-section-title">
      <svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="#2563eb" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="7" height="9" x="3" y="3" rx="1"/><rect width="7" height="5" x="14" y="3" rx="1"/><rect width="7" height="9" x="14" y="12" rx="1"/><rect width="7" height="5" x="3" y="16" rx="1"/></svg>
      核心业务模块概览
    </h2>
    <div class="modules-grid">
      <!-- GPT Card -->
      <div class="module-card gpt">
        <div class="mod-head">
          <div class="mod-brand">
            <span class="mod-logo" style="background:#ecfdf5;color:#10a37f"><svg viewBox="0 0 24 24" fill="currentColor"><path fill-rule="evenodd" clip-rule="evenodd" d="M22.2819 9.8211a5.9847 5.9847 0 0 0-.5157-4.9108 6.0462 6.0462 0 0 0-6.5098-2.9A6.0651 6.0651 0 0 0 4.9807 4.1818a5.9847 5.9847 0 0 0-3.9977 2.9 6.0462 6.0462 0 0 0 .7427 7.0966 5.98 5.98 0 0 0 .511 4.9107 6.051 6.051 0 0 0 6.5146 2.9001A5.9847 5.9847 0 0 0 13.2599 24a6.0557 6.0557 0 0 0 5.7718-4.2058 5.9894 5.9894 0 0 0 3.9977-2.9001 6.0557 6.0557 0 0 0-.7475-7.0729zm-9.022 12.6081a4.4755 4.4755 0 0 1-2.8764-1.0408l.1419-.0804 4.7783-2.7582a.7948.7948 0 0 0 .3927-.6813v-6.7369l2.02 1.1686a.071.071 0 0 1 .038.052v5.5826a4.504 4.504 0 0 1-4.4945 4.4944zm-9.6607-4.1254a4.4708 4.4708 0 0 1-.5346-3.0137l.142.0852 4.783 2.7582a.7712.7712 0 0 0 .7806 0l5.8428-3.3685v2.3324a.0804.0804 0 0 1-.0332.0615L9.74 19.9502a4.4992 4.4992 0 0 1-6.1408-1.6464zM2.3408 7.8956a4.485 4.485 0 0 1 2.3655-1.9728V11.6a.7664.7664 0 0 0 .3879.6765l5.8144 3.3543-2.0201 1.1685a.0757.0757 0 0 1-.071 0l-4.8303-2.7865A4.504 4.504 0 0 1 2.3408 7.8956zm16.0993 3.8558L12.5973 8.3829l2.02-1.1638a.0757.0757 0 0 1 .071 0l4.8303 2.7913a4.4944 4.4944 0 0 1-.6765 8.1042v-5.6772a.79.79 0 0 0-.4018-.6813zm2.0107-3.0231l-.142-.0852-4.7735-2.7818a.7759.7759 0 0 0-.7854 0L9.407 9.2297V6.8974a.0662.0662 0 0 1 .0284-.0615l4.8303-2.7866a4.4992 4.4992 0 0 1 6.6802 4.66zM8.3065 12.863l-2.02-1.1638a.0804.0804 0 0 1-.038-.0567V6.0742a4.4992 4.4992 0 0 1 7.3757-3.4537l-.142.0805L8.704 5.459a.7948.7948 0 0 0-.3927.6813zm1.0976-2.3654l2.602-1.4998 2.6069 1.4998v2.9994l-2.5974 1.4997-2.6067-1.4997Z"/></svg></span>
            <div>
              <div class="mod-title">GPT (OpenAI) 账号体系</div>
              <div class="mod-sub">Codex / ChatGPT 账号池与额度调度</div>
            </div>
          </div>
          <span class="mod-badge ok"><span class="dot"></span>有效率 {{pct .GPT.Valid .GPT.Total}}</span>
        </div>

        <div class="mod-body">
          <div class="mod-col-main">
            <div class="main-metric-box">
              <span class="main-metric-lbl">总账号资产</span>
              <div class="main-metric-val">
                {{.GPT.Total}}
                <span class="main-metric-unit">个账号</span>
              </div>
            </div>
            <div class="pills-bar">
              <span class="badge-pill green"><b>{{.GPT.Valid}}</b> 有效可用</span>
              {{if gt .GPT.Invalid 0}}
              <span class="badge-pill red"><b>{{.GPT.Invalid}}</b> 异常失效</span>
              {{else}}
              <span class="badge-pill gray">0 失效</span>
              {{end}}
              <span class="badge-pill blue"><b>{{.GPT.Enabled}}</b> 启用中</span>
            </div>
          </div>

          <div class="mod-col-sub">
            <div class="token-stat-box">
              <span class="token-stat-lbl">累计 Token 消耗</span>
              <div class="token-stat-val">{{fmtWan .GPT.TotalTokens}}</div>
              <div class="token-stat-sub">共 {{fmtInt .GPT.Requests}} 次调用</div>
            </div>
            <div class="sub-row">
              <div class="sub-head">
                <span>额度平均使用率</span>
                <span class="sub-head-val">{{pctFloat .GPT.AvgQuotaUsed}}</span>
              </div>
              <div class="sub-progress-bar">
                <div class="sub-fill green" style="width:{{.GPT.AvgQuotaUsed}}%"></div>
              </div>
            </div>
          </div>
        </div>

        <div class="mod-foot">
          <div class="mod-foot-info">
            <span style="font-weight:600">套餐分布:</span>
            {{range $plan, $cnt := .GPT.Plans}}
            <span class="badge-pill gray">{{$plan}}: <b>{{$cnt}}</b></span>
            {{else}}
            <span class="badge-pill gray">Free: <b>{{.GPT.Total}}</b></span>
            {{end}}
          </div>
          <a class="mod-link" href="/openai">进入 GPT 账号管理 →</a>
        </div>
      </div>

      <!-- XAI Card -->
      <div class="module-card xai">
        <div class="mod-head">
          <div class="mod-brand">
            <span class="mod-logo" style="background:#f1f5f9;color:#000"><svg viewBox="0 0 24 24" width="18" height="18" fill="currentColor"><path d="M18.244 2.25h3.308l-7.227 8.26 8.502 11.24H16.17l-5.214-6.817L4.99 21.75H1.68l7.73-8.835L1.254 2.25H8.08l4.713 6.231zm-1.161 17.52h1.833L7.084 4.126H5.117z"/></svg></span>
            <div>
              <div class="mod-title">XAI (Grok) 账号体系</div>
              <div class="mod-sub">Grok 独立账号池与状态监控</div>
            </div>
          </div>
          <span class="mod-badge ok"><span class="dot"></span>启用率 {{pct .XAI.Enabled .XAI.Total}}</span>
        </div>

        <div class="mod-body">
          <div class="mod-col-main">
            <div class="main-metric-box">
              <span class="main-metric-lbl">总账号资产</span>
              <div class="main-metric-val">
                {{.XAI.Total}}
                <span class="main-metric-unit">个账号</span>
              </div>
            </div>
            <div class="pills-bar">
              <span class="badge-pill green"><b>{{.XAI.Enabled}}</b> 启用可用</span>
              {{if gt .XAI.Disabled 0}}
              <span class="badge-pill gray"><b>{{.XAI.Disabled}}</b> 已停用</span>
              {{end}}
              {{if gt .XAI.Degraded 0}}
              <span class="badge-pill yellow"><b>{{.XAI.Degraded}}</b> 降级账号</span>
              {{else}}
              <span class="badge-pill gray">0 降级</span>
              {{end}}
            </div>
          </div>

          <div class="mod-col-sub">
            <div class="token-stat-box">
              <span class="token-stat-lbl">累计 Token 消耗</span>
              <div class="token-stat-val">{{fmtWan .XAI.TotalTokens}}</div>
              <div class="token-stat-sub">共 {{fmtInt .XAI.Requests}} 次调用</div>
            </div>
            <div class="sub-row">
              <div class="sub-head">
                <span>额度平均使用率</span>
                <span class="sub-head-val">{{pctFloat .XAI.AvgQuotaUsed}}</span>
              </div>
              <div class="sub-progress-bar">
                <div class="sub-fill blue" style="width:{{.XAI.AvgQuotaUsed}}%"></div>
              </div>
            </div>
          </div>
        </div>

        <div class="mod-foot">
          <div class="mod-foot-info">
            <span style="font-weight:600">服务状态:</span>
            <span class="badge-pill green">正常可用: <b>{{.XAI.Enabled}}</b></span>
            {{if gt .XAI.Degraded 0}}
            <span class="badge-pill yellow">降级: <b>{{.XAI.Degraded}}</b></span>
            {{end}}
          </div>
          <a class="mod-link" href="/xai">进入 XAI 账号管理 →</a>
        </div>
      </div>

      <!-- GEMINI Card -->
      <div class="module-card gemini">
        <div class="mod-head">
          <div class="mod-brand">
            <span class="mod-logo" style="background:#eff6ff"><svg viewBox="0 0 24 24" width="20" height="20" fill="none"><defs><linearGradient id="gmnCardGrad" x1="0%" y1="0%" x2="100%" y2="100%"><stop offset="0%" stop-color="#1ba1e3"/><stop offset="45%" stop-color="#5b7cf6"/><stop offset="100%" stop-color="#9b51e0"/></linearGradient></defs><path fill="url(#gmnCardGrad)" d="M10.5 22C10.5 15.65 5.35 10.5-1 10.5C5.35 10.5 10.5 5.35 10.5-1C10.5 5.35 15.65 10.5 22 10.5C15.65 10.5 10.5 15.65 10.5 22Z" transform="matrix(0.85 0 0 0.85 2 2)"/><path fill="#5b7cf6" opacity="0.85" d="M19 8C19 5.8 17.2 4 15 4C17.2 4 19 2.2 19 0C19 2.2 20.8 4 23 4C20.8 4 19 5.8 19 8Z" transform="matrix(0.7 0 0 0.7 5.5 0.5)"/></svg></span>
            <div>
              <div class="mod-title">GEMINI 账号体系</div>
              <div class="mod-sub">Antigravity / Google 官方直连通道</div>
            </div>
          </div>
          <span class="mod-badge ok"><span class="dot"></span>有效率 {{pct .Gemini.Valid .Gemini.Total}}</span>
        </div>

        <div class="mod-body">
          <div class="mod-col-main">
            <div class="main-metric-box">
              <span class="main-metric-lbl">总账号资产</span>
              <div class="main-metric-val">
                {{.Gemini.Total}}
                <span class="main-metric-unit">个账号</span>
              </div>
            </div>
            <div class="pills-bar">
              <span class="badge-pill green"><b>{{.Gemini.Valid}}</b> 有效可用</span>
              {{if gt .Gemini.Invalid 0}}
              <span class="badge-pill red"><b>{{.Gemini.Invalid}}</b> 异常失效</span>
              {{else}}
              <span class="badge-pill gray">0 失效</span>
              {{end}}
              <span class="badge-pill blue"><b>{{.Gemini.Enabled}}</b> 启用中</span>
            </div>
          </div>

          <div class="mod-col-sub">
            <div class="token-stat-box">
              <span class="token-stat-lbl">累计 Token 消耗</span>
              <div class="token-stat-val">{{fmtWan .Gemini.TotalTokens}}</div>
              <div class="token-stat-sub">共 {{fmtInt .Gemini.Requests}} 次调用</div>
            </div>
            <div class="sub-row">
              <div class="sub-head">
                <span>账号健康度</span>
                <span class="sub-head-val" style="color:var(--green)">100% 正常</span>
              </div>
              <div class="sub-progress-bar">
                <div class="sub-fill purple" style="width:100%"></div>
              </div>
            </div>
          </div>
        </div>

        <div class="mod-foot">
          <div class="mod-foot-info">
            <span style="font-weight:600">认证模式:</span>
            {{range $m, $cnt := .Gemini.Modes}}
            <span class="badge-pill blue">{{$m}}: <b>{{$cnt}}</b></span>
            {{else}}
            <span class="badge-pill blue">Consumer: <b>{{.Gemini.Total}}</b></span>
            {{end}}
          </div>
          <a class="mod-link" href="/gemini">进入 GEMINI 账号管理 →</a>
        </div>
      </div>

      <!-- OUTLOOK Card -->
      <div class="module-card outlook">
        <div class="mod-head">
          <div class="mod-brand">
            <span class="mod-logo" style="background:#e0f2fe;color:#0078d4"><svg viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><rect width="20" height="16" x="2" y="4" rx="2"/><path d="m22 7-8.97 5.7a1.94 1.94 0 0 1-2.06 0L2 7"/></svg></span>
            <div>
              <div class="mod-title">OUTLOOK 邮箱与注册转化</div>
              <div class="mod-sub">账号自动化注册基座与邮箱池</div>
            </div>
          </div>
          <span class="mod-badge ok"><span class="dot"></span>Token有效 {{pct .Outlook.Valid .Outlook.Total}}</span>
        </div>

        <div class="mod-body">
          <div class="mod-col-main">
            <div class="main-metric-box">
              <span class="main-metric-lbl">总邮箱资产</span>
              <div class="main-metric-val">
                {{.Outlook.Total}}
                <span class="main-metric-unit">个邮箱</span>
              </div>
            </div>
            <div class="pills-bar">
              <span class="badge-pill green"><b>{{.Outlook.Valid}}</b> Token 有效</span>
              {{if gt .Outlook.Invalid 0}}
              <span class="badge-pill red"><b>{{.Outlook.Invalid}}</b> 已失效</span>
              {{else}}
              <span class="badge-pill gray">0 失效</span>
              {{end}}
              <span class="badge-pill gray" style="font-family:ui-monospace,monospace">IMAP:{{index .Outlook.Protocols "imap"}} Graph:{{index .Outlook.Protocols "graph"}}</span>
            </div>
          </div>

          <div class="mod-col-sub">
            <div class="funnel-panel">
              <div class="funnel-item">
                <div class="funnel-item-head">
                  <span style="font-weight:650;color:#334155">ChatGPT 注册转化</span>
                  <b>{{pct .Outlook.GPTFunnel.TotalRegistered .Outlook.Total}}</b>
                </div>
                <div class="funnel-multi-bar">
                  <div class="f-seg f-blue" style="width:{{pct .Outlook.GPTFunnel.LoggedIn .Outlook.Total}}" title="已登录: {{.Outlook.GPTFunnel.LoggedIn}}"></div>
                  <div class="f-seg f-yellow" style="width:{{pct .Outlook.GPTFunnel.PendingLogin .Outlook.Total}}" title="待登录: {{.Outlook.GPTFunnel.PendingLogin}}"></div>
                  <div class="f-seg f-gray" style="width:{{pct .Outlook.GPTFunnel.Unregistered .Outlook.Total}}" title="未注册: {{.Outlook.GPTFunnel.Unregistered}}"></div>
                </div>
                <div class="funnel-desc">
                  <span><span class="f-dot" style="background:#0284c7"></span>已登录 {{.Outlook.GPTFunnel.LoggedIn}}</span>
                  <span><span class="f-dot" style="background:#f59e0b"></span>待登录 {{.Outlook.GPTFunnel.PendingLogin}}</span>
                  <span><span class="f-dot" style="background:#94a3b8"></span>未注册 {{.Outlook.GPTFunnel.Unregistered}}</span>
                </div>
              </div>

              <div class="funnel-item" style="margin-top:2px">
                <div class="funnel-item-head">
                  <span style="font-weight:650;color:#334155">Grok 注册转化</span>
                  <b style="color:var(--green)">{{pct .Outlook.GrokFunnel.TotalRegistered .Outlook.Total}}</b>
                </div>
                <div class="funnel-multi-bar">
                  <div class="f-seg f-blue" style="width:{{pct .Outlook.GrokFunnel.LoggedIn .Outlook.Total}}" title="已登录: {{.Outlook.GrokFunnel.LoggedIn}}"></div>
                  <div class="f-seg f-yellow" style="width:{{pct .Outlook.GrokFunnel.PendingLogin .Outlook.Total}}" title="待登录: {{.Outlook.GrokFunnel.PendingLogin}}"></div>
                  <div class="f-seg f-gray" style="width:{{pct .Outlook.GrokFunnel.Unregistered .Outlook.Total}}" title="未注册: {{.Outlook.GrokFunnel.Unregistered}}"></div>
                </div>
                <div class="funnel-desc">
                  <span><span class="f-dot" style="background:#0284c7"></span>已登录 {{.Outlook.GrokFunnel.LoggedIn}}</span>
                  <span><span class="f-dot" style="background:#94a3b8"></span>未注册 {{.Outlook.GrokFunnel.Unregistered}}</span>
                </div>
              </div>
            </div>
          </div>
        </div>

        <div class="mod-foot">
          <div class="mod-foot-info">
            <span>支持免登录刷新 Token 与验证码自动化抓取</span>
          </div>
          <a class="mod-link" href="/outlook">进入 OUTLOOK 邮箱管理 →</a>
        </div>
      </div>
    </div>

    <!-- 3. Bottom Row: Token Distribution & 7-day Trend -->
    <div class="bottom-grid">
      <!-- Token Share by Provider -->
      <div class="chart-panel">
        <h3 class="chart-title">各平台 Token 吞吐份额</h3>
        <div class="chart-sub">全平台模型调用与消耗分布对比</div>
        <div class="token-dist-bar">
          <div class="td-seg td-gpt" style="width:{{pct .GPT.TotalTokens .Summary.TotalTokens}}" title="GPT: {{fmtWan .GPT.TotalTokens}}"></div>
          <div class="td-seg td-gemini" style="width:{{pct .Gemini.TotalTokens .Summary.TotalTokens}}" title="Gemini: {{fmtWan .Gemini.TotalTokens}}"></div>
          <div class="td-seg td-xai" style="width:{{pct .XAI.TotalTokens .Summary.TotalTokens}}" title="XAI: {{fmtWan .XAI.TotalTokens}}"></div>
        </div>
        <table class="dist-table">
          <thead>
            <tr>
              <th>平台 / Provider</th>
              <th>总消耗</th>
              <th>占比</th>
              <th>输入 / 输出</th>
              <th>调用次数</th>
            </tr>
          </thead>
          <tbody>
            <tr>
              <td><span class="provider-dot"><span class="dot" style="background:#10a37f"></span>GPT (Codex)</span></td>
              <td><strong>{{fmtWan .GPT.TotalTokens}}</strong></td>
              <td>{{pct .GPT.TotalTokens .Summary.TotalTokens}}</td>
              <td>{{fmtWan .GPT.InputTokens}} / {{fmtWan .GPT.OutputTokens}}</td>
              <td>{{fmtInt .GPT.Requests}} 次</td>
            </tr>
            <tr>
              <td><span class="provider-dot"><span class="dot" style="background:#5b7cf6"></span>GEMINI</span></td>
              <td><strong>{{fmtWan .Gemini.TotalTokens}}</strong></td>
              <td>{{pct .Gemini.TotalTokens .Summary.TotalTokens}}</td>
              <td>{{fmtWan .Gemini.InputTokens}} / {{fmtWan .Gemini.OutputTokens}}</td>
              <td>{{fmtInt .Gemini.Requests}} 次</td>
            </tr>
            <tr>
              <td><span class="provider-dot"><span class="dot" style="background:#0f172a"></span>XAI (Grok)</span></td>
              <td><strong>{{fmtWan .XAI.TotalTokens}}</strong></td>
              <td>{{pct .XAI.TotalTokens .Summary.TotalTokens}}</td>
              <td>{{fmtWan .XAI.InputTokens}} / {{fmtWan .XAI.OutputTokens}}</td>
              <td>{{fmtInt .XAI.Requests}} 次</td>
            </tr>
          </tbody>
        </table>
      </div>

      <!-- 7-day Trend Chart -->
      <div class="chart-panel">
        <div style="display:flex;justify-content:space-between;align-items:flex-start;margin-bottom:6px;">
          <div>
            <h3 class="chart-title">近 7 日 Token 消耗走势</h3>
            <div class="chart-sub" style="margin-bottom:0;">按日统计各平台 Token 吞吐变化曲线</div>
          </div>
          <div style="display:flex;gap:12px;font-size:11px;color:var(--muted);align-items:center;padding-top:2px;">
            <span class="provider-dot"><span class="dot" style="background:#10a37f"></span>GPT</span>
            <span class="provider-dot"><span class="dot" style="background:#5b7cf6"></span>Gemini</span>
            <span class="provider-dot"><span class="dot" style="background:#0f172a"></span>XAI</span>
          </div>
        </div>
        <div class="trend-svg-box" id="trend-box">
          <svg class="trend-svg" id="trend-svg" viewBox="0 0 500 160">
            <!-- 由前端动态生成精美柱状趋势图 -->
          </svg>
          <div class="trend-tooltip" id="trend-tooltip"></div>
        </div>
      </div>
    </div>
  </main>
</div>

<script>
// 侧边栏折叠记忆
const appEl = document.querySelector('.app');
if (localStorage.getItem('sidebarCollapsed') === '1') appEl.classList.add('sidebar-collapsed');
document.getElementById('sidebar-toggle')?.addEventListener('click', () => {
  appEl.classList.toggle('sidebar-collapsed');
  localStorage.setItem('sidebarCollapsed', appEl.classList.contains('sidebar-collapsed') ? '1' : '0');
});

// 趋势数据
const trendData = {{.TokenTrend}} || [];

function formatTokensWan(v) {
  if (!v || v <= 0) return '0 万';
  const wan = v / 10000;
  if (wan >= 10000) {
    const yi = (v / 100000000).toFixed(2);
    return wan.toFixed(1) + ' 万 (' + yi + ' 亿)';
  }
  if (wan < 0.1) {
    return wan.toFixed(2) + ' 万';
  }
  return wan.toFixed(1) + ' 万';
}

function renderTrendChart(data) {
  const box = document.getElementById('trend-box');
  const svg = document.getElementById('trend-svg');
  const tooltip = document.getElementById('trend-tooltip');
  if (!svg || !box) return;
  if (!data || !data.length) {
    svg.innerHTML = '<text x="250" y="80" text-anchor="middle" fill="#94a3b8" font-size="13">近 7 天暂无调用数据</text>';
    return;
  }
  const W = 500, H = 160, padL = 40, padR = 20, padT = 20, padB = 30;
  const chartW = W - padL - padR, chartH = H - padT - padB;
  let maxV = Math.max(...data.map(d => d.total_tokens || 0), 1000);

  // 坐标轴网格线
  let lines = '';
  for (let i = 0; i <= 3; i++) {
    const y = padT + chartH * (i / 3);
    const val = Math.round(maxV * (1 - i / 3));
    const label = val >= 1000000 ? (val/1000000).toFixed(1)+'M' : (val >= 1000 ? (val/1000).toFixed(0)+'K' : val);
    lines += '<line x1="'+padL+'" y1="'+y+'" x2="'+(W-padR)+'" y2="'+y+'" stroke="#f1f5f9" stroke-width="1"/>' +
             '<text x="'+(padL-6)+'" y="'+(y+4)+'" text-anchor="end" fill="#94a3b8" font-size="10">'+label+'</text>';
  }

  const n = data.length;
  const slotW = chartW / n;
  const colW = Math.min(36, slotW * 0.55);
  let defs = '<defs>';
  let bars = '';

  data.forEach((d, i) => {
    const cx = padL + slotW * (i + 0.5);
    const total = d.total_tokens || 0;
    const barH = (total / maxV) * chartH;
    const y = padT + (chartH - barH);
    const x = cx - colW / 2;
    const clipId = 'trend-clip-' + i;

    defs += '<clipPath id="'+clipId+'"><rect x="'+x+'" y="'+y+'" width="'+colW+'" height="'+Math.max(2, barH)+'" rx="4"/></clipPath>';

    // 背景感应块 (悬浮感应区更宽，用户体验更灵敏)
    let colContent = '<rect class="trend-col-bg" x="'+(cx - slotW*0.48)+'" y="'+padT+'" width="'+(slotW*0.96)+'" height="'+chartH+'" rx="4" fill="#64748b" fill-opacity="0"/>';

    if (total === 0) {
      colContent += '<rect x="'+x+'" y="'+(padT + chartH - 2)+'" width="'+colW+'" height="2" rx="1" fill="#e2e8f0"/>';
    } else {
      const gptTokens = d.gpt_tokens || 0;
      const gmnTokens = d.gemini_tokens || 0;
      const xaiTokens = d.xai_tokens || 0;

      const gptH = barH * (gptTokens / total);
      const gmnH = barH * (gmnTokens / total);
      const xaiH = barH * (xaiTokens / total);

      // 从下到上堆叠：GPT (绿 #10a37f) -> Gemini (蓝 #5b7cf6) -> XAI (深黑 #0f172a)
      const gptY = y + barH - gptH;
      const gmnY = gptY - gmnH;
      const xaiY = y;

      colContent += '<g clip-path="url(#'+clipId+')">';
      if (gptH > 0) {
        colContent += '<rect x="'+x+'" y="'+gptY+'" width="'+colW+'" height="'+gptH+'" fill="#10a37f"/>';
      }
      if (gmnH > 0) {
        colContent += '<rect x="'+x+'" y="'+gmnY+'" width="'+colW+'" height="'+gmnH+'" fill="#5b7cf6"/>';
      }
      if (xaiH > 0) {
        colContent += '<rect x="'+x+'" y="'+xaiY+'" width="'+colW+'" height="'+xaiH+'" fill="#0f172a"/>';
      }
      colContent += '</g>';
    }

    // X 轴日期文本
    colContent += '<text x="'+cx+'" y="'+(H-10)+'" text-anchor="middle" fill="#64748b" font-size="10">'+(d.date.slice(5))+'</text>';

    bars += '<g class="trend-col" data-index="'+i+'" style="cursor:pointer">' + colContent + '</g>';
  });

  defs += '</defs>';
  svg.innerHTML = defs + lines + bars;

  // 绑定悬浮 Tooltip 事件
  if (!tooltip) return;
  const colElements = svg.querySelectorAll('.trend-col');
  colElements.forEach(col => {
    col.addEventListener('mouseenter', () => {
      const idx = parseInt(col.getAttribute('data-index'), 10);
      const d = data[idx];
      if (!d) return;

      const cx = padL + slotW * (idx + 0.5);
      const total = d.total_tokens || 0;
      const barH = (total / maxV) * chartH;
      const topY = total > 0 ? (padT + chartH - barH) : (padT + chartH);

      tooltip.innerHTML =
        '<div class="trend-tooltip-title">' +
          '<span>' + d.date + '</span>' +
          '<span style="font-size:10.5px;color:#94a3b8;font-weight:normal;">' + (d.requests || 0) + ' 次调用</span>' +
        '</div>' +
        '<div class="trend-tooltip-row">' +
          '<span class="trend-tooltip-label"><span class="trend-tooltip-dot" style="background:#10a37f"></span>GPT (Codex)</span>' +
          '<span class="trend-tooltip-val">' + formatTokensWan(d.gpt_tokens || 0) + '</span>' +
        '</div>' +
        '<div class="trend-tooltip-row">' +
          '<span class="trend-tooltip-label"><span class="trend-tooltip-dot" style="background:#5b7cf6"></span>GEMINI</span>' +
          '<span class="trend-tooltip-val">' + formatTokensWan(d.gemini_tokens || 0) + '</span>' +
        '</div>' +
        '<div class="trend-tooltip-row">' +
          '<span class="trend-tooltip-label"><span class="trend-tooltip-dot" style="background:#94a3b8"></span>XAI (Grok)</span>' +
          '<span class="trend-tooltip-val">' + formatTokensWan(d.xai_tokens || 0) + '</span>' +
        '</div>' +
        '<div class="trend-tooltip-row trend-tooltip-total">' +
          '<span class="trend-tooltip-label" style="color:#f8fafc;font-weight:700;">总 Token 消耗</span>' +
          '<span class="trend-tooltip-val" style="color:#38bdf8;font-size:12px;font-weight:700;">' + formatTokensWan(total) + '</span>' +
        '</div>';

      tooltip.style.display = 'block';

      const boxRect = box.getBoundingClientRect();
      const svgRect = svg.getBoundingClientRect();
      const pixelX = (cx / W) * svgRect.width + (svgRect.left - boxRect.left);
      const pixelY = (topY / H) * svgRect.height + (svgRect.top - boxRect.top);

      const tipW = tooltip.offsetWidth;
      const tipH = tooltip.offsetHeight;

      let left = pixelX - tipW / 2;
      if (left < 4) left = 4;
      if (left + tipW > boxRect.width - 4) left = boxRect.width - tipW - 4;

      let top = pixelY - tipH - 8;
      if (top < 0) {
        top = pixelY + 12;
      }

      tooltip.style.left = left + 'px';
      tooltip.style.top = top + 'px';
    });

    col.addEventListener('mouseleave', () => {
      tooltip.style.display = 'none';
    });
  });

  box.addEventListener('mouseleave', () => {
    tooltip.style.display = 'none';
  });
}

renderTrendChart(trendData);

// 刷新逻辑
const refreshBtn = document.getElementById('refresh-btn');
async function reloadData() {
  if (!refreshBtn) return;
  refreshBtn.classList.add('loading');
  try {
    const rsp = await fetch('/api/overview', {cache: 'no-store'});
    if (rsp.ok) {
      location.reload();
    }
  } catch(e) {}
  finally {
    refreshBtn.classList.remove('loading');
  }
}
refreshBtn?.addEventListener('click', reloadData);

// 每 15 秒轻量自动轮询
setInterval(() => {
  fetch('/api/overview', {cache: 'no-store'}).catch(() => {});
}, 15000);
</script>
</body>
</html>`

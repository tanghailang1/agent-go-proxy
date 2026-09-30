package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
)

// Outlook Web 邮件 REST(consumer)。鉴权头复刻真实浏览器:
// Authorization: MSAuth1.0 usertoken="<access_token>", type="MSACT" + x-anchormailbox。
const outlookMailAPIBase = "https://outlook.live.com/api/beta"

// 允许的文件夹白名单(拼进 URL path,避免注入)。key=前端值,value=well-known folder。
var outlookMailFolders = map[string]bool{
	"inbox": true, "sentitems": true, "drafts": true,
	"deleteditems": true, "junkemail": true, "archive": true,
}

func outlookMailAuthHeader(accessToken string) string {
	return `MSAuth1.0 usertoken="` + accessToken + `", type="MSACT"`
}

func (p *proxyServer) outlookMailClient() *http.Client {
	return &http.Client{Transport: p.proxiedTransport, Timeout: 30 * time.Second}
}

// outlookMailGet 发一个带鉴权头的 GET,返回解析后的 JSON、HTTP 状态码。
func outlookMailGet(ctx context.Context, client *http.Client, rawURL, accessToken, anchor, prefer string) (map[string]any, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", outlookMailAuthHeader(accessToken))
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", "https://outlook.live.com")
	req.Header.Set("Referer", "https://outlook.live.com/mail/0/")
	if anchor != "" {
		req.Header.Set("x-anchormailbox", anchor)
	}
	if prefer != "" {
		req.Header.Set("Prefer", prefer)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	if resp.StatusCode != http.StatusOK {
		return out, resp.StatusCode, fmt.Errorf("Outlook 邮件接口返回 %d: %s", resp.StatusCode, truncate(string(body), 300))
	}
	return out, resp.StatusCode, nil
}

// outlookServiceSvcURL 是 OWA 原生的邮件动作端点。**发信必须走这条,不能走 /api/beta/me/sendmail**:
// 后者对我们这套 token(scope MBI_SSL)只有读权限,任何写操作(sendmail / 建草稿 / 标记已读)一律
// 403 ErrorAccessDenied——已实测全部账号一致,与账号无关。service.svc 是浏览器 OWA 自己发信用的端点,
// 同一个 token 打过去就能成功,且不需要抓包脚本里那些页面态头(x-owa-sessionid / x-client-version / prefer)。
const outlookServiceSvcSend = "https://outlook.live.com/owa/service.svc?action=CreateItem&app=Mail"

// outlookMailSendOWA 通过 OWA service.svc 发信。协议特点:请求 JSON 塞在 x-owa-urlpostdata 头里
// (URL 编码)、body 为空;响应恒 HTTP 200,真正结果在 body 的 ResponseCode(成功=NoError)。
// token 失效时才回 401(交给上层刷新重试)。
func outlookMailSendOWA(ctx context.Context, client *http.Client, accessToken, anchor string, urlPostData string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, outlookServiceSvcSend, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", outlookMailAuthHeader(accessToken))
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Origin", "https://outlook.live.com")
	req.Header.Set("Referer", "https://outlook.live.com/mail/0/")
	req.Header.Set("action", "CreateItem")
	req.Header.Set("x-owa-actionsource", "CreateItem")
	req.Header.Set("x-owa-urlpostdata", urlPostData)
	if anchor != "" {
		req.Header.Set("x-anchormailbox", anchor)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusUnauthorized {
		return resp.StatusCode, fmt.Errorf("发信接口返回 401")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("Outlook 发信接口返回 %d: %s", resp.StatusCode, truncate(string(body), 300))
	}
	// **必须拿到 ResponseCode=NoError 才算真发出去**,不能只看 HTTP 2xx。
	// 实测新注册未验证账号(signup_captured)外发会被微软静默拦截:CreateItem 返回
	// 204 空 body、邮件不进「已发送」、收件人收不到,但 HTTP 是 2xx。老逻辑把这种当成功,
	// 页面就报「已发送」误导人。正常成功是 200 + ResponseMessages 里带 NoError。
	code := owaResponseCode(body)
	if code == "NoError" {
		return resp.StatusCode, nil
	}
	if code != "" {
		return resp.StatusCode, fmt.Errorf("Outlook 发信被拒: %s", code)
	}
	return resp.StatusCode, fmt.Errorf("发送未被确认(HTTP %d,无 NoError 回执):该账号可能被微软限制外发(常见于新注册未验证账号),请先在网页版正常发一封验证", resp.StatusCode)
}

// owaResponseCode 从 service.svc 响应里挖出 ResponseCode(可能在 Body 顶层或 ResponseMessages.Items 里)。
func owaResponseCode(body []byte) string {
	var parsed struct {
		Body struct {
			ResponseCode     string `json:"ResponseCode"`
			ResponseMessages struct {
				Items []struct {
					ResponseCode string `json:"ResponseCode"`
				} `json:"Items"`
			} `json:"ResponseMessages"`
		} `json:"Body"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return ""
	}
	if parsed.Body.ResponseCode != "" {
		return parsed.Body.ResponseCode
	}
	for _, item := range parsed.Body.ResponseMessages.Items {
		if item.ResponseCode != "" {
			return item.ResponseCode
		}
	}
	return ""
}

// outlookMailFetch 取该账号的 access_token 调邮件接口;遇 401(token 过期)自动刷新一次再重试。
func (p *proxyServer) outlookMailFetch(ctx context.Context, id int64, buildURL func() string, prefer string) (map[string]any, error) {
	token, email, err := p.store.GetOutlookAccessToken(ctx, id)
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, errors.New("该账号还没有 access token(尚未登录),无法查询邮件")
	}
	client := p.outlookMailClient()
	data, status, err := outlookMailGet(ctx, client, buildURL(), token, email, prefer)
	if status == http.StatusUnauthorized {
		// token 过期:用 cookie 静默刷新一次,拿到新 token 再试。
		if _, rerr := p.refreshOutlookToken(ctx, id); rerr == nil {
			if token, email, err = p.store.GetOutlookAccessToken(ctx, id); err == nil && token != "" {
				data, _, err = outlookMailGet(ctx, client, buildURL(), token, email, prefer)
			}
		} else {
			return nil, fmt.Errorf("access token 已失效且自动刷新失败(%v),请手动点「刷新 Token」或重新登录", rerr)
		}
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// ---- 发信 ----

// outlookSendInput 是两个发信接口共用的入参。
//
//	Token 只有无状态接口 POST /api/outlook/mail/send 会用:外部脚本自己拿着 token 发信,
//	代理不查库。留空且给了 Email 时回落到「按邮箱查库取 token」,这样两种用法一个接口都能覆盖。
type outlookSendInput struct {
	To       string `json:"to"`
	Subject  string `json:"subject"`
	Body     string `json:"body"`
	BodyType string `json:"body_type"` // text(默认) / html
	Token    string `json:"token"`
	Email    string `json:"email"` // 发送方邮箱:作为 x-anchormailbox,也用于 token 留空时查库
}

// outlookRecipientSplit 拆多个收件人:逗号 / 分号 / 空白都认。
var outlookRecipientSplit = regexp.MustCompile(`[,;\s]+`)

// buildOutlookSendPayload 拼 OWA service.svc CreateItem 的 x-owa-urlpostdata 值(URL 编码后的 JSON),
// 并返回解析出的收件人列表(用于回执)。正文默认按纯文本发:UI 里是个 textarea,当 HTML 发会把换行
// 吃掉、还要额外转义。MessageDisposition=SendAndSaveCopy 即「发送并存到已发送」。
func buildOutlookSendPayload(in outlookSendInput) (string, []string, error) {
	recipients := make([]map[string]any, 0, 4)
	addresses := make([]string, 0, 4)
	for _, addr := range outlookRecipientSplit.Split(strings.TrimSpace(in.To), -1) {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			continue
		}
		if !strings.Contains(addr, "@") {
			return "", nil, fmt.Errorf("收件人地址不合法: %s", addr)
		}
		addresses = append(addresses, addr)
		recipients = append(recipients, map[string]any{
			"__type": "EmailAddressWrapper:#Exchange", "EmailAddress": addr, "Name": addr,
			"MailboxType": "OneOff", "RoutingType": "SMTP",
		})
	}
	if len(recipients) == 0 {
		return "", nil, errors.New("请填写收件人")
	}
	bodyType := "Text"
	if strings.EqualFold(strings.TrimSpace(in.BodyType), "html") {
		bodyType = "HTML"
	}
	message := map[string]any{
		"__type":       "Message:#Exchange",
		"Subject":      in.Subject,
		"Body":         map[string]any{"__type": "BodyContentType:#Exchange", "BodyType": bodyType, "Value": in.Body},
		"ToRecipients": recipients,
	}
	payload := map[string]any{
		"__type": "CreateItemJsonRequest:#Exchange",
		"Header": map[string]any{"__type": "JsonRequestHeaders:#Exchange", "RequestServerVersion": "V2018_01_08"},
		"Body": map[string]any{
			"__type":             "CreateItemRequest:#Exchange",
			"MessageDisposition": "SendAndSaveCopy",
			"Items":              []any{message},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", nil, err
	}
	return url.QueryEscape(string(raw)), addresses, nil
}

// sendOutlookMailWithToken 用给定 token 直接发信,不查库、不刷新(调用方自己保证 token 有效)。
func (p *proxyServer) sendOutlookMailWithToken(ctx context.Context, token, anchor, urlPostData string) error {
	_, err := outlookMailSendOWA(ctx, p.outlookMailClient(), token, anchor, urlPostData)
	return err
}

// sendOutlookMailByAccount 用库里该账号的 token 发信;遇 401 静默刷新一次再重试,
// 与读邮件的 outlookMailFetch 同一套口径。
func (p *proxyServer) sendOutlookMailByAccount(ctx context.Context, id int64, urlPostData string) error {
	token, email, err := p.store.GetOutlookAccessToken(ctx, id)
	if err != nil {
		return err
	}
	if token == "" {
		return errors.New("该账号还没有 access token(尚未登录),无法发信")
	}
	client := p.outlookMailClient()
	status, err := outlookMailSendOWA(ctx, client, token, email, urlPostData)
	if status == http.StatusUnauthorized {
		if _, rerr := p.refreshOutlookToken(ctx, id); rerr != nil {
			return fmt.Errorf("access token 已失效且自动刷新失败(%v),请手动点「刷新 Token」或重新登录", rerr)
		}
		if token, email, err = p.store.GetOutlookAccessToken(ctx, id); err == nil && token != "" {
			_, err = outlookMailSendOWA(ctx, client, token, email, urlPostData)
		}
	}
	return err
}

// splitRecipients 只做收件人拆分与校验(供发信回执用),不涉及协议。
func splitRecipients(to string) ([]string, error) {
	out := []string{}
	for _, addr := range outlookRecipientSplit.Split(strings.TrimSpace(to), -1) {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			continue
		}
		if !strings.Contains(addr, "@") {
			return nil, fmt.Errorf("收件人地址不合法: %s", addr)
		}
		out = append(out, addr)
	}
	if len(out) == 0 {
		return nil, errors.New("请填写收件人")
	}
	return out, nil
}

// mailSendDispatch 按账号协议发信:owa 走 service.svc,graph 走 /me/sendMail,imap 走 SMTP。
func (p *proxyServer) mailSendDispatch(ctx context.Context, id int64, in outlookSendInput) error {
	proto, err := p.store.GetOutlookProtocol(ctx, id)
	if err != nil {
		return err
	}
	switch proto {
	case protoGraph, protoIMAP:
		token, email, _, terr := p.ensureOutlookToken(ctx, id)
		if terr != nil {
			return terr
		}
		if token == "" {
			return errors.New("该账号还没有可用 token,无法发信")
		}
		if proto == protoGraph {
			return p.graphSend(ctx, token, in)
		}
		return p.imapSMTPSend(ctx, email, token, in)
	default:
		payload, _, berr := buildOutlookSendPayload(in)
		if berr != nil {
			return berr
		}
		return p.sendOutlookMailByAccount(ctx, id, payload)
	}
}

// handleAPIOutlookAccountSend 行内「发邮件」:POST /api/outlook/accounts/{id}/send
// 用这一行账号的 token 发,前端只传收件人/主题/正文。
func (p *proxyServer) handleAPIOutlookAccountSend(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	var in outlookSendInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&in); err != nil {
		http.Error(w, "invalid json body", http.StatusBadRequest)
		return
	}
	addresses, err := splitRecipients(in.To)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := p.mailSendDispatch(r.Context(), id, in); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "to": addresses}, nil)
}

// handleAPIOutlookMailSend 无状态发信:POST /api/outlook/mail/send
// 供外部脚本调用,发送方凭证由入参 token 提供;token 留空时按 email 查库取(此时才有 401 自动刷新)。
func (p *proxyServer) handleAPIOutlookMailSend(w http.ResponseWriter, r *http.Request) {
	var in outlookSendInput
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&in); err != nil {
		http.Error(w, "invalid json body", http.StatusBadRequest)
		return
	}
	payload, addresses, err := buildOutlookSendPayload(in)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	token := strings.TrimSpace(in.Token)
	email := strings.TrimSpace(in.Email)
	if token == "" {
		if email == "" {
			http.Error(w, "缺少 token(也没给 email 供查库)", http.StatusBadRequest)
			return
		}
		id, lookupErr := p.store.GetOutlookIDByEmail(r.Context(), email)
		if lookupErr != nil {
			if errors.Is(lookupErr, sql.ErrNoRows) {
				http.Error(w, "该邮箱不存在于 outlook_login_tokens", http.StatusNotFound)
				return
			}
			http.Error(w, lookupErr.Error(), http.StatusInternalServerError)
			return
		}
		if err := p.mailSendDispatch(r.Context(), id, in); err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		writeJSON(w, map[string]any{"ok": true, "to": addresses, "from": email}, nil)
		return
	}
	if err := p.sendOutlookMailWithToken(r.Context(), token, email, payload); err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]any{"ok": true, "to": addresses, "from": email}, nil)
}

// ---- 处理函数 ----

func (p *proxyServer) handleOutlookAccountMail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	account, err := p.store.GetOutlookAccountByID(r.Context(), id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if err := baseTemplate.ExecuteTemplate(w, "outlook-mail", account); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// handleOutlookMailRedirect 按邮箱地址跳转到对应 Outlook 账号的邮件页面,供 GPT/XAI 等账号列表直达收件箱。
func (p *proxyServer) handleOutlookMailRedirect(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		http.Redirect(w, r, "/outlook", http.StatusFound)
		return
	}
	id, err := p.store.GetOutlookIDByEmail(r.Context(), email)
	if err != nil {
		http.Redirect(w, r, "/outlook?email="+url.QueryEscape(email), http.StatusFound)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/outlook/accounts/%d", id), http.StatusFound)
}

// mailTextCandidate 是「取验证码」用的一封候选邮件:主题/发件人/时间 + 已拼好的可解析文本。
// 三种协议各自实现取候选,验证码解析逻辑共用。
type mailTextCandidate struct {
	Subject  string
	From     string
	Received string
	Text     string
}

// ---- 按协议分流的读信 ----

// mailListDispatch 按协议列邮件,统一返回归一化摘要 + 下一页游标(owa/graph 是 URL,imap 是偏移量)。
func (p *proxyServer) mailListDispatch(ctx context.Context, id int64, folder string, top int, next string) ([]map[string]any, string, error) {
	proto, err := p.store.GetOutlookProtocol(ctx, id)
	if err != nil {
		return nil, "", err
	}
	switch proto {
	case protoGraph:
		if next != "" {
			if u, e := url.Parse(next); e != nil || !strings.EqualFold(u.Host, "graph.microsoft.com") {
				return nil, "", errors.New("invalid next link")
			}
		}
		token, _, _, e := p.ensureOutlookToken(ctx, id)
		if e != nil {
			return nil, "", e
		}
		return p.graphMailList(ctx, token, folder, top, next)
	case protoIMAP:
		offset := 0
		if next != "" {
			if !isAllDigits(next) {
				return nil, "", errors.New("invalid next cursor")
			}
			offset, _ = strconv.Atoi(next)
		}
		token, email, _, e := p.ensureOutlookToken(ctx, id)
		if e != nil {
			return nil, "", e
		}
		msgs, remaining, e := p.imapMailList(ctx, email, token, folder, top, offset)
		if e != nil {
			return nil, "", e
		}
		nl := ""
		if remaining > 0 {
			nl = strconv.Itoa(offset + len(msgs))
		}
		return msgs, nl, nil
	default:
		return p.owaMailList(ctx, id, folder, top, next)
	}
}

// owaMailList 是历史 OWA 列表逻辑(outlook.live.com/api/beta),含 401 静默刷新。
func (p *proxyServer) owaMailList(ctx context.Context, id int64, folder string, top int, next string) ([]map[string]any, string, error) {
	if next != "" {
		if u, perr := url.Parse(next); perr != nil || !strings.EqualFold(u.Host, "outlook.live.com") {
			return nil, "", errors.New("invalid next link")
		}
	}
	buildURL := func() string {
		if next != "" {
			return next
		}
		return fmt.Sprintf("%s/me/mailfolders/%s/messages?$top=%d&$select=Id,Subject,From,ReceivedDateTime,BodyPreview,IsRead&$orderby=ReceivedDateTime%%20desc",
			outlookMailAPIBase, folder, top)
	}
	data, err := p.outlookMailFetch(ctx, id, buildURL, outlookMailListPrefer)
	if err != nil {
		return nil, "", err
	}
	return summarizeOutlookMail(data), asString(data["@odata.nextLink"]), nil
}

// mailMessageDispatch 按协议取单封邮件正文。
func (p *proxyServer) mailMessageDispatch(ctx context.Context, id int64, mid, bodyType string) (map[string]any, error) {
	proto, err := p.store.GetOutlookProtocol(ctx, id)
	if err != nil {
		return nil, err
	}
	switch proto {
	case protoGraph:
		token, _, _, e := p.ensureOutlookToken(ctx, id)
		if e != nil {
			return nil, e
		}
		return p.graphMailMessage(ctx, token, mid, bodyType)
	case protoIMAP:
		token, email, _, e := p.ensureOutlookToken(ctx, id)
		if e != nil {
			return nil, e
		}
		return p.imapMailMessage(ctx, email, token, mid, bodyType)
	default:
		buildURL := func() string {
			return fmt.Sprintf("%s/me/messages/%s?$select=Id,Subject,From,ToRecipients,ReceivedDateTime,Body,IsRead,ConversationId",
				outlookMailAPIBase, url.QueryEscape(mid))
		}
		prefer := fmt.Sprintf(`outlook.body-content-type="%s"`, bodyType)
		data, e := p.outlookMailFetch(ctx, id, buildURL, prefer)
		if e != nil {
			return nil, e
		}
		return reshapeOutlookMessage(data), nil
	}
}

// inboxCandidatesDispatch 按协议取收件箱最近 top 封的可解析文本,供验证码提取。
func (p *proxyServer) inboxCandidatesDispatch(ctx context.Context, id int64, top int) ([]mailTextCandidate, error) {
	proto, err := p.store.GetOutlookProtocol(ctx, id)
	if err != nil {
		return nil, err
	}
	switch proto {
	case protoGraph:
		token, _, _, e := p.ensureOutlookToken(ctx, id)
		if e != nil {
			return nil, e
		}
		return p.graphInboxCandidates(ctx, token, top)
	case protoIMAP:
		token, email, _, e := p.ensureOutlookToken(ctx, id)
		if e != nil {
			return nil, e
		}
		return p.imapInboxCandidates(ctx, email, token, top)
	default:
		return p.owaInboxCandidates(ctx, id, top)
	}
}

// owaInboxCandidates 走 OWA:先列收件箱最近邮件,再逐封取纯文本正文。
func (p *proxyServer) owaInboxCandidates(ctx context.Context, id int64, top int) ([]mailTextCandidate, error) {
	listURL := fmt.Sprintf("%s/me/mailfolders/inbox/messages?$top=%d&$select=Id,Subject,From,ReceivedDateTime,BodyPreview&$orderby=ReceivedDateTime%%20desc", outlookMailAPIBase, top)
	listData, err := p.outlookMailFetch(ctx, id, func() string { return listURL }, outlookMailListPrefer)
	if err != nil {
		return nil, err
	}
	msgs := summarizeOutlookMail(listData)
	out := make([]mailTextCandidate, 0, len(msgs))
	for _, candidate := range msgs {
		mid := asString(candidate["id"])
		if mid == "" {
			continue
		}
		getURL := fmt.Sprintf("%s/me/messages/%s?$select=Id,Subject,From,ReceivedDateTime,Body", outlookMailAPIBase, url.QueryEscape(mid))
		msgData, err := p.outlookMailFetch(ctx, id, func() string { return getURL }, `outlook.body-content-type="text"`)
		if err != nil {
			return nil, err
		}
		msg := reshapeOutlookMessage(msgData)
		out = append(out, mailTextCandidate{
			Subject:  asString(msg["subject"]),
			From:     asString(msg["from"]),
			Received: asString(msg["received"]),
			Text:     strings.Join([]string{asString(msg["body"]), asString(candidate["preview"]), asString(msg["subject"])}, "\n"),
		})
	}
	return out, nil
}

// handleAPIOutlookMailList 邮件分页列表。folder + top,或直接用上一页返回的 next(OData @odata.nextLink)。
func (p *proxyServer) handleAPIOutlookMailList(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	next := strings.TrimSpace(q.Get("next"))
	folder := strings.ToLower(strings.TrimSpace(q.Get("folder")))
	if !outlookMailFolders[folder] {
		folder = "inbox"
	}
	top := 50
	if v, e := strconv.Atoi(q.Get("top")); e == nil && v > 0 && v <= 100 {
		top = v
	}
	msgs, nextLink, err := p.mailListDispatch(r.Context(), id, folder, top, next)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, map[string]any{
		"folder":    folder,
		"messages":  msgs,
		"next_link": nextLink,
	}, nil)
}

const outlookMailListPrefer = `outlook.body-content-type="text"`

// handleAPIOutlookMailMessage 取单封邮件正文。mid 走查询参数(消息 Id 含 =/+ 等字符,不适合放 path)。
func (p *proxyServer) handleAPIOutlookMailMessage(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		http.Error(w, "bad account id", http.StatusBadRequest)
		return
	}
	mid := strings.TrimSpace(r.URL.Query().Get("mid"))
	if mid == "" {
		http.Error(w, "missing mid", http.StatusBadRequest)
		return
	}
	bodyType := "html"
	if r.URL.Query().Get("bodyType") == "text" {
		bodyType = "text"
	}
	msg, err := p.mailMessageDispatch(r.Context(), id, mid, bodyType)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	writeJSON(w, msg, nil)
}

// outlookCodePatterns 按优先级从上到下尝试;命中即返回,不再试后面的。
// 覆盖微软安全码(Security code: 190871 / 安全代码)、ChatGPT 临时验证码(验证码...801745)
// 与 XAI/SpaceXAI 的 032-288 这类分段码,最后用「独立 6 位数字」兜底。捕获组 1 就是验证码。
// 分段码返回时会归一化为纯数字,例如 032-288 -> 032288。
var outlookCodePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)security\s*code\s*[:：]?\s*([0-9]{4,8}|[0-9]{3}\s*[-–—]\s*[0-9]{3})`),
	regexp.MustCompile(`安全代码\s*[:：]?\s*([0-9]{4,8}|[0-9]{3}\s*[-–—]\s*[0-9]{3})`),
	regexp.MustCompile(`验证码[^0-9]{0,16}([0-9]{4,8}|[0-9]{3}\s*[-–—]\s*[0-9]{3})`),
	regexp.MustCompile(`(?i)(?:verification|temporary|one[- ]?time|login|access|confirmation)\s*code[^0-9]{0,16}([0-9]{4,8}|[0-9]{3}\s*[-–—]\s*[0-9]{3})`),
	regexp.MustCompile(`(?i)\bcode\s*[:：]?\s*([0-9]{4,8}|[0-9]{3}\s*[-–—]\s*[0-9]{3})`),
	regexp.MustCompile(`(?:^|[^0-9])([0-9]{3}\s*[-–—]\s*[0-9]{3})(?:[^0-9]|$)`),
	regexp.MustCompile(`(?:^|[^0-9])([0-9]{6})(?:[^0-9]|$)`),
}

// extractVerificationCode 按 outlookCodePatterns 顺序解析,命中第一个即返回。
func extractVerificationCode(text string) string {
	for _, re := range outlookCodePatterns {
		if m := re.FindStringSubmatch(text); len(m) > 1 {
			return normalizeVerificationCode(m[1])
		}
	}
	return ""
}

func normalizeVerificationCode(code string) string {
	code = strings.TrimSpace(code)
	code = regexp.MustCompile(`\s*[-–—]\s*`).ReplaceAllString(code, "")
	code = strings.Join(strings.Fields(code), "")
	return code
}

// handleAPIOutlookMailCode 入参邮箱,查该账号收件箱最近邮件,按顺序解析验证码后返回。
// GET /api/outlook/mail/code?email=user@outlook.com
func (p *proxyServer) handleAPIOutlookMailCode(w http.ResponseWriter, r *http.Request) {
	email := strings.TrimSpace(r.URL.Query().Get("email"))
	if email == "" {
		http.Error(w, "missing email", http.StatusBadRequest)
		return
	}
	top := 10
	if v, e := strconv.Atoi(r.URL.Query().Get("top")); e == nil && v > 0 {
		top = v
	}
	if top > 50 {
		top = 50
	}
	id, err := p.store.GetOutlookIDByEmail(r.Context(), email)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			http.Error(w, "该邮箱不存在于 outlook_login_tokens", http.StatusNotFound)
			return
		}
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	// 取收件箱最近几封(按协议分流),从新到旧解析验证码。只看最新一封时,非验证码邮件插队会误判为空。
	candidates, err := p.inboxCandidatesDispatch(r.Context(), id, top)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if len(candidates) == 0 {
		writeJSON(w, map[string]any{"ok": false, "email": email, "code": "", "scanned": 0, "message": "收件箱为空"}, nil)
		return
	}
	for i, c := range candidates {
		code := extractVerificationCode(c.Text)
		if code == "" {
			continue
		}
		writeJSON(w, map[string]any{
			"ok":       true,
			"email":    email,
			"code":     code,
			"subject":  c.Subject,
			"from":     c.From,
			"received": c.Received,
			"scanned":  i + 1,
		}, nil)
		return
	}
	writeJSON(w, map[string]any{
		"ok":      false,
		"email":   email,
		"code":    "",
		"scanned": len(candidates),
		"message": "最近邮件未解析到验证码",
	}, nil)
}

// ---- OData 解析 ----

func mailChild(m map[string]any, key string) map[string]any {
	if c, ok := m[key].(map[string]any); ok {
		return c
	}
	return nil
}

func mailAddress(emailAddrHolder map[string]any) (addr, name string) {
	ea := mailChild(emailAddrHolder, "EmailAddress")
	if ea == nil {
		return "", ""
	}
	return asString(ea["Address"]), asString(ea["Name"])
}

func summarizeOutlookMail(data map[string]any) []map[string]any {
	out := []map[string]any{}
	values, _ := data["value"].([]any)
	for _, v := range values {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		addr, name := mailAddress(mailChild(m, "From"))
		out = append(out, map[string]any{
			"id":        asString(m["Id"]),
			"subject":   asString(m["Subject"]),
			"from":      addr,
			"from_name": name,
			"received":  asString(m["ReceivedDateTime"]),
			"is_read":   m["IsRead"] == true,
			"preview":   asString(m["BodyPreview"]),
		})
	}
	return out
}

func reshapeOutlookMessage(m map[string]any) map[string]any {
	addr, name := mailAddress(mailChild(m, "From"))
	body := mailChild(m, "Body")
	to := []map[string]any{}
	if tos, ok := m["ToRecipients"].([]any); ok {
		for _, t := range tos {
			if tm, ok := t.(map[string]any); ok {
				a, n := mailAddress(tm)
				to = append(to, map[string]any{"address": a, "name": n})
			}
		}
	}
	return map[string]any{
		"id":              asString(m["Id"]),
		"subject":         asString(m["Subject"]),
		"from":            addr,
		"from_name":       name,
		"to":              to,
		"received":        asString(m["ReceivedDateTime"]),
		"is_read":         m["IsRead"] == true,
		"conversation_id": asString(m["ConversationId"]),
		"body_type":       asString(mailChild(m, "Body")["ContentType"]),
		"body":            asString(body["Content"]),
	}
}

const outlookMailHTML = `
{{define "outlook-mail"}}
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
    :root{--bg:#f6f7fb;--panel:#fff;--line:#dfe5ee;--text:#20242c;--muted:#6f7787;--blue:#2f6fed;--green:#139a55;--red:#c94040}
    *{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:14px/1.55 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"PingFang SC","Microsoft YaHei",sans-serif}.app{display:flex;min-height:100vh}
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
    .page{flex:1;min-width:0;padding:20px 24px 40px;display:flex;flex-direction:column;height:100vh}.top{display:flex;align-items:center;gap:14px;flex-wrap:wrap}.top h1{font-size:17px;margin:0}.back{color:var(--blue);text-decoration:none}.spacer{flex:1}
    select,button{height:34px;border:1px solid var(--line);border-radius:7px;background:#fff;padding:0 12px;font:inherit;color:var(--text);cursor:pointer}button:hover{border-color:#b8c7dc}
    .mailbox{margin-top:16px;display:grid;grid-template-columns:minmax(320px,400px) 1fr;gap:16px;flex:1;min-height:0}
    .list-pane,.read-pane{background:var(--panel);border:1px solid var(--line);border-radius:9px;display:flex;flex-direction:column;min-height:0}
    .list-head{padding:10px 14px;border-bottom:1px solid var(--line);display:flex;align-items:center;gap:10px;font-size:12px;color:var(--muted)}
    .list-body{overflow-y:auto;flex:1}
    .mrow{padding:12px 14px;border-bottom:1px solid #eef1f6;cursor:pointer}.mrow:hover{background:#f7faff}.mrow.active{background:#eaf1ff}.mrow.unread .msubj{font-weight:700}
    .msubj{font-size:13px;margin-bottom:3px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}.mfrom{font-size:12px;color:#4b5563;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}.mmeta{display:flex;justify-content:space-between;gap:8px;margin-top:4px}.mtime{font-size:11px;color:var(--muted)}.dot{width:7px;height:7px;border-radius:50%;background:var(--blue);flex-shrink:0}
    .pager{padding:10px 14px;border-top:1px solid var(--line);display:flex;align-items:center;gap:10px;font-size:12px;color:var(--muted)}
    .read-head{padding:14px 18px;border-bottom:1px solid var(--line)}.read-subj{font-size:16px;font-weight:600;margin:0 0 6px}.read-meta{font-size:12px;color:var(--muted);line-height:1.7}
    .read-body{flex:1;min-height:0;overflow:auto;padding:0}iframe.body-frame{width:100%;min-height:200px;border:0;background:#fff;display:block}pre.body-text{margin:0;padding:16px 18px;white-space:pre-wrap;word-break:break-word;font:13px/1.6 -apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,"PingFang SC",sans-serif}
    .hint{padding:40px;color:var(--muted);text-align:center}.err{color:var(--red)}
  </style>
</head>
<body><div class="app">
  <aside class="sidebar"><div class="brand-row"><div class="brand"><span class="brand-logo"><svg viewBox="0 0 24 24" fill="none" stroke="#fff" stroke-width="2.3" stroke-linecap="round" stroke-linejoin="round"><path d="M12 2L2 7l10 5 10-5-10-5Z"/><path d="M2 17l10 5 10-5"/><path d="M2 12l10 5 10-5"/></svg></span><span class="brand-text">AGENT<span class="brand-sub">-GO-</span>PROXY</span></div><button class="sidebar-toggle" id="sidebar-toggle" type="button" title="收起/展开侧栏">‹</button></div><nav>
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
  </nav></aside>
  <main class="page">
    <div class="top">
      <a class="back" href="/outlook">← 返回账号列表</a>
      <h1 id="title">邮件</h1>
      <div class="spacer"></div>
      <select id="folder">
        <option value="inbox">收件箱</option>
        <option value="sentitems">已发送</option>
        <option value="drafts">草稿</option>
        <option value="junkemail">垃圾邮件</option>
        <option value="deleteditems">已删除</option>
        <option value="archive">存档</option>
      </select>
      <select id="bodytype"><option value="html">正文 HTML</option><option value="text">正文 纯文本</option></select>
      <button id="reload" type="button">刷新</button>
    </div>
    <div class="mailbox">
      <section class="list-pane">
        <div class="list-head"><span id="list-info">加载中…</span></div>
        <div class="list-body" id="list-body"></div>
        <div class="pager"><button id="prev" type="button" disabled>上一页</button><button id="next" type="button" disabled>下一页</button><span id="page-info"></span></div>
      </section>
      <section class="read-pane">
        <div id="read"><div class="hint">从左侧选择一封邮件查看内容</div></div>
      </section>
    </div>
  </main>
</div>
<script>
const account={{toJSON .}};
const esc=v=>String(v??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const fmtTime=v=>v?new Date(v).toLocaleString('zh-CN',{timeZone:'Asia/Shanghai',hour12:false}):'';
document.getElementById('title').textContent='邮件 · '+(account.email||'');
let history=[''];   // 每页的 next token(第一页为空串);栈式前进/后退
let cur=0;
let curFolder='inbox';
function api(path){return '/api/outlook/accounts/'+account.id+path}
async function loadList(nextToken){
  const info=document.getElementById('list-info');info.textContent='加载中…';
  const body=document.getElementById('list-body');
  try{
    const qs=nextToken?('?next='+encodeURIComponent(nextToken)):('?folder='+encodeURIComponent(curFolder)+'&top=50');
    const rsp=await fetch(api('/messages'+qs),{cache:'no-store'});
    if(!rsp.ok)throw new Error(await rsp.text());
    const data=await rsp.json();
    const msgs=data.messages||[];
    body.innerHTML=msgs.map(m=>
      '<div class="mrow'+(m.is_read?'':' unread')+'" data-id="'+esc(m.id)+'">'+
      '<div class="msubj">'+esc(m.subject||'(无主题)')+'</div>'+
      '<div class="mmeta"><span class="mfrom">'+esc(m.from_name||m.from||'-')+'</span><span class="mtime">'+esc(fmtTime(m.received))+'</span></div>'+
      '</div>').join('')||'<div class="hint">该文件夹没有邮件</div>';
    info.textContent=curFolder+' · 本页 '+msgs.length+' 封';
    // 分页 token 记账
    window.__nextLink=data.next_link||'';
    document.getElementById('next').disabled=!window.__nextLink;
    document.getElementById('prev').disabled=cur<=0;
    document.getElementById('page-info').textContent='第 '+(cur+1)+' 页';
  }catch(err){info.innerHTML='<span class="err">加载失败：'+esc(err.message)+'</span>';body.innerHTML=''}
}
document.getElementById('list-body').addEventListener('click',async event=>{
  const row=event.target.closest('.mrow');if(!row)return;
  document.querySelectorAll('.mrow.active').forEach(e=>e.classList.remove('active'));
  row.classList.add('active');row.classList.remove('unread');
  await openMessage(row.dataset.id);
});
async function openMessage(mid){
  const read=document.getElementById('read');read.innerHTML='<div class="hint">加载邮件内容…</div>';
  try{
    const bt=document.getElementById('bodytype').value;
    const rsp=await fetch(api('/message?mid='+encodeURIComponent(mid)+'&bodyType='+bt),{cache:'no-store'});
    if(!rsp.ok)throw new Error(await rsp.text());
    const m=await rsp.json();
    const to=(m.to||[]).map(t=>t.name||t.address).filter(Boolean).join(', ');
    const head='<div class="read-head"><h2 class="read-subj">'+esc(m.subject||'(无主题)')+'</h2>'+
      '<div class="read-meta">发件人：'+esc(m.from_name||'')+' &lt;'+esc(m.from||'')+'&gt;<br>收件人：'+esc(to||'-')+'<br>时间：'+esc(fmtTime(m.received))+'</div></div>';
    let bodyHTML;
    if((m.body_type||'').toLowerCase()==='html'){
      // 用 sandbox iframe 隔离渲染邮件 HTML(禁脚本,避免 XSS; 允许弹窗以便在新标签页打开邮件中的外部链接)。
      let htmlBody=m.body||'';
      if(/<head[^>]*>/i.test(htmlBody)){
        htmlBody=htmlBody.replace(/<head[^>]*>/i,'$&<base target="_blank">');
      }else{
        htmlBody='<base target="_blank">'+htmlBody;
      }
      bodyHTML='<div class="read-body"><iframe class="body-frame" sandbox="allow-same-origin allow-popups allow-popups-to-escape-sandbox" srcdoc="'+esc(htmlBody)+'"></iframe></div>';
    }else{
      bodyHTML='<div class="read-body"><pre class="body-text">'+esc(m.body||'')+'</pre></div>';
    }
    read.innerHTML=head+bodyHTML;
    // HTML 正文:iframe 高度自适应内容,让外层阅读区滚动,避免正文被固定高度截断; 确保所有外部链接均在新标签页打开。
    const frame=read.querySelector('iframe.body-frame');
    if(frame){
      const fit=()=>{
        try{
          const d=frame.contentDocument;
          if(d&&d.body){
            frame.style.height=Math.max(d.documentElement.scrollHeight,d.body.scrollHeight)+'px';
            d.querySelectorAll('a').forEach(a=>{
              if(!a.target||a.target==='_self')a.target='_blank';
              a.rel='noopener noreferrer';
            });
          }
        }catch(e){}
      };
      frame.addEventListener('load',fit);setTimeout(fit,120);setTimeout(fit,500);
    }
  }catch(err){read.innerHTML='<div class="hint err">加载失败：'+esc(err.message)+'</div>'}
}
document.getElementById('next').addEventListener('click',()=>{
  if(!window.__nextLink)return;
  history=history.slice(0,cur+1);history.push(window.__nextLink);cur++;loadList(window.__nextLink);
});
document.getElementById('prev').addEventListener('click',()=>{
  if(cur<=0)return;cur--;loadList(history[cur]);
});
function reset(){history=[''];cur=0;document.getElementById('read').innerHTML='<div class="hint">从左侧选择一封邮件查看内容</div>';loadList('')}
document.getElementById('folder').addEventListener('change',e=>{curFolder=e.target.value;reset()});
document.getElementById('reload').addEventListener('click',()=>loadList(history[cur]));
reset();
const appEl=document.querySelector('.app');if(localStorage.getItem('sidebarCollapsed')==='1')appEl.classList.add('sidebar-collapsed');const stBtn=document.getElementById('sidebar-toggle');if(stBtn)stBtn.addEventListener('click',()=>{appEl.classList.toggle('sidebar-collapsed');localStorage.setItem('sidebarCollapsed',appEl.classList.contains('sidebar-collapsed')?'1':'0')});
</script>
</body></html>
{{end}}
`

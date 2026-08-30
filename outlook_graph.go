package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Graph 协议读写邮件:走 https://graph.microsoft.com/v1.0,Bearer token,JSON 字段是 camelCase。
const graphAPIBase = "https://graph.microsoft.com/v1.0"

// graphGet 发一个 GET 到 Graph,prefer 用于指定正文类型(text/html)。返回 (JSON, 状态码, err)。
func (p *proxyServer) graphGet(ctx context.Context, rawURL, token, prefer string) (map[string]any, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if prefer != "" {
		req.Header.Set("Prefer", prefer)
	}
	client := &http.Client{Transport: p.proxiedTransport, Timeout: 40 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var m map[string]any
	if derr := json.Unmarshal(raw, &m); derr != nil {
		// 非 JSON 响应(常见:网关返回 HTML 400/5xx 错误页)。带上状态码+片段,别再甩 "invalid character '<'"。
		return nil, resp.StatusCode, fmt.Errorf("Graph 返回非 JSON 响应(HTTP %d): %s", resp.StatusCode, truncate(strings.TrimSpace(string(raw)), 200))
	}
	if resp.StatusCode >= 400 {
		return m, resp.StatusCode, fmt.Errorf("Graph 返回 %d: %s", resp.StatusCode, graphErrMsg(m))
	}
	return m, resp.StatusCode, nil
}

func graphErrMsg(m map[string]any) string {
	if e, ok := m["error"].(map[string]any); ok {
		return firstNonEmpty(asString(e["message"]), asString(e["code"]))
	}
	return ""
}

// graphMailList 列出某文件夹邮件,返回归一化后的摘要 + 下一页链接(Graph @odata.nextLink)。
func (p *proxyServer) graphMailList(ctx context.Context, token, folder string, top int, next string) ([]map[string]any, string, error) {
	rawURL := next
	if rawURL == "" {
		rawURL = fmt.Sprintf("%s/me/mailFolders/%s/messages?$top=%d&$select=id,subject,from,receivedDateTime,bodyPreview,isRead&$orderby=receivedDateTime%%20desc",
			graphAPIBase, url.PathEscape(folder), top)
	}
	data, _, err := p.graphGet(ctx, rawURL, token, `outlook.body-content-type="text"`)
	if err != nil {
		return nil, "", err
	}
	return graphSummarize(data), asString(data["@odata.nextLink"]), nil
}

// graphMailMessage 取单封邮件正文,归一化成与 OWA 一致的详情结构。
func (p *proxyServer) graphMailMessage(ctx context.Context, token, mid, bodyType string) (map[string]any, error) {
	rawURL := fmt.Sprintf("%s/me/messages/%s?$select=id,subject,from,toRecipients,receivedDateTime,body,isRead,conversationId",
		graphAPIBase, url.PathEscape(mid))
	data, _, err := p.graphGet(ctx, rawURL, token, fmt.Sprintf(`outlook.body-content-type="%s"`, bodyType))
	if err != nil {
		return nil, err
	}
	return graphReshape(data), nil
}

// graphInboxCandidates 取收件箱最近 top 封,连同纯文本正文,供验证码解析。
func (p *proxyServer) graphInboxCandidates(ctx context.Context, token string, top int) ([]mailTextCandidate, error) {
	rawURL := fmt.Sprintf("%s/me/mailFolders/inbox/messages?$top=%d&$select=id,subject,from,receivedDateTime,bodyPreview,body&$orderby=receivedDateTime%%20desc",
		graphAPIBase, top)
	data, _, err := p.graphGet(ctx, rawURL, token, `outlook.body-content-type="text"`)
	if err != nil {
		return nil, err
	}
	out := []mailTextCandidate{}
	values, _ := data["value"].([]any)
	for _, v := range values {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		addr, _ := graphAddress(m["from"])
		text := strings.Join([]string{
			asString(mailChild(m, "body")["content"]),
			asString(m["bodyPreview"]),
			asString(m["subject"]),
		}, "\n")
		out = append(out, mailTextCandidate{
			Subject:  asString(m["subject"]),
			From:     addr,
			Received: asString(m["receivedDateTime"]),
			Text:     text,
		})
	}
	return out, nil
}

// graphSend 通过 Graph /me/sendMail 发信。
func (p *proxyServer) graphSend(ctx context.Context, token string, in outlookSendInput) error {
	recipients, err := graphRecipients(in.To)
	if err != nil {
		return err
	}
	contentType := "Text"
	if strings.EqualFold(strings.TrimSpace(in.BodyType), "html") {
		contentType = "HTML"
	}
	payload := map[string]any{
		"message": map[string]any{
			"subject":      in.Subject,
			"body":         map[string]any{"contentType": contentType, "content": in.Body},
			"toRecipients": recipients,
		},
		"saveToSentItems": true,
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, graphAPIBase+"/me/sendMail", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: p.proxiedTransport, Timeout: 40 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusAccepted || resp.StatusCode == http.StatusOK {
		return nil
	}
	m, _ := decodeJSONMap(resp.Body)
	return fmt.Errorf("Graph 发信失败(HTTP %d): %s", resp.StatusCode, graphErrMsg(m))
}

func graphRecipients(to string) ([]map[string]any, error) {
	out := []map[string]any{}
	for _, addr := range outlookRecipientSplit.Split(strings.TrimSpace(to), -1) {
		addr = strings.TrimSpace(addr)
		if addr == "" {
			continue
		}
		if !strings.Contains(addr, "@") {
			return nil, fmt.Errorf("收件人地址不合法: %s", addr)
		}
		out = append(out, map[string]any{"emailAddress": map[string]any{"address": addr}})
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("请填写收件人")
	}
	return out, nil
}

// ---- Graph JSON 归一化(camelCase → 与 OWA 相同的前端结构) ----

func graphAddress(from any) (addr, name string) {
	m, ok := from.(map[string]any)
	if !ok {
		return "", ""
	}
	ea := mailChild(m, "emailAddress")
	if ea == nil {
		return "", ""
	}
	return asString(ea["address"]), asString(ea["name"])
}

func graphSummarize(data map[string]any) []map[string]any {
	out := []map[string]any{}
	values, _ := data["value"].([]any)
	for _, v := range values {
		m, ok := v.(map[string]any)
		if !ok {
			continue
		}
		addr, name := graphAddress(m["from"])
		out = append(out, map[string]any{
			"id":        asString(m["id"]),
			"subject":   asString(m["subject"]),
			"from":      addr,
			"from_name": name,
			"received":  asString(m["receivedDateTime"]),
			"is_read":   m["isRead"] == true,
			"preview":   asString(m["bodyPreview"]),
		})
	}
	return out
}

func graphReshape(m map[string]any) map[string]any {
	addr, name := graphAddress(m["from"])
	body := mailChild(m, "body")
	to := []map[string]any{}
	if tos, ok := m["toRecipients"].([]any); ok {
		for _, t := range tos {
			a, n := graphAddress(t)
			to = append(to, map[string]any{"address": a, "name": n})
		}
	}
	return map[string]any{
		"id":              asString(m["id"]),
		"subject":         asString(m["subject"]),
		"from":            addr,
		"from_name":       name,
		"to":              to,
		"received":        asString(m["receivedDateTime"]),
		"is_read":         m["isRead"] == true,
		"conversation_id": asString(m["conversationId"]),
		"body_type":       asString(body["contentType"]),
		"body":            asString(body["content"]),
	}
}

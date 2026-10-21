package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Outlook 账号支持三种邮件协议,决定 token 怎么换、邮件走哪套端点:
//
//   - owa   : 历史方案。token 靠 cookie 静默授权(authorize?prompt=none)拿,
//     读信走 outlook.live.com/api/beta,发信走 OWA service.svc。凭据是 cookie。
//   - imap  : refresh_token 换 IMAP/SMTP scope,读信走 outlook.office365.com:993(XOAUTH2),
//     发信走 smtp.office365.com:587。凭据是 refresh_token + client_id。
//   - graph : refresh_token 换 Graph scope,收发都走 graph.microsoft.com/v1.0。
//     凭据是 refresh_token + client_id。
const (
	protoOWA   = "owa"
	protoIMAP  = "imap"
	protoGraph = "graph"
)

// outlookProtocolScope 返回某协议用 refresh_token grant 时申请的 scope。
// 都带 offline_access,微软才会在响应里滚动返回新的 refresh_token。
func outlookProtocolScope(protocol string) string {
	switch protocol {
	case protoGraph:
		// .default 会带出该 client 已被授权的全部 Graph 委托权限(Mail.ReadWrite/Send 等)。
		// 实测 Mail.Read 单独申请会被拒(AADSTS70000),.default 则通过。
		return "https://graph.microsoft.com/.default offline_access"
	case protoIMAP:
		return "https://outlook.office.com/IMAP.AccessAsUser.All https://outlook.office.com/SMTP.Send offline_access"
	default:
		return outlookScope
	}
}

// normalizeOutlookProtocol 把外部传入的协议名归一化,非法值回落 owa。
func normalizeOutlookProtocol(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case protoImapAlias, protoIMAP:
		return protoIMAP
	case protoGraph:
		return protoGraph
	default:
		return protoOWA
	}
}

const protoImapAlias = "imap4"

// mintOutlookTokenByRefresh 用 refresh_token grant 向 MSA 消费者 token 端点换一套新 token。
// 返回 token 端点原始 JSON。走固定本地代理(与刷新/读信同一出口)。
func mintOutlookTokenByRefresh(ctx context.Context, transport http.RoundTripper, clientID, scope, refreshToken string) (map[string]any, error) {
	if strings.TrimSpace(clientID) == "" {
		return nil, errors.New("缺少 client_id,无法用 refresh_token 换取 token")
	}
	if strings.TrimSpace(refreshToken) == "" {
		return nil, errors.New("缺少 refresh_token,无法换取 token")
	}
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("grant_type", "refresh_token")
	form.Set("scope", scope)
	form.Set("refresh_token", refreshToken)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, outlookTokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Transport: transport, Timeout: 40 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	tj, err := decodeJSONMap(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("解析 token 响应失败(HTTP %d): %w", resp.StatusCode, err)
	}
	if e := asString(tj["error"]); e != "" {
		return nil, fmt.Errorf("换取 token 失败: %s - %s", e, truncate(asString(tj["error_description"]), 160))
	}
	if asString(tj["access_token"]) == "" {
		return nil, fmt.Errorf("token 响应里没有 access_token(HTTP %d)", resp.StatusCode)
	}
	return tj, nil
}

// outlookTokenUpdateFromGrant 把 refresh_token grant 的响应拼成写库字段。
// 关键:新响应没带 refresh_token 时,保留旧的(oldRefresh),绝不清空,否则下次就换不了了。
// imap/graph 无 cookie,CookiesJSON 留空。
func outlookTokenUpdateFromGrant(tj map[string]any, oldRefresh string) outlookTokenUpdate {
	now := time.Now()
	upd := outlookTokenUpdate{
		TokenType:            firstNonEmpty(asString(tj["token_type"]), "Bearer"),
		Scope:                asString(tj["scope"]),
		AccessToken:          asString(tj["access_token"]),
		RefreshToken:         firstNonEmpty(asString(tj["refresh_token"]), oldRefresh),
		IDToken:              asString(tj["id_token"]),
		TokenIssuedAt:        now,
		AccessTokenExpiresAt: now,
	}
	if v, ok := jsonInt(tj["expires_in"]); ok {
		upd.ExpiresIn = &v
		upd.AccessTokenExpiresAt = now.Add(time.Duration(v) * time.Second)
	}
	if v, ok := jsonInt(tj["ext_expires_in"]); ok {
		upd.ExtExpiresIn = &v
	}
	return upd
}

// refreshOutlookByRefreshToken 用库里存的 refresh_token + client_id 换新 token 并写回。
// 供 imap/graph 协议使用。返回写回后的账号视图。
func (p *proxyServer) refreshOutlookByRefreshToken(ctx context.Context, id int64, tc outlookTokenContext) (OutlookAccount, error) {
	scope := outlookProtocolScope(tc.Protocol)
	runCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	tj, err := mintOutlookTokenByRefresh(runCtx, p.proxiedTransport, tc.ClientID, scope, tc.RefreshToken)
	if err != nil {
		return OutlookAccount{}, err
	}
	upd := outlookTokenUpdateFromGrant(tj, tc.RefreshToken)
	if err := p.store.UpdateOutlookTokens(ctx, id, upd); err != nil {
		return OutlookAccount{}, err
	}
	return p.store.GetOutlookAccountByID(ctx, id)
}

// ensureOutlookToken 返回某账号「当下可用」的 access_token 及其协议。
//   - owa       : 直接返回库里的 access_token(过期由读信时的 401 重试用 cookie 静默刷新兜底)。
//   - imap/graph: 库里 token 还没过期(留 60s 余量)直接用;否则用 refresh_token 现换一套再返回。
func (p *proxyServer) ensureOutlookToken(ctx context.Context, id int64) (token, email, protocol string, err error) {
	tc, err := p.store.GetOutlookTokenContext(ctx, id)
	if err != nil {
		return "", "", "", err
	}
	switch tc.Protocol {
	case protoIMAP, protoGraph:
		if tc.AccessToken != "" && !tc.AccessTokenExpiresAt.IsZero() &&
			time.Now().Before(tc.AccessTokenExpiresAt.Add(-60*time.Second)) {
			return tc.AccessToken, tc.Email, tc.Protocol, nil
		}
		if _, rerr := p.refreshOutlookByRefreshToken(ctx, id, tc); rerr != nil {
			// 换失败也把原因落库,和 owa 刷新失败一样能在页面上看到。
			markCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_ = p.store.MarkOutlookRefreshError(markCtx, id, rerr.Error())
			cancel()
			return "", tc.Email, tc.Protocol, rerr
		}
		fresh, e := p.store.GetOutlookTokenContext(ctx, id)
		if e != nil {
			return "", tc.Email, tc.Protocol, e
		}
		return fresh.AccessToken, fresh.Email, tc.Protocol, nil
	default:
		return tc.AccessToken, tc.Email, protoOWA, nil
	}
}

// ---- IMAP/SMTP 的裸 TCP 连接:经本地 HTTP 代理 CONNECT 隧道 + TLS ----

// dialOutlookTLS 通过本地代理(scopedLocalProxyURL,HTTP CONNECT)连到 host:port 并完成 TLS 握手,
// 与其它 OUTLOOK 出站请求同一出口。代理不可用时回落直连,保证本机能测通。
func dialOutlookTLS(ctx context.Context, hostPort string) (*tls.Conn, error) {
	host, _, err := net.SplitHostPort(hostPort)
	if err != nil {
		return nil, err
	}
	raw, err := dialViaLocalProxy(ctx, hostPort)
	if err != nil {
		// 代理拨号失败:回落直连,便于本机直接联通微软。
		d := &net.Dialer{Timeout: 20 * time.Second}
		raw, err = d.DialContext(ctx, "tcp", hostPort)
		if err != nil {
			return nil, err
		}
	}
	tconn := tls.Client(raw, &tls.Config{ServerName: host})
	if dl, ok := ctx.Deadline(); ok {
		_ = tconn.SetDeadline(dl)
	} else {
		_ = tconn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	if err := tconn.Handshake(); err != nil {
		raw.Close()
		return nil, err
	}
	_ = tconn.SetDeadline(time.Time{})
	return tconn, nil
}

// dialOutlookPlain 经本地代理 CONNECT 连到 target(明文,给 STARTTLS 用);代理不可用回落直连。
func dialOutlookPlain(ctx context.Context, target string) (net.Conn, error) {
	if conn, err := dialViaLocalProxy(ctx, target); err == nil {
		return conn, nil
	}
	d := &net.Dialer{Timeout: 20 * time.Second}
	return d.DialContext(ctx, "tcp", target)
}

// dialViaLocalProxy 对本地 HTTP 代理发 CONNECT,建立到 target 的裸隧道。
func dialViaLocalProxy(ctx context.Context, target string) (net.Conn, error) {
	if isDirectProxy(scopedLocalProxyURL) {
		return nil, errors.New("proxy disabled (direct mode)")
	}
	pu, err := url.Parse(scopedLocalProxyURL)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{Timeout: 20 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", pu.Host)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	}
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\nProxy-Connection: keep-alive\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		conn.Close()
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		return nil, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		return nil, fmt.Errorf("代理 CONNECT %s 失败: %s", target, resp.Status)
	}
	_ = conn.SetDeadline(time.Time{})
	if br.Buffered() > 0 {
		// 代理在 200 之后可能已预读了字节,包一层保住它们。
		return &bufferedConn{Conn: conn, r: br}, nil
	}
	return conn, nil
}

// bufferedConn 在 CONNECT 握手后保留 bufio 里已缓冲的字节。
type bufferedConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufferedConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// decodeJSONMap 把响应体解析成 map[string]any(token 端点等 JSON 对象响应用)。
func decodeJSONMap(r io.Reader) (map[string]any, error) {
	var m map[string]any
	if err := json.NewDecoder(r).Decode(&m); err != nil {
		return nil, err
	}
	return m, nil
}

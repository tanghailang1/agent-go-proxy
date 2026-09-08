package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/smtp"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 手写最小 IMAP/SMTP 客户端(XOAUTH2),供 protocol=imap 的账号收发信。零第三方依赖,
// 风格对齐工程里手写的 cdp_ws.go。IMAP 走 outlook.office365.com:993(隐式 TLS),
// SMTP 走 smtp.office365.com:587(STARTTLS)。裸 TCP 经本地代理 CONNECT 隧道。
const (
	imapHostPort = "outlook.office365.com:993"
	smtpHost     = "smtp.office365.com"
	smtpHostPort = "smtp.office365.com:587"
)

// imapFolderMap 把页面上的文件夹 key 映射到 Outlook IMAP 的文件夹名。
var imapFolderMap = map[string]string{
	"inbox":        "INBOX",
	"sentitems":    "Sent",
	"drafts":       "Drafts",
	"deleteditems": "Deleted",
	"junkemail":    "Junk",
	"archive":      "Archive",
}

var imapLiteralRe = regexp.MustCompile(`\{(\d+)\}$`)
var imapUIDRe = regexp.MustCompile(`UID (\d+)`)

// imapConn 是一条已认证的 IMAP 连接。
type imapConn struct {
	conn *tls.Conn
	r    *bufio.Reader
	tag  int
}

// imapDialAuth 建连 + XOAUTH2 认证。
func imapDialAuth(ctx context.Context, email, token string) (*imapConn, error) {
	tconn, err := dialOutlookTLS(ctx, imapHostPort)
	if err != nil {
		return nil, fmt.Errorf("连接 IMAP 失败: %w", err)
	}
	c := &imapConn{conn: tconn, r: bufio.NewReader(tconn)}
	// 读服务器问候(* OK ...)。
	if _, err := c.r.ReadString('\n'); err != nil {
		tconn.Close()
		return nil, fmt.Errorf("读 IMAP 问候失败: %w", err)
	}
	sasl := base64.StdEncoding.EncodeToString([]byte("user=" + email + "\x01auth=Bearer " + token + "\x01\x01"))
	tag := c.nextTag()
	if _, err := fmt.Fprintf(c.conn, "%s AUTHENTICATE XOAUTH2 %s\r\n", tag, sasl); err != nil {
		tconn.Close()
		return nil, err
	}
	lines, _, err := c.readResponse(tag)
	if err != nil {
		// XOAUTH2 认证失败时服务器先回一个 `+ <base64 json>` continuation,需再发一个空行拿最终 NO。
		fmt.Fprintf(c.conn, "\r\n")
		c.readResponse(tag)
		tconn.Close()
		return nil, fmt.Errorf("IMAP XOAUTH2 认证失败: %v", err)
	}
	_ = lines
	// 认证后给整条会话设一个总超时,防某步读挂住(dialOutlookTLS 握手后已清掉握手 deadline)。
	_ = tconn.SetDeadline(time.Now().Add(60 * time.Second))
	return c, nil
}

func (c *imapConn) nextTag() string {
	c.tag++
	return fmt.Sprintf("a%03d", c.tag)
}

// readResponse 读到给定 tag 的完成行为止。返回所有逻辑行、遇到的 literal 字节块(按出现顺序)。
func (c *imapConn) readResponse(tag string) ([]string, [][]byte, error) {
	var lines []string
	var literals [][]byte
	for {
		line, lits, err := c.readLogicalLine()
		if len(lits) > 0 {
			literals = append(literals, lits...)
		}
		if line != "" {
			lines = append(lines, line)
		}
		if err != nil {
			return lines, literals, err
		}
		if strings.HasPrefix(line, tag+" ") {
			rest := strings.TrimSpace(line[len(tag):])
			if strings.HasPrefix(strings.ToUpper(rest), "OK") {
				return lines, literals, nil
			}
			return lines, literals, fmt.Errorf("%s", rest)
		}
	}
}

// readLogicalLine 读一整条 IMAP 逻辑行:遇到行尾 {N} 就读 N 字节 literal 再接着读剩余部分。
// 返回拼好的整行文本(含 literal 内联)与本行内出现的 literal 字节块。
func (c *imapConn) readLogicalLine() (string, [][]byte, error) {
	var sb strings.Builder
	var lits [][]byte
	for {
		chunk, err := c.r.ReadString('\n')
		sb.WriteString(chunk)
		if err != nil {
			return sb.String(), lits, err
		}
		trimmed := strings.TrimRight(chunk, "\r\n")
		if m := imapLiteralRe.FindStringSubmatch(trimmed); m != nil {
			n, _ := strconv.Atoi(m[1])
			buf := make([]byte, n)
			if _, err := io.ReadFull(c.r, buf); err != nil {
				return sb.String(), lits, err
			}
			sb.Write(buf)
			lits = append(lits, buf)
			continue // literal 之后本行可能还有内容
		}
		return sb.String(), lits, nil
	}
}

func (c *imapConn) cmd(format string, args ...any) ([]string, [][]byte, error) {
	tag := c.nextTag()
	if _, err := fmt.Fprintf(c.conn, tag+" "+format+"\r\n", args...); err != nil {
		return nil, nil, err
	}
	return c.readResponse(tag)
}

// selectFolder 选中文件夹,返回其中邮件总数(EXISTS)。
func (c *imapConn) selectFolder(folderKey string) (int, error) {
	name := imapFolderMap[folderKey]
	if name == "" {
		name = "INBOX"
	}
	lines, _, err := c.cmd(`SELECT "%s"`, name)
	if err != nil {
		return 0, fmt.Errorf("选择文件夹 %s 失败: %w", name, err)
	}
	exists := 0
	for _, ln := range lines {
		if strings.HasSuffix(strings.TrimRight(ln, "\r\n"), " EXISTS") {
			fields := strings.Fields(ln)
			if len(fields) >= 2 {
				exists, _ = strconv.Atoi(fields[1])
			}
		}
	}
	return exists, nil
}

func (c *imapConn) logout() {
	if c == nil || c.conn == nil {
		return
	}
	fmt.Fprintf(c.conn, "%s LOGOUT\r\n", c.nextTag())
	c.conn.Close()
}

// imapFetchListItem 是列表视图一行的原始素材。
type imapFetchItem struct {
	UID    string
	Seen   bool
	Header textproto.MIMEHeader
}

// fetchRange 拉取序号 [lo, hi] 的 UID/FLAGS/头部(SUBJECT/FROM/DATE)。
func (c *imapConn) fetchRange(lo, hi int) ([]imapFetchItem, error) {
	if lo < 1 {
		lo = 1
	}
	if hi < lo {
		return nil, nil
	}
	lines, lits, err := c.cmd("FETCH %d:%d (UID FLAGS BODY.PEEK[HEADER.FIELDS (SUBJECT FROM DATE)])", lo, hi)
	if err != nil {
		return nil, err
	}
	// 每个 `* N FETCH (...)` 对应一个头部 literal,按出现顺序配对。
	items := []imapFetchItem{}
	li := 0
	for _, ln := range lines {
		if !strings.HasPrefix(ln, "* ") || !strings.Contains(ln, " FETCH ") {
			continue
		}
		it := imapFetchItem{}
		if m := imapUIDRe.FindStringSubmatch(ln); m != nil {
			it.UID = m[1]
		}
		it.Seen = strings.Contains(ln, `\Seen`)
		if li < len(lits) {
			it.Header = parseMIMEHeader(lits[li])
			li++
		}
		items = append(items, it)
	}
	return items, nil
}

// fetchRawByUID 按 UID 拉整封原始邮件。
func (c *imapConn) fetchRawByUID(uid string) ([]byte, error) {
	if !isAllDigits(uid) {
		return nil, fmt.Errorf("非法邮件 UID")
	}
	_, lits, err := c.cmd("UID FETCH %s (BODY.PEEK[])", uid)
	if err != nil {
		return nil, err
	}
	if len(lits) == 0 {
		return nil, fmt.Errorf("邮件不存在或已删除")
	}
	return lits[0], nil
}

// ---- proxyServer 上的 IMAP 邮件操作(与 OWA/Graph 归一化结构一致) ----

func (p *proxyServer) imapMailList(ctx context.Context, email, token, folder string, top int, offset int) ([]map[string]any, int, error) {
	c, err := imapDialAuth(ctx, email, token)
	if err != nil {
		return nil, 0, err
	}
	defer c.logout()
	exists, err := c.selectFolder(folder)
	if err != nil {
		return nil, 0, err
	}
	if exists == 0 || offset >= exists {
		return []map[string]any{}, 0, nil
	}
	// 从新到旧:序号大的是新的。取 [hi-top+1, hi],hi = exists-offset。
	hi := exists - offset
	lo := hi - top + 1
	items, err := c.fetchRange(lo, hi)
	if err != nil {
		return nil, 0, err
	}
	// 翻转成从新到旧。
	out := make([]map[string]any, 0, len(items))
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		subject := decodeMIMEWord(it.Header.Get("Subject"))
		addr, name := parseAddress(it.Header.Get("From"))
		out = append(out, map[string]any{
			// IMAP 的 UID 只在单个文件夹内唯一,所以把文件夹编进 id,详情页据此重新 SELECT。
			"id":        folder + ":" + it.UID,
			"subject":   subject,
			"from":      addr,
			"from_name": name,
			"received":  it.Header.Get("Date"),
			"is_read":   it.Seen,
			"preview":   "",
		})
	}
	remaining := exists - offset - len(items)
	return out, remaining, nil
}

func (p *proxyServer) imapMailMessage(ctx context.Context, email, token, mid, bodyType string) (map[string]any, error) {
	// mid 形如 "<folderKey>:<uid>"(imapMailList 拼的);兼容纯 uid 时按 inbox。
	folder, uid := "inbox", mid
	if i := strings.LastIndex(mid, ":"); i >= 0 {
		folder, uid = mid[:i], mid[i+1:]
	}
	c, err := imapDialAuth(ctx, email, token)
	if err != nil {
		return nil, err
	}
	defer c.logout()
	if _, err := c.selectFolder(folder); err != nil {
		return nil, err
	}
	raw, err := c.fetchRawByUID(uid)
	if err != nil {
		return nil, err
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("解析邮件失败: %w", err)
	}
	ctype, content := extractMailBody(msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), msg.Body, bodyType == "html")
	addr, name := parseAddress(msg.Header.Get("From"))
	to := []map[string]any{}
	for _, a := range parseAddressList(msg.Header.Get("To")) {
		to = append(to, map[string]any{"address": a.Address, "name": a.Name})
	}
	return map[string]any{
		"id":              mid,
		"subject":         decodeMIMEWord(msg.Header.Get("Subject")),
		"from":            addr,
		"from_name":       name,
		"to":              to,
		"received":        msg.Header.Get("Date"),
		"is_read":         true,
		"conversation_id": "",
		"body_type":       ctype,
		"body":            content,
	}, nil
}

func (p *proxyServer) imapInboxCandidates(ctx context.Context, email, token string, top int) ([]mailTextCandidate, error) {
	c, err := imapDialAuth(ctx, email, token)
	if err != nil {
		return nil, err
	}
	defer c.logout()
	exists, err := c.selectFolder("inbox")
	if err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, nil
	}
	hi := exists
	lo := hi - top + 1
	if lo < 1 {
		lo = 1
	}
	out := []mailTextCandidate{}
	// 从新到旧逐封取整信解析纯文本。
	for seq := hi; seq >= lo; seq-- {
		_, lits, err := c.cmd("FETCH %d (BODY.PEEK[])", seq)
		if err != nil || len(lits) == 0 {
			continue
		}
		msg, err := mail.ReadMessage(bytes.NewReader(lits[0]))
		if err != nil {
			continue
		}
		ctype, text := extractMailBody(msg.Header.Get("Content-Type"), msg.Header.Get("Content-Transfer-Encoding"), msg.Body, false)
		// 纯 HTML 邮件(无 text/plain 部分)要先去标签转纯文本再拿去取码,
		// 否则 <style> 里的十六进制颜色(如 ChatGPT 邮件的 #202123)会被 [0-9]{6} 正则误当验证码。
		if ctype == "html" {
			text = htmlToText(text)
		}
		addr, _ := parseAddress(msg.Header.Get("From"))
		subject := decodeMIMEWord(msg.Header.Get("Subject"))
		out = append(out, mailTextCandidate{
			Subject:  subject,
			From:     addr,
			Received: msg.Header.Get("Date"),
			Text:     strings.Join([]string{text, subject}, "\n"),
		})
	}
	return out, nil
}

// imapSMTPSend 经 SMTP(STARTTLS + XOAUTH2)发信。
func (p *proxyServer) imapSMTPSend(ctx context.Context, email, token string, in outlookSendInput) error {
	recipients, err := smtpRecipients(in.To)
	if err != nil {
		return err
	}
	raw := buildRFC822(email, recipients, in)

	conn, err := dialOutlookPlain(ctx, smtpHostPort)
	if err != nil {
		return fmt.Errorf("连接 SMTP 失败: %w", err)
	}
	client, err := smtp.NewClient(conn, smtpHost)
	if err != nil {
		conn.Close()
		return err
	}
	defer client.Close()
	if err := client.Hello("localhost"); err != nil {
		return err
	}
	if err := client.StartTLS(&tls.Config{ServerName: smtpHost}); err != nil {
		return fmt.Errorf("SMTP STARTTLS 失败: %w", err)
	}
	if err := client.Auth(&xoauth2Auth{user: email, token: token}); err != nil {
		return fmt.Errorf("SMTP XOAUTH2 认证失败: %w", err)
	}
	if err := client.Mail(email); err != nil {
		return err
	}
	for _, rcpt := range recipients {
		if err := client.Rcpt(rcpt); err != nil {
			return err
		}
	}
	wc, err := client.Data()
	if err != nil {
		return err
	}
	if _, err := wc.Write(raw); err != nil {
		wc.Close()
		return err
	}
	if err := wc.Close(); err != nil {
		return err
	}
	return client.Quit()
}

// xoauth2Auth 实现 net/smtp.Auth 的 XOAUTH2。
type xoauth2Auth struct{ user, token string }

func (a *xoauth2Auth) Start(*smtp.ServerInfo) (string, []byte, error) {
	return "XOAUTH2", []byte("user=" + a.user + "\x01auth=Bearer " + a.token + "\x01\x01"), nil
}

func (a *xoauth2Auth) Next(fromServer []byte, more bool) ([]byte, error) {
	if more {
		// 认证失败时服务器回 base64 错误 challenge,回空行拿最终失败。
		return []byte{}, nil
	}
	return nil, nil
}

func smtpRecipients(to string) ([]string, error) {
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
		return nil, fmt.Errorf("请填写收件人")
	}
	return out, nil
}

// buildRFC822 拼一封最简 RFC822 邮件。正文默认纯文本(html 时 Content-Type 换成 text/html)。
func buildRFC822(from string, to []string, in outlookSendInput) []byte {
	ctype := "text/plain; charset=UTF-8"
	if strings.EqualFold(strings.TrimSpace(in.BodyType), "html") {
		ctype = "text/html; charset=UTF-8"
	}
	var b strings.Builder
	b.WriteString("From: " + from + "\r\n")
	b.WriteString("To: " + strings.Join(to, ", ") + "\r\n")
	b.WriteString("Subject: " + mime.QEncoding.Encode("UTF-8", in.Subject) + "\r\n")
	b.WriteString("Date: " + time.Now().Format(time.RFC1123Z) + "\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: " + ctype + "\r\n")
	b.WriteString("Content-Transfer-Encoding: 8bit\r\n")
	b.WriteString("\r\n")
	b.WriteString(strings.ReplaceAll(in.Body, "\n", "\r\n"))
	return []byte(b.String())
}

// ---- MIME 解析辅助 ----

func parseMIMEHeader(headerBytes []byte) textproto.MIMEHeader {
	// textproto 需要以空行结尾。
	buf := append(bytes.TrimRight(headerBytes, "\r\n"), []byte("\r\n\r\n")...)
	h, err := textproto.NewReader(bufio.NewReader(bytes.NewReader(buf))).ReadMIMEHeader()
	if err != nil && len(h) == 0 {
		return textproto.MIMEHeader{}
	}
	return h
}

var mimeWordDecoder = &mime.WordDecoder{}

func decodeMIMEWord(s string) string {
	if s == "" {
		return ""
	}
	if d, err := mimeWordDecoder.DecodeHeader(s); err == nil {
		return d
	}
	return s
}

func parseAddress(s string) (addr, name string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	if a, err := mail.ParseAddress(s); err == nil {
		return a.Address, decodeMIMEWord(a.Name)
	}
	return s, ""
}

func parseAddressList(s string) []*mail.Address {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	if list, err := mail.ParseAddressList(s); err == nil {
		for _, a := range list {
			a.Name = decodeMIMEWord(a.Name)
		}
		return list
	}
	return nil
}

// extractMailBody 从邮件体里挖出正文。wantHTML=true 优先 text/html,否则优先 text/plain。
// 返回 ("html"|"text", 内容)。递归处理 multipart,按 CTE 解码 base64/quoted-printable。
// cte 是整封信顶层的 Content-Transfer-Encoding:单份邮件(非 multipart)的正文
// 只有靠它才能解码,multipart 时顶层一般是 7bit/8bit,decodeCTE 会原样放行。
func extractMailBody(contentType, cte string, body io.Reader, wantHTML bool) (string, string) {
	data, _ := io.ReadAll(body)
	data = decodeCTE(cte, data)
	plain, html := walkMIME(contentType, data)
	if wantHTML && html != "" {
		return "html", html
	}
	if !wantHTML && plain != "" {
		return "text", plain
	}
	if plain != "" {
		return "text", plain
	}
	if html != "" {
		return "html", html
	}
	return "text", strings.TrimSpace(string(data))
}

// walkMIME 递归收集 text/plain 与 text/html 内容。
func walkMIME(contentType string, data []byte) (plain, html string) {
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType == "" {
		mediaType = "text/plain"
	}
	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return "", ""
		}
		mr := multipart.NewReader(bytes.NewReader(data), boundary)
		for {
			part, err := mr.NextPart()
			if err != nil {
				break
			}
			partData, _ := io.ReadAll(part)
			partData = decodeCTE(part.Header.Get("Content-Transfer-Encoding"), partData)
			p, h := walkMIME(part.Header.Get("Content-Type"), partData)
			if p != "" && plain == "" {
				plain = p
			}
			if h != "" && html == "" {
				html = h
			}
		}
		return plain, html
	}
	text := strings.TrimSpace(string(data))
	switch {
	case strings.HasPrefix(mediaType, "text/html"):
		return "", text
	case strings.HasPrefix(mediaType, "text/"):
		return text, ""
	default:
		return "", ""
	}
}

func decodeCTE(cte string, data []byte) []byte {
	switch strings.ToLower(strings.TrimSpace(cte)) {
	case "base64":
		if dec, err := base64.StdEncoding.DecodeString(stripWhitespace(string(data))); err == nil {
			return dec
		}
	case "quoted-printable":
		if dec, err := io.ReadAll(quotedprintable.NewReader(bytes.NewReader(data))); err == nil {
			return dec
		}
	}
	return data
}

var (
	htmlStyleScriptRe = regexp.MustCompile(`(?is)<(style|script|head)[^>]*>.*?</(style|script|head)>`)
	htmlTagRe         = regexp.MustCompile(`(?s)<[^>]+>`)
	htmlBlankLineRe   = regexp.MustCompile(`[ \t]*\n[ \t]*(\n[ \t]*)+`)
)

// htmlToText 把邮件 HTML 粗略转纯文本:先整段删掉 style/script/head(里面的 CSS 十六进制
// 颜色会污染验证码识别),再删所有标签、还原实体。只求「能拿去取码」,不追求排版。
func htmlToText(s string) string {
	s = htmlStyleScriptRe.ReplaceAllString(s, " ")
	s = htmlTagRe.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	s = htmlBlankLineRe.ReplaceAllString(s, "\n")
	return strings.TrimSpace(s)
}

func stripWhitespace(s string) string {
	return strings.NewReplacer("\r", "", "\n", "", " ", "", "\t", "").Replace(s)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

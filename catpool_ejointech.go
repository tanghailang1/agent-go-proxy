package main

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type catPoolSMS struct {
	Slot     string `json:"slot"`
	Sender   string `json:"sender"`
	Received string `json:"received"`
	Content  string `json:"content"`
	MsgCount int    `json:"message_count"`
}

type catPoolStoredCookie struct {
	Name    string    `json:"name"`
	Value   string    `json:"value"`
	Path    string    `json:"path,omitempty"`
	Domain  string    `json:"domain,omitempty"`
	Expires time.Time `json:"expires,omitempty"`
}

const catPoolSessionFallbackTTL = 30 * time.Minute

var catPoolInboxDataRE = regexp.MustCompile(`splitPortDataFormat\('\s*(\{.*?\})\s*',`) // 测试设备的短信列表内嵌 JSON。

func catPoolDeviceBaseURL(device CatPoolDevice) (*url.URL, error) {
	base, err := url.Parse(device.BaseURL)
	if err != nil {
		return nil, err
	}
	base.Path, base.RawQuery, base.Fragment = "", "", ""
	return base, nil
}

func catPoolLogin(device CatPoolDevice) (string, time.Time, error) {
	base, err := catPoolDeviceBaseURL(device)
	if err != nil {
		return "", time.Time{}, err
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return "", time.Time{}, err
	}
	client := &http.Client{Jar: jar, Timeout: 12 * time.Second}
	loginURL := base.ResolveReference(&url.URL{Path: "/login_en.html"})
	response, err := client.Get(loginURL.String())
	if err != nil {
		return "", time.Time{}, err
	}
	response.Body.Close()
	var nonce string
	for _, cookie := range jar.Cookies(loginURL) {
		if strings.HasPrefix(cookie.Name, "auth_") {
			nonce = cookie.Value
			break
		}
	}
	if nonce == "" {
		return "", time.Time{}, errors.New("测试猫池没有返回登录 nonce Cookie")
	}
	digest := md5.Sum([]byte(device.Username + ":" + device.Password + ":" + nonce))
	form := url.Values{"encoded": {device.Username + ":" + hex.EncodeToString(digest[:])}, "nonce": {""}, "loginStatus": {"-1"}}
	response, err = client.PostForm(loginURL.String(), form)
	if err != nil {
		return "", time.Time{}, err
	}
	response.Body.Close()
	cookies := jar.Cookies(base)
	if len(cookies) == 0 {
		return "", time.Time{}, errors.New("测试猫池登录后没有返回会话 Cookie")
	}
	expiresAt := time.Now().Add(catPoolSessionFallbackTTL)
	stored := make([]catPoolStoredCookie, 0, len(cookies))
	for _, cookie := range cookies {
		stored = append(stored, catPoolStoredCookie{Name: cookie.Name, Value: cookie.Value, Path: cookie.Path, Domain: cookie.Domain, Expires: cookie.Expires})
		if !cookie.Expires.IsZero() && cookie.Expires.Before(expiresAt) {
			expiresAt = cookie.Expires
		}
	}
	raw, err := json.Marshal(stored)
	return string(raw), expiresAt, err
}

// ensureCatPoolDeviceSession 检查设备是否登录，若已过期或即将过期（3分钟内），自动重新登录并更新数据库。
func ensureCatPoolDeviceSession(ctx context.Context, store *Store, device CatPoolDevice) (CatPoolDevice, error) {
	if !device.Enabled {
		return device, errors.New("CatPool已禁用")
	}
	if strings.TrimSpace(device.AuthCookies) != "" && !device.AuthExpiresAt.IsZero() && time.Now().Add(3*time.Minute).Before(device.AuthExpiresAt) {
		return device, nil
	}
	return forceLoginCatPoolDeviceSession(ctx, store, device)
}

// forceLoginCatPoolDeviceSession 强制重新向设备发起登录，刷新 Cookie 并写入数据库。
func forceLoginCatPoolDeviceSession(ctx context.Context, store *Store, device CatPoolDevice) (CatPoolDevice, error) {
	if !device.Enabled {
		return device, errors.New("CatPool已禁用")
	}
	cookies, expiresAt, err := catPoolLogin(device)
	if err != nil {
		return device, fmt.Errorf("自动登录CatPool %s 失败: %w", device.Name, err)
	}
	if err := store.UpdateCatPoolDeviceSession(ctx, device.ID, cookies, expiresAt); err != nil {
		return device, fmt.Errorf("保存CatPool %s 会话失败: %w", device.Name, err)
	}
	device.AuthCookies = cookies
	device.AuthExpiresAt = expiresAt
	return device, nil
}

func catPoolSessionClient(device CatPoolDevice) (*http.Client, *url.URL, error) {
	if strings.TrimSpace(device.AuthCookies) == "" || device.AuthExpiresAt.IsZero() || !time.Now().Before(device.AuthExpiresAt) {
		return nil, nil, errors.New("未登录或登录会话已过期，请先点击“登录”")
	}
	base, err := catPoolDeviceBaseURL(device)
	if err != nil {
		return nil, nil, err
	}
	var stored []catPoolStoredCookie
	if err := json.Unmarshal([]byte(device.AuthCookies), &stored); err != nil {
		return nil, nil, errors.New("保存的猫池登录会话无效，请重新登录")
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, nil, err
	}
	cookies := make([]*http.Cookie, 0, len(stored))
	for _, cookie := range stored {
		cookies = append(cookies, &http.Cookie{Name: cookie.Name, Value: cookie.Value, Path: cookie.Path, Domain: cookie.Domain, Expires: cookie.Expires})
	}
	jar.SetCookies(base, cookies)
	return &http.Client{Jar: jar, Timeout: 12 * time.Second}, base, nil
}

func catPoolTestInbox(device CatPoolDevice) ([]catPoolSMS, error) {
	return catPoolTestInboxReload(device, false)
}

// catPoolTestInboxReload 仅读取短信页。refresh=true 模拟设备网页的「刷新」：
// 对同一收件箱页面发一次带 cache-buster 的 GET，不调用清空、发送或任何配置接口。
func catPoolTestInboxReload(device CatPoolDevice, refresh bool) ([]catPoolSMS, error) {
	client, base, err := catPoolSessionClient(device)
	if err != nil {
		return nil, err
	}
	inboxURL := base.ResolveReference(&url.URL{Path: "/goip_sms_inbox_en.html"})
	query := inboxURL.Query()
	query.Set("_", fmt.Sprintf("%d", time.Now().UnixMilli()))
	inboxURL.RawQuery = query.Encode()
	response, err := client.Get(inboxURL.String())
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("短信页返回 HTTP %d", response.StatusCode)
	}
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	match := catPoolInboxDataRE.FindSubmatch(body)
	if len(match) != 2 {
		return nil, errors.New("会话已失效或未在测试猫池短信页找到列表数据，请重新登录")
	}
	decoded := strings.ReplaceAll(string(match[1]), `\'`, `'`)
	var payload struct {
		Data [][]any `json:"data"`
	}
	if err := json.Unmarshal([]byte(decoded), &payload); err != nil {
		return nil, err
	}
	out := make([]catPoolSMS, 0, len(payload.Data))
	for _, row := range payload.Data {
		if len(row) < 6 {
			continue
		}
		content, _ := row[5].(string)
		if strings.TrimSpace(content) == "" {
			continue
		}
		slot := fmt.Sprint(row[1])
		sender, _ := row[3].(string)
		received, _ := row[4].(string)
		count := 0
		if value, ok := row[2].(float64); ok {
			count = int(value)
		}
		out = append(out, catPoolSMS{Slot: slot, Sender: sender, Received: received, Content: content, MsgCount: count})
	}
	return out, nil
}

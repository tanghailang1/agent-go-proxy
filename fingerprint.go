package main

import (
	"encoding/json"
	"math/rand"
	"net/http"
	"regexp"
	"strings"
)

// —— 身份指纹伪装（仅 OPENAI 账号直连 Codex 后端路径）——
//
// Codex CLI 会把一枚持久化的 installation_id（~/.codex/installation_id 里的 UUIDv4）连同
// User-Agent 一起发给上游，二者跨会话固定，是最强的设备指纹：换了账号打同一个上游，靠这枚
// 指纹照样能把多个账号关联到同一台机器。
//
// 伪装策略：**一条 OPENAI 账号记录固定一套指纹**。指纹在账号新增(登录)时生成、随账号一起
// 落库(openai_accounts.installation_id + ua_env)，之后不再变。请求进来选到某个账号，转发
// 出去时就用这个账号自己的指纹替换真值。这样同一个账号永远是同一台"假机器"，多个账号则彼此
// 独立，无法被关联；同时对上游按 installation_id 的缓存/风控也稳定(账号不变指纹就不变)。
//
// 指纹只固定「设备段」，**codex-tui 版本号仍以请求里的实际值为准**：ua_env 存的是 UA 里
// 版本号之外的环境段(OS/架构/终端)，转发时再套上请求带来的真实版本，避免版本错配触发风控。
//
// 涉及三处载体，必须同时改，漏一处就会露出真值：
//   - header  X-Codex-Turn-Metadata（JSON，里面有 installation_id 字段）
//   - header  User-Agent
//   - body    client_metadata.x-codex-installation-id
//   - body    client_metadata.x-codex-turn-metadata（JSON 字符串，里面又有 installation_id）
//
// window_id / session_id 一类是会话级、每会话本就在变，不是设备指纹，保持原样（动它反而会
// 破坏上游按 session 的缓存/风控预期）。

// codexFingerprint 是一次转发要用的假指纹：installationID + 完整 User-Agent。
// installationID 来自账号记录的固定值；userAgent 由账号固定的 ua_env 加请求里的真实版本拼成。
type codexFingerprint struct {
	installationID string
	userAgent      string
}

var installationIDInJSONRe = regexp.MustCompile(`("installation_id"\s*:\s*")[^"]*(")`)

var codexTUIVersionRe = regexp.MustCompile(`codex-tui/([^\s]+)`)

// UA 环境段候选池：只换「设备/终端」部分，保留客户端真实的 codex-tui 版本号（版本要与实际
// 发出的协议特性/beta flag 对得上，乱填版本可能被上游判为异常），这样既生成了新的 UA、又不
// 至于因版本错配触发 400/风控。要更激进可以把 codex-tui 版本也纳入随机。
var uaOSPool = []string{
	"Mac OS 14.2.1",
	"Mac OS 14.5",
	"Mac OS 14.6.1",
	"Mac OS 15.1",
	"Mac OS 15.2",
	"Mac OS 15.3.1",
	"Mac OS 13.6.1",
}

var uaArchPool = []string{"arm64", "arm64", "arm64", "x86_64"} // 偏向 Apple Silicon

var uaTerminalPool = []string{
	"iTerm.app/3.6.11",
	"iTerm.app/3.5.14",
	"Apple_Terminal/453",
	"Apple_Terminal/447",
	"WezTerm/20240203-110809",
	"Alacritty/0.13.2",
	"tmux/3.4",
}

const defaultCodexTUIVersion = "0.151.0-alpha.7.2"

// newInstallationID 生成一枚全新的假 installation_id(纯 UUIDv4)。账号新增时调用、落库固定。
func newInstallationID() string {
	return randUUID()
}

// newUAEnv 随机生成一段 UA「环境段」——即完整 UA 里 codex-tui 版本号之外的部分:
//
//	(Mac OS 15.1; arm64) iTerm.app/3.6.11
//
// 账号新增时调用、落库固定。转发时由 buildCodexUserAgent 套上请求里的真实版本还原成完整 UA。
func newUAEnv() string {
	os := uaOSPool[rand.Intn(len(uaOSPool))]
	arch := uaArchPool[rand.Intn(len(uaArchPool))]
	term := uaTerminalPool[rand.Intn(len(uaTerminalPool))]
	return "(" + os + "; " + arch + ") " + term
}

// buildCodexUserAgent 用账号固定的环境段 uaEnv + 请求里的真实 codex-tui 版本，拼出完整 UA:
//
//	codex-tui/<ver> (Mac OS 15.1; arm64) iTerm.app/3.6.11 (codex-tui; <ver>)
//
// 版本号沿用客户端 baseUA 里的真实值(解析不到则用默认)。uaEnv 为空时返回空串，表示该账号
// 没有指纹、不改写 UA。
func buildCodexUserAgent(uaEnv, baseUA string) string {
	uaEnv = strings.TrimSpace(uaEnv)
	if uaEnv == "" {
		return ""
	}
	ver := defaultCodexTUIVersion
	if m := codexTUIVersionRe.FindStringSubmatch(baseUA); len(m) == 2 && m[1] != "" {
		ver = m[1]
	}
	return "codex-tui/" + ver + " " + uaEnv + " (codex-tui; " + ver + ")"
}

// applyCodexFingerprintHeaders 在转发请求头上替换 User-Agent，并改写 X-Codex-Turn-Metadata
// 里的 installation_id。只应作用于发往上游的 upstreamReq.Header（别动客户端原始请求，否则
// 会污染日志/后续尝试）。
func applyCodexFingerprintHeaders(h http.Header, fp codexFingerprint) {
	if fp.userAgent != "" {
		h.Set("User-Agent", fp.userAgent)
	}
	if raw := h.Get("X-Codex-Turn-Metadata"); raw != "" && fp.installationID != "" {
		h.Set("X-Codex-Turn-Metadata", replaceInstallationIDInJSON(raw, fp.installationID))
	}
}

// rewriteCodexBodyFingerprint 改写请求体里的 client_metadata：把 x-codex-installation-id 换成
// 假 id，并把 x-codex-turn-metadata（JSON 字符串）里的 installation_id 一起换掉。返回改写后的
// 新 body；解析失败或没有 client_metadata 时原样返回。
func rewriteCodexBodyFingerprint(body []byte, installationID string) []byte {
	if installationID == "" || len(body) == 0 {
		return body
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	rawMeta, ok := obj["client_metadata"]
	if !ok {
		return body
	}
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(rawMeta, &meta); err != nil {
		return body
	}
	changed := false
	if _, exists := meta["x-codex-installation-id"]; exists {
		enc, _ := json.Marshal(installationID)
		meta["x-codex-installation-id"] = enc
		changed = true
	}
	if rawTM, exists := meta["x-codex-turn-metadata"]; exists {
		var tm string
		if json.Unmarshal(rawTM, &tm) == nil && tm != "" {
			enc, _ := json.Marshal(replaceInstallationIDInJSON(tm, installationID))
			meta["x-codex-turn-metadata"] = enc
			changed = true
		}
	}
	if !changed {
		return body
	}
	newMeta, err := json.Marshal(meta)
	if err != nil {
		return body
	}
	obj["client_metadata"] = newMeta
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

// replaceInstallationIDInJSON 把一段 JSON 文本里 "installation_id":"..." 的值替换掉。用正则而
// 非反序列化，是为了不打乱 turn-metadata 里其余字段的顺序/内容（那串是原样透传的整体）。
func replaceInstallationIDInJSON(jsonText, installationID string) string {
	if !strings.Contains(jsonText, "installation_id") {
		return jsonText
	}
	// installationID 是纯 UUID（randUUID 产出），无需再转义。
	return installationIDInJSONRe.ReplaceAllString(jsonText, `${1}`+installationID+`${2}`)
}

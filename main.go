package main

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
)

const versionSidebarMarkup = `<section class="codex-source-version" id="codex-source-version">
  <div class="codex-ver-top">
    <span class="codex-ver-brand">
      <svg viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor" stroke-width="2.2" stroke-linecap="round" stroke-linejoin="round"><polyline points="4 17 10 11 4 5"/><line x1="12" y1="19" x2="20" y2="19"/></svg>
      <span>Codex CLI</span>
    </span>
    <span class="codex-status-dot" id="codex-status-dot" title="版本状态"></span>
  </div>
  <div class="codex-ver-row">
    <span class="codex-ver-lbl">当前源码</span>
    <span class="codex-ver-code codex-source-current"><b id="codex-ver-current">加载中…</b></span>
  </div>
  <div class="codex-source-status" id="codex-ver-status">正在检查版本</div>
</section>`

const versionSidebarAssets = `<style>
.sidebar { display: flex !important; flex-direction: column !important; height: 100vh !important; max-height: 100vh !important; box-sizing: border-box !important; padding-bottom: 10px !important; overflow: hidden !important; }
.sidebar nav { flex: 1 1 auto !important; min-height: 0 !important; overflow-y: auto !important; overflow-x: hidden !important; padding-bottom: 4px !important; }
.sidebar nav::-webkit-scrollbar { width: 3px; }
.sidebar nav::-webkit-scrollbar-thumb { background: #cbd5e1; border-radius: 3px; }
.sidebar .nav-item { line-height: 1.55 !important; }
.codex-source-version { flex-shrink: 0 !important; margin: auto 0 0 !important; padding: 7px 10px !important; border: 1px solid #e2e8f0; border-radius: 8px; background: #f8fafc; box-shadow: 0 1px 2px rgba(15,23,42,.03); color: #334155; transition: all .15s ease; user-select: none; }
.codex-source-version:hover { background: #fff; border-color: #cbd5e1; box-shadow: 0 2px 5px rgba(15,23,42,.06); }
.codex-ver-top { display: flex; align-items: center; justify-content: space-between; margin-bottom: 2px; }
.codex-ver-brand { display: inline-flex; align-items: center; gap: 4px; font-size: 11px; font-weight: 700; color: #1e293b; letter-spacing: .02em; }
.codex-ver-brand svg { color: #475569; width: 12px; height: 12px; }
.codex-status-dot { width: 6px; height: 6px; border-radius: 50%; background: #94a3b8; display: inline-block; flex-shrink: 0; }
.codex-status-dot.ok { background: #10b981; box-shadow: 0 0 0 2px rgba(16,185,129,.2); }
.codex-status-dot.update { background: #f59e0b; box-shadow: 0 0 0 2px rgba(245,158,11,.2); }
.codex-status-dot.err { background: #ef4444; }
.codex-status-dot.idle { background: #94a3b8; }
.codex-ver-row { display: flex; align-items: center; justify-content: space-between; gap: 4px; margin-top: 2px; }
.codex-ver-lbl { font-size: 10.5px; color: #64748b; font-weight: 500; }
.codex-ver-code { font-family: ui-monospace, SFMono-Regular, Menlo, Consolas, monospace; font-size: 10.5px; font-weight: 700; color: #0f172a; background: #fff; border: 1px solid #cbd5e1; padding: 1px 5px; border-radius: 4px; max-width: 90px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; line-height: 1.2; }
.codex-ver-code b { font-weight: inherit; }
.codex-source-status { margin-top: 2px; font-size: 10px; color: #64748b; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; display: block; line-height: 1.2; }
.codex-source-status.ok { color: #15803d; font-weight: 600; }
.codex-source-status.update { color: #b45309; font-weight: 600; }
.codex-source-status.err { color: #b91c1c; }
.codex-source-status.idle { color: #94a3b8; }
.app.sidebar-collapsed .codex-source-version { display: none; }
</style><script>
(function(){
  const box = document.getElementById('codex-source-version');
  if (!box) return;
  const current = document.getElementById('codex-ver-current') || box.querySelector('.codex-source-current b');
  const status = document.getElementById('codex-ver-status') || box.querySelector('.codex-source-status');
  const dot = document.getElementById('codex-status-dot') || box.querySelector('.codex-status-dot');

  function render(info) {
    if (!info) return;
    if (current && info.current) current.textContent = info.current;
    if (status) {
      status.textContent = info.statusText || '已是最新';
      status.className = 'codex-source-status ' + (info.statusClass || 'ok');
      if (info.statusTitle) status.title = info.statusTitle;
    }
    if (dot) dot.className = 'codex-status-dot ' + (info.dotClass || 'ok');
  }

  let cacheObj = null;
  try {
    const raw = localStorage.getItem('codex_cli_version_cache');
    if (raw) cacheObj = JSON.parse(raw);
  } catch(e) {}

  if (cacheObj) render(cacheObj);

  const isDashboard = window.location.pathname === '/dashboard';
  if (!isDashboard) {
    if (!cacheObj) {
      if (current) current.textContent = '—';
      if (status) {
        status.textContent = '在仪表盘自动检查';
        status.className = 'codex-source-status idle';
      }
      if (dot) dot.className = 'codex-status-dot idle';
    }
    return;
  }

  if (status) status.textContent = '检查版本中…';
  fetch('/api/version?check=1', { cache: 'no-store' })
    .then(r => r.ok ? r.json() : Promise.reject())
    .then(data => {
      const codex = data.codex_cli || {};
      const ver = codex.current || '未知';
      let info = { current: ver, statusText: '已是最新源码', statusClass: 'ok', dotClass: 'ok' };
      if (codex.error) {
        info.statusText = '检查更新失败';
        info.statusClass = 'err';
        info.dotClass = 'err';
        info.statusTitle = codex.error;
      } else if (codex.update) {
        info.statusText = '发现新版 ' + (codex.latest || '');
        info.statusClass = 'update';
        info.dotClass = 'update';
        info.statusTitle = '请拉取 Codex 源码并重新编译';
      }
      render(info);
      try {
        localStorage.setItem('codex_cli_version_cache', JSON.stringify(info));
      } catch(e){}
    })
    .catch(() => {
      if (!cacheObj) {
        if (current) current.textContent = '未知';
        if (status) {
          status.textContent = '检查更新失败';
          status.className = 'codex-source-status err';
        }
        if (dot) dot.className = 'codex-status-dot err';
      }
    });
})();
</script>`

type bufferedResponseWriter struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newBufferedResponseWriter() *bufferedResponseWriter {
	return &bufferedResponseWriter{header: make(http.Header), status: http.StatusOK}
}

func (w *bufferedResponseWriter) Header() http.Header            { return w.header }
func (w *bufferedResponseWriter) WriteHeader(status int)         { w.status = status }
func (w *bufferedResponseWriter) Write(data []byte) (int, error) { return w.body.Write(data) }

func versionSidebarMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path == "/favicon.ico" || strings.HasPrefix(r.URL.Path, "/api/") || strings.HasPrefix(r.URL.Path, "/assets/") || strings.HasPrefix(r.URL.Path, "/v1/") {
			next.ServeHTTP(w, r)
			return
		}
		buffered := newBufferedResponseWriter()
		next.ServeHTTP(buffered, r)
		for key, values := range buffered.header {
			w.Header()[key] = append([]string(nil), values...)
		}
		body := buffered.body.String()
		if strings.Contains(body, `<aside class="sidebar"`) {
			body = strings.Replace(body, "</aside>", versionSidebarMarkup+"</aside>", 1)
			body = strings.Replace(body, "</body>", versionSidebarAssets+"</body>", 1)
		}
		w.WriteHeader(buffered.status)
		_, _ = io.WriteString(w, body)
	})
}

var hopByHopHeaders = map[string]struct{}{
	"connection":          {},
	"keep-alive":          {},
	"proxy-authenticate":  {},
	"proxy-authorization": {},
	"te":                  {},
	"trailer":             {},
	"trailers":            {},
	"transfer-encoding":   {},
	"upgrade":             {},
}

type config struct {
	listenAddr   string
	target       *url.URL
	claudeTarget *url.URL
	logDir       string
	dsn          string
	proxyURL     string
}

type proxyServer struct {
	cfg              config
	client           *http.Client
	proxiedClient    *http.Client
	proxiedTransport http.RoundTripper
	logs             *logWriter
	store            *Store
	recorder         *asyncRecorder
	chains           *chainRouteState
	accounts         *accountPool
	openaiLogins     *openAILoginManager
	grokLogins       *grokLoginManager
	geminiLogins     *geminiLoginManager
	outlookLogins    *outlookLoginManager // OUTLOOK 页「登录账号」(拉起 Chrome 手动登录)
	gptSignups       *gptSignupManager    // OUTLOOK 页「注册 GPT」(CDP 自动化)
	gptLogins        *gptLoginManager     // OUTLOOK 页「登录 Codex」(CDP 自动化 + HeroSMS 手机验证)
	grokSignups      *grokSignupManager   // OUTLOOK 页「注册 Grok」(调用 Grok signup skill 脚本)
	grokWebLogins    *grokWebLoginManager // OUTLOOK 页「登录 Grok」(隔离 Chrome + CDP 自动化)
	herosmsTrack     herosmsTracker       // 买过号码的后台自动取消跟踪器
	outlookJob       *batchRefreshJob     // OUTLOOK 页「刷新全部 Token」
	openaiJob        *batchRefreshJob     // OPENAI 页「刷新全部额度」
	xaiJob           *batchRefreshJob     // XAI 页「刷新全部额度」
	xaiModelsJob     *batchRefreshJob     // XAI 页「拉取全部模型」
	geminiJob        *batchRefreshJob     // GEMINI 页「刷新全部额度」

	openaiModelsJob *batchRefreshJob // OPENAI 页「拉取全部模型」

	// quotaAutoRefresh 控制「每 5 分钟定时刷新全部额度」是否开启(OPENAI 页开关,持久化在
	// app_settings)。定时 goroutine 一直在跑,每次 tick 读这个标志决定是否真去刷,所以开关
	// 一点就生效、无需重启。
	quotaAutoRefresh atomic.Bool

	// outlookAutoRefresh 控制「每 10 分钟定时刷新全部 Outlook token」是否开启(OUTLOOK 页开关,
	// 持久化在 app_settings)。与 quotaAutoRefresh 同款:goroutine 常驻、每次 tick 读标志,
	// 开关一点即生效、无需重启。
	outlookAutoRefresh atomic.Bool
}

func defaultScopedProxyURL() string {
	if v := os.Getenv("SCOPED_PROXY_URL"); v != "" {
		return v
	}
	if v := os.Getenv("LOCAL_PROXY_URL"); v != "" {
		return v
	}
	for _, port := range []string{"7890", "7899"} {
		conn, err := net.DialTimeout("tcp", "127.0.0.1:"+port, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			return "http://127.0.0.1:" + port
		}
	}
	return "http://127.0.0.1:7890"
}

var scopedLocalProxyURL = defaultScopedProxyURL()

type scopedProxyContextKey struct{}

const chainRouteCooldown = 2 * time.Minute

type chainSessionState struct {
	LastSuccessRouteID int64
	FailedUntil        map[int64]time.Time
}

type chainRouteState struct {
	mu       sync.Mutex
	sessions map[string]*chainSessionState
}

type forwardPlan struct {
	route          *APIRoute
	chainID        int64
	upstreamURL    string
	upstreamHost   string
	forwardBody    []byte
	effectiveModel string
	// accountStickyModel 是账号池粘性使用的模型 key。对 XAI/Gemini 这类
	// 会把客户端 model(gpt-5.5)改写成上游 model(grok-4.6/selected_model)的 provider，
	// 调度查找和成功绑定必须用同一个原始 key，否则同一 session 每轮都会当成新会话轮转。
	accountStickyModel string
	adaptTarget        string
	adaptState         *adapterState
	mismatch           string
	// accountAuth 非空表示走「API Key 直连」:用 OPENAI 菜单里配置的 GPT 账号
	// 凭证直接打官方 ChatGPT 后端,不经过路由/链式代理。
	accountAuth *openaiAccountAuth
	// xaiAccountAuth 非空表示走「API Key 直连」:用 XAI 菜单里配置的 Grok 账号
	// 凭证直接打 cli-chat-proxy.grok.com。
	xaiAccountAuth    *xaiAccountAuth
	geminiAccountAuth *geminiAccountAuth
	// apiKeyID 是命中的「API Key」页配置 id(account 直连路径),用于 token 明细关联。
	apiKeyID int64
	// accountCandidate 是 account 直连路径待尝试的候选账号(负载均衡/容错时逐个尝试)。
	// 鉴权(刷新+解析 token)延后到真正尝试前再做,避免为用不到的候选浪费刷新。
	accountCandidate       *OpenAIAccount
	xaiAccountCandidate    *XAIAccount
	geminiAccountCandidate *GeminiAccount
	// directJSON:直连时客户端要非流式响应。上游一律流式,拿到 SSE 后聚合成单个 JSON 返回。
	directJSON bool
	// codexFingerprint 非空表示走 OPENAI 账号直连时,要用这套假身份指纹(installation_id +
	// User-Agent)替换转发出去的头/体。指纹取自命中账号记录的固定值(账号新增时生成、落库),
	// UA 版本号再套上本次请求的真实值,见 fingerprint.go。
	codexFingerprint *codexFingerprint
}

func (p forwardPlan) poolModel() string {
	if strings.TrimSpace(p.accountStickyModel) != "" {
		return p.accountStickyModel
	}
	return p.effectiveModel
}

// openaiAccountAuth 是直连官方上游时要注入的账号凭证。
type openaiAccountAuth struct {
	AccessToken string
	AccountID   string
	Label       string
	// AccountDBID 是 openai_accounts.id,用于负载均衡状态跟踪与 token 明细关联。
	AccountDBID int64
}

type geminiAccountAuth struct {
	AccessToken string
	Email       string
	Label       string
	AccountDBID int64
}

type xaiAccountAuth struct {
	AccessToken string
	UserID      string
	Email       string
	AuthMode    string
	Label       string
	AccountDBID int64
}

// planSource 依据最终命中的转发计划算出 token 明细要记录的来源信息(尽量用 id 关联)。
func planSource(plan forwardPlan) (sourceType string, routeID, chainID, apiKeyID, accountDBID int64) {
	switch {
	case plan.accountAuth != nil || plan.xaiAccountAuth != nil || plan.geminiAccountAuth != nil:
		sourceType = "account"
		apiKeyID = plan.apiKeyID
		if plan.accountAuth != nil {
			accountDBID = plan.accountAuth.AccountDBID
		} else if plan.xaiAccountAuth != nil {
			accountDBID = plan.xaiAccountAuth.AccountDBID
		} else {
			accountDBID = plan.geminiAccountAuth.AccountDBID
		}
	case plan.chainID != 0:
		sourceType = "chain"
		chainID = plan.chainID
		if plan.route != nil {
			routeID = plan.route.ID
		}
	case plan.route != nil:
		sourceType = "route"
		routeID = plan.route.ID
	default:
		sourceType = "direct"
	}
	return sourceType, routeID, chainID, apiKeyID, accountDBID
}

// observeReasoningForDegrade 是 recorder 每条 trace 收尾后的回调,负责 Grok 账号"降智"判定。
//
// 背景:Grok 走本代理时从不流式吐 reasoning 事件(prepareGrokProxyBody 剥了 encrypted_content,
// Grok 这条端只在 response.completed 的 usage 里报 reasoning_tokens),所以"有没有 think 块"在
// 代理侧看不到,唯一能拿到的思考量信号就是 reasoning_tokens。实测降智/死循环的特征是某账号
// 连续多次响应 reasoning_tokens 恒为 0(且反复吐同一小段输出),而健康会话会穿插 reasoning>0 的轮次。
//
// 判定为降智时和 429 一样:禁用账号(available=0)+进冷却,后续请求自动切到别的账号。这里不重试
// 当前这条(响应已流式返回),死循环场景客户端下一条请求会自然落到新账号。手动启用账号时
// ClearCooldown 会清掉连零计数这条"降智标记"。
func (p *proxyServer) observeReasoningForDegrade(provider string, accountDBID int64, usage usageStats, status int) {
	// 只管 Grok/XAI 账号直连的成功响应。非 2xx 由 429/failover 那套单独处理,不掺和;
	// TotalTokens==0 说明是空/中断的轮次(如客户端提前断开),不该计入"无思考"。
	if provider != providerXAI || accountDBID == 0 {
		return
	}
	if status < 200 || status >= 300 || usage.TotalTokens == 0 {
		return
	}
	poolID := xaiPoolAccountID(accountDBID)
	streak := p.accounts.RecordReasoning(poolID, usage.ReasoningTokens)
	// 只在恰好跨过阈值的那一次动手:后续在途请求即使把计数推到 6、7 也不再重复禁用/刷日志。
	if streak != xaiDegradeZeroStreakThreshold {
		return
	}
	if err := p.store.MarkXAIAccountDegraded(context.Background(), accountDBID); err != nil {
		log.Printf("降智判定后标记 XAI 账号 %d 不可用失败: %v", accountDBID, err)
		return
	}
	// 顺手进冷却并解绑调度状态,和 429 一致,避免粘性会话还惦记着这个已禁用的账号。
	p.accounts.MarkFailure("", "", poolID, accountCooldown)
	log.Printf("降智判定:XAI 账号 %d 连续 %d 次响应 reasoning_tokens=0(疑似模型降智),已禁用并切号", accountDBID, xaiDegradeZeroStreakThreshold)
}

// localError 是代理自己产生的错误(不是上游返回的),带上要回给客户端的状态码。
type localError struct {
	status  int
	message string
}

func (e *localError) Error() string { return e.message }

func newLocalError(status int, format string, args ...any) *localError {
	return &localError{status: status, message: fmt.Sprintf(format, args...)}
}

func newChainRouteState() *chainRouteState {
	return &chainRouteState{sessions: make(map[string]*chainSessionState)}
}

func (s *chainRouteState) OrderedRoutes(chainID int64, sessionID string, routes []APIRoute) []APIRoute {
	if len(routes) == 0 {
		return nil
	}
	key := chainSessionKey(chainID, sessionID)
	now := time.Now()

	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.sessions[key]
	if state == nil {
		state = &chainSessionState{FailedUntil: make(map[int64]time.Time)}
		s.sessions[key] = state
	}
	for routeID, until := range state.FailedUntil {
		if !until.After(now) {
			delete(state.FailedUntil, routeID)
		}
	}

	lastSuccessIndex := -1
	for i, route := range routes {
		if route.ID == state.LastSuccessRouteID {
			lastSuccessIndex = i
			break
		}
	}

	out := make([]APIRoute, 0, len(routes))
	addIfReady := func(route APIRoute) {
		if until, cooling := state.FailedUntil[route.ID]; cooling && until.After(now) {
			return
		}
		out = append(out, route)
	}
	if lastSuccessIndex > 0 {
		for _, route := range routes[:lastSuccessIndex] {
			addIfReady(route)
		}
	}
	if lastSuccessIndex >= 0 {
		addIfReady(routes[lastSuccessIndex])
		for _, route := range routes[lastSuccessIndex+1:] {
			addIfReady(route)
		}
		return out
	}
	for _, route := range routes {
		addIfReady(route)
	}
	return out
}

func (s *chainRouteState) MarkFailure(chainID int64, sessionID string, routeID int64) {
	if routeID == 0 {
		return
	}
	key := chainSessionKey(chainID, sessionID)
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.sessions[key]
	if state == nil {
		state = &chainSessionState{FailedUntil: make(map[int64]time.Time)}
		s.sessions[key] = state
	}
	state.FailedUntil[routeID] = time.Now().Add(chainRouteCooldown)
}

func (s *chainRouteState) MarkSuccess(chainID int64, sessionID string, routeID int64) {
	if routeID == 0 {
		return
	}
	key := chainSessionKey(chainID, sessionID)
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.sessions[key]
	if state == nil {
		state = &chainSessionState{FailedUntil: make(map[int64]time.Time)}
		s.sessions[key] = state
	}
	state.LastSuccessRouteID = routeID
	delete(state.FailedUntil, routeID)
}

func (s *chainRouteState) ClearFailures(chainID int64, sessionID string) {
	key := chainSessionKey(chainID, sessionID)
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.sessions[key]
	if state == nil {
		return
	}
	state.FailedUntil = make(map[int64]time.Time)
}

func chainSessionKey(chainID int64, sessionID string) string {
	return fmt.Sprintf("%d:%s", chainID, fallback(sessionID, "unknown"))
}

func main() {
	if loc, err := time.LoadLocation("Asia/Shanghai"); err == nil {
		time.Local = loc
	}
	listenAddr := flag.String("listen", "127.0.0.1:8080", "local listen address")
	targetValue := flag.String("target", envOrDefault("UPSTREAM_BASE_URL", "https://chatgpt.com/backend-api/codex"), "upstream base URL for Codex requests")
	claudeTargetValue := flag.String("claude-target", envOrDefault("CLAUDE_BASE_URL", "https://api.anthropic.com"), "upstream base URL for Claude (Anthropic) requests")
	logDir := flag.String("log-dir", "log", "directory for date-based JSONL logs")
	dsn := flag.String("mysql-dsn", envOrDefault("MYSQL_DSN", "root:123456@tcp(127.0.0.1:3306)/agent_go_proxy?parseTime=true&charset=utf8mb4&loc=Asia%2FShanghai"), "MySQL DSN")
	bridgeLibrary := flag.String("codex-bridge-lib", defaultBridgeLoginBin(), "path to libcodex_bridge dynamic library")
	grokBridgeLibrary := flag.String("grok-bridge-lib", defaultGrokBridgeBin(), "path to libgrok_bridge dynamic library")
	proxyURLFlag := flag.String("proxy", defaultScopedProxyURL(), "scoped outbound proxy URL for Gemini/OpenAI/Outlook ('direct' or 'none' for direct connection)")
	flag.Parse()
	scopedLocalProxyURL = *proxyURLFlag

	target, err := url.Parse(*targetValue)
	if err != nil || target.Scheme == "" || target.Host == "" {
		log.Fatalf("invalid -target %q", *targetValue)
	}

	claudeTarget, err := url.Parse(*claudeTargetValue)
	if err != nil || claudeTarget.Scheme == "" || claudeTarget.Host == "" {
		log.Fatalf("invalid -claude-target %q", *claudeTargetValue)
	}

	if err := os.MkdirAll(*logDir, 0755); err != nil {
		log.Fatalf("create log dir: %v", err)
	}

	lw := newLogWriter(*logDir)
	defer lw.Close()

	store, err := NewStore(*dsn)
	if err != nil {
		log.Fatalf("init mysql store: %v", err)
	}
	defer store.Close()
	startTraceCleanupScheduler(store)
	recorder := newAsyncRecorder(store)
	defer recorder.Close()
	openaiLogins := newOpenAILoginManager(*bridgeLibrary, store, scopedLocalProxyURL)
	defer openaiLogins.Close()
	grokLogins := newGrokLoginManager(*grokBridgeLibrary, store, scopedLocalProxyURL)
	defer grokLogins.Close()
	geminiLogins := newGeminiLoginManager(store, scopedLocalProxyURL)
	defer geminiLogins.Close()

	// Bridge(C 库)只能从进程环境变量读代理,ABI 没有按调用传参的入口(status/tokenRefresh/modelsList
	// 只收 auth)。早期做法是每次 Bridge 调用前把 7899 写进 env、调用后还原,并用全局锁串行化,这会把
	// 批量刷额度/拉取模型的并发彻底打回串行(每次都要独占进程 env)。
	// 改为:启动时先固化主转发用的“系统代理”快照——http.ProxyFromEnvironment 首次读取后即全局缓存,
	// 这里主动触发一次,把当前(未被覆盖的)env 快照下来;随后把 7899 永久写进 env 专供 Bridge。
	// 主转发的代理已缓存、不再受 env 变化影响;拉起的 Chrome 子进程本就用 withoutProxyEnv 剥掉代理 env,
	// 也不会误吃 7899。这样 Bridge 调用无需再改 env、无需全局锁,批量任务恢复真并发。
	_, _ = http.ProxyFromEnvironment(&http.Request{URL: &url.URL{Scheme: "https", Host: "chatgpt.com"}})
	setProcessProxyEnv(scopedLocalProxyURL)

	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2: true,
		MaxIdleConns:      100,
		// 经本地代理(clash 等)时空闲隧道常被上游提前关闭,复用会得到 EOF。
		// 缩短空闲超时,减少复用失效连接的概率(配合上层重试基本消除瞬时 502)。
		IdleConnTimeout:       15 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
	proxiedTransport, err := localProxyTransport(scopedLocalProxyURL)
	if err != nil {
		log.Fatalf("init scoped local proxy: %v", err)
	}

	srv := &proxyServer{
		cfg: config{
			listenAddr:   *listenAddr,
			target:       target,
			claudeTarget: claudeTarget,
			logDir:       *logDir,
			dsn:          *dsn,
			proxyURL:     scopedLocalProxyURL,
		},
		client: &http.Client{
			Transport: transport,
			Timeout:   0,
		},
		proxiedClient: &http.Client{
			Transport: proxiedTransport,
			Timeout:   0,
		},
		proxiedTransport: proxiedTransport,
		logs:             lw,
		store:            store,
		recorder:         recorder,
		chains:           newChainRouteState(),
		accounts:         newAccountPool(),
		openaiLogins:     openaiLogins,
		grokLogins:       grokLogins,
		geminiLogins:     geminiLogins,
		outlookLogins:    newOutlookLoginManager(store, proxiedTransport),
		outlookJob:       &batchRefreshJob{},
		openaiJob:        &batchRefreshJob{},
		xaiJob:           &batchRefreshJob{},
		xaiModelsJob:     &batchRefreshJob{},
		geminiJob:        &batchRefreshJob{},

		openaiModelsJob: &batchRefreshJob{},
	}
	defer srv.outlookLogins.Close()
	srv.gptSignups = newGPTSignupManager(srv)
	defer srv.gptSignups.Close()
	srv.gptLogins = newGPTLoginManager(srv)
	defer srv.gptLogins.Close()
	// 降智检测:每条 trace 解析完 usage 后回调,统计 Grok 账号"连续无思考"次数并按需禁用。
	srv.recorder.onFinishUsage = srv.observeReasoningForDegrade
	srv.grokSignups = newGrokSignupManager(srv)
	srv.grokWebLogins = newGrokWebLoginManager(srv)
	defer srv.grokWebLogins.Close()
	defer srv.grokSignups.Close()

	// 买过号码超 125s 未用上就自动取消(login 手机验证配套)。
	herosmsCancelCtx, stopHeroSMSCancel := context.WithCancel(context.Background())
	defer stopHeroSMSCancel()
	go srv.runHeroSMSCanceler(herosmsCancelCtx)

	// 定时刷新额度的开关:默认关闭,从 app_settings 读回上次的选择。
	srv.quotaAutoRefresh.Store(false)
	if v, err := store.GetSetting(context.Background(), settingQuotaAutoRefresh, "0"); err == nil {
		srv.quotaAutoRefresh.Store(v == "1")
	}
	// 每 5 分钟刷一次全部账号额度(开关开启时),让 100% 用满的账号能被及时标记、进而不被选中。
	quotaCtx, stopQuota := context.WithCancel(context.Background())
	defer stopQuota()
	go srv.runQuotaAutoRefresh(quotaCtx)

	// 定时刷新 Outlook token 的开关:默认关闭,从 app_settings 读回上次的选择。
	srv.outlookAutoRefresh.Store(false)
	if v, err := store.GetSetting(context.Background(), settingOutlookAutoRefresh, "0"); err == nil {
		srv.outlookAutoRefresh.Store(v == "1")
	}
	// 每 10 分钟刷一次全部 Outlook 账号 token(开关开启时),让登录态在过期前被续上。
	outlookCtx, stopOutlook := context.WithCancel(context.Background())
	defer stopOutlook()
	go srv.runOutlookAutoRefresh(outlookCtx)

	router := chi.NewRouter()
	router.Use(versionSidebarMiddleware)
	router.Get("/dashboard", srv.handleOverview)
	router.Get("/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/dashboard", http.StatusFound)
	})
	router.Get("/conversations", srv.handleIndex)
	router.Get("/logs", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/conversations", http.StatusFound)
	})
	router.Get("/routes", srv.handleRoutes)
	router.Get("/chains", srv.handleChains)
	router.Get("/api-keys", srv.handleAPIKeysPage)
	router.Get("/herosms", srv.handleHeroSMS)
	router.Get("/catpool", srv.handleCatPool)
	router.Get("/openai", srv.handleOpenAI)
	router.Get("/openai/accounts/{id}", srv.handleOpenAIAccount)
	router.Get("/xai", srv.handleXAI)
	router.Get("/gemini", srv.handleGemini)
	router.Get("/outlook", srv.handleOutlook)
	router.Get("/conversations/{id}", srv.handleConversationDetail)
	router.Get("/favicon.ico", srv.handleFavicon)
	router.Head("/favicon.ico", srv.handleFavicon)
	router.Get("/assets/*", srv.handleFavicon)
	router.Head("/assets/*", srv.handleFavicon)
	router.Get("/api/dashboard", srv.handleAPIDashboard)
	router.Get("/api/overview", srv.handleAPIOverview)
	router.Get("/api/version", srv.handleAPIVersion)
	router.Get("/api/routes", srv.handleAPIRoutesList)
	router.Post("/api/routes", srv.handleAPIRouteCreate)
	router.Put("/api/routes/{id}", srv.handleAPIRouteUpdate)
	router.Post("/api/routes/{id}/test", srv.handleAPIRouteTest)
	router.Post("/api/routes/{id}/toggle", srv.handleAPIRouteToggle)
	router.Delete("/api/routes/{id}", srv.handleAPIRouteDelete)
	router.Get("/api/chains", srv.handleAPIChainsList)
	router.Post("/api/chains", srv.handleAPIChainCreate)
	router.Put("/api/chains/{id}", srv.handleAPIChainUpdate)
	router.Post("/api/chains/{id}/toggle", srv.handleAPIChainToggle)
	router.Delete("/api/chains/{id}", srv.handleAPIChainDelete)
	router.Get("/api/api-keys", srv.handleAPIKeysList)
	router.Post("/api/api-keys", srv.handleAPIKeyCreate)
	router.Put("/api/api-keys/{id}", srv.handleAPIKeyUpdate)
	router.Post("/api/api-keys/{id}/toggle", srv.handleAPIKeyToggle)
	router.Delete("/api/api-keys/{id}", srv.handleAPIKeyDelete)
	router.Get("/api/active-provider", srv.handleGetActiveProvider)
	router.Post("/api/active-provider", srv.handleSetActiveProvider)
	router.Get("/api/openai/accounts", srv.handleAPIOpenAIAccounts)
	router.Get("/api/xai/accounts", srv.handleAPIXAIAccounts)
	router.Post("/api/xai/accounts/{id}/refresh", srv.handleAPIXAIAccountRefresh)
	router.Post("/api/xai/accounts/refresh-all", srv.handleAPIXAIRefreshAllQuota)
	router.Get("/api/xai/refresh-all", srv.handleAPIXAIRefreshAllQuotaStatus)
	router.Post("/api/xai/accounts/{id}/models", srv.handleAPIXAIAccountModels)
	router.Post("/api/xai/accounts/models-all", srv.handleAPIXAIModelsAll)
	router.Get("/api/xai/models-all", srv.handleAPIXAIModelsAllStatus)
	router.Post("/api/xai/accounts/available/all", srv.handleAPIXAIAvailableAll)
	router.Post("/api/xai/accounts/{id}/available/toggle", srv.handleAPIXAIAccountAvailableToggle)
	router.Post("/api/xai/accounts/{id}/tags", srv.handleAPIXAIAccountTags)
	router.Post("/api/xai/accounts/{id}/web-login", func(w http.ResponseWriter, r *http.Request) { srv.grokWebLogins.handleStartXAI(w, r) })
	router.Delete("/api/xai/accounts/{id}", srv.handleAPIXAIAccountDelete)
	router.Post("/api/xai/logins", srv.handleAPIXAILoginStart)
	router.Get("/api/xai/logins/{id}", srv.handleAPIXAILoginStatus)
	router.Post("/api/xai/logins/{id}/cancel", srv.handleAPIXAILoginCancel)
	router.Get("/api/gemini/accounts", srv.handleAPIGeminiAccounts)
	router.Post("/api/gemini/accounts/{id}/refresh", srv.handleAPIGeminiAccountRefresh)
	router.Post("/api/gemini/accounts/refresh-all", srv.handleAPIGeminiRefreshAllQuota)
	router.Get("/api/gemini/refresh-all", srv.handleAPIGeminiRefreshAllQuotaStatus)
	router.Post("/api/gemini/accounts/{id}/models", srv.handleAPIGeminiAccountModels)
	router.Post("/api/gemini/accounts/{id}/settings", srv.handleAPIGeminiAccountSettings)
	router.Post("/api/gemini/accounts/{id}/available/toggle", srv.handleAPIGeminiAccountAvailableToggle)
	router.Delete("/api/gemini/accounts/{id}", srv.handleAPIGeminiAccountDelete)
	router.Post("/api/gemini/logins", srv.handleAPIGeminiLoginStart)
	router.Get("/api/gemini/logins/{id}", srv.handleAPIGeminiLoginStatus)
	router.Post("/api/gemini/logins/{id}/cancel", srv.handleAPIGeminiLoginCancel)
	router.Delete("/api/openai/accounts/{id}", srv.handleAPIOpenAIAccountDelete)
	router.Post("/api/openai/logins", srv.handleAPIOpenAILoginStart)
	router.Get("/api/openai/logins/{id}", srv.handleAPIOpenAILoginStatus)
	router.Post("/api/openai/logins/{id}/cancel", srv.handleAPIOpenAILoginCancel)
	router.Post("/api/openai/accounts/{id}/refresh", srv.handleAPIOpenAIAccountRefresh)
	router.Post("/api/openai/accounts/refresh-all", srv.handleAPIOpenAIRefreshAllQuota)
	router.Get("/api/openai/refresh-all", srv.handleAPIOpenAIRefreshAllQuotaStatus)
	router.Post("/api/openai/accounts/models-all", srv.handleAPIOpenAIModelsAll)
	router.Get("/api/openai/models-all", srv.handleAPIOpenAIModelsAllStatus)
	router.Post("/api/openai/accounts/{id}/models", srv.handleAPIOpenAIAccountModels)
	router.Post("/api/openai/accounts/{id}/settings", srv.handleAPIOpenAIAccountSettings)
	router.Post("/api/openai/accounts/{id}/tags", srv.handleAPIOpenAIAccountTags)
	router.Post("/api/openai/accounts/{id}/toggle", srv.handleAPIOpenAIAccountToggle)
	router.Post("/api/openai/accounts/toggle-all", srv.handleAPIOpenAIAccountsToggleAll)
	router.Get("/api/openai/quota-auto-refresh", srv.handleAPIOpenAIQuotaAutoRefresh)
	router.Post("/api/openai/quota-auto-refresh", srv.handleAPIOpenAIQuotaAutoRefreshToggle)
	router.Post("/api/outlook/logins", srv.handleAPIOutlookLoginStart)
	router.Get("/api/outlook/logins/{id}", srv.handleAPIOutlookLoginStatus)
	router.Post("/api/outlook/logins/{id}/cancel", srv.handleAPIOutlookLoginCancel)
	router.Get("/outlook/accounts/{id}", srv.handleOutlookAccountMail)
	router.Get("/outlook/mail", srv.handleOutlookMailRedirect)
	router.Get("/api/outlook/accounts", srv.handleAPIOutlookAccounts)
	router.Get("/api/outlook/valid-emails", srv.handleAPIOutlookValidEmails)
	router.Get("/api/outlook/unregistered-emails", srv.handleAPIOutlookUnregisteredEmails)
	router.Post("/api/outlook/accounts", srv.handleAPIOutlookAccountCreate)
	router.Post("/api/outlook/import", srv.handleAPIOutlookImport)
	router.Get("/api/outlook/accounts/{id}/credentials", srv.handleAPIOutlookAccountCredentials)
	router.Get("/api/outlook/accounts/{id}/messages", srv.handleAPIOutlookMailList)
	router.Get("/api/outlook/accounts/{id}/message", srv.handleAPIOutlookMailMessage)
	router.Get("/api/outlook/mail/code", srv.handleAPIOutlookMailCode)
	router.Post("/api/outlook/accounts/{id}/gpt-signup", func(w http.ResponseWriter, r *http.Request) { srv.gptSignups.handleStart(w, r) })
	router.Get("/api/gpt-signup/{id}", func(w http.ResponseWriter, r *http.Request) { srv.gptSignups.handleStatus(w, r) })
	router.Post("/api/gpt-signup/{id}/cancel", func(w http.ResponseWriter, r *http.Request) { srv.gptSignups.handleCancel(w, r) })
	router.Post("/api/outlook/accounts/{id}/gpt-login", func(w http.ResponseWriter, r *http.Request) { srv.gptLogins.handleStart(w, r) })
	router.Post("/api/outlook/accounts/{id}/gpt-login-catpool", func(w http.ResponseWriter, r *http.Request) { srv.gptLogins.handleCatPoolStart(w, r) })
	router.Get("/api/gpt-login/{id}", func(w http.ResponseWriter, r *http.Request) { srv.gptLogins.handleStatus(w, r) })
	router.Post("/api/gpt-login/{id}/cancel", func(w http.ResponseWriter, r *http.Request) { srv.gptLogins.handleCancel(w, r) })
	router.Post("/api/outlook/accounts/{id}/grok-signup", func(w http.ResponseWriter, r *http.Request) { srv.grokSignups.handleStart(w, r) })
	router.Get("/api/grok-signup/{id}", func(w http.ResponseWriter, r *http.Request) { srv.grokSignups.handleStatus(w, r) })
	router.Post("/api/grok-signup/{id}/cancel", func(w http.ResponseWriter, r *http.Request) { srv.grokSignups.handleCancel(w, r) })
	router.Post("/api/outlook/accounts/{id}/grok-login", func(w http.ResponseWriter, r *http.Request) { srv.grokWebLogins.handleStart(w, r) })
	router.Get("/api/grok-login/{id}", func(w http.ResponseWriter, r *http.Request) { srv.grokWebLogins.handleStatus(w, r) })
	router.Post("/api/grok-login/{id}/cancel", func(w http.ResponseWriter, r *http.Request) { srv.grokWebLogins.handleCancel(w, r) })
	router.Post("/api/outlook/accounts/{id}/send", srv.handleAPIOutlookAccountSend)
	router.Post("/api/outlook/mail/send", srv.handleAPIOutlookMailSend)
	router.Put("/api/outlook/accounts/{id}", srv.handleAPIOutlookAccountUpdate)
	router.Post("/api/outlook/accounts/{id}/tags", srv.handleAPIOutlookAccountTags)
	router.Post("/api/outlook/accounts/{id}/refresh", srv.handleAPIOutlookAccountRefresh)
	router.Post("/api/outlook/accounts/{id}/logout", srv.handleAPIOutlookAccountLogout)
	router.Post("/api/outlook/accounts/{id}/login", srv.handleAPIOutlookAccountAutoLogin)
	router.Post("/api/outlook/accounts/refresh-all", srv.handleAPIOutlookRefreshAll)
	router.Get("/api/outlook/refresh-all", srv.handleAPIOutlookRefreshAllStatus)
	router.Get("/api/outlook/token-auto-refresh", srv.handleAPIOutlookAutoRefresh)
	router.Post("/api/outlook/token-auto-refresh", srv.handleAPIOutlookAutoRefreshToggle)
	router.Delete("/api/outlook/accounts/{id}", srv.handleAPIOutlookAccountDelete)
	router.Get("/api/conversations", srv.handleAPIConversations)
	router.Get("/api/conversations/{id}", srv.handleAPIConversationDetail)
	router.Delete("/api/conversations/{id}", srv.handleAPIConversationDelete)
	router.Post("/api/conversations/batch-delete", srv.handleAPIConversationsBatchDelete)
	router.Get("/api/herosms/config", srv.handleAPIHeroSMSConfig)
	router.Post("/api/herosms/config", srv.handleAPIHeroSMSConfigSave)
	router.Get("/api/herosms/balance", srv.handleAPIHeroSMSBalance)
	router.Get("/api/herosms/services", srv.handleAPIHeroSMSServices)
	router.Get("/api/herosms/offers", srv.handleAPIHeroSMSOffers)
	router.Post("/api/herosms/number", srv.handleAPIHeroSMSBuyNumber)
	router.Get("/api/herosms/status", srv.handleAPIHeroSMSStatus)
	router.Post("/api/herosms/cancel", srv.handleAPIHeroSMSCancel)
	router.Post("/api/herosms/finish", srv.handleAPIHeroSMSFinish)
	router.Get("/api/herosms/activations", srv.handleAPIHeroSMSActivations)
	router.Delete("/api/herosms/activations/done", srv.handleAPIHeroSMSActivationsClearDone)
	router.Get("/api/herosms/attempt-logs", srv.handleAPIHeroSMSAttemptLogs)
	router.Get("/api/herosms/countries", srv.handleAPIHeroSMSCountries)
	router.Get("/api/herosms/blacklist", srv.handleAPIHeroSMSBlacklist)
	router.Post("/api/herosms/blacklist", srv.handleAPIHeroSMSBlacklistSave)
	router.Delete("/api/herosms/blacklist", srv.handleAPIHeroSMSBlacklistDelete)
	router.Get("/api/herosms/active", srv.handleAPIHeroSMSActive)
	router.Get("/api/catpool/devices", srv.handleAPICatPoolDevices)
	router.Post("/api/catpool/devices", srv.handleAPICatPoolDeviceCreate)
	router.Put("/api/catpool/devices/{id}", srv.handleAPICatPoolDeviceUpdate)
	router.Delete("/api/catpool/devices/{id}", srv.handleAPICatPoolDeviceDelete)
	router.Post("/api/catpool/devices/{id}/test", srv.handleAPICatPoolDeviceTest)
	router.Get("/api/catpool/devices/{id}/sms", srv.handleAPICatPoolDeviceSMS)
	router.Post("/api/catpool/devices/{id}/login", srv.handleAPICatPoolDeviceLogin)
	router.Get("/api/catpool/numbers", srv.handleAPICatPoolNumbers)
	router.Post("/api/catpool/numbers/import", srv.handleAPICatPoolNumbersImport)
	router.Put("/api/catpool/numbers/{id}/status", srv.handleAPICatPoolNumberStatus)
	router.Put("/api/catpool/numbers/{id}/reason", srv.handleAPICatPoolNumberReason)
	router.Post("/api/catpool/numbers/batch", srv.handleAPICatPoolNumbersBatch)
	router.Post("/api/catpool/numbers/batch-delete", srv.handleAPICatPoolNumbersBatchDelete)
	router.Delete("/api/catpool/numbers/{id}", srv.handleAPICatPoolNumberDelete)
	router.Get("/stats/tokens", srv.handleTokenStatsPage)
	router.Get("/api/stats/tokens", srv.handleAPITokenStats)
	router.Post("/api/conversations/{id}/tags", srv.handleAPIConversationTags)
	router.Post("/api/accounts/{id}/alias", srv.handleAPIAccountAlias)
	router.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	// /v1/* 是代理入口，必须显式注册为所有 HTTP 方法均可达。
	// 不能只依赖 NotFound/MethodNotAllowed 回调，否则 chi 会让部分
	// 已知方法（尤其 POST）在路由匹配阶段直接返回 404。
	router.Handle("/v1/*", http.HandlerFunc(srv.ServeHTTP))
	router.NotFound(srv.handleProxyFallback)
	router.MethodNotAllowed(srv.handleProxyFallback)

	httpServer := &http.Server{
		Addr:              *listenAddr,
		Handler:           router,
		ReadHeaderTimeout: 30 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("agent-go-proxy listening on http://%s\n", *listenAddr)
		fmt.Printf("codex upstream target: %s\n", target.String())
		fmt.Printf("claude upstream target: %s\n", claudeTarget.String())
		fmt.Printf("log dir: %s\n", *logDir)
		fmt.Printf("dashboard: http://%s/dashboard\n", *listenAddr)
		fmt.Printf("codex bridge library: %s\n", *bridgeLibrary)
		if isDirectProxy(scopedLocalProxyURL) {
			fmt.Printf("scoped OPENAI/XAI/GEMINI/OUTLOOK proxy: direct (no proxy)\n")
		} else {
			fmt.Printf("scoped OPENAI/XAI/GEMINI/OUTLOOK proxy: %s\n", scopedLocalProxyURL)
		}
		fmt.Printf("for Codex CLI: CODEX_HOME=/path/to/codex_home NO_PROXY=127.0.0.1,localhost no_proxy=127.0.0.1,localhost codex\n")
		errCh <- httpServer.ListenAndServe()
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	select {
	case sig := <-sigCh:
		fmt.Printf("\nreceived %s, shutting down\n", sig)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(ctx); err != nil {
			log.Printf("shutdown: %v", err)
		}
	case err := <-errCh:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("server: %v", err)
		}
	}
}

func (p *proxyServer) handleProxyFallback(w http.ResponseWriter, r *http.Request) {
	if !strings.HasPrefix(r.URL.Path, "/v1/") {
		http.NotFound(w, r)
		return
	}
	p.ServeHTTP(w, r)
}

func (p *proxyServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	provider := detectProvider(r)
	reqBody, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		p.logs.Write(logEntry{
			Timestamp:  time.Now().Format(time.RFC3339Nano),
			DurationMS: time.Since(start).Milliseconds(),
			Method:     r.Method,
			Path:       r.URL.RequestURI(),
			Status:     http.StatusBadRequest,
			Error:      err.Error(),
		})
		fmt.Printf("<- %s %s status=%d error=%s\n", r.Method, r.URL.RequestURI(), http.StatusBadRequest, err.Error())
		return
	}
	defer r.Body.Close()
	recordedReqBody := truncateBase64Images(string(reqBody))
	logModel := modelFromBody(reqBody)
	effectiveModel := logModel
	clientStream := clientWantsStream(reqBody)
	meta := requestMetaFromHeaders(r.Header, reqBody, provider)
	// Claude Code 的 quota/warmup 探测请求(max_tokens<=1,内容为 "quota"):
	// 只转发给上游让 CC 读限流状态,不落库、不写日志,避免污染看板。
	isProbe := provider == providerClaude && isClaudeQuotaProbe(reqBody)

	upstreamTarget := p.cfg.target
	if provider == providerClaude {
		upstreamTarget = p.cfg.claudeTarget
	}
	routeStyle := "openai"
	if provider == providerClaude {
		routeStyle = "anthropic"
	}

	reqProtocol := detectProtocol(r.URL.Path)
	plans, chainMode, accountMode, planErr := p.forwardPlans(r.Context(), routeStyle, upstreamTarget, r, reqProtocol, reqBody, logModel, meta.SessionID)
	failoverMode := chainMode || accountMode
	if planErr != nil {
		// 代理自己产生的错误可以指定状态码(如模型匹配不上用 400,避免 CLI 反复重试)。
		status := http.StatusServiceUnavailable
		var local *localError
		if errors.As(planErr, &local) {
			status = local.status
		}
		p.finishLocalError(w, r, start, nil, provider, status, planErr.Error(), recordedReqBody, effectiveModel, !isProbe)
		return
	}
	if len(plans) == 0 {
		msg := "链式代理所有路由都在冷却中"
		p.finishLocalError(w, r, start, nil, provider, http.StatusServiceUnavailable, msg, recordedReqBody, effectiveModel, !isProbe)
		return
	}

	var plan forwardPlan
	var resp *http.Response
	var preparedNative string
	var preparedResponseBytes int
	var preparedReadErr error
	var adapterInfo map[string]any
	var lastErr error
	var lastMismatch string
	// acquiredAccountID 记录当前持有在途计数的账号,响应彻底结束后释放(least-connections 需要)。
	var acquiredAccountID int64
	defer func() { p.accounts.Release(acquiredAccountID) }()
	for i, candidate := range plans {
		plan = candidate
		preparedNative = ""
		preparedResponseBytes = 0
		preparedReadErr = nil
		adapterInfo = nil
		effectiveModel = plan.effectiveModel
		if plan.mismatch != "" {
			lastMismatch = plan.mismatch
			if chainMode && plan.route != nil {
				p.chains.MarkFailure(plan.chainID, meta.SessionID, plan.route.ID)
			}
			if !failoverMode || i == len(plans)-1 {
				if chainMode {
					p.chains.ClearFailures(plan.chainID, meta.SessionID)
				}
				p.finishLocalError(w, r, start, &plan, provider, http.StatusMisdirectedRequest, plan.mismatch, recordedReqBody, effectiveModel, !isProbe)
				return
			}
			fmt.Printf("!! chain route failed current=%s next=%s reason=%s\n", chainPlanLabel(plans, i), chainNextLabel(plans, i), plan.mismatch)
			continue
		}
		// account 直连:尝试前解析当前候选账号的鉴权,并接管在途计数(换账号时释放上一个)。
		if accountMode && plan.accountCandidate != nil {
			if acquiredAccountID != 0 && acquiredAccountID != plan.accountCandidate.ID {
				p.accounts.Release(acquiredAccountID)
				acquiredAccountID = 0
			}
			resolved, resolveErr := p.resolveAccountAuth(r.Context(), plan.accountCandidate, plan.apiKeyID)
			if resolveErr != nil {
				lastErr = resolveErr
				p.accounts.MarkFailure(meta.SessionID, plan.poolModel(), plan.accountCandidate.ID, 0)
				if i == len(plans)-1 {
					status := http.StatusServiceUnavailable
					var local *localError
					if errors.As(resolveErr, &local) {
						status = local.status
					}
					p.finishLocalError(w, r, start, &plan, provider, status, resolveErr.Error(), recordedReqBody, effectiveModel, !isProbe)
					return
				}
				fmt.Printf("!! account auth failed id=%d next id=%d err=%v\n", plan.accountCandidate.ID, accountNextID(plans, i), resolveErr)
				continue
			}
			plan.accountAuth = resolved
			if acquiredAccountID == 0 {
				p.accounts.Acquire(plan.accountCandidate.ID)
				acquiredAccountID = plan.accountCandidate.ID
			}
			// 身份指纹伪装:用命中账号记录里固定的那套假 installation_id + UA 环境段
			// (账号新增时生成、随账号落库),UA 版本号再套上本次请求的真实值。一条账号=一套
			// 固定指纹,选到谁就用谁的。头在 doUpstream 里改(作用于 upstreamReq,不污染客户端
			// 原始请求/日志),体在这里改(client_metadata 里的两处 installation_id)。
			// 账号还没有指纹(installation_id 为空)时不改写,原样透传。
			if instID := plan.accountCandidate.InstallationID; instID != "" {
				fp := codexFingerprint{
					installationID: instID,
					userAgent:      buildCodexUserAgent(plan.accountCandidate.UAEnv, r.Header.Get("User-Agent")),
				}
				plan.codexFingerprint = &fp
				plan.forwardBody = rewriteCodexBodyFingerprint(plan.forwardBody, fp.installationID)
			}
		}
		if accountMode && plan.xaiAccountCandidate != nil {
			xaiPID := xaiPoolAccountID(plan.xaiAccountCandidate.ID)
			if acquiredAccountID != 0 && acquiredAccountID != xaiPID {
				p.accounts.Release(acquiredAccountID)
				acquiredAccountID = 0
			}
			xaiAccount := *plan.xaiAccountCandidate
			if refreshed, err := p.grokLogins.EnsureFreshAuth(r.Context(), xaiAccount); err != nil {
				log.Printf("refresh xai account %d: %v", xaiAccount.ID, err)
				lastErr = err
				p.accounts.MarkFailure(meta.SessionID, plan.poolModel(), xaiPID, 0)
				if i == len(plans)-1 {
					p.finishLocalError(w, r, start, &plan, provider, http.StatusServiceUnavailable, err.Error(), recordedReqBody, effectiveModel, !isProbe)
					return
				}
				continue
			} else {
				xaiAccount = refreshed
			}
			resolved, resolveErr := newXAIAccountAuth(xaiAccount)
			if resolveErr != nil {
				lastErr = resolveErr
				if i == len(plans)-1 {
					p.finishLocalError(w, r, start, &plan, provider, http.StatusServiceUnavailable, resolveErr.Error(), recordedReqBody, effectiveModel, !isProbe)
					return
				}
				fmt.Printf("!! xai account auth failed id=%d next id=%d err=%v\n", plan.xaiAccountCandidate.ID, accountNextID(plans, i), resolveErr)
				continue
			}
			plan.xaiAccountAuth = resolved
			if acquiredAccountID == 0 {
				p.accounts.Acquire(xaiPID)
				acquiredAccountID = xaiPID
			}
		}
		if accountMode && plan.geminiAccountCandidate != nil {
			geminiPID := geminiPoolAccountID(plan.geminiAccountCandidate.ID)
			if acquiredAccountID != 0 && acquiredAccountID != geminiPID {
				p.accounts.Release(acquiredAccountID)
				acquiredAccountID = 0
			}
			geminiAccount := *plan.geminiAccountCandidate
			if refreshed, err := p.geminiLogins.EnsureFreshAuth(r.Context(), geminiAccount); err != nil {
				log.Printf("refresh gemini account %d: %v", geminiAccount.ID, err)
				lastErr = err
				p.accounts.MarkFailure(meta.SessionID, plan.poolModel(), geminiPID, 0)
				if i == len(plans)-1 {
					p.finishLocalError(w, r, start, &plan, provider, http.StatusServiceUnavailable, err.Error(), recordedReqBody, effectiveModel, !isProbe)
					return
				}
				continue
			} else {
				geminiAccount = refreshed
			}
			resolved, resolveErr := newGeminiAccountAuth(geminiAccount)
			if resolveErr != nil {
				lastErr = resolveErr
				if i == len(plans)-1 {
					p.finishLocalError(w, r, start, &plan, provider, http.StatusServiceUnavailable, resolveErr.Error(), recordedReqBody, effectiveModel, !isProbe)
					return
				}
				continue
			}
			plan.geminiAccountAuth = resolved
			if acquiredAccountID == 0 {
				p.accounts.Acquire(geminiPID)
				acquiredAccountID = geminiPID
			}
		}
		accountNote := ""
		if plan.accountAuth != nil {
			accountNote = " account=" + plan.accountAuth.Label
		} else if plan.xaiAccountAuth != nil {
			accountNote = " xai_account=" + plan.xaiAccountAuth.Label
		} else if plan.geminiAccountAuth != nil {
			accountNote = " gemini_account=" + plan.geminiAccountAuth.Label
		}
		fmt.Printf("-> [%s] %s %s upstream=%s adapt=%s%s\n", provider, r.Method, r.URL.RequestURI(), plan.upstreamURL, fallback(plan.adaptTarget, "none"), accountNote)
		resp, err = p.doUpstream(r, plan)
		if err != nil {
			lastErr = err
			// 传输层错误(EOF / 连接失败)在账号模式下既不熔断账号、也不换账号:
			// 所有账号打的是同一个上游地址,换账号只换鉴权头、不换网络路径,同一个网络
			// 故障必然全部失败。逐个试只会让客户端多等 N×3 次徒劳重试,还会把所有账号
			// 打进冷却、把会话粘性全解绑,网络恢复后缓存命中率归零。
			// 链式代理相反:不同路由是不同的上游主机,换一个确实可能通,所以照旧。
			p.markAttemptFailure(chainMode, false, plan, meta.SessionID, 0)
			if !chainMode || i == len(plans)-1 {
				if chainMode {
					p.chains.ClearFailures(plan.chainID, meta.SessionID)
				}
				p.finishLocalError(w, r, start, &plan, provider, http.StatusBadGateway, err.Error(), recordedReqBody, effectiveModel, !isProbe)
				return
			}
			fmt.Printf("!! attempt failed current=%s next=%s error=%v\n", chainPlanLabel(plans, i), chainNextLabel(plans, i), err)
			continue
		}
		// 直连路径的 401 兜底:凭证被上游拒绝时强制刷新并重试一次。
		if plan.accountAuth != nil && resp.StatusCode == http.StatusUnauthorized {
			if retried, ok := p.retryDirectWithRefresh(r, &plan); ok {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
				resp = retried
				plans[i] = plan
				fmt.Printf("== upstream 401, refreshed credentials and retried, status=%d\n", resp.StatusCode)
			}
		}
		if plan.xaiAccountAuth != nil && resp.StatusCode == http.StatusUnauthorized {
			if refreshed, ferr := p.grokLogins.ForceRefreshAccount(r.Context(), plan.xaiAccountAuth.AccountDBID); ferr == nil {
				if resolved, rerr := newXAIAccountAuth(refreshed); rerr == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					plan.xaiAccountAuth = resolved
					resp, err = p.doUpstream(r, plan)
					if err != nil {
						lastErr = err
						p.finishLocalError(w, r, start, &plan, provider, http.StatusBadGateway, err.Error(), recordedReqBody, effectiveModel, !isProbe)
						return
					}
					plans[i] = plan
					fmt.Printf("== xai upstream 401, refreshed credentials and retried, status=%d\n", resp.StatusCode)
				}
			} else {
				log.Printf("xai upstream returned 401 and refresh failed for account %d: %v", plan.xaiAccountAuth.AccountDBID, ferr)
			}
		}
		if plan.geminiAccountAuth != nil && resp.StatusCode == http.StatusUnauthorized {
			if refreshed, ferr := p.geminiLogins.ForceRefreshAccount(r.Context(), plan.geminiAccountAuth.AccountDBID); ferr == nil {
				if resolved, rerr := newGeminiAccountAuth(refreshed); rerr == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					plan.geminiAccountAuth = resolved
					resp, err = p.doUpstream(r, plan)
					if err != nil {
						lastErr = err
						p.finishLocalError(w, r, start, &plan, provider, http.StatusBadGateway, err.Error(), recordedReqBody, effectiveModel, !isProbe)
						return
					}
					plans[i] = plan
					fmt.Printf("== gemini upstream 401, refreshed credentials and retried, status=%d\n", resp.StatusCode)
				}
			} else {
				log.Printf("gemini upstream returned 401 and refresh failed for account %d: %v", plan.geminiAccountAuth.AccountDBID, ferr)
			}
		}
		// 上游说限流/额度用尽时,顺手异步补刷一次这个账号的额度。额度数据平时只有
		// 页面上手动点才更新,靠这一下它才能自己变成「已用满」,进而被调度沉底、
		// 不再被反复选中。同一账号 60 秒内只刷一次,防止并发 429 把它刷爆。
		if accountMode && resp.StatusCode == http.StatusTooManyRequests && plan.accountCandidate != nil {
			if accountID := plan.accountCandidate.ID; p.accounts.ShouldRefreshQuota(accountID) {
				go func() {
					if err := p.openaiLogins.Refresh(accountID); err != nil {
						log.Printf("429 后补刷账号 %d 额度失败: %v", accountID, err)
					}
				}()
			}
		}
		if accountMode && resp.StatusCode == http.StatusTooManyRequests && plan.xaiAccountCandidate != nil {
			accountID := plan.xaiAccountCandidate.ID
			if err := p.store.SetXAIAccountAvailable(context.Background(), accountID, false); err != nil {
				log.Printf("429 后标记 XAI 账号 %d 不可用失败: %v", accountID, err)
			} else {
				log.Printf("429 后标记 XAI 账号 %d 不可用", accountID)
			}
		}
		if accountMode && resp.StatusCode == http.StatusTooManyRequests && plan.geminiAccountCandidate != nil {
			accountID := plan.geminiAccountCandidate.ID
			if err := p.store.SetGeminiAccountAvailable(context.Background(), accountID, false); err != nil {
				log.Printf("429 后标记 Gemini 账号 %d 不可用失败: %v", accountID, err)
			} else {
				log.Printf("429 后标记 Gemini 账号 %d 不可用", accountID)
			}
		}
		// 账号直连:上游可能用 HTTP 200 的 SSE 流内 response.failed 返回失败(如
		// "Selected model is at capacity" / 额度耗尽)。这类失败状态码仍是 200,会
		// 逃过下面「按状态码容错」的判断,被当成功、还把会话粘死在坏账号上,导致明明
		// 有额度的账号永远轮不上。所以在往客户端吐正文前先偷看流头识别它:命中就熔断
		// 当前账号(上冷却)、解绑会话粘性,并在还有候选时于同一请求内 failover。
		streamFailed := false
		if accountMode && plan.accountCandidate != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			failed, failMsg, rebuilt := peekResponsesStreamFailure(resp)
			resp.Body = rebuilt
			if failed {
				streamFailed = true
				p.accounts.MarkFailure(meta.SessionID, plan.poolModel(), plan.accountCandidate.ID, accountCooldown)
				if i < len(plans)-1 {
					_, _ = io.Copy(io.Discard, resp.Body)
					_ = resp.Body.Close()
					fmt.Printf("!! account stream failed current id=%d msg=%q next id=%d\n", plan.accountCandidate.ID, failMsg, accountNextID(plans, i))
					continue
				}
				// 最后一个候选:把失败流原样回给客户端(别吞),但下面不再 MarkSuccess。
				fmt.Printf("!! account stream failed id=%d msg=%q (无更多候选,原样回传客户端)\n", plan.accountCandidate.ID, failMsg)
			}
		}
		if shouldFailoverStatus(chainMode, accountMode, plan, resp) {
			p.markAttemptFailure(chainMode, accountMode, plan, meta.SessionID, accountFailureCooldown(resp))
			if i < len(plans)-1 {
				rawFail, _ := io.ReadAll(resp.Body)
				decodedFail := decodeResponseBody(rawFail, resp.Header.Get("Content-Encoding"))
				_ = resp.Body.Close()
				if chainMode {
					p.writeChainAttemptLog(r, start, plan, resp, recordedReqBody, decodedFail, rawFail, map[string]any{
						"chain_attempt_result": "status_failure",
						"chain_current":        chainPlanLabel(plans, i),
						"chain_next":           chainNextLabel(plans, i),
					}, !isProbe)
				}
				fmt.Printf("!! attempt returned current=%s status=%d next=%s\n", chainPlanLabel(plans, i), resp.StatusCode, chainNextLabel(plans, i))
				continue
			}
			if chainMode {
				p.chains.ClearFailures(plan.chainID, meta.SessionID)
			}
		}
		if chainMode && plan.adaptTarget != "" && resp.StatusCode >= 200 && resp.StatusCode < 300 {
			rawUp, readErr := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			chatDecoded := decodeResponseBody(rawUp, resp.Header.Get("Content-Encoding"))
			chat := parseChatResponse(chatDecoded)
			adapterInfo = chainAdapterInfo(plan, plans, i, rawUp, chatDecoded, chat, resp.Header.Get("Content-Encoding"))
			if emptyChatCompletion(chat) {
				if plan.route != nil {
					p.chains.MarkFailure(plan.chainID, meta.SessionID, plan.route.ID)
				}
				lastErr = errors.New("chain route returned empty response")
				if i < len(plans)-1 {
					adapterInfo["chain_attempt_result"] = "empty_response"
					p.writeChainAttemptLog(r, start, plan, resp, recordedReqBody, "", rawUp, adapterInfo, !isProbe)
					fmt.Printf("!! chain route empty current=%s next=%s\n", chainPlanLabel(plans, i), chainNextLabel(plans, i))
					continue
				}
				p.chains.ClearFailures(plan.chainID, meta.SessionID)
				preparedNative = adaptChatResponseToNative(plan.adaptTarget, chatDecoded, clientStream, effectiveModel, plan.adaptState)
				preparedResponseBytes = len(preparedNative)
				preparedReadErr = readErr
				adapterInfo["chain_attempt_result"] = "final_empty_response"
				break
			}
			preparedNative = adaptChatResponseToNative(plan.adaptTarget, chatDecoded, clientStream, effectiveModel, plan.adaptState)
			preparedResponseBytes = len(preparedNative)
			preparedReadErr = readErr
			adapterInfo["chain_attempt_result"] = "selected"
		}
		if resp.StatusCode < 400 {
			if chainMode && plan.route != nil {
				p.chains.MarkSuccess(plan.chainID, meta.SessionID, plan.route.ID)
			}
			if accountMode && plan.accountAuth != nil && !streamFailed {
				p.accounts.MarkSuccess(meta.SessionID, plan.poolModel(), plan.accountAuth.AccountDBID)
			}
			if accountMode && plan.xaiAccountAuth != nil && !streamFailed {
				p.accounts.MarkSuccess(meta.SessionID, plan.poolModel(), xaiPoolAccountID(plan.xaiAccountAuth.AccountDBID))
			}
			if accountMode && plan.geminiAccountAuth != nil && !streamFailed {
				p.accounts.MarkSuccess(meta.SessionID, plan.poolModel(), geminiPoolAccountID(plan.geminiAccountAuth.AccountDBID))
			}
		}
		break
	}
	if resp == nil {
		msg := fallback(lastMismatch, "链式代理没有可用路由")
		if lastErr != nil {
			msg = lastErr.Error()
		}
		p.finishLocalError(w, r, start, &plan, provider, http.StatusBadGateway, msg, recordedReqBody, effectiveModel, !isProbe)
		return
	}
	defer resp.Body.Close()

	var traceHandle *traceHandle
	if !isProbe {
		traceProvider := provider
		if plan.xaiAccountAuth != nil {
			traceProvider = providerXAI
		}
		if plan.geminiAccountAuth != nil {
			traceProvider = providerGemini
		}
		p.logs.Write(logEntry{
			Timestamp:   time.Now().Format(time.RFC3339Nano),
			Phase:       "start",
			DurationMS:  time.Since(start).Milliseconds(),
			Method:      r.Method,
			Path:        r.URL.RequestURI(),
			UpstreamURL: plan.upstreamURL,
			Model:       effectiveModel,
			RequestBody: recordedReqBody,
			RequestHdrs: sanitizeHeader(cloneHeader(r.Header)),
		})

		traceHandle = p.recorder.Start(TraceStartRecord{
			Provider:     traceProvider,
			Method:       r.Method,
			Path:         r.URL.RequestURI(),
			UpstreamURL:  plan.upstreamURL,
			Model:        effectiveModel,
			RequestBody:  recordedReqBody,
			RequestHdrs:  sanitizeHeader(cloneHeader(r.Header)),
			RequestBytes: len(reqBody),
		})
	}

	var decodedRespBody string
	var copyErr error
	var responseBytes int
	if plan.adaptTarget == "gemini_responses" && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// Gemini/Antigravity 适配路径:上游是 Gemini SSE,转换回 OpenAI Responses SSE/JSON。
		rawUp, err := io.ReadAll(resp.Body)
		geminiDecoded := decodeResponseBody(rawUp, resp.Header.Get("Content-Encoding"))
		native := convertGeminiSSEToResponses(geminiDecoded, effectiveModel, plan.adaptState, clientStream)
		if clientStream {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
		}
		w.WriteHeader(resp.StatusCode)
		_, writeErr := io.WriteString(w, native)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if err != nil {
			copyErr = err
		} else {
			copyErr = writeErr
		}
		decodedRespBody = native
		responseBytes = len(native)
	} else if plan.adaptTarget == "grok_responses" && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// Grok 直连:上游已是 Responses 风格 SSE,边流边把降级过的 custom 工具(apply_patch)
		// 回的 function_call 还原成 Codex 期待的 custom_tool_call。逐事件改写,保持实时流式。
		decoded, n, err := streamGrokRewrite(w, resp, plan.adaptState)
		decodedRespBody = decoded
		responseBytes = n
		copyErr = err
	} else if plan.adaptTarget != "" && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// 适配路径:读完上游 chat 响应,转换回原生协议(SSE/JSON)后一次性回写。
		native := preparedNative
		readErr := preparedReadErr
		if native == "" {
			rawUp, err := io.ReadAll(resp.Body)
			readErr = err
			chatDecoded := decodeResponseBody(rawUp, resp.Header.Get("Content-Encoding"))
			chat := parseChatResponse(chatDecoded)
			adapterInfo = chainAdapterInfo(plan, nil, -1, rawUp, chatDecoded, chat, resp.Header.Get("Content-Encoding"))
			adapterInfo["chain_attempt_result"] = "selected"
			native = adaptChatResponseToNative(plan.adaptTarget, chatDecoded, clientStream, effectiveModel, plan.adaptState)
		}
		if clientStream {
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
		}
		w.WriteHeader(resp.StatusCode)
		_, writeErr := io.WriteString(w, native)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if readErr != nil {
			copyErr = readErr
		} else {
			copyErr = writeErr
		}
		decodedRespBody = native
		responseBytes = fallbackInt(preparedResponseBytes, len(native))
	} else if plan.directJSON && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// 直连但客户端要非流式:上游是强制的 SSE,读完聚合成单个 Responses JSON 返回。
		rawUp, err := io.ReadAll(resp.Body)
		sse := decodeResponseBody(rawUp, resp.Header.Get("Content-Encoding"))
		jsonBody, ok := aggregateResponsesSSEToJSON(sse)
		if !ok {
			// 聚合不出来(异常流)就把解码后的原文回给客户端,别吞掉。
			jsonBody = sse
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(resp.StatusCode)
		_, writeErr := io.WriteString(w, jsonBody)
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		if err != nil {
			copyErr = err
		} else {
			copyErr = writeErr
		}
		// 记录/统计仍用原始 SSE:usage 与事件解析都依赖它,客户端拿到的 JSON 只是聚合结果。
		decodedRespBody = sse
		responseBytes = len(jsonBody)
	} else {
		// 原生透传:边读边写回(可能 gzip),记录/解析前再按 Content-Encoding 解压副本。
		copyHeaders(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		var respBody bytes.Buffer
		copyErr = copyAndFlush(w, resp.Body, &respBody)
		decodedRespBody = decodeResponseBody(respBody.Bytes(), resp.Header.Get("Content-Encoding"))
		responseBytes = respBody.Len()
	}
	recordedRespBody := truncateBase64Images(decodedRespBody)

	entry := logEntry{
		Timestamp:    time.Now().Format(time.RFC3339Nano),
		DurationMS:   time.Since(start).Milliseconds(),
		Method:       r.Method,
		Path:         r.URL.RequestURI(),
		UpstreamURL:  plan.upstreamURL,
		Model:        effectiveModel,
		Status:       resp.StatusCode,
		RequestBody:  recordedReqBody,
		ResponseBody: recordedRespBody,
		RequestHdrs:  sanitizeHeader(cloneHeader(r.Header)),
		ResponseHdrs: sanitizeHeader(cloneHeader(resp.Header)),
		AdapterInfo:  adapterInfo,
	}
	if copyErr != nil && !errors.Is(copyErr, context.Canceled) {
		entry.Error = copyErr.Error()
	}
	if !isProbe {
		p.logs.Write(entry)
	}

	sourceType, srcRouteID, srcChainID, srcAPIKeyID, srcAccountDBID := planSource(plan)
	recordProvider := provider
	if plan.xaiAccountAuth != nil {
		recordProvider = providerXAI
	}
	if plan.geminiAccountAuth != nil {
		recordProvider = providerGemini
	}
	finishRecord := TraceFinishRecord{
		Provider:      recordProvider,
		Probe:         isProbe,
		Status:        resp.StatusCode,
		DurationMS:    time.Since(start).Milliseconds(),
		ResponseBody:  recordedRespBody,
		ResponseHdrs:  sanitizeHeader(cloneHeader(resp.Header)),
		ResponseBytes: responseBytes,
		SourceType:    sourceType,
		RouteID:       srcRouteID,
		ChainID:       srcChainID,
		APIKeyID:      srcAPIKeyID,
		AccountDBID:   srcAccountDBID,
	}
	if copyErr != nil && !errors.Is(copyErr, context.Canceled) {
		finishRecord.Error = copyErr.Error()
	}
	p.recorder.Finish(traceHandle, finishRecord)
	if copyErr != nil {
		fmt.Printf("<- %s %s status=%d duration=%dms copy_error=%s\n", r.Method, r.URL.RequestURI(), resp.StatusCode, entry.DurationMS, copyErr.Error())
	} else {
		fmt.Printf("<- %s %s status=%d duration=%dms bytes=%d\n", r.Method, r.URL.RequestURI(), resp.StatusCode, entry.DurationMS, responseBytes)
	}
}

// forwardPlans 决定这次请求要依次尝试哪些转发计划,并返回是否处于「可容错重试」的模式:
// chainMode(链式代理逐路由)/ accountMode(API Key 直连多账号负载均衡)。
func (p *proxyServer) forwardPlans(ctx context.Context, routeStyle string, upstreamTarget *url.URL, r *http.Request, reqProtocol string, reqBody []byte, logModel, sessionID string) (plans []forwardPlan, chainMode bool, accountMode bool, err error) {
	// 最高优先级:请求头里的 key 命中「API Key」页配置 → 换成 GPT 账号凭证直连官方上游,
	// 按负载均衡在候选账号里逐个尝试,不走链式代理/路由。没命中则继续下面的老逻辑。
	accountPlans, ok, authErr := p.accountPlansForRequest(ctx, r, routeStyle, logModel, sessionID, upstreamTarget, reqProtocol, reqBody)
	if authErr != nil {
		return nil, false, false, authErr
	}
	if ok {
		return accountPlans, false, true, nil
	}

	chain, chainOK, err := p.store.EnabledChainProxyForStyle(ctx, routeStyle)
	if err != nil {
		log.Printf("load enabled chain proxy: %v", err)
		chainOK = false
	}
	if chainOK {
		routes := p.chains.OrderedRoutes(chain.ID, sessionID, chain.Routes)
		if len(routes) == 0 && len(chain.Routes) > 0 {
			p.chains.ClearFailures(chain.ID, sessionID)
			routes = p.chains.OrderedRoutes(chain.ID, sessionID, chain.Routes)
		}
		plans := make([]forwardPlan, 0, len(routes))
		for _, route := range routes {
			plans = append(plans, buildRoutePlan(route, chain.ID, reqProtocol, r.URL, reqBody, logModel))
		}
		return plans, true, false, nil
	}

	route, routeOK, err := p.store.EnabledAPIRouteForStyle(ctx, routeStyle)
	if err != nil {
		log.Printf("load enabled route: %v", err)
		routeOK = false
	}
	if routeOK {
		return []forwardPlan{buildRoutePlan(route, 0, reqProtocol, r.URL, reqBody, logModel)}, false, false, nil
	}
	return []forwardPlan{{
		upstreamURL:    buildUpstreamURL(upstreamTarget, r.URL),
		upstreamHost:   upstreamTarget.Host,
		forwardBody:    reqBody,
		effectiveModel: logModel,
	}}, false, false, nil
}

// accountPlansForRequest 构造「API Key 直连」路径的候选计划集:命中 api_keys 且模型有匹配账号时,
// 按 accountPool 的会话粘性 + 最少连接排序返回全部候选账号(逐个作为一个 plan),供上层做负载均衡与容错。
// 每个 plan 只带候选账号,鉴权(刷新+解析 token)延后到真正尝试前再做。
func (p *proxyServer) accountPlansForRequest(ctx context.Context, r *http.Request, routeStyle, model, sessionID string, upstreamTarget *url.URL, reqProtocol string, reqBody []byte) ([]forwardPlan, bool, error) {
	if routeStyle != "openai" {
		return nil, false, nil
	}
	// 检查是否关闭了 API Key 直连通道接管
	if directEnabled, err := p.store.GetAPIKeyDirectEnabled(ctx); err == nil && !directEnabled {
		return nil, false, nil
	}
	key := clientAPIKey(r)
	if key == "" {
		return nil, false, nil
	}
	apiKeyConfig, matched, err := p.store.MatchAPIKey(ctx, key)
	if err != nil {
		log.Printf("match api key: %v", err)
		return nil, false, nil
	}
	if !matched {
		return nil, false, nil
	}

	// 方案二：检查是否有全局直连通道接管(active_direct_provider: "openai" | "gemini" | "xai" | "by_key")
	effectiveProvider := apiKeyConfig.Provider
	if activeDirect, aerr := p.store.GetActiveDirectProvider(ctx); aerr == nil && activeDirect != "" && activeDirect != "by_key" {
		effectiveProvider = activeDirect
	}

	if effectiveProvider == "xai" {
		return p.xaiAccountPlansForRequest(ctx, r, routeStyle, model, sessionID, reqProtocol, reqBody, apiKeyConfig.ID)
	}
	if effectiveProvider == "gemini" {
		return p.geminiAccountPlansForRequest(ctx, r, routeStyle, model, sessionID, reqProtocol, reqBody, apiKeyConfig.ID)
	}

	model = strings.TrimSpace(model)
	// 如果客户端传的是 auto/default 或未指定模型，尝试自动寻找当前账号池中已配置的模型
	isAutoModel := model == "" || strings.EqualFold(model, "auto") || strings.EqualFold(model, "default")
	var candidates []OpenAIAccount
	if !isAutoModel {
		candidates, err = p.store.OpenAIAccountsForModel(ctx, model)
		if err != nil {
			log.Printf("load openai accounts for model %q: %v", model, err)
			return nil, false, newLocalError(http.StatusServiceUnavailable, "查询 GPT 账号失败: %v", err)
		}
	}

	effectiveModel := model
	if len(candidates) == 0 {
		// 自动回落: 获取当前已启用账号配置的第一个模型并改写请求体
		fallbackModel, ferr := p.store.FirstEnabledOpenAIModel(ctx)
		if ferr == nil && fallbackModel != "" {
			candidates, err = p.store.OpenAIAccountsForModel(ctx, fallbackModel)
			if err != nil {
				log.Printf("load fallback openai accounts for model %q: %v", fallbackModel, err)
				return nil, false, newLocalError(http.StatusServiceUnavailable, "查询 GPT 账号失败: %v", err)
			}
			if len(candidates) > 0 {
				effectiveModel = fallbackModel
			}
		}
	}

	if len(candidates) == 0 {
		if model == "" || isAutoModel {
			return nil, false, newLocalError(http.StatusBadRequest, "没有已启用的 GPT 账号，请先在 OPENAI 页面启用账号并选择模型")
		}
		return nil, false, newLocalError(http.StatusBadRequest,
			"没有已启用的账号配置了模型 %s，且当前账号池没有其它已启用的模型可用，请在 OPENAI 页面为某个账号选择该模型并确认「启用」是「是」", model)
	}
	// 剔除已用满(used_percent>=100,QuotaExhausted)的账号——打过去必然 429。
	selectable := make([]OpenAIAccount, 0, len(candidates))
	for _, account := range candidates {
		if !account.QuotaExhausted {
			selectable = append(selectable, account)
		}
	}
	if len(selectable) == 0 {
		selectable = candidates
	}
	ordered := p.accounts.OrderedAccounts(sessionID, effectiveModel, selectable)
	forwardBody := p.prepareCodexBackendBody(reqBody, effectiveModel)
	directJSON := !clientWantsSSE(reqBody)
	upstreamURL := buildUpstreamURL(upstreamTarget, r.URL)
	plans := make([]forwardPlan, 0, len(ordered))
	for i := range ordered {
		account := ordered[i]
		plans = append(plans, forwardPlan{
			upstreamURL:        upstreamURL,
			upstreamHost:       upstreamTarget.Host,
			forwardBody:        forwardBody,
			effectiveModel:     effectiveModel,
			accountStickyModel: effectiveModel,
			apiKeyID:           apiKeyConfig.ID,
			accountCandidate:   &account,
			directJSON:         directJSON,
		})
	}
	return plans, true, nil
}

func (p *proxyServer) geminiAccountPlansForRequest(ctx context.Context, r *http.Request, routeStyle, model, sessionID, reqProtocol string, reqBody []byte, apiKeyID int64) ([]forwardPlan, bool, error) {
	if routeStyle != "openai" {
		return nil, false, nil
	}
	if reqProtocol != "responses" {
		return nil, false, newLocalError(http.StatusBadRequest, "Gemini/Antigravity 直连暂只支持 /v1/responses，当前请求协议是 %s", fallback(reqProtocol, "unknown"))
	}
	accounts, err := p.store.EnabledGeminiAccountsForProxy(ctx)
	if err != nil {
		log.Printf("load gemini accounts: %v", err)
		return nil, false, newLocalError(http.StatusServiceUnavailable, "查询 Gemini 账号失败: %v", err)
	}
	if len(accounts) == 0 {
		return nil, false, newLocalError(http.StatusBadRequest, "没有可用的 Gemini 账号，请先在 GEMINI 页面登录账号或手动把账号「可用」切为是")
	}
	ordered := p.accounts.OrderedGeminiAccounts(sessionID, model, accounts)
	plans := make([]forwardPlan, 0, len(ordered))
	for i := range ordered {
		account := ordered[i]
		reqModel := model
		if strings.TrimSpace(account.SelectedModel) != "" {
			reqModel = account.SelectedModel
		}
		prepared := prepareGeminiProxyBody(reqProtocol, reqBody, reqModel)
		plans = append(plans, forwardPlan{upstreamURL: "https://daily-cloudcode-pa.googleapis.com/v1internal:streamGenerateContent?alt=sse", upstreamHost: "daily-cloudcode-pa.googleapis.com", forwardBody: prepared.Body, effectiveModel: prepared.Model, accountStickyModel: model, apiKeyID: apiKeyID, geminiAccountCandidate: &account, adaptTarget: "gemini_responses", adaptState: prepared.State, directJSON: !clientWantsSSE(reqBody)})
	}
	return plans, true, nil
}

func (p *proxyServer) xaiAccountPlansForRequest(ctx context.Context, r *http.Request, routeStyle, model, sessionID, reqProtocol string, reqBody []byte, apiKeyID int64) ([]forwardPlan, bool, error) {
	if routeStyle != "openai" {
		return nil, false, nil
	}
	if reqProtocol != "responses" && reqProtocol != "chat_completions" {
		return nil, false, newLocalError(http.StatusBadRequest, "XAI/Grok 直连暂只支持 /v1/responses 和 /v1/chat/completions，当前请求协议是 %s", fallback(reqProtocol, "unknown"))
	}
	accounts, err := p.store.EnabledXAIAccountsForProxy(ctx)
	if err != nil {
		log.Printf("load xai accounts: %v", err)
		return nil, false, newLocalError(http.StatusServiceUnavailable, "查询 XAI 账号失败: %v", err)
	}
	if len(accounts) == 0 {
		return nil, false, newLocalError(http.StatusBadRequest, "没有可用的 XAI/Grok 账号，请先在 XAI 页面登录账号或手动把账号「可用」切为是")
	}
	base, err := url.Parse(p.grokLogins.grokProxyBaseURL())
	if err != nil || base.Scheme == "" || base.Host == "" {
		return nil, false, newLocalError(http.StatusServiceUnavailable, "Grok proxy base URL 无效")
	}
	ordered := p.accounts.OrderedXAIAccounts(sessionID, model, accounts)
	plans := make([]forwardPlan, 0, len(ordered))
	for i := range ordered {
		account := ordered[i]
		forwardBody, effectiveModel, adaptState := prepareGrokProxyBody(reqProtocol, reqBody, model, account)
		// 只有 responses 协议且确有 custom→function 降级时,才挂响应侧改写(把 function_call
		// 还原成 custom_tool_call)。其余情况保持原有裸透传,不引入额外处理。
		adaptTarget := ""
		if reqProtocol == "responses" && adaptState != nil && len(adaptState.CustomToolNames) > 0 {
			adaptTarget = "grok_responses"
		}
		plans = append(plans, forwardPlan{
			upstreamURL:         buildUpstreamURL(base, r.URL),
			upstreamHost:        base.Host,
			forwardBody:         forwardBody,
			effectiveModel:      effectiveModel,
			accountStickyModel:  model,
			apiKeyID:            apiKeyID,
			xaiAccountCandidate: &account,
			adaptTarget:         adaptTarget,
			adaptState:          adaptState,
			directJSON:          false,
		})
	}
	return plans, true, nil
}

// resolveAccountAuth 在尝试某个候选账号前解析其鉴权:先按需刷新 access_token,再构造直连凭证。
func (p *proxyServer) resolveAccountAuth(ctx context.Context, account *OpenAIAccount, apiKeyID int64) (*openaiAccountAuth, error) {
	acc := *account
	if refreshed, err := p.openaiLogins.EnsureFreshAuth(ctx, acc); err != nil {
		log.Printf("refresh openai account %d: %v", acc.ID, err)
	} else {
		acc = refreshed
	}
	auth, err := newAccountAuth(acc)
	if err != nil {
		log.Printf("parse openai account auth (id=%d): %v", acc.ID, err)
		return nil, newLocalError(http.StatusServiceUnavailable,
			"账号 %s 的鉴权信息不可用，请重新登录", fallback(acc.Name, acc.AccountID))
	}
	return auth, nil
}

func buildRoutePlan(route APIRoute, chainID int64, reqProtocol string, requestURL *url.URL, reqBody []byte, logModel string) forwardPlan {
	plan := forwardPlan{
		route:          &route,
		chainID:        chainID,
		forwardBody:    reqBody,
		effectiveModel: logModel,
	}
	base, err := url.Parse(route.BaseURL)
	switch {
	case err != nil || base.Scheme == "" || base.Host == "":
		plan.mismatch = "启用路由的 Base URL 无效"
	case reqProtocol == route.Protocol:
		plan.upstreamURL = buildRouteUpstreamURL(route.BaseURL, reqProtocol, requestURL.RawQuery)
		plan.upstreamHost = base.Host
		plan.forwardBody = rewriteModel(reqBody, route.Model)
		plan.effectiveModel = effectiveRequestModel(plan.forwardBody, route.Model, logModel)
	case route.Protocol == "chat_completions" && (reqProtocol == "messages" || reqProtocol == "responses"):
		chatBody, state, err := adaptRequestToChat(reqProtocol, reqBody, route.Multimodal)
		if err != nil {
			plan.mismatch = "请求转换为 Chat 失败: " + err.Error()
		} else {
			plan.upstreamURL = buildRouteUpstreamURL(route.BaseURL, "chat_completions", requestURL.RawQuery)
			plan.upstreamHost = base.Host
			plan.forwardBody = rewriteModel(chatBody, route.Model)
			plan.effectiveModel = effectiveRequestModel(plan.forwardBody, route.Model, logModel)
			plan.adaptTarget = reqProtocol
			plan.adaptState = state
		}
	default:
		plan.mismatch = fmt.Sprintf("请求接口协议(%s)与启用路由(%s)不匹配", fallback(reqProtocol, "unknown"), route.Protocol)
	}
	return plan
}

func (p *proxyServer) doUpstream(r *http.Request, plan forwardPlan) (*http.Response, error) {
	const maxAttempts = 3
	var resp *http.Response
	var err error
	for attempt := 1; ; attempt++ {
		var upstreamReq *http.Request
		upstreamReq, err = http.NewRequestWithContext(r.Context(), r.Method, plan.upstreamURL, bytes.NewReader(plan.forwardBody))
		if err != nil {
			return nil, err
		}
		copyHeaders(upstreamReq.Header, r.Header)
		upstreamReq.Host = plan.upstreamHost
		if plan.route != nil {
			applyRouteAuth(upstreamReq.Header, *plan.route)
		}
		if plan.accountAuth != nil {
			applyAccountAuth(upstreamReq.Header, *plan.accountAuth)
			if plan.codexFingerprint != nil {
				applyCodexFingerprintHeaders(upstreamReq.Header, *plan.codexFingerprint)
			}
		}
		if plan.xaiAccountAuth != nil {
			applyXAIAccountAuth(upstreamReq.Header, *plan.xaiAccountAuth)
		}
		if plan.geminiAccountAuth != nil {
			applyGeminiAccountAuth(upstreamReq.Header, *plan.geminiAccountAuth)
		}
		client := p.client
		if plan.accountAuth != nil || plan.xaiAccountAuth != nil || plan.geminiAccountAuth != nil {
			client = p.proxiedClient
		}
		resp, err = client.Do(upstreamReq)
		if err == nil {
			return resp, nil
		}
		if r.Context().Err() != nil || attempt >= maxAttempts {
			return nil, err
		}
		fmt.Printf("!! upstream attempt %d/%d failed, retrying: %v\n", attempt, maxAttempts, err)
		time.Sleep(time.Duration(attempt) * 150 * time.Millisecond)
	}
}

// retryDirectWithRefresh 是直连路径的 401 兜底:强制刷新凭证后用新 token 重试一次。
// 只有拿到新响应才算成功,失败时不动原响应,由调用方把上游的 401 原样返回。
func (p *proxyServer) retryDirectWithRefresh(r *http.Request, plan *forwardPlan) (*http.Response, bool) {
	var auth *openaiAccountAuth
	var err error
	if plan.accountAuth != nil && plan.accountAuth.AccountDBID != 0 {
		// 多账号直连:只刷新当前命中的这个账号,不要动别的账号。
		auth, err = p.openaiLogins.ForceRefreshAccount(r.Context(), plan.accountAuth.AccountDBID)
	} else {
		auth, err = p.openaiLogins.ForceRefreshAuth(r.Context(), plan.accountAuth.AccessToken)
	}
	if err != nil {
		log.Printf("upstream returned 401 but refreshing credentials failed: %v", err)
		return nil, false
	}
	retryPlan := *plan
	retryPlan.accountAuth = auth
	retried, err := p.doUpstream(r, retryPlan)
	if err != nil {
		log.Printf("retry after credential refresh failed: %v", err)
		return nil, false
	}
	plan.accountAuth = auth
	return retried, true
}

func (p *proxyServer) finishLocalError(w http.ResponseWriter, r *http.Request, start time.Time, plan *forwardPlan, provider string, status int, message, recordedReqBody, model string, record bool) {
	upstreamURL := ""
	if plan != nil {
		upstreamURL = plan.upstreamURL
	}
	http.Error(w, message, status)
	if record {
		p.logs.Write(logEntry{
			Timestamp:   time.Now().Format(time.RFC3339Nano),
			DurationMS:  time.Since(start).Milliseconds(),
			Method:      r.Method,
			Path:        r.URL.RequestURI(),
			UpstreamURL: upstreamURL,
			Model:       model,
			Status:      status,
			RequestBody: recordedReqBody,
			RequestHdrs: sanitizeHeader(cloneHeader(r.Header)),
			Error:       message,
		})
		traceHandle := p.recorder.Start(TraceStartRecord{
			Provider:     provider,
			Method:       r.Method,
			Path:         r.URL.RequestURI(),
			UpstreamURL:  upstreamURL,
			Model:        model,
			RequestBody:  recordedReqBody,
			RequestHdrs:  sanitizeHeader(cloneHeader(r.Header)),
			RequestBytes: len(recordedReqBody),
		})
		p.recorder.Finish(traceHandle, TraceFinishRecord{
			Provider:   provider,
			Status:     status,
			DurationMS: time.Since(start).Milliseconds(),
			Error:      message,
		})
	}
	fmt.Printf("<- %s %s status=%d error=%s\n", r.Method, r.URL.RequestURI(), status, message)
}

func (p *proxyServer) writeChainAttemptLog(r *http.Request, start time.Time, plan forwardPlan, resp *http.Response, recordedReqBody, decodedBody string, rawBody []byte, info map[string]any, record bool) {
	if !record {
		return
	}
	if info == nil {
		info = make(map[string]any)
	}
	info["upstream_raw_body"] = truncateBase64Images(string(rawBody))
	if decodedBody != "" {
		info["upstream_decoded_body"] = truncateBase64Images(decodedBody)
	}
	p.logs.Write(logEntry{
		Timestamp:    time.Now().Format(time.RFC3339Nano),
		Phase:        "chain_attempt",
		DurationMS:   time.Since(start).Milliseconds(),
		Method:       r.Method,
		Path:         r.URL.RequestURI(),
		UpstreamURL:  plan.upstreamURL,
		Model:        plan.effectiveModel,
		Status:       resp.StatusCode,
		RequestBody:  recordedReqBody,
		ResponseBody: truncateBase64Images(decodedBody),
		RequestHdrs:  sanitizeHeader(cloneHeader(r.Header)),
		ResponseHdrs: sanitizeHeader(cloneHeader(resp.Header)),
		AdapterInfo:  info,
	})
}

// markAttemptFailure 按当前模式给失败的这一跳打上失败标记:链式代理按路由冷却,账号模式按账号熔断。
// cooldown 由上游响应决定(见 accountFailureCooldown),传 0 用默认时长。
func (p *proxyServer) markAttemptFailure(chainMode, accountMode bool, plan forwardPlan, sessionID string, cooldown time.Duration) {
	if chainMode && plan.route != nil {
		p.chains.MarkFailure(plan.chainID, sessionID, plan.route.ID)
	}
	if accountMode && plan.accountCandidate != nil {
		p.accounts.MarkFailure(sessionID, plan.poolModel(), plan.accountCandidate.ID, cooldown)
	}
	if accountMode && plan.xaiAccountCandidate != nil {
		p.accounts.MarkFailure(sessionID, plan.poolModel(), xaiPoolAccountID(plan.xaiAccountCandidate.ID), cooldown)
	}
	if accountMode && plan.geminiAccountCandidate != nil {
		p.accounts.MarkFailure(sessionID, plan.poolModel(), geminiPoolAccountID(plan.geminiAccountCandidate.ID), cooldown)
	}
}

func shouldFailoverStatus(chainMode, accountMode bool, plan forwardPlan, resp *http.Response) bool {
	if resp == nil || resp.StatusCode < 400 {
		return false
	}
	if chainMode {
		return true
	}
	if accountMode && (plan.xaiAccountCandidate != nil || plan.geminiAccountCandidate != nil) {
		// XAI/Grok/Gemini 多账号只把 429 当作账号可用性问题并切换；协议/请求体错误
		// 换账号也不会好，直接回给客户端，避免把所有账号误标不可用。
		return resp.StatusCode == http.StatusTooManyRequests
	}
	return accountMode
}

// accountFailureCooldown 按上游响应决定这个账号该冷却多久。
// 429 优先采信 Retry-After(ChatGPT 后端基本都给 60 秒),避免限流刚解除就又被跳过,
// 也避免额度类失败只冷却 90 秒、每个新会话都要再白撞一次。其余失败沿用默认。
func accountFailureCooldown(resp *http.Response) time.Duration {
	if resp == nil || resp.StatusCode != http.StatusTooManyRequests {
		return accountCooldown
	}
	clamp := func(d time.Duration) time.Duration {
		if d < accountRateLimitCooldownMin {
			return accountRateLimitCooldownMin
		}
		if d > accountRateLimitCooldownMax {
			return accountRateLimitCooldownMax
		}
		return d
	}
	value := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if seconds, err := strconv.Atoi(value); err == nil && seconds > 0 {
		return clamp(time.Duration(seconds) * time.Second)
	}
	if deadline, err := http.ParseTime(value); err == nil {
		return clamp(time.Until(deadline))
	}
	return accountRateLimitCooldownMin
}

// streamFailurePeekCap 限制「偷看流头」最多缓冲多少字节:超过还没定论就认定为正常
// 响应、放行透传,避免把长回答整个缓冲进内存、破坏账号直连的增量输出。
const streamFailurePeekCap = 512 * 1024

// multiReadCloser 把「已读走的缓冲 + 剩余流」拼成一个 io.ReadCloser,Close 仍关原始流。
type multiReadCloser struct {
	r io.Reader
	c io.Closer
}

func (m *multiReadCloser) Read(p []byte) (int, error) { return m.r.Read(p) }
func (m *multiReadCloser) Close() error               { return m.c.Close() }

// peekResponsesStreamFailure 在账号直连(Codex Responses SSE)路径上,于「还没往客户端
// 吐正文」之前偷看上游流,判断这次是不是流内失败(response.failed,如 "at capacity"/额度
// 耗尽——上游用 HTTP 200 的事件流返回,状态码骗不出问题)。
// 返回:failed 是否命中;message 失败信息(日志用);body 重新拼好的响应体(已读走的字节
// + 剩余流),无论成败都能让下游把完整内容透传给客户端。
func peekResponsesStreamFailure(resp *http.Response) (failed bool, message string, body io.ReadCloser) {
	orig := resp.Body
	enc := strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding")))
	// 压缩流没法增量解析:整体读完、解码判断,再把原始字节拼回去(此响应失去增量,但
	// event-stream 基本不压缩,属极少数情况)。
	if enc != "" && enc != "identity" {
		raw, _ := io.ReadAll(orig)
		_ = orig.Close()
		f, m := sseDecisionFromEvents(parseSSEEvents(decodeResponseBody(raw, enc)))
		return f == streamDecisionFailed, m, io.NopCloser(bytes.NewReader(raw))
	}
	// 未压缩:逐块读、边读边判,命中失败或出现正文/结束事件即停,最多缓冲 streamFailurePeekCap。
	var buf bytes.Buffer
	tmp := make([]byte, 16*1024)
	for buf.Len() < streamFailurePeekCap {
		n, readErr := orig.Read(tmp)
		if n > 0 {
			buf.Write(tmp[:n])
			if decision, m := sseDecisionFromEvents(parseSSEEvents(buf.String())); decision != streamDecisionPending {
				failed = decision == streamDecisionFailed
				message = m
				break
			}
		}
		if readErr != nil {
			break
		}
	}
	return failed, message, &multiReadCloser{r: io.MultiReader(bytes.NewReader(buf.Bytes()), orig), c: orig}
}

type streamDecision int

const (
	streamDecisionPending streamDecision = iota // 还没定论,继续读
	streamDecisionFailed                        // 命中 response.failed
	streamDecisionOK                            // 出现正文/结束事件,判为正常
)

// sseDecisionFromEvents 扫描已解析出的 Responses 事件,给出判定:
//   - 命中 response.failed → Failed(顺带取出 error.message);
//   - 出现正文(response.output* / reasoning)或结束(response.completed)→ OK;
//   - 只看到 response.created / in_progress 这类前置事件 → Pending,继续读。
func sseDecisionFromEvents(events []sseEvent) (streamDecision, string) {
	for _, ev := range events {
		name := ev.Event
		if name == "" || name == "message" {
			// 有些实现不带 event: 行,退回按 data 里的 type 判定。
			if t := sseEventType(ev.Data); t != "" {
				name = t
			}
		}
		switch {
		case name == "response.failed":
			return streamDecisionFailed, sseFailureMessage(ev.Data)
		case name == "response.completed",
			name == "response.output_text.delta",
			strings.HasPrefix(name, "response.output_"),
			strings.HasPrefix(name, "response.reasoning"),
			strings.HasPrefix(name, "response.content"):
			return streamDecisionOK, ""
		}
	}
	return streamDecisionPending, ""
}

func sseEventType(data json.RawMessage) string {
	if len(data) == 0 {
		return ""
	}
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return ""
	}
	return probe.Type
}

func sseFailureMessage(data json.RawMessage) string {
	if len(data) == 0 {
		return "response.failed"
	}
	var probe struct {
		Response struct {
			Error struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"response"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &probe); err == nil {
		if probe.Response.Error.Message != "" {
			return probe.Response.Error.Message
		}
		if probe.Error.Message != "" {
			return probe.Error.Message
		}
	}
	return "response.failed"
}

// accountNextID 返回下一个待尝试候选账号的 id,仅用于日志。
func accountNextID(plans []forwardPlan, idx int) int64 {
	if idx+1 >= len(plans) {
		return 0
	}
	if plans[idx+1].accountCandidate != nil {
		return plans[idx+1].accountCandidate.ID
	}
	if plans[idx+1].xaiAccountCandidate != nil {
		return plans[idx+1].xaiAccountCandidate.ID
	}
	if plans[idx+1].geminiAccountCandidate != nil {
		return plans[idx+1].geminiAccountCandidate.ID
	}
	return 0
}

func chainPlanLabel(plans []forwardPlan, idx int) string {
	if idx < 0 || idx >= len(plans) {
		return "none"
	}
	plan := plans[idx]
	if plan.route == nil {
		return fmt.Sprintf("%d/%d official", idx+1, len(plans))
	}
	parts := []string{fmt.Sprintf("%d/%d", idx+1, len(plans)), fmt.Sprintf("id=%d", plan.route.ID)}
	if name := strings.TrimSpace(plan.route.Name); name != "" {
		parts = append(parts, "name="+name)
	}
	if model := strings.TrimSpace(plan.route.Model); model != "" {
		parts = append(parts, "model="+model)
	}
	return strings.Join(parts, " ")
}

func chainNextLabel(plans []forwardPlan, idx int) string {
	if idx+1 >= len(plans) {
		return "none"
	}
	return chainPlanLabel(plans, idx+1)
}

func emptyChatCompletion(c chatCompletion) bool {
	return strings.TrimSpace(c.Text) == "" && len(c.ToolCalls) == 0
}

func chainAdapterInfo(plan forwardPlan, plans []forwardPlan, idx int, rawBody []byte, decoded string, chat chatCompletion, encoding string) map[string]any {
	info := map[string]any{
		"adapt_target":              plan.adaptTarget,
		"upstream_content_encoding": encoding,
		"upstream_raw_bytes":        len(rawBody),
		"upstream_decoded_bytes":    len(decoded),
		"upstream_raw_body":         truncateBase64Images(string(rawBody)),
		"upstream_decoded_body":     truncateBase64Images(decoded),
		"chat_text_chars":           len(chat.Text),
		"chat_text_trimmed_chars":   len(strings.TrimSpace(chat.Text)),
		"chat_tool_calls":           len(chat.ToolCalls),
		"chat_finish_reason":        chat.FinishReason,
		"chat_usage_input":          chat.Usage.Input,
		"chat_usage_output":         chat.Usage.Output,
		"chat_usage_total":          chat.Usage.total(),
		"chat_usage_cached":         chat.Usage.Cached,
		"chat_usage_reasoning":      chat.Usage.Reasoning,
		"chat_empty":                emptyChatCompletion(chat),
	}
	if plan.route != nil {
		info["route_id"] = plan.route.ID
		info["route_name"] = plan.route.Name
		info["route_model"] = plan.route.Model
		info["route_protocol"] = plan.route.Protocol
	}
	if len(plans) > 0 && idx >= 0 {
		info["chain_current"] = chainPlanLabel(plans, idx)
		info["chain_next"] = chainNextLabel(plans, idx)
	}
	if len(chat.ToolCalls) > 0 {
		tools := make([]map[string]string, 0, len(chat.ToolCalls))
		for _, tc := range chat.ToolCalls {
			tools = append(tools, map[string]string{
				"id":        tc.ID,
				"name":      tc.Name,
				"arguments": limitString(tc.Arguments, 1000),
			})
		}
		info["chat_tool_call_details"] = tools
	}
	if strings.TrimSpace(chat.Text) != "" {
		info["chat_text_preview"] = limitString(chat.Text, 2000)
	}
	return info
}

func buildUpstreamURL(target *url.URL, requestURL *url.URL) string {
	out := *target
	targetPath := strings.TrimRight(target.Path, "/")
	requestPath := requestURL.EscapedPath()
	if requestPath == "" {
		requestPath = "/"
	}

	forwardPath := requestPath
	if strings.Contains(targetPath, "/backend-api/codex") && strings.HasPrefix(forwardPath, "/v1/") {
		forwardPath = strings.TrimPrefix(forwardPath, "/v1")
	}

	if targetPath == "" {
		out.Path = forwardPath
	} else if targetPath == "/v1" && strings.HasPrefix(forwardPath, "/v1/") {
		out.Path = forwardPath
	} else {
		out.Path = targetPath + "/" + strings.TrimLeft(forwardPath, "/")
	}
	out.RawQuery = requestURL.RawQuery
	return out.String()
}

func copyHeaders(dst, src http.Header) {
	for key, values := range src {
		if _, skip := hopByHopHeaders[strings.ToLower(key)]; skip {
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func cloneHeader(src http.Header) map[string][]string {
	dst := make(map[string][]string, len(src))
	for key, values := range src {
		copied := make([]string, len(values))
		copy(copied, values)
		dst[key] = copied
	}
	return dst
}

func copyAndFlush(dst http.ResponseWriter, src io.Reader, logBuf *bytes.Buffer) error {
	flusher, _ := dst.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			logBuf.Write(chunk)
			if _, writeErr := dst.Write(chunk); writeErr != nil {
				return writeErr
			}
			if flusher != nil {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

// decodeResponseBody 按响应的 Content-Encoding 解压,仅用于本地记录与解析。
// 转发给客户端的仍是原始压缩字节,这里只解压副本。无法识别或解压失败时回退原文。
func decodeResponseBody(raw []byte, encoding string) string {
	if len(raw) == 0 {
		return ""
	}
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "gzip", "x-gzip":
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return string(raw)
		}
		defer zr.Close()
		if out, err := io.ReadAll(zr); err == nil {
			return string(out)
		}
	case "deflate":
		// deflate 可能带 zlib 头,也可能是裸 flate,两种都试一下。
		if zr, err := zlib.NewReader(bytes.NewReader(raw)); err == nil {
			defer zr.Close()
			if out, err := io.ReadAll(zr); err == nil {
				return string(out)
			}
		}
		fr := flate.NewReader(bytes.NewReader(raw))
		defer fr.Close()
		if out, err := io.ReadAll(fr); err == nil {
			return string(out)
		}
	}
	// 空 / identity / 不支持的(br、zstd)直接回退原文
	return string(raw)
}

// protocolEndpoint 是每种接口协议对应的标准 endpoint 后缀,用于拼第三方路由的上游地址。
var protocolEndpoint = map[string]string{
	"chat_completions": "/chat/completions",
	"responses":        "/responses",
	"messages":         "/messages",
}

// detectProtocol 从请求路径判断接口协议,用于和启用路由配置的协议做匹配。
// 命中不了(如 legacy /v1/complete)返回空,交由上层判定为不匹配。
func detectProtocol(path string) string {
	p := strings.ToLower(path)
	switch {
	case strings.Contains(p, "/chat/completions"):
		return "chat_completions"
	case strings.Contains(p, "/responses"):
		return "responses"
	case strings.Contains(p, "/messages"):
		return "messages"
	}
	return ""
}

// buildRouteUpstreamURL 用路由配置的 Base URL 拼上游地址:Base URL 已含版本前缀
// (如 .../v1),按协议追加标准 endpoint,并保留原查询串。
func buildRouteUpstreamURL(baseURL, protocol, rawQuery string) string {
	u := strings.TrimRight(baseURL, "/") + protocolEndpoint[protocol]
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	return u
}

// codexBackendUnsupportedParams 是 ChatGPT Codex 后端不认、但原生 SDK 会带的参数,
// 直连转发前剥掉,否则报 400 {"detail":"Unsupported parameter: ..."}。Codex CLI 本身不带这些。
var codexBackendUnsupportedParams = []string{"max_output_tokens"}

// sanitizeCodexBackendInput 清洗 input 数组中的悬空引用项。
// 当 store=false 时(ChatGPT Codex 后端强制要求 store=false)，上游不会持久化 response/item。
// 若客户端历史消息中包含无实体内容(content 与 encrypted_content 均为 null/空)的 reasoning item，
// 上游 OpenAI 看到带 rs_... 的引用 ID 会在服务端数据库查找，查不到就会返回 404：
// "Item with id 'rs_...' not found. Items are not persisted when store is set to false. Try again with store set to true, or remove this item from your input."
// 按照上游官方错误提示中的建议("remove this item from your input")，在转发给后端前过滤掉此类无内容的悬空 reasoning 项。
func sanitizeCodexBackendInput(raw []byte) []byte {
	if len(raw) == 0 {
		return raw
	}
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return raw
	}
	filtered := make([]map[string]any, 0, len(items))
	for _, it := range items {
		typ, _ := it["type"].(string)
		if typ == "reasoning" {
			hasContent := false
			if c, ok := it["content"]; ok && c != nil {
				if str, isStr := c.(string); isStr && str != "" {
					hasContent = true
				} else if arr, isArr := c.([]any); isArr && len(arr) > 0 {
					hasContent = true
				}
			}
			if ec, ok := it["encrypted_content"]; ok && ec != nil {
				if str, isStr := ec.(string); isStr && str != "" {
					hasContent = true
				}
			}
			if !hasContent {
				continue
			}
		}
		filtered = append(filtered, it)
	}
	out, err := json.Marshal(filtered)
	if err != nil {
		return raw
	}
	return out
}

// prepareCodexBackendBody 把请求体补成 ChatGPT Codex 后端(/backend-api/codex)能接受的形式。
// Codex CLI 自带 store/include/stream 等字段,原生 OpenAI SDK 客户端不带,直连时代理据 Bridge 的
// JSON Schema 默认值补齐缺失字段(客户端已设的保留),并处理后端的两条硬性要求:
//
//   - store 必须 false —— 缺了 400 {"detail":"Store must be set to false"}
//   - stream 必须 true —— 缺了 400 {"detail":"Stream must be set to true"}
//
// 无论客户端是否要流式,上游都强制 stream=true(后端不支持非流式);客户端若要非流式,
// 由转发层把 SSE 聚合回 JSON,见 aggregateResponsesSSEToJSON。
func (p *proxyServer) prepareCodexBackendBody(body []byte, overrideModel string) []byte {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	for key, def := range p.openaiLogins.ResponsesDefaults() {
		if _, exists := obj[key]; !exists {
			obj[key] = def
		}
	}
	if strings.TrimSpace(overrideModel) != "" {
		if b, err := json.Marshal(overrideModel); err == nil {
			obj["model"] = b
		}
	}
	if rawInput, ok := obj["input"]; ok {
		obj["input"] = sanitizeCodexBackendInput(rawInput)
	}
	// 后端硬性要求,强制覆盖(Schema 默认值也是这两个,这里再兜一层保证 Bridge 不可用时也对)。
	obj["store"] = json.RawMessage("false")
	obj["stream"] = json.RawMessage("true")
	for _, key := range codexBackendUnsupportedParams {
		delete(obj, key)
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

func prepareGrokProxyBody(reqProtocol string, body []byte, requestedModel string, account XAIAccount) ([]byte, string, *adapterState) {
	model := chooseGrokModel(requestedModel, account)
	state := &adapterState{CustomToolNames: map[string]bool{}}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return body, model, state
	}
	if model != "" {
		encoded, _ := json.Marshal(model)
		obj["model"] = encoded
	}
	if reqProtocol == "responses" {
		// Codex CLI 会带一些 OpenAI/Codex 私有字段。Grok 的 Responses endpoint 是 OpenAI
		// Responses 风格,但不理解 Codex 内部扩展;直连前剥掉最容易触发 400 的字段。
		delete(obj, "client_metadata")
		delete(obj, "stream_options")
		if filtered, ok := filterGrokResponseInclude(obj["include"]); ok {
			if len(filtered) == 0 {
				delete(obj, "include")
			} else {
				obj["include"] = filtered
			}
		}
		if filtered, extraTools, ok := filterGrokResponseInput(obj["input"]); ok {
			obj["input"] = filtered
			if len(extraTools) > 0 {
				var currentTools []map[string]json.RawMessage
				if len(obj["tools"]) > 0 {
					_ = json.Unmarshal(obj["tools"], &currentTools)
				}
				currentTools = append(currentTools, extraTools...)
				if b, err := json.Marshal(currentTools); err == nil {
					obj["tools"] = b
				}
			}
		}
		// tools:把 Codex 的 custom(FREEFORM)工具降级成 function,并记录工具名供响应侧还原。
		if filtered, names, ok := filterGrokResponseTools(obj["tools"]); ok {
			obj["tools"] = filtered
			for name := range names {
				state.CustomToolNames[name] = true
			}
		}
		// 不强制覆盖 stream/store:Codex 自己通常已经是 stream=true/store=false;普通 SDK
		// 调用 XAI 时也允许按自己的 stream 选择走 Grok 的原生 Responses。
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return body, model, state
	}
	return out, model, state
}

func filterGrokResponseInclude(raw json.RawMessage) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	var includes []string
	if err := json.Unmarshal(raw, &includes); err != nil {
		return raw, false
	}
	filtered := includes[:0]
	changed := false
	for _, include := range includes {
		if include == "reasoning.encrypted_content" {
			changed = true
			continue
		}
		filtered = append(filtered, include)
	}
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(filtered)
	if err != nil {
		return raw, false
	}
	return out, true
}

func filterGrokResponseInput(raw json.RawMessage) (json.RawMessage, []map[string]json.RawMessage, bool) {
	var extraTools []map[string]json.RawMessage
	if len(raw) == 0 {
		return raw, extraTools, false
	}
	var items []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return raw, extraTools, false
	}
	filtered := make([]map[string]json.RawMessage, 0, len(items))
	changed := false
	for _, item := range items {
		var typ string
		_ = json.Unmarshal(item["type"], &typ)
		switch typ {
		case "additional_tools":
			// 新版 Codex CLI 把 tools 放在 input[] 中作为 additional_tools 条目。
			// Grok 不认该 item type（报 422: unknown item type "additional_tools"），
			// 必须从 input 中移除，并将里面的 tools 提取到顶层 tools。
			changed = true
			if rawTools, ok := item["tools"]; ok {
				var toolsList []map[string]json.RawMessage
				if err := json.Unmarshal(rawTools, &toolsList); err == nil {
					for _, t := range toolsList {
						var tTyp string
						_ = json.Unmarshal(t["type"], &tTyp)
						if tTyp == "namespace" {
							if rawSub, ok := t["tools"]; ok {
								var subTools []map[string]json.RawMessage
								if err := json.Unmarshal(rawSub, &subTools); err == nil {
									extraTools = append(extraTools, subTools...)
								}
							}
						} else {
							extraTools = append(extraTools, t)
						}
					}
				}
			}
			continue
		case "reasoning":
			// 1. 剥掉 encrypted_content:Grok 会把它当自己的 compaction blob 解码,
			// 第二轮请求直接 400 "Could not decode the compaction blob"。
			if _, ok := item["encrypted_content"]; ok {
				delete(item, "encrypted_content")
				changed = true
			}
			// 2. 剥掉 content: null 或空数组。Grok 的 Rust 反序列化器定义 content 为 sequence,
			// 收到 null 时会直接报 422: "invalid reasoning item: content: invalid type: null, expected a sequence"。
			if rawContent, ok := item["content"]; ok {
				var contentArr []map[string]json.RawMessage
				if err := json.Unmarshal(rawContent, &contentArr); err != nil || len(contentArr) == 0 {
					delete(item, "content")
					changed = true
				} else {
					// 若有有效 content,补全缺少 type 鉴别器的项为 reasoning_text
					contentChanged := false
					for _, c := range contentArr {
						if _, hasType := c["type"]; !hasType {
							c["type"] = json.RawMessage(`"reasoning_text"`)
							contentChanged = true
						}
					}
					if contentChanged {
						if b, err := json.Marshal(contentArr); err == nil {
							item["content"] = b
							changed = true
						}
					}
				}
			}
			// 3. 剥掉 summary: null 或空数组
			if rawSummary, ok := item["summary"]; ok {
				var summaryArr []json.RawMessage
				if err := json.Unmarshal(rawSummary, &summaryArr); err != nil || len(summaryArr) == 0 {
					delete(item, "summary")
					changed = true
				}
			}
			// 4. 若 summary 和 content 均已无内容,直接丢弃该 reasoning item
			if reasoningItemEmpty(item) {
				changed = true
				continue
			}
			filtered = append(filtered, item)
			continue
		case "custom_tool_call":
			// Codex 会把上一轮执行过的 custom(FREEFORM)工具调用回放进历史,Grok 不认
			// custom_tool_call 类型,转回 function_call(input 文本包进 arguments)。
			filtered = append(filtered, customToolCallToFunctionCall(item))
			changed = true
			continue
		case "custom_tool_call_output":
			filtered = append(filtered, customToolCallOutputToFunctionOutput(item))
			changed = true
			continue
		}
		if _, ok := item["encrypted_content"]; ok {
			delete(item, "encrypted_content")
			changed = true
		}
		if string(item["reasoning"]) == "null" {
			delete(item, "reasoning")
			changed = true
		}
		filtered = append(filtered, item)
	}
	if !changed {
		return raw, extraTools, false
	}
	out, err := json.Marshal(filtered)
	if err != nil {
		return raw, extraTools, false
	}
	return out, extraTools, true
}

// reasoningItemEmpty 判断一个 reasoning item 剥掉 encrypted_content 后是否已无内容可回放。
func reasoningItemEmpty(item map[string]json.RawMessage) bool {
	hasSummary := false
	if len(item["summary"]) > 0 {
		var s []json.RawMessage
		if json.Unmarshal(item["summary"], &s) == nil && len(s) > 0 {
			hasSummary = true
		}
	}
	hasContent := false
	if len(item["content"]) > 0 {
		var c []json.RawMessage
		if json.Unmarshal(item["content"], &c) == nil && len(c) > 0 {
			hasContent = true
		}
	}
	return !hasSummary && !hasContent
}

// customToolCallToFunctionCall 把 Codex 历史里的 custom_tool_call 转成 Grok 认的 function_call。
// custom_tool_call.input 是原始文本,function_call.arguments 是 JSON 字符串,统一包成 {"input": <text>}。
func customToolCallToFunctionCall(item map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{"type": json.RawMessage(`"function_call"`)}
	for _, k := range []string{"call_id", "name", "id", "status"} {
		if len(item[k]) > 0 {
			out[k] = item[k]
		}
	}
	var input string
	_ = json.Unmarshal(item["input"], &input)
	argObj, _ := json.Marshal(map[string]string{"input": input})
	argStr, _ := json.Marshal(string(argObj))
	out["arguments"] = argStr
	return out
}

// customToolCallOutputToFunctionOutput 把 custom_tool_call_output 转成 function_call_output。
// 两者的 output 字段用同一套 wire 编码,只需改 type 并保留 call_id/output。
func customToolCallOutputToFunctionOutput(item map[string]json.RawMessage) map[string]json.RawMessage {
	out := map[string]json.RawMessage{"type": json.RawMessage(`"function_call_output"`)}
	for _, k := range []string{"call_id", "id", "output"} {
		if len(item[k]) > 0 {
			out[k] = item[k]
		}
	}
	return out
}

var grokResponseToolTypes = map[string]bool{
	"function":           true,
	"web_search":         true,
	"x_search":           true,
	"image_generation":   true,
	"collections_search": true,
	"file_search":        true,
	"code_execution":     true,
	"code_interpreter":   true,
	"mcp":                true,
	"shell":              true,
}

func filterGrokResponseTools(raw json.RawMessage) (json.RawMessage, map[string]bool, bool) {
	customNames := map[string]bool{}
	if len(raw) == 0 {
		return raw, customNames, false
	}
	var tools []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &tools); err != nil {
		return raw, customNames, false
	}
	filtered := make([]map[string]json.RawMessage, 0, len(tools))
	changed := false
	for _, tool := range tools {
		var typ string
		_ = json.Unmarshal(tool["type"], &typ)
		switch {
		case typ == "custom":
			// Grok 的 /v1/responses 不接受 type=custom(Codex 的 FREEFORM 工具,如 apply_patch),
			// 降级成 function(参数 input:string 承载原始文本)。响应侧再把同名 function_call
			// 还原成 custom_tool_call,Codex 的 ApplyPatchHandler 才能执行。
			conv, name := convertCustomToolToFunction(tool)
			if name != "" {
				customNames[name] = true
			}
			filtered = append(filtered, conv)
			changed = true
		case grokResponseToolTypes[typ]:
			filtered = append(filtered, tool)
		default:
			// tool_search 等 Grok 不认的类型:删除(本轮不做 tool_search 逆向)。
			changed = true
		}
	}
	if !changed {
		return raw, customNames, false
	}
	out, err := json.Marshal(filtered)
	if err != nil {
		return raw, customNames, false
	}
	return out, customNames, true
}

// convertCustomToolToFunction 把 Codex 的 custom(FREEFORM)工具定义降级成 Grok 认的 function。
// 原文本参数统一命名为 input;原 description 与 grammar 格式说明并进 input 的 description,
// 让 Grok 知道 input 就是原始文本(如完整 patch),而不是被 JSON 包裹的结构。
func convertCustomToolToFunction(tool map[string]json.RawMessage) (map[string]json.RawMessage, string) {
	var name string
	_ = json.Unmarshal(tool["name"], &name)
	var desc string
	_ = json.Unmarshal(tool["description"], &desc)

	inputDesc := "The raw freeform text payload for this tool. Provide the exact text (for apply_patch, the full patch), NOT wrapped in JSON."
	if len(tool["format"]) > 0 {
		inputDesc += " Required syntax/grammar: " + string(tool["format"])
	}
	inputProp := map[string]any{"type": "string", "description": inputDesc}
	params := map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"input": inputProp},
		"required":             []string{"input"},
		"additionalProperties": false,
	}
	paramsJSON, _ := json.Marshal(params)

	out := map[string]json.RawMessage{"type": json.RawMessage(`"function"`)}
	if len(tool["name"]) > 0 {
		out["name"] = tool["name"]
	}
	if desc != "" {
		out["description"] = tool["description"]
	}
	out["parameters"] = paramsJSON
	return out, name
}

// streamGrokRewrite 把 Grok 的 Responses SSE 边流边写回客户端,同时对降级过的 custom 工具
// (state.CustomToolNames 里记录的名字)把 output_item.added/done 里的 function_call item
// 还原成 custom_tool_call。逐事件(以空行分隔的块)处理,只在内存里暂存单个事件块,保持实时流式。
// 返回改写后写给客户端的全文(供入库/日志)与字节数。
func streamGrokRewrite(w http.ResponseWriter, resp *http.Response, state *adapterState) (string, int, error) {
	// 若上游压缩,先解压再逐事件改写;改写后写的是明文,响应头去掉 Content-Encoding/Length。
	var src io.Reader = resp.Body
	switch strings.ToLower(strings.TrimSpace(resp.Header.Get("Content-Encoding"))) {
	case "gzip":
		if gz, err := gzip.NewReader(resp.Body); err == nil {
			defer gz.Close()
			src = gz
		}
	case "deflate":
		fr := flate.NewReader(resp.Body)
		defer fr.Close()
		src = fr
	}
	h := w.Header()
	copyHeaders(h, resp.Header)
	h.Del("Content-Encoding")
	h.Del("Content-Length")
	w.WriteHeader(resp.StatusCode)
	flusher, _ := w.(http.Flusher)

	var captured bytes.Buffer
	total := 0
	writeBlock := func(b []byte) error {
		if len(b) == 0 {
			return nil
		}
		captured.Write(b)
		total += len(b)
		if _, err := w.Write(b); err != nil {
			return err
		}
		if flusher != nil {
			flusher.Flush()
		}
		return nil
	}

	reader := bufio.NewReader(src)
	var block bytes.Buffer
	flushBlock := func() error {
		if block.Len() == 0 {
			return nil
		}
		out := rewriteGrokEventBlock(block.Bytes(), state)
		block.Reset()
		return writeBlock(out)
	}
	for {
		line, err := reader.ReadBytes('\n')
		if len(line) > 0 {
			block.Write(line)
			if isBlankSSELine(line) {
				if ferr := flushBlock(); ferr != nil {
					return captured.String(), total, ferr
				}
			}
		}
		if err != nil {
			ferr := flushBlock()
			if err == io.EOF {
				return captured.String(), total, ferr
			}
			return captured.String(), total, err
		}
	}
}

func isBlankSSELine(line []byte) bool {
	t := strings.Trim(string(line), "\r\n")
	return t == ""
}

// rewriteGrokEventBlock 改写单个 SSE 事件块:当块是 response.output_item.added/done 且其
// item 是被降级工具的 function_call 时,把 item 还原成 custom_tool_call。其它块原样返回。
func rewriteGrokEventBlock(block []byte, state *adapterState) []byte {
	if state == nil || len(state.CustomToolNames) == 0 {
		return block
	}
	if !bytes.Contains(block, []byte("output_item")) {
		return block
	}
	lines := bytes.Split(block, []byte("\n"))
	changed := false
	for i, ln := range lines {
		// 保留行尾的 \r(若有),只在 data 载荷上做改写。
		cr := ""
		body := ln
		if len(body) > 0 && body[len(body)-1] == '\r' {
			cr = "\r"
			body = body[:len(body)-1]
		}
		trimmed := bytes.TrimLeft(body, " ")
		if !bytes.HasPrefix(trimmed, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(trimmed[len("data:"):])
		if len(payload) == 0 || payload[0] != '{' {
			continue
		}
		var ev map[string]json.RawMessage
		if json.Unmarshal(payload, &ev) != nil {
			continue
		}
		var typ string
		_ = json.Unmarshal(ev["type"], &typ)
		if typ != "response.output_item.added" && typ != "response.output_item.done" {
			continue
		}
		newItem, ok := rewriteGrokFunctionItem(ev["item"], state)
		if !ok {
			continue
		}
		ev["item"] = newItem
		nb, err := json.Marshal(ev)
		if err != nil {
			continue
		}
		lines[i] = append([]byte("data: "), append(nb, []byte(cr)...)...)
		changed = true
	}
	if !changed {
		return block
	}
	return bytes.Join(lines, []byte("\n"))
}

// rewriteGrokFunctionItem 把降级工具的 function_call item 还原成 custom_tool_call:
// arguments(JSON 字符串 {"input": "..."})里的 input 抽出来当 custom_tool_call.input(原始文本)。
func rewriteGrokFunctionItem(raw json.RawMessage, state *adapterState) (json.RawMessage, bool) {
	if len(raw) == 0 {
		return raw, false
	}
	var item map[string]json.RawMessage
	if json.Unmarshal(raw, &item) != nil {
		return raw, false
	}
	var typ string
	_ = json.Unmarshal(item["type"], &typ)
	if typ != "function_call" {
		return raw, false
	}
	var name string
	_ = json.Unmarshal(item["name"], &name)
	if !state.CustomToolNames[name] {
		return raw, false
	}
	out := map[string]json.RawMessage{"type": json.RawMessage(`"custom_tool_call"`)}
	for _, k := range []string{"call_id", "name", "id", "status"} {
		if len(item[k]) > 0 {
			out[k] = item[k]
		}
	}
	input := extractGrokFunctionInput(item["arguments"])
	ij, _ := json.Marshal(input)
	out["input"] = ij
	nb, err := json.Marshal(out)
	if err != nil {
		return raw, false
	}
	return nb, true
}

// extractGrokFunctionInput 从 function_call.arguments 抽出原始文本。arguments 通常是被 JSON
// 编码的字符串 `{"input":"..."}`;兼容直接是对象、或整体就是原始文本的情况。
func extractGrokFunctionInput(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var argStr string
	if json.Unmarshal(raw, &argStr) == nil {
		var m map[string]any
		if json.Unmarshal([]byte(argStr), &m) == nil {
			if v, ok := m["input"].(string); ok {
				return v
			}
		}
		return argStr
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		if v, ok := m["input"].(string); ok {
			return v
		}
	}
	return ""
}

func chooseGrokModel(requested string, account XAIAccount) string {
	requested = strings.TrimSpace(requested)
	if strings.HasPrefix(strings.ToLower(requested), "grok") {
		return requested
	}
	if model := firstXAIModelID(account.Models); model != "" {
		return model
	}
	return "grok-4.6"
}

func firstXAIModelID(models any) string {
	var root any = models
	if root == nil {
		return ""
	}
	obj, _ := root.(map[string]any)
	var arr []any
	if obj != nil {
		if data, ok := obj["data"].([]any); ok {
			arr = data
		} else if data, ok := obj["models"].([]any); ok {
			arr = data
		}
	} else if data, ok := root.([]any); ok {
		arr = data
	}
	for _, item := range arr {
		switch v := item.(type) {
		case string:
			if strings.TrimSpace(v) != "" {
				return strings.TrimSpace(v)
			}
		case map[string]any:
			for _, key := range []string{"id", "model", "name"} {
				if s, ok := v[key].(string); ok && strings.TrimSpace(s) != "" {
					return strings.TrimSpace(s)
				}
			}
		}
	}
	return ""
}

// clientWantsSSE 判断客户端是否期望 SSE 流式响应。
// 与 clientWantsStream 不同:这里「缺省」视为非流式——原生 OpenAI SDK 的非流式调用会
// 省略 stream 字段(期待一次性 JSON),只有显式 stream:true 才当作要流。
func clientWantsSSE(body []byte) bool {
	var s struct {
		Stream *bool `json:"stream"`
	}
	if json.Unmarshal(body, &s) == nil && s.Stream != nil {
		return *s.Stream
	}
	return false
}

// aggregateResponsesSSEToJSON 把 Responses 协议的 SSE 流聚合成非流式响应体。
//
// 注意 ChatGPT Codex 后端的一个特性:response.completed 事件里的 response.output 是**空**的,
// 真正的输出项分散在流式过程的 response.output_item.done 事件里。所以只取 completed 会得到
// 一个没有正文的壳(SDK 的 output_text 为空)。这里以 completed 的 response 为基,若它的
// output 为空,就用各 output_item.done 的 item 按 output_index 顺序重建 output 数组。
func aggregateResponsesSSEToJSON(sseBody string) (string, bool) {
	events := parseSSEEvents(sseBody)
	var completed map[string]any
	type indexedItem struct {
		idx  int
		item json.RawMessage
	}
	var items []indexedItem
	for _, ev := range events {
		if len(ev.Data) == 0 {
			continue
		}
		var d struct {
			Type        string          `json:"type"`
			OutputIndex int             `json:"output_index"`
			Item        json.RawMessage `json:"item"`
			Response    json.RawMessage `json:"response"`
		}
		if json.Unmarshal(ev.Data, &d) != nil {
			continue
		}
		switch d.Type {
		case "response.completed":
			if len(d.Response) > 0 {
				var m map[string]any
				if json.Unmarshal(d.Response, &m) == nil {
					completed = m
				}
			}
		case "response.output_item.done":
			if len(d.Item) > 0 {
				items = append(items, indexedItem{idx: d.OutputIndex, item: d.Item})
			}
		}
	}
	if completed == nil {
		return "", false
	}
	if out, ok := completed["output"].([]any); !ok || len(out) == 0 {
		sort.SliceStable(items, func(i, j int) bool { return items[i].idx < items[j].idx })
		rebuilt := make([]any, 0, len(items))
		for _, it := range items {
			var v any
			if json.Unmarshal(it.item, &v) == nil {
				rebuilt = append(rebuilt, v)
			}
		}
		completed["output"] = rebuilt
	}
	out, err := json.Marshal(completed)
	if err != nil {
		return "", false
	}
	return string(out), true
}

// rewriteModel 把请求体里的 model 改成路由配置的 model(仅当配置了 model 时)。
// 用 RawMessage map 只替换 model 键,其余字段原值保留,避免 re-marshal 改动。
func rewriteModel(body []byte, model string) []byte {
	if strings.TrimSpace(model) == "" {
		return body
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return body
	}
	mj, err := json.Marshal(model)
	if err != nil {
		return body
	}
	obj["model"] = mj
	out, err := json.Marshal(obj)
	if err != nil {
		return body
	}
	return out
}

func effectiveRequestModel(body []byte, routeModel, fallbackModel string) string {
	if model := strings.TrimSpace(routeModel); model != "" {
		return model
	}
	if model := modelFromBody(body); model != "" {
		return model
	}
	return fallbackModel
}

// applyRouteAuth 用路由配置的凭证替换客户端自带的认证头,按 API 风格设置。
func applyRouteAuth(h http.Header, route APIRoute) {
	h.Del("Authorization")
	h.Del("X-Api-Key")
	h.Del("Chatgpt-Account-Id")
	h.Del("Openai-Organization")
	if route.APIKey == "" {
		return
	}
	if route.APIStyle == "anthropic" {
		h.Set("X-Api-Key", route.APIKey)
		if h.Get("Anthropic-Version") == "" {
			h.Set("Anthropic-Version", "2023-06-01")
		}
	} else {
		h.Set("Authorization", "Bearer "+route.APIKey)
	}
}

// clientAPIKey 从请求头取客户端携带的 key:OpenAI 风格在 Authorization: Bearer,
// Anthropic 风格在 X-Api-Key。两者都取不到返回空串。
func clientAPIKey(r *http.Request) string {
	if value := strings.TrimSpace(r.Header.Get("Authorization")); value != "" {
		if len(value) >= 7 && strings.EqualFold(value[:7], "Bearer ") {
			return strings.TrimSpace(value[7:])
		}
		return value
	}
	return strings.TrimSpace(r.Header.Get("X-Api-Key"))
}

// accountAuthFromJSON 从存库的 Codex auth.json 里取出 access token 与 account id。
// account_id 缺失时回落到登录时解析出的列值。
func accountAuthFromJSON(raw, fallbackAccountID string) (*openaiAccountAuth, error) {
	var parsed struct {
		Tokens struct {
			AccessToken string `json:"access_token"`
			AccountID   string `json:"account_id"`
		} `json:"tokens"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, err
	}
	if strings.TrimSpace(parsed.Tokens.AccessToken) == "" {
		return nil, errors.New("账号鉴权信息里没有 access_token")
	}
	return &openaiAccountAuth{
		AccessToken: parsed.Tokens.AccessToken,
		AccountID:   fallback(parsed.Tokens.AccountID, fallbackAccountID),
	}, nil
}

// applyAccountAuth 用 GPT 账号凭证替换客户端带来的代理 key,直连官方上游时使用。
func applyAccountAuth(h http.Header, auth openaiAccountAuth) {
	h.Del("Authorization")
	h.Del("X-Api-Key")
	h.Del("Chatgpt-Account-Id")
	h.Set("Authorization", "Bearer "+auth.AccessToken)
	if auth.AccountID != "" {
		h.Set("Chatgpt-Account-Id", auth.AccountID)
	}
}

func newXAIAccountAuth(account XAIAccount) (*xaiAccountAuth, error) {
	parsed, err := parseGrokStoredAuth(account.AuthJSON)
	if err != nil {
		return nil, err
	}
	auth := &xaiAccountAuth{
		AccessToken: parsed.Auth.Key,
		UserID:      fallback(parsed.Auth.UserID, account.AccountID),
		Email:       fallback(parsed.Auth.Email, account.Email),
		AuthMode:    fallback(parsed.Auth.AuthMode, account.AuthMode),
		Label:       fallback(account.Name, fallback(account.Email, account.AccountID)),
		AccountDBID: account.ID,
	}
	if strings.TrimSpace(auth.AccessToken) == "" {
		return nil, errors.New("XAI 账号鉴权信息里没有 auth.key")
	}
	return auth, nil
}

func applyXAIAccountAuth(h http.Header, auth xaiAccountAuth) {
	h.Del("Authorization")
	h.Del("X-Api-Key")
	h.Del("Chatgpt-Account-Id")
	h.Del("OpenAI-Organization")
	h.Del("OpenAI-Project")
	for name := range h {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-codex-") || strings.HasPrefix(lower, "openai-") {
			h.Del(name)
		}
	}
	h.Set("Authorization", "Bearer "+auth.AccessToken)
	if auth.AuthMode != "api_key" {
		h.Set("X-XAI-Token-Auth", "xai-grok-cli")
	}
	if auth.UserID != "" {
		h.Set("x-userid", auth.UserID)
	}
	if auth.Email != "" {
		h.Set("x-email", auth.Email)
	}
	h.Set("x-grok-client-version", grokClientVersion)
	h.Set("x-grok-client-mode", grokClientMode)
	if h.Get("Accept") == "" {
		h.Set("Accept", "text/event-stream")
	}
}

// detectProvider 区分进来的是 Claude(Anthropic)还是 Codex(OpenAI)请求。
// 以路径为主、请求头为辅，默认回落到 Codex 以兼容历史行为。
func detectProvider(r *http.Request) string {
	path := strings.ToLower(r.URL.Path)
	switch {
	case strings.Contains(path, "/messages"), strings.Contains(path, "/v1/complete"):
		return providerClaude
	case strings.Contains(path, "/responses"), strings.Contains(path, "/chat/completions"):
		return providerCodex
	}
	if r.Header.Get("Anthropic-Version") != "" || r.Header.Get("X-Api-Key") != "" {
		return providerClaude
	}
	if strings.Contains(strings.ToLower(r.Header.Get("User-Agent")), "claude") {
		return providerClaude
	}
	return providerCodex
}

func envOrDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func isDirectProxy(proxyURLValue string) bool {
	p := strings.ToLower(strings.TrimSpace(proxyURLValue))
	return p == "" || p == "direct" || p == "none" || p == "off" || p == "false" || p == "no"
}

func localProxyTransport(proxyURLValue string) (*http.Transport, error) {
	if isDirectProxy(proxyURLValue) {
		return &http.Transport{
			DialContext: (&net.Dialer{
				Timeout:   30 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          100,
			IdleConnTimeout:       15 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		}, nil
	}
	u, err := url.Parse(strings.TrimSpace(proxyURLValue))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid proxy URL %q", proxyURLValue)
	}
	return &http.Transport{
		Proxy: http.ProxyURL(u),
		DialContext: (&net.Dialer{
			Timeout:   30 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       15 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}, nil
}

func setProcessProxyEnv(proxyURLValue string) func() {
	keys := []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"}
	old := make(map[string]string, len(keys))
	present := make(map[string]bool, len(keys))
	for _, key := range keys {
		if v, ok := os.LookupEnv(key); ok {
			old[key] = v
			present[key] = true
		}
		if isDirectProxy(proxyURLValue) {
			_ = os.Unsetenv(key)
		} else {
			_ = os.Setenv(key, proxyURLValue)
		}
	}
	return func() {
		for _, key := range keys {
			if present[key] {
				_ = os.Setenv(key, old[key])
			} else {
				_ = os.Unsetenv(key)
			}
		}
	}
}

func withoutProxyEnv(env []string) []string {
	proxyKeys := map[string]bool{
		"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true,
		"http_proxy": true, "https_proxy": true, "all_proxy": true,
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if proxyKeys[key] {
			continue
		}
		out = append(out, kv)
	}
	return out
}

func newGeminiAccountAuth(account GeminiAccount) (*geminiAccountAuth, error) {
	parsed, err := parseGeminiStoredAuth(account.AuthJSON)
	if err != nil {
		return nil, err
	}
	auth := &geminiAccountAuth{AccessToken: parsed.Token.AccessToken, Email: account.Email, Label: fallback(account.Name, fallback(account.Email, account.AccountID)), AccountDBID: account.ID}
	if strings.TrimSpace(auth.AccessToken) == "" {
		return nil, errors.New("Gemini 账号鉴权信息里没有 access_token")
	}
	return auth, nil
}

func applyGeminiAccountAuth(h http.Header, auth geminiAccountAuth) {
	h.Del("Authorization")
	h.Del("X-Api-Key")
	h.Del("Chatgpt-Account-Id")
	h.Del("OpenAI-Organization")
	h.Del("OpenAI-Project")
	for name := range h {
		lower := strings.ToLower(name)
		if strings.HasPrefix(lower, "x-codex-") || strings.HasPrefix(lower, "openai-") {
			h.Del(name)
		}
	}
	h.Set("Authorization", "Bearer "+auth.AccessToken)
	h.Set("User-Agent", geminiUserAgent)
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "text/event-stream")
	if auth.Email != "" {
		h.Set("X-Goog-Authenticated-User-Email", auth.Email)
	}
}

// startTraceCleanupScheduler 在后台定时检查并在跨天时自动清理昨天之前的旧 traces
func startTraceCleanupScheduler(store *Store) {
	go func() {
		ctx := context.Background()
		// 1. 启动时先检查今天是否已处理，若未处理则执行清理
		if handled, err := store.CheckAndCleanupTracesIfNeeded(ctx); err != nil {
			log.Printf("[TraceCleanup] startup check error: %v", err)
		} else if !handled {
			log.Printf("[TraceCleanup] startup check: already processed today, skip")
		}

		// 2. 定时器: 每 10 分钟检查一次当前日期，跨天后自动执行当天的清理
		ticker := time.NewTicker(10 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			if _, err := store.CheckAndCleanupTracesIfNeeded(ctx); err != nil {
				log.Printf("[TraceCleanup] periodic check error: %v", err)
			}
		}
	}()
}

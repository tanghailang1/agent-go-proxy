# Grok 接入设计思路

本文记录将 Grok CLI 鉴权能力接入 `agent-go-proxy` 的设计、已实现状态、源码线索和已知坑点。

> 归档状态：最初本文是设计草案；截至当前，Grok 已按“独立动态库 + 独立 XAI 页面”的方向完成原型接入，本文后半部分补充了实际落地结果和调研结论。

## 1. 背景

当前 Go 代理通过 `codex-bridge` 依赖 Codex CLI 源码编译出的动态库获取 ChatGPT/Codex 登录凭证、刷新凭证和账号信息。

现有链路大致如下：

```text
Codex CLI 源码
    -> codex-bridge Rust 适配层
    -> libcodex_bridge.dylib
    -> agent-go-proxy 动态加载 C ABI
    -> Go 账号池和请求转发
```

接入 Grok 的目标是沿用同样的工程思路：由 Rust/Grok 源码负责 OAuth 登录和 Token 刷新，Go 代理只负责调用动态库、保存账号、调度账号和注入请求头。

## 2. Grok 鉴权特点

Grok CLI 的认证代码位于 Grok 源码中的：

```text
crates/codegen/xai-grok-shell/src/auth/
```

Grok 和 Codex 的凭证格式不同：

```text
Codex: auth.tokens.access_token
Grok:  auth.key
```

Grok 的认证对象还需要保留刷新所需的元数据：

```text
key
refresh_token
expires_at
oidc_issuer
oidc_client_id
auth_mode
user_id/email
principal/team/organization 信息
```

Grok 默认将认证信息保存到：

```text
~/.grok/auth.json
```

也支持：

```text
GROK_HOME
GROK_AUTH_PATH
GROK_AUTH
```

`auth.json` 不是单个认证对象，而是按 scope 保存的 Map。默认 xAI OAuth scope 类似：

```text
https://auth.x.ai::<client_id>
```

## 3. 登录和刷新流程

Grok CLI 当前支持两种登录传输：

1. Loopback OAuth Authorization Code + PKCE。
2. RFC 8628 Device Code Flow。

默认 OAuth Issuer：

```text
https://auth.x.ai
```

默认 Client ID：

```text
b1a00492-073a-47ea-816f-4c329264a828
```

登录流程包含：

```text
OIDC discovery
    -> 生成 PKCE/state/nonce
    -> 启动 loopback callback 或 device code
    -> 浏览器/设备完成授权
    -> token exchange
    -> 生成 GrokAuth
    -> 持久化 auth.json
```

刷新流程使用标准 OAuth refresh token 请求：

```text
grant_type=refresh_token
refresh_token=...
client_id=...
```

Grok 已经处理了以下复杂情况，应尽量复用而不是在 Go 中重复实现：

- refresh token 轮换。
- 账号级刷新串行化。
- `auth.json.lock` 跨进程锁。
- 其他进程已经刷新时读取磁盘上的新凭证。
- `invalid_grant` 后检查兄弟进程写入的新 refresh token。
- 5 分钟提前刷新窗口。
- 临时失败和永久失败分类。
- 401 后重新恢复认证。

## 4. 总体架构

建议在 `codex-bridge` 中增加 Grok submodule：

```text
codex-bridge/
├── upstream/codex/
├── upstream/grok/
├── src/                         # Codex bridge
├── grok-bridge/                 # Grok bridge 适配层，候选目录
└── include/
```

推荐让 `upstream/grok` 指向一个包含 Bridge 适配所需 API 的 Grok 源码分支或 fork，并固定 submodule commit。

不建议直接在 `codex-bridge` 中依赖完整 `xai-grok-shell` 作为最终公共接口，原因是：

- `xai-grok-shell` 仍然是完整 CLI crate，依赖闭包很大。
- 认证管理器的很多核心方法是 `pub(crate)` 或私有的。
- `run_cli_login` 依赖完整 CLI 配置和 telemetry 初始化。
- Grok 当前登录流程是阻塞式编排，不直接对应现有 Bridge 的 `start/wait/cancel` 会话模型。

更合适的演进方向是：

```text
xai-grok-auth-core
    -> GrokAuth、AuthManager、OIDC、存储和刷新

xai-grok-shell
    -> Grok CLI 展示和命令行适配

xai-grok-auth-bridge
    -> 面向 codex-bridge 的稳定 Rust API/C ABI 适配
```

如果暂时不拆分 `xai-grok-shell`，可以先在 Grok 源码侧增加最小公开 API，再由 Bridge crate 调用；后续再根据依赖规模抽取 `xai-grok-auth-core`。

## 5. 动态库组织方案

有两种可选方案。

### 方案 A：单独生成 Grok 动态库

```text
libcodex_bridge.dylib
libgrok_bridge.dylib
```

Go 代理分别加载两个动态库。

优点：

- Codex 和 Grok 的 ABI、依赖和升级互不影响。
- 动态库职责清晰。
- Grok 认证格式不会污染 Codex Bridge 的接口。

缺点：

- Go 侧需要维护两套动态库加载器。
- 分发时需要同时携带两个产物。

### 方案 B：合并到现有 `libcodex_bridge.dylib`

在同一动态库中增加 `grok_bridge_*` 符号。

优点：

- Go 代理只加载一个动态库。
- 分发产物较少。

缺点：

- 动态库依赖树更大。
- Codex 和 Grok 的版本升级耦合。
- ABI 和错误处理必须严格区分命名空间。

当前更推荐方案 A。若后续明确要求单文件分发，再考虑方案 B。

## 6. 建议的 Grok C ABI

接口风格可以与现有 Codex Bridge 保持一致，但符号必须使用 `grok_bridge_` 前缀：

```c
uint32_t grok_bridge_abi_version(void);
const char *grok_bridge_last_error(void);

int32_t grok_bridge_login_start(
    const uint8_t *config_json,
    size_t config_len,
    grok_bridge_login_session_t **out_session,
    char **out_start_json
);

int32_t grok_bridge_login_wait(
    grok_bridge_login_session_t *session,
    char **out_auth_json
);

int32_t grok_bridge_login_cancel(
    grok_bridge_login_session_t *session
);

int32_t grok_bridge_login_credentials(
    const uint8_t *config_json,
    size_t config_len,
    char **out_auth_json
);

int32_t grok_bridge_token_refresh(
    const uint8_t *auth_json,
    size_t auth_len,
    char **out_result_json
);

void grok_bridge_login_session_free(
    grok_bridge_login_session_t *session
);

void grok_bridge_string_free(char *value);
```

建议统一使用现有返回码约定：

```text
0 OK
1 ERROR
2 PANIC
```

刷新成功或刷新失败本身不一定返回非零错误码，而是通过 JSON 区分：

```json
{
  "refreshed": true,
  "permanent": false,
  "message": "",
  "auth": { }
}
```

## 7. 登录会话适配

现有 Grok 的 `run_login_flow_with_config` 是完整阻塞流程，而 Go 代理需要先拿到登录 URL，再异步等待用户完成登录。因此需要在 Grok Bridge 层提供会话对象：

```rust
pub struct GrokLoginSession {
    pub auth_url: String,
    pub callback_port: u16,
    // callback server、runtime、取消句柄、状态通道
}

impl GrokLoginSession {
    pub fn start(config: GrokLoginConfig) -> Result<Self>;
    pub async fn wait(self) -> Result<GrokAuth>;
    pub fn cancel(&self);
}
```

`start` 应完成 discovery、PKCE 和 loopback callback server 的初始化，并把 URL 返回给 Go 代理；`wait` 等待 callback、完成 code exchange、构造并保存 `GrokAuth`；`cancel` 关闭 callback server 和等待任务。

Device Code Flow 可以作为第二阶段加入。第一阶段优先打通 loopback OAuth，因为它最接近当前 Codex Bridge 的浏览器登录模式。

## 8. Go 代理侧改造范围

Go 代理需要新增 Grok 专属动态库加载和账号管理逻辑，不应复用 Codex 的 `auth_json` 解析结构。

建议新增独立类型和存储表/字段，例如：

```text
grok_accounts
    id
    display_name
    auth_json
    access_token / key
    refresh metadata
    expires_at
    status
```

第一阶段也可以先复用现有账号表，但必须通过账号类型或 provider 字段区分：

```text
provider = codex | grok
```

不能仅凭 JSON 字段猜测账号类型，也不能把 Grok JSON 交给 Codex Bridge 刷新。

Go 侧负责：

- 启动和维护 Grok 登录任务。
- 保存 Grok Bridge 返回的完整认证 JSON。
- 调用 Grok Bridge 刷新 Token。
- 对同一账号串行化刷新调用。
- 刷新后替换完整认证 JSON，保留轮换后的 refresh token。
- 账号池调度和失败账号暂时隔离。
- 组装上游请求头。

## 9. Grok 请求头

普通 xAI OAuth 用户 Token 请求通常需要：

```http
Authorization: Bearer <access_token>
X-XAI-Token-Auth: xai-grok-cli
```

部署密钥模式只发送：

```http
Authorization: Bearer <deployment_key>
```

不应为 deployment key 添加 `X-XAI-Token-Auth`。

Bridge 返回认证 JSON 时，Go 可以根据 `auth_mode` 组装请求头；也可以由 Bridge 直接返回已构造的请求头。更建议 Go 根据认证类型构造，避免把请求转发策略和底层凭证对象绑定在一起。

## 10. 构建和版本管理

`codex-bridge` 当前通过 Cargo path dependency 使用 `upstream/codex`，并通过 `build.rs` 将上游 commit 写进动态库。

Grok 接入后建议同样记录：

```text
codex commit
grok commit
grok bridge ABI version
```

构建目标应包括：

```text
libcodex_bridge.dylib
libgrok_bridge.dylib
```

必须验证：

- `cargo build --release` 能在干净环境完成。
- Grok submodule 初始化后依赖路径正确。
- C ABI 冒烟测试能完成登录启动、取消、凭证读取和参数校验。
- Go 的 `dlopen` 能找到所有 Grok 符号。
- Token 刷新后的完整 JSON 包含新的 refresh token。
- 同一账号并发刷新不会重复消费 refresh token。
- 动态库升级时 ABI 版本可检测。

## 11. 分阶段实施建议

### 阶段一：认证 Bridge 原型

- 添加 Grok submodule。
- 确认 Grok 源码 commit 和许可证边界。
- 抽取或公开最小认证 API。
- 实现 `login_start/wait/cancel`。
- 实现 `login_credentials` 和 `token_refresh`。
- 生成独立 `libgrok_bridge`。
- 增加 Rust/C ABI 单测和冒烟测试。

### 阶段二：Go 动态库和账号接入

- 新增 Grok C ABI loader。
- 新增 Grok 登录任务管理器。
- 增加 Grok 账号存储和 provider 区分。
- 接入刷新、过期判断和 401 恢复。
- 注入 Grok 请求头。

### 阶段三：账号池和完整传输

- Grok 多账号轮询/故障隔离。
- 模型能力和账号权限管理。
- Device Code Flow。
- 统一前端登录状态和账号管理接口。
- 完善集成测试和发布脚本。

## 12. 当前结论

总体方向确认如下：

```text
Grok CLI 源码作为 submodule
    -> Grok Auth Bridge Rust API
    -> Grok C ABI 动态库
    -> agent-go-proxy 动态加载
    -> Go 账号池和请求代理
```

核心原则：

- Grok OAuth、OIDC、refresh token 轮换和文件锁继续由 Grok Rust 代码负责。
- Go 代理不重复实现 OAuth 协议。
- Grok 和 Codex 使用独立的凭证模型、ABI 命名空间和刷新入口。
- 优先使用独立的 `libgrok_bridge.dylib`，后续再评估是否合并动态库。
- 在正式改造前，先完成 Grok 认证核心的依赖裁剪和登录会话拆分。

## 13. 当前实际落地状态

当前已经按“Grok 和 Codex 分开动态库”的方案落地：

```text
codex-bridge/
├── upstream/codex/
└── upstream/grok/                         # xai-org/grok-build submodule
    └── crates/codegen/xai-grok-auth-bridge/
```

Grok submodule：

```text
/Users/chenxy/workspace/codex/codex-bridge/upstream/grok
```

Go 代理：

```text
/Users/chenxy/workspace/codex/agent-go-proxy
```

已生成并复制的动态库：

```text
codex-bridge/upstream/grok/target/release/libgrok_bridge.dylib
agent-go-proxy/libgrok_bridge.dylib
```

已实现的 Grok ABI 前缀独立于 Codex：

```text
grok_bridge_login_start
grok_bridge_login_wait
grok_bridge_login_cancel
grok_bridge_login_session_free
grok_bridge_string_free
grok_bridge_token_refresh
grok_bridge_last_error
```

Go 侧新增/相关文件：

```text
grok_bridge_dynamic_cgo.go
grok_bridge_dynamic_stub.go
grok_login.go
xai_web.go
main.go
store.go
```

`main.go` 已新增：

```text
-grok-bridge-lib
grokLogins
/xai
/api/xai/*
```

当前运行端口：

```text
0.0.0.0:8080
```

## 14. XAI 页面和账号存储

当前前端已新增 `XAI` 菜单，页面地址：

```text
http://127.0.0.1:8080/xai
```

已新增表：

```text
xai_accounts
```

主要字段：

```text
id
name
email
account_id
auth_mode
scope
auth_json
token_expires_at
status_json
status_error
status_at
models_json
models_at
enabled
created_at
updated_at
```

页面已有列：

```text
名称
邮箱
XAI User ID
Auth Mode
额度使用
Token 过期
模型
创建时间
操作
```

页面已有操作：

```text
额度
模型
删除
```

已经登录成功过的账号示例：

```text
id=1
email=oliviapayne20001201@outlook.com
account_id=3e02b538-4ad0-4dd5-a85c-c3bd1fa04a93
auth_mode=oidc
```

## 15. 登录弹两个授权页的问题和修复

现象：点击 XAI 登录时会弹出两个授权页。

原因：

```text
前端 beginLogin() 里 window.open()
Grok Rust 登录流程内部 webbrowser::open()
```

两边都打开浏览器，所以出现两个页。

当前修复方式：

```text
Grok upstream auth/oidc/login.rs 增加环境变量 GROK_LOGIN_OPEN_BROWSER=0 控制是否自动打开浏览器。
Bridge 在 open_browser=false 时设置 GROK_LOGIN_OPEN_BROWSER=0。
前端负责 window.open(auth_url)。
```

这样浏览器只由 Go 代理页面打开一次。

## 16. Grok 模型和额度接口

从 Grok 源码确认到的接口如下。

### 16.1 模型接口

```http
GET https://cli-chat-proxy.grok.com/v1/models
Authorization: Bearer <auth.key>
X-XAI-Token-Auth: xai-grok-cli
x-userid: <user_id>
x-grok-client-version: <version>
x-grok-client-mode: cli
```

源码线索：

```text
upstream/grok/crates/codegen/xai-grok-shell/src/remote/client.rs
```

Go 侧已实现：

```text
grokLoginManager.RefreshModels
POST /api/xai/accounts/{id}/models
```

实测返回过：

```text
grok-4.6
```

### 16.2 额度/billing 接口

```http
GET https://cli-chat-proxy.grok.com/v1/billing?format=credits
Authorization: Bearer <auth.key>
X-XAI-Token-Auth: xai-grok-cli
x-userid: <user_id>
x-grok-client-version: <version>
x-grok-client-mode: cli
```

源码线索：

```text
upstream/grok/crates/codegen/xai-grok-shell/src/extensions/billing.rs
```

Go 侧已实现：

```text
grokLoginManager.RefreshStatus
POST /api/xai/accounts/{id}/refresh
```

该接口会返回类似：

```json
{
  "config": {
    "creditUsagePercent": 42.5,
    "currentPeriod": {
      "type": "USAGE_PERIOD_TYPE_WEEKLY",
      "start": "...",
      "end": "..."
    }
  },
  "onDemandEnabled": true,
  "subscriptionTier": "SuperGrok"
}
```

但注意：Free 账号上这个接口不一定可靠，见下一节。

## 17. Free 账号额度显示 0% 的已知坑

用户实测 Free 账号已经不能对话，CLI 提示：

```text
You hit your free usage limit.
```

Usage limit tab 显示：

```text
Weekly limit (Free)
0%
reset time
```

但实际已经用完。当前判断：

```text
/billing?format=credits 对 Free 账号不一定提供真实 free usage 消耗百分比。
```

也就是说：

- `billing?format=credits` 更像是 coding credits / paid credits 配置接口。
- Free 账号可能只返回 weekly period / reset time。
- `creditUsagePercent` 缺失或为 0，不能代表 Free 账号还有额度。
- 当前页面如果把缺失的 `creditUsagePercent` 当成 `0%`，会误导。

Grok 源码里的真实 Free 用尽判断来自对话请求错误：

```text
upstream/grok/crates/codegen/xai-grok-shell/src/sampling/error.rs
```

关键常量：

```rust
FREE_USAGE_EXHAUSTED_ERROR_CODE = "subscription:free-usage-exhausted"
FREE_USAGE_USER_MESSAGE = "You’ve reached your free Grok Build usage limit for now..."
```

也就是说，Free 是否可对话的可靠判断是：

```text
对话请求返回 HTTP 429
且 body/detail 包含 subscription:free-usage-exhausted
```

后续页面展示建议：

```text
有 creditUsagePercent       -> 显示百分比
无 creditUsagePercent + weekly period -> 显示 Free 周额度：未知/需检测
probe 对话返回 free exhausted -> 显示 Free 已用完
billing 失败                 -> 查询失败
未拉取                       -> 未查询
```

不要再把：

```text
config 存在但 creditUsagePercent 缺失
```

简单兜底成：

```text
0%
```

## 18. Free 可用性检测建议

目前未确认有专用接口能在不发对话的情况下准确判断 Free 是否耗尽。

建议新增“可用性检测”或让“额度”按钮扩展为：

1. 调 `/billing?format=credits`，保存 period/reset 信息。
2. 根据模型 backend 发一个最小对话 probe。
3. 如果返回 HTTP 429 且 body 包含：

```text
subscription:free-usage-exhausted
free usage
Grok Build usage limit
You hit your free usage limit
```

则写入：

```json
{
  "free_usage_exhausted": true,
  "source": "probe",
  "message": "...",
  "checked_at": "..."
}
```

并可同步设置：

```text
status_error = subscription:free-usage-exhausted
```

页面显示：

```text
Free 已用完
下次重置：<billing.currentPeriod.end>
```

调度层后续可根据这个状态过滤/沉底该账号，避免请求持续撞 429。

## 19. Grok 对话协议和 Codex CLI Responses 协议对比

### 19.1 总结

Grok 可以走 OpenAI Responses 风格协议，但不等于 Codex CLI 完全一样。

更准确地说：

```text
Grok 支持 chat_completions / responses / messages 三种 backend。
如果模型 apiBackend=responses，则请求路径和 SSE 事件形态接近 Codex CLI 的 Responses API。
但 endpoint、headers、auth、扩展字段、错误码和模型 backend 选择都不同。
```

### 19.2 Grok backend 类型

Grok 源码：

```text
upstream/grok/crates/codegen/xai-grok-sampling-types/src/types.rs
```

定义：

```rust
pub enum ApiBackend {
    ChatCompletions,
    Responses,
    Messages,
}
```

默认：

```text
ChatCompletions
```

远程模型列表或配置里可以指定：

```json
{
  "apiBackend": "responses"
}
```

解析源码：

```text
upstream/grok/crates/codegen/xai-grok-shell/src/remote/client.rs
```

### 19.3 Endpoint 对比

Codex CLI：

```http
POST https://api.openai.com/v1/responses
```

Grok Responses backend：

```http
POST https://cli-chat-proxy.grok.com/v1/responses
```

Grok ChatCompletions backend：

```http
POST https://cli-chat-proxy.grok.com/v1/chat/completions
```

Grok Messages backend：

```http
POST https://cli-chat-proxy.grok.com/v1/messages
```

### 19.4 请求体对比

Codex CLI Responses 请求体主要字段：

```json
{
  "model": "...",
  "instructions": "...",
  "input": [],
  "tools": [],
  "tool_choice": "auto",
  "parallel_tool_calls": true,
  "reasoning": {},
  "store": false,
  "stream": true,
  "stream_options": {},
  "include": ["reasoning.encrypted_content"],
  "service_tier": "...",
  "prompt_cache_key": "...",
  "text": {},
  "client_metadata": {}
}
```

Codex 源码：

```text
upstream/codex/codex-rs/core/src/client.rs
upstream/codex/codex-rs/codex-api/src/common.rs
upstream/codex/codex-rs/codex-api/src/endpoint/responses.rs
```

Grok Responses 请求体主要字段：

```json
{
  "model": "...",
  "input": [],
  "tools": [],
  "tool_choice": "...",
  "reasoning": {
    "effort": "...",
    "summary": "concise"
  },
  "store": false,
  "stream": true,
  "include": ["reasoning.encrypted_content"],
  "prompt_cache_key": "...",
  "temperature": 0,
  "top_p": 1,
  "max_output_tokens": 0
}
```

Grok 源码：

```text
upstream/grok/crates/codegen/xai-grok-sampler/src/client.rs
upstream/grok/crates/codegen/xai-grok-sampling-types/src/conversation/responses.rs
```

Grok 额外可能注入：

```text
stream_tool_calls
x_search / hosted tools
x-grok-doom-loop-check
reasoning_text type patch
extra_response_includes
```

### 19.5 Headers 对比

Codex CLI Responses 常见 headers：

```http
Authorization: Bearer <openai token/api key>
Accept: text/event-stream
x-codex-beta-features: ...
x-codex-turn-state: ...
x-client-request-id: ...
x-openai-subagent: ...
```

Codex header 源码：

```text
upstream/codex/codex-rs/core/src/client.rs
upstream/codex/codex-rs/codex-api/src/endpoint/responses.rs
```

Grok Responses 常见 headers：

```http
Authorization: Bearer <grok auth.key>
Accept: text/event-stream
X-XAI-Token-Auth: xai-grok-cli
x-userid: <user_id>
x-email: <email>
x-grok-client-version: <version>
x-grok-client-mode: cli
x-grok-conv-id: <conversation_id>
x-grok-req-id: <request_id>
x-grok-session-id: <session_id>
x-grok-turn-idx: <turn_index>
x-grok-agent-id: <agent_id>
```

Grok header 源码：

```text
upstream/grok/crates/codegen/xai-grok-sampler/src/client.rs
upstream/grok/crates/codegen/xai-grok-auth/src/auth_provider.rs
```

结论：

```text
即使都走 /v1/responses，也不能直接拿 Codex 的 auth/header 去打 Grok。
```

### 19.6 SSE 事件对比

两边都消费 OpenAI Responses 风格 SSE，例如：

```text
response.created
response.output_item.added
response.output_item.done
response.output_text.delta
response.output_text.done
response.reasoning_summary_text.delta
response.reasoning_summary_text.done
response.reasoning_text.delta
response.completed
response.failed
response.incomplete
```

Codex 解析源码：

```text
upstream/codex/codex-rs/codex-api/src/sse/responses.rs
```

Grok 解析源码：

```text
upstream/grok/crates/codegen/xai-grok-sampler/src/client.rs
upstream/grok/crates/codegen/xai-grok-sampler/src/stream/responses.rs
```

Codex 额外处理：

```text
codex.response.metadata
safety buffering
rate limit snapshot
model verification
x-codex-turn-state
responses websocket
responses_lite
```

Grok 额外处理：

```text
doom-loop 检测事件
xAI hosted tools
x_search
stream_tool_calls
subscription:free-usage-exhausted
```

## 20. 后续开发注意事项

### 20.1 Free probe 不能硬编码只打 `/responses`

因为 Grok 模型可能是：

```text
chat_completions
responses
messages
```

所以可用性检测应优先看模型配置/模型列表里的 backend：

```text
apiBackend=responses         -> POST /v1/responses
apiBackend=chat_completions  -> POST /v1/chat/completions
apiBackend=messages          -> POST /v1/messages
```

然后统一识别：

```text
HTTP 429 + subscription:free-usage-exhausted
```

### 20.2 页面额度展示修正点

当前页面如果有类似逻辑：

```js
const pct = Number(cfg.creditUsagePercent ?? cfg.credit_usage_percent ?? (hasCfg ? 0 : NaN));
```

需要改掉。正确逻辑应是：

```text
只有明确存在 creditUsagePercent / credit_usage_percent 才显示百分比。
缺失时显示未知/需检测。
```

### 20.3 status_json 建议结构

建议把 billing 和 probe 合并保存，避免后续覆盖掉 reset time：

```json
{
  "billing": {
    "config": {
      "currentPeriod": {
        "type": "USAGE_PERIOD_TYPE_WEEKLY",
        "end": "..."
      }
    }
  },
  "availability": {
    "source": "probe",
    "checked_at": "...",
    "ok": false,
    "free_usage_exhausted": true,
    "http_status": 429,
    "error_code": "subscription:free-usage-exhausted",
    "message": "..."
  }
}
```

也可以先保持兼容，在顶层写：

```json
{
  "free_usage_exhausted": true,
  "source": "probe"
}
```

但长期建议使用分层结构。

### 20.4 常用构建/重启命令

Go 代理：

```bash
cd /Users/chenxy/workspace/codex/agent-go-proxy
gofmt -w *.go
go build -o agent-go-proxy .
old=$(pgrep -f '^./agent-go-proxy -listen 0.0.0.0:8080$' || true)
[ -n "$old" ] && kill $old && sleep 1
nohup ./agent-go-proxy -listen 0.0.0.0:8080 > /tmp/agent-go-proxy-8080.log 2>&1 &
```

Grok bridge：

```bash
cd /Users/chenxy/workspace/codex/codex-bridge/upstream/grok
cargo +stable build --release -p xai-grok-auth-bridge
cp target/release/libgrok_bridge.dylib /Users/chenxy/workspace/codex/agent-go-proxy/libgrok_bridge.dylib
```

接口测试：

```bash
curl -s http://127.0.0.1:8080/api/xai/accounts
curl -s -X POST http://127.0.0.1:8080/api/xai/accounts/1/models
curl -s -X POST http://127.0.0.1:8080/api/xai/accounts/1/refresh
```

## 21. API Key provider 分流改造现状

### 21.1 需求

API Key 页面原先只有：

```text
名称
API Key
启用
操作
```

原逻辑是：请求带来的 API Key 如果命中 `api_keys`，就进入 OPENAI/Codex 账号直连路径。

现在需要在 API Key 配置里增加代理类型：

```text
OPENAI / GPT
XAI / Grok
```

同一个代理入口仍然兼容 Codex CLI/OpenAI Responses 请求，但命中 API Key 后根据配置分流：

```text
provider=openai -> 使用 OPENAI 页面登录的 Codex/GPT 账号
provider=xai    -> 使用 XAI 页面登录的 Grok 账号
```

### 21.2 数据库变更

`api_keys` 新增字段：

```sql
provider VARCHAR(32) NOT NULL DEFAULT 'openai'
```

旧数据迁移后默认：

```json
{
  "provider": "openai"
}
```

Go 类型：

```go
type APIKey struct {
    ID       int64
    Name     string
    Provider string // openai | xai
    Enabled  bool
    APIKey   string
}
```

新增/调整方法：

```text
Store.MatchAPIKey(ctx, key)      -> 返回完整 APIKey，包括 provider
Store.MatchAPIKeyID(ctx, key)    -> 保留兼容旧调用
normalizeAPIKeyProvider(provider)
```

### 21.3 页面变更

文件：

```text
apikeys_web.go
```

API Key 页面新增：

```text
代理类型
```

弹窗新增 select：

```html
<select id="f-provider">
  <option value="openai">OPENAI / GPT</option>
  <option value="xai">XAI / Grok</option>
</select>
```

列表显示：

```text
OPENAI
XAI
```

### 21.4 转发分流

转发入口：

```text
main.go
proxyServer.forwardPlans
proxyServer.accountPlansForRequest
```

逻辑：

```text
1. 从 Authorization: Bearer 或 X-Api-Key 取客户端 API Key。
2. Store.MatchAPIKey 查 api_keys。
3. provider=openai -> 原 OPENAI 账号直连。
4. provider=xai    -> XAI/Grok 账号直连。
5. 未命中 key      -> 继续原链式代理/路由/default target 逻辑。
```

XAI 直连新增核心函数：

```text
xaiAccountPlansForRequest
newXAIAccountAuth
applyXAIAccountAuth
prepareGrokProxyBody
chooseGrokModel
firstXAIModelID
```

### 21.5 XAI/Grok 直连 headers

XAI 直连会把客户端请求头替换为 Grok 需要的头：

```http
Authorization: Bearer <xai_accounts.auth_json.auth.key>
X-XAI-Token-Auth: xai-grok-cli
x-userid: <user_id>
x-email: <email>
x-grok-client-version: 1.0.8
x-grok-client-mode: cli
Accept: text/event-stream
```

会删除客户端带来的：

```text
Authorization
X-Api-Key
Chatgpt-Account-Id
OpenAI-Organization
OpenAI-Project
x-codex-*
openai-*
```

注意：当前日志里的 `request_headers` 记录的是客户端原始请求头，不是最终发给 Grok 的 upstream headers。因此日志里仍可能看到 `X-Codex-*`，不能据此判断上游实际 headers 未替换。

### 21.6 XAI/Grok 直连 endpoint

当前 XAI 直连使用：

```text
grokLogins.grokProxyBaseURL()
```

默认：

```text
https://cli-chat-proxy.grok.com/v1
```

根据客户端请求路径转发：

```text
POST /v1/responses         -> https://cli-chat-proxy.grok.com/v1/responses
POST /v1/chat/completions  -> https://cli-chat-proxy.grok.com/v1/chat/completions
```

当前 XAI 直连暂只允许：

```text
responses
chat_completions
```

`messages` 后续再补。

### 21.7 XAI/Grok 请求体最小转换

当前先在 Go 侧做最小兼容转换：

```text
prepareGrokProxyBody
```

已做：

```text
1. model 替换为 Grok 模型。
2. 若请求 model 已是 grok*，保留。
3. 否则优先使用 XAI 账号 models_json 中第一个模型。
4. 若未拉模型，兜底 grok-4.6。
5. responses 请求删除 client_metadata。
6. responses 请求删除 stream_options。
```

当前未做完整转换：

```text
Codex tools -> Grok tools
Codex ResponseItem -> Grok ConversationRequest
Grok SSE -> Codex 期望事件的完全兼容映射
```

因此当前只是“能把一部分 OpenAI Responses 风格请求转给 Grok”，不是完整 Grok CLI 会话协议复刻。

## 22. 当前 422 问题：Codex custom tool 与 Grok tools 不兼容

### 22.1 现象

使用 Codex CLI 通过 XAI API Key 调 Grok 时，上游返回：

```text
HTTP 422 Unprocessable Entity
```

错误体：

```json
{
  "error": "Failed to deserialize the JSON body into the target type: tools[4].type: unknown variant `custom`, expected one of `function`, `web_search`, `x_search`, `image_generation`, `collections_search`, `file_search`, `code_execution`, `code_interpreter`, `mcp`, `shell`"
}
```

### 22.2 直接原因

从 `log/2026-08-24-grok-4.6.log` 解析请求体后确认：

```text
tools[4].type = custom
tools[4].name = apply_patch
```

具体工具：

```json
{
  "type": "custom",
  "name": "apply_patch",
  "description": "The `apply_patch` tool can be used to edit files. This is a FREEFORM tool, so do not wrap the patch in JSON.",
  "format": {
    "type": "grammar",
    "syntax": "lark",
    "definition": "..."
  }
}
```

这是 Codex CLI 的 FREEFORM/custom tool，用于 `apply_patch`。

Grok 的 `/v1/responses` 不接受：

```text
type=custom
```

它只接受：

```text
function
web_search
x_search
image_generation
collections_search
file_search
code_execution
code_interpreter
mcp
shell
```

所以请求在 Grok 反序列化阶段直接失败，还没进入模型推理。

### 22.3 不是这些问题

该 422 不是：

```text
API Key provider 没生效
XAI 账号没登录
Grok token 失效
Free 额度耗尽
请求 headers 没替换
```

原因是：Grok 已经能解析到 request body 的 `tools[4]`，说明请求已到达 Grok API 并进入 JSON 反序列化。

### 22.4 后续还可能遇到的 tool 不兼容

同一请求里还包含：

```text
type=tool_search
type=web_search
```

其中：

```text
web_search
```

Grok 支持。

但：

```text
tool_search
```

是 Codex 本地工具发现机制，Grok `/v1/responses` 支持列表里没有这个类型，后续也可能触发类似 422。

### 22.5 Grok 源码线索

Grok Responses 工具构造源码：

```text
upstream/grok/crates/codegen/xai-grok-sampling-types/src/conversation/responses.rs
```

关键函数：

```rust
fn build_responses_tools(req: &ConversationRequest) -> Vec<rs::Tool>
```

它只把 Grok `ConversationRequest.tools` 中的普通工具转成：

```rust
rs::Tool::Function(rs::FunctionTool { ... })
```

Grok hosted tools 走 raw JSON splice：

```rust
pub fn extra_tool_entries(hosted_tools: &[HostedTool]) -> Vec<serde_json::Value>
```

目前 hosted tools 主要是：

```text
web_search
x_search
```

Grok 支持 `CustomToolCall` 作为响应/上下文里的 backend tool call，但请求 `tools[]` schema 不接受 Codex 的 `type=custom` tool definition。

### 22.6 短期修复建议

在 Go 侧 `prepareGrokProxyBody()` 中增加 tools 过滤/转换：

```text
保留:
  function
  web_search
  x_search
  image_generation
  collections_search
  file_search
  code_execution
  code_interpreter
  mcp
  shell

删除:
  custom       // apply_patch FREEFORM
  tool_search  // Codex 本地 tool discovery
  其他 Grok 不认识的 tool type
```

短期效果：

```text
先让 Grok 对话请求不再 422，能进入模型推理。
```

副作用：

```text
Grok 不能直接调用 Codex 的 apply_patch custom tool。
```

但仍可通过普通 function tools 工作，例如：

```text
exec_command
write_stdin
view_image
update_plan
```

对于代码修改任务，Grok 仍可生成 shell 命令或让代理通过已有 function tool 间接完成。

### 22.7 中期方案：把 custom 转 function

可以尝试把 Codex 的：

```json
{
  "type": "custom",
  "name": "apply_patch",
  "format": {
    "type": "grammar",
    "syntax": "lark",
    "definition": "..."
  }
}
```

降级为 Grok 支持的 function：

```json
{
  "type": "function",
  "name": "apply_patch",
  "description": "...",
  "parameters": {
    "type": "object",
    "properties": {
      "patch": {
        "type": "string"
      }
    },
    "required": ["patch"],
    "additionalProperties": false
  },
  "strict": false
}
```

问题：

```text
Codex CLI 原本期待 apply_patch 是 FREEFORM tool call，而不是 JSON function call。
如果模型按 function 形式返回 {"patch":"..."}，Codex 客户端未必能按原 apply_patch FREEFORM 执行。
```

所以这个方案需要同时做响应侧转换，把 Grok function call 再转换回 Codex custom tool call 期望的形态。

### 22.8 长期方案：用 Grok 源码编译 Bridge 做协议转换

最理想是在 `xai-grok-auth-bridge` 或新的 bridge crate 中增加 ABI：

```c
int32_t grok_bridge_prepare_responses_request(
    const uint8_t *codex_request_json,
    size_t codex_request_len,
    const uint8_t *config_json,
    size_t config_len,
    char **out_grok_request_json
);

int32_t grok_bridge_translate_responses_event(
    const uint8_t *grok_event_json,
    size_t grok_event_len,
    const uint8_t *state_json,
    size_t state_len,
    char **out_codex_event_json
);
```

Bridge 内部复用 Grok 源码：

```text
xai-grok-sampling-types
xai-grok-sampler
conversation/responses.rs
```

但要注意：

```text
Grok 源码的核心转换入口是 ConversationRequest -> rs::CreateResponse。
Codex 发进来的是 Codex ResponsesApiRequest/ResponseItem，不是 Grok ConversationRequest。
仍需要写一层 Codex Responses -> Grok ConversationRequest 的映射。
```

长期目标：

```text
Codex CLI request
  -> bridge 转成 Grok ConversationRequest / CreateResponse
  -> cli-chat-proxy.grok.com/v1/responses
  -> Grok SSE
  -> bridge 转回 Codex CLI 可理解的 Responses SSE
```

### 22.9 当前状态总结

当前已经完成：

```text
API Key 页面 provider 配置
provider=openai/xai 入库和返回
provider=xai 分流到 XAI/Grok 账号
XAI auth header 替换
Grok endpoint 转发
Grok model 替换
部分 Codex 私有字段剥离
```

当前阻塞点：

```text
Codex tools[].type=custom 不被 Grok /v1/responses 接受，导致 422。
```

下一步最小修复：

```text
prepareGrokProxyBody 增加 tools[] allowlist 过滤，先删除 custom/tool_search。
```

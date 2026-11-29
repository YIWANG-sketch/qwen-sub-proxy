# Qwen Code CLI 订阅模式对照

中文摘要：官方「Qwen Account with Subscription」在当前 CLI 里只打 `https://api.qwen.ai/compatible-mode/v1/chat/completions`。订阅 OAuth 是 `auth.qwen.ai` 上的公开客户端 device flow，`client_id=qwen-code-cli`，scope `model:invoke profile:read`，**没有 PKCE**。PKCE、`x-request-id` 请求头和 `X-DashScope-*` 属于已停用的免费 OAuth / DashScope 路径，订阅推理不发送。本仓库代理已经覆盖 device、refresh、`slow_down`、401 单次重试和原始 Chat Completions 透传。缺口是跨进程文件锁、被拒 token 的比较、模型列表的 401 重试、思考预算与 `stream_options`、三种客户端协议的转换，以及可热更新的配置。不要把出站 User-Agent 改成 `QwenCode/…`：那是官方客户端的标识，本代理的约束是使用诚实的 `qwen-sub-proxy/…`。

本文只记录源码对照，不改代理行为。没有用真实 token 打过 `auth.qwen.ai` 或 `api.qwen.ai`。凡是源码推不出来的网关行为，都标成待 live token 验证，清单在 [implementation-plan.md](implementation-plan.md)。

## 1. 引用来源与提交

| 来源 | 钉住的版本 | 用途 |
|---|---|---|
| [QwenLM/qwen-code](https://github.com/QwenLM/qwen-code) `main` | [`0fbc9574e311da433fa92bf347e71557f19e44bd`](https://github.com/QwenLM/qwen-code/commit/0fbc9574e311da433fa92bf347e71557f19e44bd)（2026-11-29） | 订阅模式实现 |
| 设计说明 | [`docs/design/qwen-subscription.md`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/docs/design/qwen-subscription.md) | 思考预算、配额、401 策略 |
| [NousResearch/hermes-agent#156945](https://github.com/NousResearch/hermes-agent/issues/156945) | 2026-11-17 开、评论 0；作者观察的是 Qwen Code CLI v0.27.4 | 凭证文件字段、锁、TTL、模型 id |
| [zznobzz/dsh-qwen-sub-oauth](https://github.com/zznobzz/dsh-qwen-sub-oauth) | 树 [`384f647`](https://github.com/zznobzz/dsh-qwen-sub-oauth/commit/384f64760096e422ad70609a05888d4c92ab8a8d) 的 `index.js` / `README.md` | 第三方对同一 device flow 的用法，以及与官方源码冲突的网关说法 |
| 本仓库 | `main` 上的 `internal/oauth`、`internal/gateway`、`internal/proxy`、`internal/tokenmgr`、`internal/creds` | 对照基准 |

下文「Core」指 `packages/core`，这是今天 CLI 进程实际加载的订阅实现。「Harness」指 `packages/harness/core/src/qwen/subscription`，是同一仓库里的并行重写，协议细节已经分叉，不能当成正在出货的 CLI。

## 2. 哪条代码是订阅模式

CLI 的认证类型是 `AuthType.QWEN_SUBSCRIPTION = 'qwen-subscription'`。`createContentGenerator` 在这个类型上调用 `createSubscriptionContentGenerator`：

- [`packages/core/src/utils/auth-type.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/utils/auth-type.ts)
- [`packages/core/src/core/contentGenerator.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/core/contentGenerator.ts)（`QWEN_SUBSCRIPTION` 分支）
- [`packages/core/src/qwen/subscription-content-generator.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/qwen/subscription-content-generator.ts)

这个 generator 把 OpenAI SDK 的 `baseURL` 固定为 `https://api.qwen.ai/compatible-mode/v1`，并在自定义 `fetch` 里拒绝除此之外的任何 URL。唯一放行的地址是 `${QWEN_SUBSCRIPTION_BASE_URL}/chat/completions`。官方客户端因此不会调用订阅网关的 `/responses` 或 `/messages`。这不能证明网关拒绝那两个路径，只能证明 CLI 不用它们。探测计划见实现文档。

Harness 的 `QwenSubscriptionProviderConfig` 同样把协议设成 `OPENAI_CHAT_COMPLETIONS`（[`provider.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/harness/core/src/qwen/subscription/provider.ts)）。它是第二份实现，不是当前 CLI 的请求整形器。下面凡是写「CLI 会发送」，都指 Core 路径。

## 3. OAuth device flow 与 refresh

订阅授权源是 `https://auth.qwen.ai`，客户端 id 是 `qwen-code-cli`，网页源是 `https://chat.qwen.ai`。常量在 [`oauth-config.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/qwen/oauth-config.ts)。

请求实现：[`subscription-oauth-client.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/qwen/subscription-oauth-client.ts)。全部是 `application/x-www-form-urlencoded`，`Accept: application/json`。OAuth 请求**不**设置 `User-Agent`，也**不**设置 `x-request-id`。单次请求超时 30 秒。

| 步骤 | 方法与路径 | 表单字段 |
|---|---|---|
| Device authorization | `POST /api/oauth/device/code` | `client_id=qwen-code-cli`，`scope=model:invoke profile:read` |
| 用 device code 换票 | `POST /api/oauth/token` | `grant_type=urn:ietf:params:oauth:grant-type:device_code`，`client_id`，`device_code` |
| Refresh | `POST /api/oauth/token` | `grant_type=refresh_token`，`client_id`，`refresh_token` |
| 身份与会员 | `GET /api/oauth/userinfo` | `Authorization: Bearer <access_token>` |
| 撤销 | `POST /api/oauth/revoke` | `client_id`，`token`，`token_type_hint=refresh_token`（也允许 `access_token`） |

Device 响应经 zod 校验，字段为 `device_code`、`user_code`、`verification_uri`、`verification_uri_complete`、`expires_in`、`interval`，全部必填且为正数。客户端自己算 `expiresAt = 发出时刻 + expires_in * 1000`，不另写死 600 秒。设计文档写的是服务端返回 600 秒 / 5 秒，那是观察值，不是客户端常量。

Token 响应必填：`access_token`、`refresh_token`、`token_type` 字面量 `Bearer`、`expires_in`、`scope`。Refresh 响应被同一 schema 约束，所以 CLI 把每次 refresh 都当成**整对轮换**；响应里缺 `refresh_token` 会校验失败，而不是沿用旧的。

Userinfo：`sub`、`name`、`email`、`member_type`。设计文档要求原样保留服务端返回的档位名字（Free、Lite、Plus、Pro 等），只有大小写不敏感的 Plus/Pro 才算「已开通」。

错误体只认 `error` 与可选的 `error_description`。`Retry-After` 会解析成毫秒（秒数或 HTTP-date）。

### 轮询与 `slow_down`

`pollForToken`（同文件，约 188–263 行）：

1. 先等到 `interval` 秒再发第一次 token 请求。`interval` 来自 device 响应。
2. HTTP 400 且 `error=authorization_pending`：按当前间隔继续。
3. HTTP 400 且 `error=slow_down`：间隔 **加 5 秒**，然后按新间隔继续。
4. HTTP 429、5xx、`network_error`、`request_timeout`：延迟取 `max(当前间隔, 上次延迟 * 2, Retry-After)`。这只发生在 **device 换票轮询**，不是推理重试。
5. 其他错误立即失败。
6. 超过 `expiresAt`，或轮询的 abort 被触发：抛 `expired_token`，阶段 `exchange`。

另外，device / refresh / userinfo 的 429 会把 `retryAfter.<stage> = now + Retry-After` 写进凭证文件。下次在锁内如果冷却还没过，直接抛 `rate_limited`，不再打网络。见 [`subscription-session.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/qwen/subscription-session.ts) 的 `requestWithCooldown`。

浏览器确认页不是服务端给的 `verification_uri_complete`。CLI 自己拼：

`https://chat.qwen.ai/authorize?user_code=<code>&client=<scene>&entry=qwen_code&paywallScene=<scene>`

`scene` 为 `cli`、`desktop` 或 `plugin`。终端用 `cli`。升级页是 `https://chat.qwen.ai/?memberPlan=qwen_code&entry=qwen_code&paywallScene=<scene>`。

### PKCE

订阅客户端的 device、token、refresh 表单里没有 `code_challenge`、`code_verifier` 或 `code_challenge_method`。在 `packages/core/src/qwen/` 里搜 PKCE，只命中已停用的免费档 [`qwenOAuth2.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/qwen/qwenOAuth2.ts)。

那条旧路径不要搬进代理：

| 项 | 免费档 `qwenOAuth2.ts` | 订阅档 |
|---|---|---|
| 源 | `https://chat.qwen.ai` | `https://auth.qwen.ai` |
| Device | `POST /api/v1/oauth2/device/code` | `POST /api/oauth/device/code` |
| Token | `POST /api/v1/oauth2/token` | `POST /api/oauth/token` |
| client id | `f0304373b74a44d2b584a3fb70ca9e56` | `qwen-code-cli` |
| scope | `openid profile email model.completion` | `model:invoke profile:read` |
| PKCE | RFC 7636，`S256`，verifier 是 32 字节 `base64url` | 无 |
| 请求头 | `x-request-id: randomUUID()`，无 User-Agent | `Accept` + `Content-Type`，无 `x-request-id` |
| 凭证文件 | `~/.qwen/oauth_creds.json`，锁文件 `oauth_creds.lock` | `subscription_credentials.json` |

Hermes issue #156945 记录：旧 token 端点现在返回阿里云 WAF 的 HTTP 405 HTML；CLI 把 `qwen-oauth` 标成 2026-04-15 停用。本代理已经走订阅端点，这一点与官方当前 CLI 一致。

### 本代理已对齐的 OAuth 行为

[`internal/oauth/oauth.go`](../internal/oauth/oauth.go) 的 client id、scope、四个端点、grant、`authorization_pending` 与 `slow_down`（间隔 +5 秒）、自己拼的 `/authorize?user_code&client=cli&entry=qwen_code&paywallScene=cli`，与 Core 的 CLI scene 一致。OAuth 超时 30 秒也一致。代理多送了一个诚实的 `User-Agent`；官方订阅 OAuth 客户端没送。这不是缺口。

代理轮询在 429/5xx/网络错误上直接失败，没有官方的指数退避，也不把 `Retry-After` 写入凭证。Refresh 响应如果省略 `refresh_token`，代理保留旧值（[`tokenmgr.go`](../internal/tokenmgr/tokenmgr.go)）；官方 schema 要求新的 refresh token 必须在场。

## 4. 请求头

### 订阅 Chat 实际发送的头

Core 的订阅 provider 继承 `DefaultOpenAICompatibleProvider`，不是 DashScope provider。`buildHeaders` 只放：

```text
User-Agent: QwenCode/<cliVersion|unknown> (<platform>; <arch>)
```

外加调用方的 `customHeaders`。然后订阅 `fetch` 覆盖 `Authorization: Bearer <access_token>`，并设置 `redirect: 'error'`。见 [`provider/default.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/core/openaiContentGenerator/provider/default.ts) 与 [`subscription-content-generator.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/qwen/subscription-content-generator.ts)。

模型列表使用同一 UA 格式，另加 `Accept: application/json` 和 Bearer。`redirect` 在 `fetchWithPolicy` 里是 `maxRedirects: 0`。超时 5 秒，正文上限 1 MiB。见 `subscription-session.ts` 的 `getModels`。

`session_id` 头只加给 `routify.alibaba-inc.com`、`routify-online.alibaba-inc.com`、`routify-pub.alibaba-inc.com`（[`outbound-session-id.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/core/outbound-session-id.ts)）。`api.qwen.ai` 不在名单里，所以订阅推理**没有** session 头。

### 订阅路径明确不发送的头

`X-DashScope-CacheControl`、`X-DashScope-UserAgent`、`X-DashScope-AuthType`、`X-DashScope-OssResourceResolve`、`X-DashScope-Source-Config` 只在 [`provider/dashscope.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/core/openaiContentGenerator/provider/dashscope.ts)。订阅测试断言请求头里没有 `X-DashScope-AuthType`（`subscription-content-generator.test.ts`）。

出站 `x-request-id` 只在旧 `qwenOAuth2.ts` 的 device 请求里生成。订阅推理不生成。CLI 只**读取响应**里的 `x-request-id` 和 `x-gateway-request-id` 做调试日志（[`subscription-errors.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/qwen/subscription-errors.ts) 的 `logSubscriptionGatewayResponse`）。本代理已经把这两个响应头和 `Retry-After` 转给客户端。

### User-Agent 约束

官方聊天与模型列表的 UA 是 `QwenCode/<version> (<platform>; <arch>)`。dsh 插件把 `QwenCode/0.15.0 (dsh-qwen-sub-oauth)` 写死，并在 README 里说非这个形状会吃到 WAF 405。本仓库 [`docs/protocol.md`](protocol.md) 的实测结论相反：默认 `curl` UA 会 405，其他 UA 可以通过，因此代理发送 `qwen-sub-proxy/<version> (<GOOS>; <GOARCH>)`。

这两份说法都没有在本次研究里重放。实现时保持诚实 UA，把「三种 UA 对 auth 与 api 的 405/200」列进 live 清单。仓库规则要求二进制里不出现 `QwenCode`。计划不把官方 UA 抄进代理。

Harness 的模型请求甚至不设置 User-Agent（[`harness .../session.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/harness/core/src/qwen/subscription/session.ts) 的 `requestModels`）。以 Core 为准。

## 5. 发往 `api.qwen.ai` 的请求体

订阅测试把下面的形状钉死（`subscription-content-generator.test.ts`，模型 `qwen3.8-max` / `qwen3.8-flash`，以及 `qwen3.7-plus` 的默认档）：

非流式：

```json
{
  "model": "<请求里的模型 id>",
  "stream": false,
  "enable_thinking": true,
  "thinking_budget": 16384
}
```

流式在此之上还有 `"stream": true` 和 `"stream_options": { "include_usage": true }`。

显式关闭思考：`enable_thinking: false`，删除 `thinking_budget`。测试同时断言身体里**没有** `metadata`、`reasoning`、`reasoning_effort`。`chat_template_kwargs.enable_thinking` 会被删掉；该对象里的其他键保留。

思考预算表在 [`pipeline.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/core/openaiContentGenerator/pipeline.ts) 约 1850–1894 行。只有 `authType === 'qwen-subscription'` 会走这段。它先删掉 `reasoning` 和 `reasoning_effort`，再写 `enable_thinking`。

| effort | `qwen3.8-*` 以及其他非 `qwen4-max` | `qwen4-max`（`model.startsWith('qwen4-max')`） |
|---|---|---|
| 关闭 / 每请求 opt-out | `enable_thinking: false`，无 budget | 同左 |
| low | 4096 | 4096 |
| medium（默认） | 16384 | 131072 |
| high | 32768 | 131072 |
| xhigh | 32768 | 262144 |
| max | 32768 | 262144 |
| `thinkingMandatory` 且会话关闭了思考 | `enable_thinking: true`，不补 budget | 同左 |
| `extra_body` 已带原生 `enable_thinking` / `thinking_budget` | 保留调用方的值，不用上表覆盖 | 同左 |

`qwen4-max` 的注释写明：服务端把 1–4096 映射成 low，4097–131072 映射成 high，131073–262144 映射成 xhigh。这是源码注释，不是本次 live 探针。

默认能力在没有模型声明时是 `thinking: true`，efforts `low|medium|xhigh`，`defaultEffort: medium`，关闭字段 `enable_thinking`（[`reasoning-overrides.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/core/reasoning-overrides.ts) 约 156–162 行）。`high` 仍在预算表里，因为显式 effort 会照表发送。

### `max_tokens`

CLI 用 [`tokenLimits.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/core/tokenLimits.ts) 的正则表填输出上限，不是网关目录里的字段：

| 模型 id | 上下文（输入表） | CLI 自动输出上限 |
|---|---|---|
| `qwen3.<digit>…`（含 `qwen3.8-max`、`qwen3.8-flash`） | 1_000_000 | 65_536 |
| `qwen4…` 除下面一行 | 1_000_000 | 落到 `^qwen` 的 32_768 |
| `qwen4-max…` | 1_000_000 | 262_144（思考 + 回答共用） |
| 其他 `qwen…` | 256_000（`^qwen` 回退，会盖住更早未命中的名字） | 32_768 |

`qwen4-max` 在最终身体已经是 `enable_thinking: false` 或 `reasoning_effort: 'none'` 时，把 `max_tokens` 和一组 provider 输出字段钳到 **131_072**（`QWEN4_NON_THINKING_OUTPUT_CAP`）。注释说非思考模式超过这个值会 400。

本仓库 README 给 ZCode 的 max output 是 131072，和这条非思考钳制相同，和 `qwen3.8` 的 65536 自动上限不同。目录本身没有 max output 字段，见下一节。

### `thinking_budget` 与输出上限

`qwen4-max` 上，思考和回答共用同一个输出上限。网关报错文案是 `max_completion_tokens [N] must be greater than thinking_budget [M]`（身体里的字段即使叫 `max_tokens`，报错也用这个名字）。[Qwen Code #17258](https://github.com/QwenLM/qwen-code/issues/17258) 的实测（2026-11-16）里相等可以通过，所以实际规则更接近 `>=`；`qwen3.8` / `qwen3.7` 仍接受上限小于预算。本代理按报错文案的严格不等式处理。

钉死的 `0fbc957` **不**把 `thinking_budget` 压到调用方的上限以下，也**不**为了预算去抬高调用方已经给出的 `max_tokens`。两件事是分开算的：

- 订阅分支只在字段缺失时按上一张表写 `thinking_budget`（`pipeline.ts` 约 1850–1894 行）。`qwen4-max` 的 medium 和 high 都是 131072，xhigh / max 是 262144。
- 自动 `max_tokens` 来自 `tokenLimits.ts` 的 `QWEN4_OUTPUT_EXTENDED`，思考模式是 262144。因此 high 的 131072 自然小于自动上限；xhigh / max 与自动上限相等。思考关闭时才把 `max_tokens` 和 `max_completion_tokens` **往下**钳到 131072（`pipeline.ts` 约 1897–1923 行）。窗口压缩或调用方自己的更小上限会原样留下，于是 131072 的预算配 64000 的上限会 400。

本代理默认避免这组 400：出站 Chat 身体同时带 `thinking_budget` 和 `max_tokens` / `max_completion_tokens`（含 `limits.apply_output_cap` 补上的值，以及从 `max_output_tokens`、Anthropic `max_tokens`、`thinking.budget_tokens` 转来的值）时，把预算收到 `limit-1`。多个上限同时存在时取最小的正数。上限 ≤ 1 时没有既 ≥ 1 又严格更小的预算，于是删掉 `thinking_budget`，不改 `enable_thinking`。不提高调用方的上限。已经小于上限的预算不动，也不按比例再砍一刀。因此 64000 的上限配 high 档会变成预算 63999，回答只剩 1 个 token；要留回答空间就提高上限或把 effort 降到 low（4096），而不是等代理把上限抬高。

开关是 `thinking.clamp_budget`，默认 `true`，热更新。设为 `false` 时三条路由都不改。Chat 透传只替换这个数字或删掉这个字段，其余字节保持原样。Chat 的 `reasoning_effort` 仍然不会被翻译成预算；Responses 的 `reasoning.effort` 会。

### 角色、工具、图片、思考回放

订阅请求走通用 OpenAI Chat 转换器 [`converter.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/core/openaiContentGenerator/converter.ts)，再被上面的订阅整形盖住思考字段。转换器的输入是 Gemini 风格的 `contents`，不是直接的 OpenAI `messages`。落到线上的 Chat 形状是：

- system instruction → `role: system`。转换器源码里没有 `developer` 角色。
- user 文本、`image_url`、`video_url`（`inlineData` 的 `image/*` 与 `video/*`）。订阅测试断言 `qwen3.8-max` 和 `qwen3.8-flash` 的用户内容里同时有 `image_url` 和 `video_url`。
- assistant 文本、`reasoning_content`（由 thought part 拼出）、`tool_calls`（`id`、`type: function`、`function.name`、`function.arguments` JSON 字符串）。有工具调用且没有正文时 `content` 为 null。
- 工具结果 → `role: tool`，`tool_call_id`。
- `tools[].type = function`，`tool_choice` 仅在有工具时出现。Gemini `ANY` 变成 `required`，`NONE` 变成 `none`。DashScope 在思考开启时会删掉 `tool_choice=required`；订阅网关**没有**被当成 DashScope，这段删除不作用于订阅，除非模型 id 同时满足那段函数里的其他条件。订阅整形本身不删 `tool_choice`。

流式解析读 `delta.content`、`delta.reasoning_content`（也接受 `delta.reasoning`）、`delta.tool_calls[]` 的 index / id / 参数增量。并行工具调用按 index 分开累积。

### `cache_control`、`metadata`、session

| 字段 | 订阅 CLI 是否发送 | 依据 |
|---|---|---|
| `stream_options.include_usage` | 流式请求发送 | pipeline 在 `stream: true` 时设置；订阅测试断言 |
| `enable_thinking` / `thinking_budget` | 发送，见上表 | pipeline 订阅分支 |
| `reasoning` / `reasoning_effort` | 订阅整形会删除 | 测试断言身体无这两键 |
| `metadata`（sessionId / promptId） | 不发送 | 订阅测试 `not.toHaveProperty('metadata')`。DashScope provider 才会注入 |
| `cache_control` | 订阅 provider 不注入 | `cache_control` 在 `dashscope.ts`。默认 provider 的 `buildRequest` 不写它 |
| `prompt_cache_key` | 不发送 | 只在 `isOfficialOpenAIEndpoint` 时加 `qwen-code:<sessionId>` |
| 身体里的 session id | 不发送 | 没有对应字段 |

dsh 的 `index.js`（约路由注册处的注释，日期写的是 2026-11-18）声称：网关忽略 `enable_thinking`、认 `reasoning_effort`；Anthropic 式 `cache_control` 能打中隐式前缀缓存；`developer` 角色和 `max_completion_tokens` 被接受。思考字段仍以 Core 为准：2026-11-29 直连订阅网关时，不带思考参数模型默认会想，关掉要 `enable_thinking: false`。`developer`、`max_completion_tokens` 和内容分片上的 `cache_control` 确实返回 200。显式标记没有测出额外缓存命中。细节在第 11 节。默认身体仍不注入 `cache_control`。

Harness 的 Chat 工厂（[`chatCompletionsStreamReqFactory.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/harness/core/src/provider/transport/impl/chat-completions-factory/request/chatCompletionsStreamReqFactory.ts)）会同时写 `reasoning_effort` 和 `enable_thinking`，也会投影 `cache_control: { type: ephemeral }`。但 `qwenSubscriptionModel()` 把 `capabilities.reasoning.supported` 设成 `false`，`applyThinking` 因此对订阅模型直接返回，**不写**思考字段。Harness 目前也不能代表出货 CLI。

## 6. 模型目录与元数据

`GET https://api.qwen.ai/compatible-mode/v1/models`。Core schema（[`subscription-models.ts`](https://github.com/QwenLM/qwen-code/blob/0fbc9574e311da433fa92bf347e71557f19e44bd/packages/core/src/qwen/subscription-models.ts)）只接受：

- `data[].id`：1–256 字符，不能含逗号或格式字符
- `data[].input_modalities`：可选，元素为 `text|image|video|audio|pdf`
- `data[].context_window_tokens`：可选正整数

没有 `max_output_tokens`、`owned_by` 或思考能力字段。输出上限是客户端按模型 id 推的，见上一节。缺字段时 CLI 保留「按模型名的旧默认」，不发明目录里没给的模态。

写入凭证的 `modelMetadata[]` 只保留非 text 的模态布尔值（`image` / `video` / `audio` / `pdf`）和 `contextWindowSize`。纯文本且没有窗口的模型不进 metadata。

不同文档里出现过的 id，不能合成一份「当前官方列表」：

| 观察 | 模型 id |
|---|---|
| 本仓库 `docs/protocol.md`（写「当前内容」） | `qwen4.0-max-preview`、`qwen3.8-max`、`qwen3.8-flash`；三者 `context_window_tokens=1000000`，模态 `text,image,video` |
| Hermes #156945，Qwen Plus，2026-11-17 | `qwen4-max`、`qwen3.8-max`、`qwen3.8-flash` |
| 设计文档里的预发目录 | `qwen3.8-max`、`qwen3.7-flash`、`qwen3.7-plus` |
| Harness `KNOWN_MODELS` | 只给 `qwen3.8-max` 与 `qwen3.8-flash` 写了 1_000_000 和 vision；其他 id 用保守默认（上下文 128_000，无 vision，思考关闭，最大输出 32_000） |
| dsh `ROUTE_MODELS` | `qwen3.8-max`、`qwen3.8-flash`、`qwen4-max`；上下文 1_000_000，`maxTokens` 32768，输入 `text+image` |

CLI 不使用 allowlist：目录里返回的 id 都可以选。显式登录选目录第一项；若存在常量 `QWEN_SUBSCRIPTION_MODEL`（Core 与 Harness 都是 `qwen3.8-max`）且目录包含它，Harness 的选择函数会优先它。Core 的设计文档写的是「显式登录选网关返回的第一个」。这两处又是分叉。代理应原样暴露网关顺序，不在本地重排。

HTTP 403 时 CLI **不**回退缓存目录。5xx 或传输失败才用同一账号上次成功的 id 和 metadata。401 则刷新一次再取。

## 7. `subscription_credentials.json` 与锁

Core 路径：`path.join(Storage.getGlobalQwenDir(), 'subscription_credentials.json')`。设计文档说同一 `QWEN_HOME` 的宿主共享这份文件。Hermes #156945 在 CLI v0.27.4 上看到的路径是 `~/.qwen/subscription_credentials.json`。Harness 用 `getGlobalConfigDir()`，默认同样落在 `~/.qwen`，但环境变量可以让两个目录分开。代理**不读**这份文件，自己的凭证在 `$QWEN_SUB_PROXY_HOME/credentials.json`。

Core schema（`subscription-session.ts` 约 31–56 行）：

```json
{
  "revision": "<非空字符串，登录时是 sign-in UUID>",
  "signInAttempt": "<可选 UUID，仅登录进行中>",
  "baseUrl": "https://auth.qwen.ai",
  "clientId": "qwen-code-cli",
  "models": ["qwen3.8-max"],
  "modelMetadata": [
    {
      "id": "qwen3.8-max",
      "modalities": { "image": true, "video": true },
      "contextWindowSize": 1000000
    }
  ],
  "tokens": {
    "access_token": "...",
    "refresh_token": "...",
    "token_type": "Bearer",
    "scope": "model:invoke profile:read",
    "expires_in": 900,
    "expiresAt": 1764000000000
  },
  "retryAfter": { "device": 0, "refresh": 0, "userinfo": 0 }
}
```

`expiresAt` 是毫秒。Hermes 写 access token TTL 为 900 秒；源码只保存服务端给的 `expires_in`，没有写死 900。`member_type` / email / name **不**在这份文件里，CLI 每次向 userinfo 要。

锁（Core，约 154–180 行）：

- 目录 `0700`，文件经 `atomicWriteFile`，`mode: 0o600`，`forceMode`，`noFollow`。
- `proper-lockfile`：`realpath: false`，`stale: 60000`，`retries: 0`，锁的是目录 realpath 加上文件名，从而产生 `subscription_credentials.json.lock`。
- `ELOCKED` 时每 100 ms 重试，最多 350 次（约 35 秒）。
- 读文件用 `O_RDONLY | O_NOFOLLOW`。
- 网络请求在持锁期间进行（refresh、userinfo）。设计文档说推理 HTTP 在锁外，锁内只取 token。
- 刷新条件：`expiresAt <= now + 30_000`，或存储的 access token **等于**这次 401 被拒的那个 token。若别的进程已经换成新 token，不再旋转。
- `invalid_grant`：没有进行中的 `signInAttempt` 时删除文件；有的话清掉 tokens 和目录，保留文件。之后要求重新 `/auth`。
- 登出：先删本地文件，再 best-effort revoke。远程失败仍然算本地已登出。
- `watchFile` 每 500 ms 看文件变化。

Harness 的 schema 更小：没有 `modelMetadata` 和 `retryAfter`。锁参数相同（stale 60 s，350 × 100 ms），但锁直接打在文件路径上，`invalid_grant` 总是删文件。授权 URL 用 `client=qwen-code`，不带 `entry` 和 `paywallScene`。

本代理的 [`credentials.json`](../internal/creds/creds.go) 是另一份文档：`access_token`、`refresh_token`、`token_type`、`scope`、`expires_at`（秒）、`member_type`、`email`、`name`、整数 `revision`、`updated_at`。目录 0700，`CreateTemp` + `Sync` + `Rename`。进程内 `single-flight`，没有跨进程 flock，不比较被拒 token，leeway 是 60 秒不是 30 秒。`invalid_grant` 保留文件并标 `reauth_required`，这和 Hermes 对外部刷新器的建议一致（不要删），和 CLI 删文件不一致。

## 8. 重试、超时、401 与 429

### 推理

订阅 `fetch`（`subscription-content-generator.ts` 约 62–98 行）：

- URL 不是 `/chat/completions` 就抛错，不带 token 出去。
- `redirect: 'error'`。
- 401 且不是 `singleAttempt`：丢掉响应体，`getAccessToken(signal, rejectedToken)`，再发**一次**。第二次 401 返回给调用方。测试 `does not replay a second 401` 断言 `getAccessToken` 两次、`fetch` 两次。
- 403、404、429 不刷新、不在这层重放。402 `insufficient_quota` 同样不重试。测试覆盖 402、403、429、503 都只打一次 fetch。
- 已开始的流不重放。设计文档写明不要为 403/404/429 刷新。

OpenAI SDK 客户端仍是 `maxRetries: config.maxRetries ?? 3`（`DEFAULT_MAX_RETRIES`）。订阅测试把 `maxRetries` 设为 0，所以「wrapper 不重试 429」和「SDK 默认最多 3 次」是两层。`singleAttempt` 会把 SDK `maxRetries` 打成 0。更高的 `llm-chat` 还有自己的流错误重试预算，那是 agent 层，不是网关协议。

超时：

| 项 | CLI | 本代理 |
|---|---|---|
| SDK / 首包 | `resolveRequestTimeout`，默认 120_000 ms；`0` 表示禁用 | 网关 `ResponseHeaderTimeout` 120 s；无整体超时 |
| 流空闲 | 默认 240_000 ms，`QWEN_STREAM_IDLE_TIMEOUT_MS` | 无；靠客户端断开取消上游 |
| 流总寿命 | 默认 900_000 ms，`QWEN_STREAM_MAX_LIFETIME_MS` | 无 |
| 连接 | undici / 运行时 fetch | Dial 10 s，TLS 10 s，KeepAlive 30 s，IdleConn 90 s |
| 模型列表 | 5 s，1 MiB，不跟随重定向 | 与聊天共用 120 s 首包；读上限 4 MiB；默认 `http.Client` 会跟随重定向 |

402 的分类只看 HTTP 402 且 `error.code == insufficient_quota`。可选 `error.quota.reset_at`（Unix 秒）和 `error.quota.member_type`（代码读的是 `member_type`，不是 `tier`）。文案按 lite/plus/pro 给周额度说明。本代理原样透传 402，不重试，符合这条。

401 的业务码在测试里是 `PROXY_TOKEN_INVALID`。本仓库 `docs/protocol.md` 写的是 `PROXY_TOKEN_MISSING`。两个码都没有在本次研究里对网上验证。代理把任何 HTTP 401 都当成「刷新一次」，不看 code。

### 本代理推理行为

[`internal/proxy/chat.go`](../internal/proxy/chat.go) 对 `/v1/chat/completions` 做字节透传。401 时 `ForceRefresh` 再打一次。402/429/5xx 不重试。SSE 按块 flush，客户端断开通过请求 context 取消上游。默认 `thinking.clamp_budget` 仍会在透传身体里改掉冲突的 `thinking_budget`，其余字节不动。

缺口：`ForceRefresh` 不看「被拒的是哪一枚 token」。若令牌已经由别的请求换成新的，这次 401 仍会再旋转一次。`/v1/models` 根本不在 401 上刷新。默认 HTTP 客户端会跟随重定向，Bearer 可能被带到同主机的下一个 URL；CLI 用 `redirect: error`。

## 9. 外部材料用在哪里

### Hermes #156945

用来核对 CLI 已经换掉的凭证布局，不用它的 Hermes 修复建议当代理需求。具体采用的观察：

- 文件名和键：`revision`、`baseUrl`、`clientId`、`models`、`modelMetadata`、`tokens.{access_token,refresh_token,token_type,scope,expires_in,expiresAt}`。
- `proper-lockfile`，`subscription_credentials.json.lock`，`stale: 60000`，文件模式 0600。
- 剩余 TTL ≤ 30 秒就刷新；refresh token 每次轮换；`invalid_grant` 后 CLI 清凭证。作者建议外部刷新器加同样的锁，并且 `invalid_grant` 时不要删文件（非零退出即可）。
- 推理基址 `https://api.qwen.ai/compatible-mode/v1`；他在 Plus 上看到的模型是 `qwen4-max`、`qwen3.8-max`、`qwen3.8-flash`。
- access token TTL 900 秒（观察，不是源码常量）。
- 旧端点 `chat.qwen.ai/api/v1/oauth2/token` 已 405，不能再实现。

他的 `key_cmd` workaround 是给 Hermes 的，代理不采用「把 access token 打到 stdout」这条。

### dsh-qwen-sub-oauth

[`index.js`](https://github.com/zznobzz/dsh-qwen-sub-oauth/blob/384f64760096e422ad70609a05888d4c92ab8a8d/index.js) 与 README 用的是同一套 device / token / userinfo URL、client id 和 scope，授权页也是 `/authorize?user_code&client=cli&entry=qwen_code&paywallScene=cli`。轮询处理 `authorization_pending`、`slow_down`（+5 秒）、`expired_token`、`access_denied`，429/5xx 把间隔加倍到最多 30 秒。Refresh 提前量是 10 分钟，并且从 JWT `exp` 算过期，不读 OAuth 的 `expires_in`。凭证进 DSH credential store，不写 `subscription_credentials.json`，也没有 CLI 那把锁。

和他冲突、因此**不**当成默认实现的说法：`User-Agent` 必须长得像 `QwenCode/…`；网关忽略 `enable_thinking` 而认 `reasoning_effort`；应默认发送 Anthropic `cache_control`。前两条仍和 Core 以及 2026-11-29 的默认思考行为相反。第三条的标记本身会被订阅网关接受，但没有测出额外命中，所以默认仍然不发。见第 11 节。

## 10. 缺口表

「对齐」表示代理已经做了同样的事，或官方订阅路径本来就不发送。

| 项 | 官方订阅 CLI（Core） | 本代理 | 结论 |
|---|---|---|---|
| Device / token / refresh / userinfo / revoke 端点与字段 | 第 3 节 | `internal/oauth` 一致 | 对齐 |
| PKCE | 不使用 | 不使用 | 对齐。不要从 `qwenOAuth2.ts` 搬 |
| 授权 URL | `client=cli` + `entry` + `paywallScene` | 同左 | 对齐 |
| OAuth `slow_down` +5 s | 有 | 有 | 对齐 |
| Device 轮询的 429/5xx 退避与 `retryAfter` 落盘 | 有 | 无，直接失败 | 缺口，只影响登录，不影响推理配额 |
| Refresh 必须带回新 refresh token | schema 要求 | 省略则留旧的 | 缺口 |
| 提前刷新 | 30 s | 60 s | 差异。代理更早刷新。建议保持 60 s 为默认，做成配置 |
| 401 只重试一次 | 聊天和模型列表 | 仅聊天 | 模型列表是缺口 |
| 被拒 token 与文件中的 token 比较 | 相同才旋转 | `ForceRefresh` 总是旋转 | 缺口，多一次轮换会作废刚换到的 refresh token |
| 402 / 429 / 5xx 推理不重试 | wrapper 不重试；SDK `maxRetries` 默认可到 3 | 从不重试 | 代理更严，保持 |
| 不跟随重定向 | `redirect: error` | 默认客户端会跟随 | 缺口，Bearer 可能离开原 URL |
| 流空闲 / 总寿命超时 | 240 s / 15 min | 无 | 缺口 |
| 跨进程锁、`O_NOFOLLOW`、0600 | 有 | 仅进程内 single-flight；创建临时文件是 0600 | 缺口。单 systemd 进程今天够用，和 CLI 共享文件时不够 |
| 凭证字段 | 第 7 节 | 另一 schema，含 email / 整数 revision | 不要改成去写 `~/.qwen/subscription_credentials.json` |
| `invalid_grant` | CLI 删文件 | 保留并 `reauth_required` | 有意不同，保持 |
| 登出顺序 | 先删本地再 revoke | 先 revoke 再删 | 差异。远程失败时两边最终都删本地 |
| User-Agent | `QwenCode/<version> (platform; arch)` | `qwen-sub-proxy/<version> (GOOS; GOARCH)` | 有意不同。见第 4 节 |
| `X-DashScope-*`、出站 `x-request-id`、`session_id`、`metadata`、`prompt_cache_key` | 订阅推理不发送 | 不发送 | 对齐。不要为了「看起来完整」加上 |
| `cache_control` | 订阅 provider 不发送 | 默认 `cache.mode=off`，透传客户端标记；`auto` 可选，按 DashScope CLI 补标记 | 隐式前缀缓存已在订阅网关打中。显式标记 200，额外命中未证实。见第 11 节 |
| `enable_thinking` / `thinking_budget` | 按表注入 | 只有客户端自己写了才透传 | 缺口。默认透传不能突然改身体 |
| `stream_options.include_usage` | 流式总是带 | 透传 | 缺口，同上 |
| `max_tokens` 钳制 | 按模型表，`qwen4-max` 非思考 131072 | 透传；`limits.apply_output_cap` 默认关 | 自动上限仍默认不注入 |
| `thinking_budget` 与输出上限 | 不比较。自动上限 262144 高于 high 档 131072；调用方更小的上限原样留下，可能 400 | 默认把预算收到严格小于 `max_tokens` / `max_completion_tokens` 的 `limit-1`，不提高上限 | 有意不同。见第 5 节 `thinking.clamp_budget` |
| 角色 / 工具 / 图片 / 思考 | CLI 自己编成 Chat | 字节透传 Chat | 客户端已说 Chat 时是对齐的。代理不会把 Responses / Messages 编成 Chat |
| `/v1/responses`、`/v1/messages` | 官方 fetch 直接拒绝 | 无此路由 | 缺口。见实现计划 |
| 模型目录 | 保留 id、模态、上下文；403 不用缓存；401 刷新 | 重新编码后丢掉未知字段和 `object`；任何错误都可能回旧缓存；401 不刷新 | 缺口 |
| 配置面 | CLI 自己的 settings | 两个环境变量、`--host` `--port` `--no-browser` | 缺口，见实现计划 |
| 监听与本地密钥 | 不适用 | `127.0.0.1:8791`，Bearer 本地密钥，`/health` 不回 token | 保持 |

现有透传已经做到、转换层必须继续保证的事：不把 `system` / `developer` / `user` / `assistant` / `tool` 收成一种角色；并行 `tool_calls` 和参数增量按 index 分开；`reasoning_content` 与正文分开；图片不换成文字占位，除非目标协议没有对应模态并且调用方明确要求降级。

## 11. 上下文缓存

订阅网关只有 Chat Completions。能稳定打中的是隐式前缀缓存，靠的是请求字节前缀不变，不是多打一个标记。

### Model Studio 文档

依据是阿里云模型服务的上下文缓存说明（查阅时页面更新于 2026-11-24）：

- 中文：<https://help.aliyun.com/zh/model-studio/context-cache>
- 英文：<https://www.alibabacloud.com/help/en/model-studio/context-cache>

文档里的两部分：

- **隐式缓存**自动发生，不能关掉。一般从 1024 token 起才可能命中（GLM 为 512）。不保证每次命中。命中价通常约为输入价的 20%，`qwen4-max` 等型号另有价格。TTL 不确定。OpenAI 兼容用法里，`usage.prompt_tokens_details.cached_tokens` 是 `prompt_tokens` 的一部分。
- **显式缓存**在内容分片上放 `cache_control: {"type":"ephemeral"}`，`content` 必须是数组。文档写它和隐式缓存互斥。最低约 1024 token，TTL 5 分钟，命中后续期。最多 4 个标记，多出来只认最后 4 个，并向后回看约 20 个内容块。创建价约为输入的 125%，命中约为 10%，`qwen4-max` 另计。工具定义算在 system 前缀里，打在工具上的标记会被忽略，工具顺序和 JSON 字段顺序要稳定。OpenAI 兼容示例走 `compatible-mode/v1`，用量字段是 `prompt_tokens_details.cache_creation_input_tokens` 和 `cached_tokens`。支持列表里有 `qwen4-max`、`qwen3.8-max`、`qwen3.8-flash`、`qwen3-coder-flash` 等。这是 Model Studio 的名单，不能直接当成 `api.qwen.ai` 订阅网关的承诺。

`cache_control.ttl: "1h"` 是 Qwen Code / DashScope 对 qwen4 的扩展。公开的 context-cache 页只写 ephemeral 的 5 分钟，并链到一节 Qwen4 说明；抓取到的正文里没有独立的「Explicit cache (Qwen4)」小节。Responses 的会话缓存是另一个机制，请求头是 `x-dashscope-session-cache`。订阅路径不发任何 `X-DashScope-*`。

### Qwen Code 怎么做

钉死的提交 `0fbc9574e311da433fa92bf347e71557f19e44bd`（2026-11-29）和当时默认分支 `00da4b734f0e7136b33d9b0c9ca41a48fe261eb6` 上，下面三个文件的 blob 相同：

| 文件 | blob |
|---|---|
| `packages/core/src/core/openaiContentGenerator/provider/dashscope.ts` | `4ab7ae39ebcfabe860d24f11e17b9ee56ea2521c` |
| `packages/core/src/qwen/subscription-content-generator.ts` | `36d18e7772656fca48272d559788c6cc1b0e63b7` |
| `packages/core/src/core/openaiContentGenerator/provider/default.ts` | `21a5a94466d72c7b1ea4e74105b56fcdce7ad756` |

DashScope provider 在 `enableCacheControl !== false` 时注入标记，默认开。非流式只标第一条 system。流式再标最后一条稳定消息。标记是 `{type: ephemeral}`；模型 id 以 `qwen4` 开头且 `cacheRetention === '1h'` 时加上 `ttl: '1h'`。字符串内容会先变成只有一个 text 分片的数组，标记打在最后一个分片上。它不给 tools 打标记。它还会注入 `metadata`（sessionId、promptId、channel），并发送 `X-DashScope-CacheControl: enable`。这两样订阅路径都没有。

订阅 content generator 和默认 provider 不写 `cache_control`。设计说明 [2026-11-16 qwen4-max integration](https://github.com/QwenLM/qwen-code/blob/00da4b734f0e7136b33d9b0c9ca41a48fe261eb6/docs/design/2026-11-16-qwen4-max-integration.md) 也写了：订阅 provider 不注入 `cache_control`，`cacheRetention` 只在 DashScope 上有意义。`prompt_cache_key` 只在官方 OpenAI 端点加上 `qwen-code:<sessionId>`，订阅请求不带。

Qwen Code 读用量时优先 `usage.prompt_tokens_details.cached_tokens`，否则看顶层 `usage.cached_tokens`。它认的创建字段是 `prompt_tokens_details.cache_write_tokens`（注释说这是 OpenAI Chat 在较新 SDK 里的名字）。Model Studio 的 OpenAI 兼容示例用的是 `cache_creation_input_tokens`。context-cache 页没有 `cache_type`。

### 2026-11-29 订阅网关

直连 `https://api.qwen.ai/compatible-mode/v1`，用订阅 access token，不经过本代理：

- 隐式前缀缓存有效。同一条约 5.6k token 的 system 前缀发 3 次，`usage.prompt_tokens_details.cached_tokens` 为 flash `0 → 5120 → 5120`，`qwen4-max` `0 → 5632 → 5632`。观察上是 512 token 一档。
- 显式 `cache_control` 打在 system 和最后一条 user 内容分片上，返回 200。没有更高的 `cached_tokens`，也没有 cache-creation 类字段。前缀当时已经被隐式缓存打中，所以这组数不能用来宣称显式标记有额外命中，也不能用来宣称它无效。
- `developer`、`max_completion_tokens`、身体 `metadata`、内容分片 `cache_control` 都被接受。
- `include_usage: true` 时，usage 帧在 `data: [DONE]` 正前方。

因此本代理默认 `cache.mode=off`，和订阅 CLI 一样不注入。`auto` 留给想对齐 DashScope provider 的人，不承诺它能提高命中。Model Studio 写显式和隐式互斥；若订阅网关也这样，打开 `auto` 反而可能让已经证实的隐式缓存失效。这一点没有隔离实验。

### 本代理怎么处理

`cache.mode`：`off`（默认）或 `auto`。`cache.ttl`：`5m`（默认）或 `1h`。文件、环境变量 `QWEN_SUB_PROXY_CACHE_MODE` / `QWEN_SUB_PROXY_CACHE_TTL`、`serve --cache-mode` / `--cache-ttl`，热更新。标志优先。

- `off`：Chat 透传保持字节。客户端自己的 `cache_control` 原样转发。`thinking.clamp_budget` 仍然只改预算那个数字。不重排工具 schema 的键。
- `auto`：身体里还没有任何消息内容标记时，才按 DashScope CLI 补 `{type: ephemeral}`。非流式只标第一条 system。流式再标最后一条。`ttl: "1h"` 只在 `cache.ttl=1h` 且模型 id 以 `qwen4` 开头时写入。已经有标记就整段原样返回，不再加，也不重编码。不发 `X-DashScope-CacheControl`，不注入 `metadata` 或 `prompt_cache_key`。
- Chat `normalize` 在没有要补的字段、预算也没被钳时，返回原字节。要改时按原键序改，不按字母排序。
- Messages：Anthropic `cache_control` 映到 Chat 内容分片。只接受 `type: ephemeral`。`ttl: 1h` 只留给 `qwen4` 前缀，`5m` 和其他 ttl 省略。每条 system 块仍是独立消息。有标记的消息不折成字符串。工具上的标记 Qwen 会忽略，所以最后一个工具标记挪到第一条还没有标记的 system 上；没有 system 就丢掉，不发明一条 system。超过 4 个时只留最后 4 个。Chat 透传不裁。
- Responses：内容分片上的 `cache_control` 同样保留。`prompt_cache_key` 和 `metadata` 丢掉。不发明 Responses 的 cache-creation 字段。
- 用量：`prompt_tokens_details.cached_tokens` 优先，否则顶层 `cached_tokens`。有这个键才转发，包括 0；没有就不写 0。创建量优先 `cache_creation_input_tokens`，否则 `cache_write_tokens`，只出现在 Anthropic 的 `cache_creation_input_tokens`。读命中分别变成 Responses 的 `input_tokens_details.cached_tokens` 和 Anthropic 的 `cache_read_input_tokens`。流式 usage 在最后，所以 Anthropic 的 cache 数写在 `message_delta`，不写进还不知道用量的 `message_start`。Chat 透传不重编码 usage，网关的 `cached_tokens` 原样回去。

还没在订阅网关上证实的，见实现计划第 12 节：显式标记的额外命中、它和隐式缓存是否互斥、`ttl: 1h`、创建量字段、超过 4 个标记时网关的行为。

# 实现计划：三路推理与可热更新配置

**状态：已实现。** 下面各节是当时确认、现在已经写进代码的设计。第 12 节仍是上线前要用真实 token 手工核对的清单，不进入 CI，也不进 `make smoke`。

中文摘要：聊天接口默认字节透传，现有的 `127.0.0.1:8791` 和 `/opt/qwen-sub-proxy/config/client-key` 不用迁移。Responses 与 Anthropic Messages 在代理里转换成 Chat Completions；有 token 之后可以把 `upstream.responses` 或 `upstream.messages` 设为 `probe`，探测失败就用转换。配置用「标志 > 环境变量 > 文件 > 默认」，标准库热更新文件，本机管理接口默认关闭。出站 User-Agent 维持 `qwen-sub-proxy/…`，推理只在 401 上刷新一次，402/429/5xx 不重试。网关客户端默认不再跟随重定向。

对照依据是 [qwen-code-cli-parity.md](qwen-code-cli-parity.md)。官方订阅客户端只调用 `POST /chat/completions`。`/v1/responses` 和 `/v1/messages` 是否被 `api.qwen.ai` 接受，现在无法验证。

## 1. 确认后再做的事

本文件现在是已实现行为的设计记录。合并它会带上转换、配置和锁。

仓库 `AGENTS.md` 把「tool-call 翻译」和「vision 转换」列在边界外，也禁止二进制里出现 `QwenCode`，并要求只使用 Go 标准库。本计划：

- 保持标准库、诚实 User-Agent、loopback、本地密钥、401 单次重试、不重试 402/429/5xx、不缓冲 SSE、不建账号池。
- 把协议转换做成**显式的新路由**，默认不改写现有 `/v1/chat/completions` 身体。这需要在开工前改 `AGENTS.md` 的「边界外」一句，把「为 Responses / Messages 做的协议转换」从禁止列表挪到本计划的范围内。不改那句就开始写转换，会和仓库规则冲突。
- 不新增 systemd 单元，不改 ZCode 配置脚本的现有供应商条目。下面只写出现有部署怎样继续工作。

## 2. 目标行为

监听默认仍是 `127.0.0.1:8791`。非 loopback 的 `RemoteAddr` 继续 403。推理路由要本地 client key。管理路由要另一把 admin key，client key 不能调用管理路由，admin key 也不能当推理密钥。日志和 `/health`、`/admin/v1/config` 都不打印 token、refresh token、client key、admin key。

三条推理路由都要保留这些区别，不能并成一个 role 或一段字符串：

- 角色：`system`、`developer`、`user`、`assistant`、`tool`。
- 工具：并行调用、流式参数增量、`tool_call_id` 与结果配对。
- 思考：与正文分开的 `reasoning_content` / reasoning item / `thinking` 块。
- 图片：能映射的模态保持图片；映射不了时返回 400，不静默换成文字。
- 流：每块 flush；客户端断开则取消上游。

`/v1/models` 继续可用，并补上 OpenAI 列表形状，同时留下网关给的上下文和模态。

## 3. 上游策略：透传、探测、转换

```text
客户端协议
    │
    ├─ POST /v1/chat/completions
    │     默认 passthrough：身体原样转发（今天的行为）
    │     可选 normalize：只补缺失的 CLI 字段，不重写已有角色和工具
    │
    ├─ POST /v1/responses
    │     upstream.responses = convert（默认）
    │                       或 probe：进程内对每个模型试一次原生
    │                          2xx → 该模型以后透传
    │                          400/404/405 → 记住失败，走转换
    │                          403 且 code=endpoint_not_available → 同样记住失败
    │                          其他 403、402、429 → 这次走转换，下次再探
    │
    └─ POST /v1/messages
          同上，upstream.messages
```

探测只用调用方这次请求的模型，发一个最小、`max_tokens` 很小的非流式探针，并且只在该进程里做一次。探针失败不重试 429/402。探针结果不落盘。没有 token 的 CI 不跑探针。默认 `convert`，所以未探测时 Responses 和 Messages 仍然可用。

`upstream.chat = passthrough | normalize`，默认 `passthrough`。`normalize` 只在字段缺失时补上下面三样，已有值一律不动：

| 缺失字段 | 补上的值 |
|---|---|
| 流式且没有 `stream_options` | `{"include_usage": true}` |
| 没有 `enable_thinking` 且配置 `thinking.inject=true` | CLI 表：默认 medium。`qwen3.8-*` 与其他非 `qwen4-max` 为 16384；`qwen4-max` 为 131072。关闭则 `enable_thinking:false` 且不带 budget。表见对照文档第 5 节 |
| 没有输出上限且 `limits.apply_output_cap=true` | `qwen3.<digit>*` → 65536；`qwen4-max*` 思考 262144、非思考 131072；其余 `qwen*` → 32768 |

`thinking.inject` 和 `limits.apply_output_cap` 默认 **false**，这样打开 `normalize` 也不会突然给老客户端加思考预算。不注入 `metadata`、`reasoning_effort`、`prompt_cache_key`、`X-DashScope-*`，也不改 User-Agent。显式 `cache_control` 由 `cache.mode` 控制，默认 **off**：透传保持客户端字节，包括客户端自己带的标记，代理不另打。`auto` 才按 Qwen Code 的 DashScope provider 补标记（第一条 system；流式再加最后一条消息）。2026-11-29 的订阅网关实测见第 12 节：隐式前缀缓存有效；显式标记返回 200，但没有测出额外命中，也没有 cache-creation 字段。默认因此保持 off，不把显式缓存说成已经打中。

`thinking.clamp_budget` 默认 **true**。出站身体同时有 `thinking_budget` 和 `max_tokens` / `max_completion_tokens`，且预算不小于上限时，预算收到 `limit-1`（上限 ≤1 则删掉该字段）。不提高上限。Chat 透传只改这个字段。`cache.mode=off` 时这一步之后不再改字节。`auto` 才可能为了补 `cache_control` 重编码，并保持其余键的顺序。

Chat 透传已经把角色、工具增量、图片和 `reasoning_content` 原样交给网关，除了上一句的预算钳制。转换层要达到同样的粒度，而不是在透传路径上再解析一遍。

## 4. `POST /v1/chat/completions`

保持今天的处理器：读身体、401 刷新一次、按 `Content-Type` 决定是不是 SSE、按块 flush。

`normalize` 在转发前做一次 JSON 对象级补丁。不是对象就 400，不把失败请求发给上游。补丁规则：

- 不合并相邻同角色消息，不把 `developer` 改成 `system` 或 `user`。
- `messages[].role` 只接受 `system|developer|user|assistant|tool`。未知角色 400 `unknown_role`。
- `tool` 必须有 `tool_call_id`。`assistant.tool_calls[]` 保留 `id`、`type`、`function.name`、`function.arguments`（字符串，允许还不是合法 JSON 的增量，但非流式请求里的 arguments 必须是字符串）。
- 内容可以是字符串，或 `text` / `image_url` / `video_url` / `input_audio` 分片。不识别的分片类型 400，不丢弃。
- 若身体里已有 `enable_thinking` 或 `thinking_budget`，normalize 不覆盖。这和 CLI「`extra_body` 原生字段优先」一致。

响应继续字节透传。不在透传模式解析 SSE。

## 5. `POST /v1/responses`

输入按 OpenAI Responses 的 `input` 转换，不把多项收成一条 user 消息。

| Responses 输入 | Chat 消息 |
|---|---|
| `input` 为字符串 | 一条 `user` |
| `message`，`role=system\|developer\|user\|assistant` | 同角色一条。`developer` 保持 `developer` |
| `message.content[]` 的 `input_text` / `output_text` | `text` 分片，或在整条都是文本时用字符串 |
| `input_image` | `image_url`，`url` 用原 URL 或 `data:<media_type>;base64,<data>` |
| `input_file`、PDF、视频 | 400 `unsupported_modality`，除非 live 清单证明网关的 Chat 接受对应分片。视频如果证明接受，映射为 CLI 已发送的 `video_url` |
| `reasoning` item | 下一条 assistant 的 `reasoning_content`。没有正文时仍单独保留，不并进 `content` |
| `function_call` | 归并到前一条 assistant 的 `tool_calls`。连续的多个 `function_call` 是并行调用，共用一条 assistant，`content` 为 null |
| `function_call_output` | `role:tool`，`tool_call_id` = `call_id`，内容不改写 |
| `instructions` | 插在消息数组最前的 `system`，不与后面的 system/developer 拼接 |

也接受等价的 `conversation` 式历史：调用方把上一轮的 `function_call` 和 `function_call_output` 放进 `input`。按上表顺序走。

请求侧其他字段：

- `model` 原样。
- `max_output_tokens` → `max_tokens`。两者都缺且开关打开时才用第 3 节的上限。
- `temperature`、`top_p`、`truncation` 不发明替代字段。`truncation` 无 Chat 等价物时忽略并在调试日志记一个不含身体的计数。
- `tools[]` 里 `type=function` 的 `name`、`description`、`parameters` 变成 Chat `tools`。`builtin` 工具 400。
- `tool_choice`：`auto|none|required` 原样；具名函数变成 `{"type":"function","function":{"name":...}}`。
- `reasoning.effort`：仅当 `thinking.inject` 或请求明确给了 effort，且身体还没有 `enable_thinking` 时，按对照文档的预算表写 `enable_thinking` 与 `thinking_budget`。`effort=none` 写 `enable_thinking:false` 并不带 budget。
- `stream:true` 时 Chat 侧加 `stream_options.include_usage`。

非流式响应从 Chat completion 编成一条 Response：

- `id`：`resp_` + 随机 24 字节 hex。不上传到日志以外的地方；日志只记这个 id，不记上游 id 里的任何密钥。上游 `id` 放到 `qwen_gateway_id` 扩展字段，便于排障。
- `status`：`finish_reason=stop|tool_calls` → `completed`；`length` → `incomplete`，`incomplete_details.reason=max_output_tokens`；`content_filter` → `incomplete`，reason `content_filter`。
- 输出顺序固定：先 `reasoning` item（仅当有 `reasoning_content`），再 `message`（有正文时），再每个 `function_call` item。并行工具调用保持上游顺序。
- `usage.input_tokens` = `prompt_tokens`，`output_tokens` = `completion_tokens`。有 `prompt_tokens_details.cached_tokens` 时写入 `input_tokens_details.cached_tokens`。

流式要发出下面的 SSE 序列。`event:` 行和 `data:` 行都写，每事件后 flush。Chat 的一个 TCP 块里可能有多条 `data:`，按 SSE 帧拆，不按读缓冲拆。

文本回答：

1. `response.created`
2. `response.in_progress`
3. `response.output_item.added`（`message`）
4. `response.content_part.added`（`output_text`）
5. 每个正文增量：`response.output_text.delta`
6. `response.output_text.done`
7. `response.content_part.done`
8. `response.output_item.done`
9. 若有 usage：`response.completed` 带最终 usage；否则也发 `response.completed`

思考在正文 item 之前：

1. `response.output_item.added`（`type=reasoning`）
2. 每个 `delta.reasoning_content`：`response.reasoning_summary_text.delta`
3. `response.reasoning_summary_text.done`
4. `response.output_item.done`

工具，每个 call index 一组，增量到来才 `added`：

1. `response.output_item.added`（`function_call`，带 `call_id` 与 `name`）
2. 每个 arguments 片段：`response.function_call_arguments.delta`（原样拼接，中途不 `json.Unmarshal`）
3. `response.function_call_arguments.done`
4. `response.output_item.done`

上游 `data: [DONE]` 或流正常 EOF 之后不再发增量。上游中途错误：已 `WriteHeader` 则发 `event: error`，否则返回 OpenAI 风格 JSON 错误。不把半截流再重放。401 发生在首包之前才允许那一次 refresh；已经向前端写出任何字节之后，401 不能重试。

## 6. `POST /v1/messages`

Anthropic 形状转换成 Chat，再把 Chat 响应编回 Anthropic。`anthropic-version` 缺省按 `2023-06-01` 理解；其他版本先接受，不认识的字段 400 而不是丢弃。

| Anthropic | Chat |
|---|---|
| 顶层 `system` 字符串 | 一条 `system` |
| 顶层 `system` 内容块数组 | 每块一条 `system`，不拼成一个字符串 |
| `messages[].role=user`，文本块 | `user` |
| `user` 里的 `image`（base64 或 url） | `image_url` |
| `tool_result` | `role:tool`。多个 `tool_result` 不并进周围的 user 文本；它们是独立的 tool 消息，夹在它们之间的 user 文本仍是 user |
| `role=assistant` 文本 | `assistant` 文本 |
| `thinking` / `redacted_thinking` | `reasoning_content` 只放 `thinking` 的文本。`redacted_thinking` 没有 Chat 回放位，400 `unsupported_block`，避免把签名当正文 |
| `tool_use` | `tool_calls[]`，`id` 用 `tool_use.id`，`arguments` 是 `input` 的 JSON 字符串 |
| `tools[]` | Chat function tools，`input_schema` → `parameters` |
| `tool_choice` `auto\|any\|none\|tool` | `auto`、`required`、`none`、具名 function |
| `max_tokens` | `max_tokens`。Anthropic 要求必填；缺失 400 |
| `thinking.type=enabled` 且带 `budget_tokens` | 映射到 `enable_thinking:true` 与 `thinking_budget`，仅在调用方没有同时给出矛盾的 Chat 字段时。`disabled` → `enable_thinking:false` |
| `metadata.user_id` | 不放进上游 `metadata`。官方订阅测试断言不发送 `metadata` |

`stop_reason` 与 usage：

| Chat `finish_reason` | Anthropic `stop_reason` |
|---|---|
| `stop` | `end_turn` |
| `length` | `max_tokens` |
| `tool_calls` | `tool_use` |
| `content_filter` | `refusal` |
| 上游断流 | 不编造 stop_reason；发 `error` 事件 |

`usage.input_tokens` = `prompt_tokens`，`output_tokens` = `completion_tokens`。`prompt_tokens_details.cached_tokens` → `cache_read_input_tokens`。没有缓存字段就不写 0。`cache_creation_input_tokens` 不发明。

SSE：

1. `message_start`（message 骨架，usage 先带 input；output 先 0）
2. 若有思考：`content_block_start`（`thinking`），每个增量 `content_block_delta` / `thinking_delta`，然后 `content_block_stop`
3. 正文：`content_block_start`（`text`），`text_delta`，`content_block_stop`
4. 每个工具：`content_block_start`（`tool_use`，`id` 与 `name`），`input_json_delta` 的 `partial_json` 为参数增量，`content_block_stop`
5. `message_delta`（`stop_reason` 与 output usage）
6. `message_stop`

块索引按实际发出的块递增。并行工具调用是多个连续的 `tool_use` 块，不合并 JSON。参数增量不解析。

非流式则把上述块收成一条 `message`。`type` 为 `message`，`role` 为 `assistant`。

错误体用 Anthropic 形状 `{"type":"error","error":{"type":"...","message":"..."}}`，但 401 `invalid_local_key` 仍然先被认证中间件挡住，保持现有 OpenAI 形状，避免现有客户端的健康检查路径分裂。只有进入 `/v1/messages` 处理器之后的错误才用 Anthropic 形状。

## 7. `GET /v1/models`

在现有缓存上补字段，不改 TTL（默认 10 分钟）和「上游失败时用内存里的上次成功结果」这个行为，除了下面的 403 例外。

响应：

```json
{
  "object": "list",
  "data": [
    {
      "id": "qwen3.8-max",
      "object": "model",
      "created": 0,
      "owned_by": "qwen-subscription",
      "context_window_tokens": 1000000,
      "input_modalities": ["text", "image", "video"]
    }
  ]
}
```

`context_window_tokens` 和 `input_modalities` 只在网关提供时出现。不把 CLI 的 65536/262144 写进这个对象冒充网关字段。派生上限放在单独的可选对象 `derived_output_cap`，并且 `derived_output_cap.source` 固定为 `"client_table"`，等 live 清单确认网关并不返回该字段之后再默认打开。默认关闭，避免客户端把推算值当成目录事实。

401：和聊天一样刷新一次再取。403：不回旧缓存，把上游状态转出去。5xx 或网络错误：才用内存旧目录。这和 CLI「403 不用缓存、5xx 可以用」一致。

## 8. 配置

### 8.1 优先级

每个字段按这个顺序取值，高的赢：

1. 进程启动时的命令行标志。被标志钉住的字段，热更新不能改，直到重启时不再传该标志。
2. 环境变量。只在启动和 `SIGHUP` 时从进程环境读。systemd 改单元环境变量仍然要重启服务，这是 systemd 的限制，不是文件热更新能绕过的。
3. 配置文件。
4. 代码里的默认值。

文件缺失、环境变量未设置、标志未传，行为与今天相同。

### 8.2 文件、信号、管理接口

默认路径：`$QWEN_SUB_PROXY_HOME/config.json`。今天这个目录是 `~/.config/qwen-sub-proxy`，部署上是 `/opt/qwen-sub-proxy/config`。文件不存在就跳过。格式是 JSON，因为不能为 YAML 加依赖。

热更新三路，都只换一份不可变快照：

- 每 `reload.poll_interval`（默认 2 秒）看文件 mtime 与 size。变了就重新解析。解析失败保留旧快照，打一条不含文件正文的错误。
- `SIGHUP` 立即重读文件和进程环境。
- `POST /admin/v1/reload` 同上。

监听地址和端口是启动属性。热更新若发现它们与当前监听不同，不重新 `Listen`，`GET /admin/v1/config` 里标 `restart_required: ["listen.host","listen.port"]`。管理接口返回 200，并在 JSON 里写明需要重启，而不是悄悄绑新端口。

管理接口和推理接口同一个 `http.Server`，仍然只绑 loopback。认证在路由之前分流：

- `/admin/` 只接受 admin key。
- 其他路径只接受 client key。`/health` 保持要 client key，这样现有 `healthcheck` 不用改。
- 比较用 `crypto/subtle.ConstantTimeCompare`。空 admin key 表示管理接口关闭，`/admin/` 全部 404，避免一个空密钥把管理面打开。

| 方法与路径 | 作用 |
|---|---|
| `GET /admin/v1/config` | 当前生效配置。密钥只出现 `"configured": true/false` 和长度，不出现值 |
| `PUT /admin/v1/config` | 原子替换 `config.json`（临时文件、`Sync`、`Rename`、0600），再加载。身体里的密钥字段若是空字符串则保留旧值 |
| `POST /admin/v1/reload` | 重读文件与环境 |

admin key 的文件默认是 `$HOME/admin-key`，权限 0600。不存在且环境变量和标志都没给，则不生成，管理接口保持关闭。不要在首次启动时自动生成，否则现有部署会多出一个没人知道的密钥文件。需要管理接口的人显式 `qwen-sub-proxy admin-key` 或自己放文件。

### 8.3 字段表

默认列是「不传任何新配置」时的值。`标志` 为空表示只能靠环境变量、文件或管理接口。

| 字段 | 默认 | 环境变量 | 标志 | 热更新 |
|---|---|---|---|---|
| `listen.host` | `127.0.0.1` | `QWEN_SUB_PROXY_HOST` | `serve --host` | 否 |
| `listen.port` | `8791` | `QWEN_SUB_PROXY_PORT` | `serve --port` | 否 |
| `auth.client_key` | 文件 `$HOME/client-key`，没有则生成 | `QWEN_SUB_PROXY_KEY` | `serve --client-key-file` | 是 |
| `auth.admin_key` | 未设置则关闭管理接口 | `QWEN_SUB_PROXY_ADMIN_KEY` | `serve --admin-key-file` | 是 |
| `paths.home` | `~/.config/qwen-sub-proxy` | `QWEN_SUB_PROXY_HOME` | `serve --home` | 否 |
| `paths.config` | `$HOME/config.json` | `QWEN_SUB_PROXY_CONFIG` | `--config` | 否，改路径要重启 |
| `paths.credentials` | `$HOME/credentials.json` | `QWEN_SUB_PROXY_CREDENTIALS` | `--credentials` | 否 |
| `oauth.base_url` | `https://auth.qwen.ai` | `QWEN_SUB_PROXY_OAUTH_BASE_URL` | 无 | 是 |
| `oauth.client_id` | `qwen-code-cli` | `QWEN_SUB_PROXY_OAUTH_CLIENT_ID` | 无 | 是 |
| `oauth.scope` | `model:invoke profile:read` | `QWEN_SUB_PROXY_OAUTH_SCOPE` | 无 | 是 |
| `oauth.web_origin` | `https://chat.qwen.ai` | `QWEN_SUB_PROXY_OAUTH_WEB_ORIGIN` | 无 | 是 |
| `oauth.timeout` | `30s` | `QWEN_SUB_PROXY_OAUTH_TIMEOUT` | 无 | 是 |
| `oauth.refresh_leeway` | `60s` | `QWEN_SUB_PROXY_REFRESH_LEEWAY` | 无 | 是 |
| `gateway.base_url` | `https://api.qwen.ai/compatible-mode/v1` | `QWEN_SUB_PROXY_GATEWAY_BASE_URL` | 无 | 是 |
| `gateway.user_agent` | `qwen-sub-proxy/<version> (<GOOS>; <GOARCH>)` | `QWEN_SUB_PROXY_USER_AGENT` | 无 | 是。拒绝包含 `QwenCode` 的值，启动和热更新都 拒绝并保留旧值 |
| `gateway.header_timeout` | `120s` | `QWEN_SUB_PROXY_HEADER_TIMEOUT` | 无 | 是 |
| `gateway.stream_idle_timeout` | `0`（关闭） | `QWEN_SUB_PROXY_STREAM_IDLE_TIMEOUT` | 无 | 是 |
| `gateway.stream_max_lifetime` | `0`（关闭） | `QWEN_SUB_PROXY_STREAM_MAX_LIFETIME` | 无 | 是 |
| `gateway.dial_timeout` | `10s` | `QWEN_SUB_PROXY_DIAL_TIMEOUT` | 无 | 是，作用于新连接 |
| `gateway.max_body_bytes` | `33554432` | `QWEN_SUB_PROXY_MAX_BODY_BYTES` | 无 | 是 |
| `gateway.follow_redirects` | `false` | `QWEN_SUB_PROXY_FOLLOW_REDIRECTS` | 无 | 是 |
| `models.cache_ttl` | `10m` | `QWEN_SUB_PROXY_MODELS_TTL` | 无 | 是 |
| `upstream.chat` | `passthrough` | `QWEN_SUB_PROXY_CHAT_MODE` | 无 | 是 |
| `upstream.responses` | `convert` | `QWEN_SUB_PROXY_RESPONSES_MODE` | 无 | 是。`probe` 或 `convert` |
| `upstream.messages` | `convert` | `QWEN_SUB_PROXY_MESSAGES_MODE` | 无 | 是 |
| `thinking.inject` | `false` | `QWEN_SUB_PROXY_THINKING_INJECT` | 无 | 是 |
| `thinking.default_effort` | `medium` | `QWEN_SUB_PROXY_THINKING_EFFORT` | 无 | 是 |
| `thinking.clamp_budget` | `true` | `QWEN_SUB_PROXY_CLAMP_THINKING_BUDGET` | `serve --clamp-thinking-budget` | 是 |
| `cache.mode` | `off` | `QWEN_SUB_PROXY_CACHE_MODE` | `serve --cache-mode` | 是。`off` 或 `auto` |
| `cache.ttl` | `5m` | `QWEN_SUB_PROXY_CACHE_TTL` | `serve --cache-ttl` | 是。`5m` 或 `1h`。`1h` 只写进模型 id 以 `qwen4` 开头的标记，其余模型省略 `ttl` |
| `limits.apply_output_cap` | `false` | `QWEN_SUB_PROXY_APPLY_OUTPUT_CAP` | 无 | 是 |
| `reload.poll_interval` | `2s` | `QWEN_SUB_PROXY_RELOAD_INTERVAL` | 无 | 是 |
| `log.level` | `info` | `QWEN_SUB_PROXY_LOG_LEVEL` | 无 | 是 |

`login --no-browser` 保持现状。`serve` 现有的 `--host` 和 `--port` 不改名。

OAuth 的 base URL、client id、scope 做成配置，是为了测试假服务器，不是为了换一套生产协议。默认值必须仍是表里的生产值。

`gateway.follow_redirects` 默认 false，用 `CheckRedirect` 返回错误。这是相对今天默认 `http.Client` 的行为收紧，属于安全修复，应在配置阶段就做，并加测试。生产默认因此从「会跟随」变成「不跟随」。同主机重定向今天几乎不会出现；若 live 探针发现模型列表依赖一次重定向，再把该默认改回，并只允许 `api.qwen.ai`。

### 8.4 凭证锁

不把默认存储改成 `~/.qwen/subscription_credentials.json`。两个进程轮换同一 refresh token 会互相作废。可选的后续模式 `credentials.backend=qwen_cli` 若要做，必须先实现与 CLI 相同的锁：`flock`、stale 60 秒、100 ms × 350 次、`O_NOFOLLOW`、整文件原子替换、只有文件里的 access token 仍等于被拒 token 时才 refresh。本计划的第一阶段只给**自己的** `credentials.json` 加锁，修的是 `serve` 与同时跑的 `models` 子命令。锁用 `syscall.Flock`（Linux 部署）并在非 Linux 上退回进程内互斥，同时在 `status` 里说明。不引入 `proper-lockfile` 或任何 Go 模块依赖。

`invalid_grant` 继续保留文件并置 `reauth_required`。不学习 CLI 的删除行为。

## 9. 现有部署怎样继续工作

今天的进程等价于：

- 工作目录或单元里 `QWEN_SUB_PROXY_HOME=/opt/qwen-sub-proxy/config`
- 因此 client key 是 `/opt/qwen-sub-proxy/config/client-key`
- 凭证是 `/opt/qwen-sub-proxy/config/credentials.json`
- `qwen-sub-proxy serve`，或显式 `serve --host 127.0.0.1 --port 8791`
- 单元名 `qwen-sub-proxy`，监听 `127.0.0.1:8791`

不需要迁移的条件：

- 不创建也会被自动执行的 `config.json`。没有文件就用默认。
- 不移动 `client-key` 和 `credentials.json`。
- 不改 `/health`、`/v1/models`、`/v1/chat/completions` 的方法和认证。
- Chat 默认仍是字节透传，所以现有客户端的工具调用和图片不用改请求。
- 不自动生成 admin key，不打开新端口。

要启用新路由或热更新时，在同一目录放 `config.json`，或用管理接口写入。systemd 单元本身不用改。若单元把 `--port` 写死，热更新不能改端口，这是第 8.1 节的规则，不是兼容性破坏。

唯一会碰到现有进程的默认行为变化是：网关客户端不再跟随重定向。上线前用第 11 节的探针确认 `GET /models` 和 `POST /chat/completions` 都是直接 200，而不是 30x。

`status` 今天会把 local api key 打到 stdout。保持这个命令的行为，但服务日志仍然不能打。热更新日志只写「config reloaded」和变更的字段名。

## 10. 建议的代码布局

仍只有标准库。

| 路径 | 职责 |
|---|---|
| `internal/config/file.go` | JSON 文件、环境变量、标志的合并与校验 |
| `internal/config/runtime.go` | 原子快照、mtime 轮询、`SIGHUP` |
| `internal/gateway/gateway.go` | `CheckRedirect` 拒绝、可配置超时；行为对测试可注入 |
| `internal/tokenmgr/tokenmgr.go` | 文件锁；`ForceRefresh` 接受被拒 token，不一致则不旋转 |
| `internal/proxy/server.go` | 注册新路由；admin 与 client 分认证 |
| `internal/proxy/chat.go` | 透传不变；`normalize` 走 `internal/convert/chatnorm`；`cache.mode=auto` 走 `internal/convert/cachectrl` |
| `internal/convert/cachectrl` | `off` 原样返回。`auto` 在还没有内容标记时，按 DashScope CLI 补 ephemeral 标记 |
| `internal/convert/responses/` | Responses ↔ Chat，含 SSE 写器 |
| `internal/convert/messages/` | Messages ↔ Chat，含 SSE 写器 |
| `internal/proxy/models.go` | OpenAI 列表形状、401 一次、403 不走旧缓存 |
| `internal/proxy/admin.go` | 三个管理路由；响应里只报告密钥是否已配置 |

不把转换器放进 `chat.go` 的透传循环里。透传路径的测试 `TestPassesThroughUpstreamResponse` 必须仍然逐字节比较。

## 11. 分阶段

每阶段都要 `make test` 与 `make vet` 通过，且不出现 `go.sum`。

1. **配置与重定向。** 第 8 节的加载器和热更新，默认值保证除「不跟随重定向」外行为不变。管理接口默认关闭。补 loopback 的回归测试（现在 `server.go` 有检查，测试里没有）。
2. **凭证锁与 401 比较。** `models` 的 401 也只刷新一次。并发测试仍要求 token 端点只被打一次。
3. **模型列表形状与 403。** `derived_output_cap` 默认不出现。
4. **Chat normalize。** 默认关闭。单测覆盖「已有 `enable_thinking` 不被覆盖」和「角色不被合并」。
5. **Responses 转换。** 用录好的 Chat SSE 夹具生成第 5 节的事件序列。不访问网络。
6. **Messages 转换。** 同样用夹具。
7. **探针模式。** 第 12 节已经看到原生 `/responses` 是 403 `endpoint_not_available`，原生 `/messages` 是 404。默认仍是 `convert`。只有把某个部署设成 `probe` 时才会打那一次探针，并把这两种回答记成不支持。

阶段 5 和 6 开始前先改 `AGENTS.md` 的边界说明。

## 12. 需要 live token 才能定的事

这些项不进 CI。2026-11-29 用订阅 access token 直连 `https://api.qwen.ai/compatible-mode/v1` 看过一轮。下面先写已经看到的，再写仍未测的。继续控制请求量。不要把 token、邮箱、`set-cookie` 写进仓库。

### 2026-11-29 已经看到

1. **隐式前缀缓存有效。** 同一条约 5.6k token 的 system 前缀发 3 次。`usage.prompt_tokens_details.cached_tokens`：flash 为 `0 → 5120 → 5120`，`qwen4-max` 为 `0 → 5632 → 5632`。两次命中都落在 512 的倍数上。这是这次的观察，不是文档里的常量。Model Studio 写的最低门槛仍是 1024。命中数包含在 `prompt_tokens` 里。
2. **显式 `cache_control: {"type":"ephemeral"}`** 打在 system 和最后一条 user 内容分片上，返回 200。没有看到比隐式缓存更高的 `cached_tokens`，响应里也没有 `cache_creation_input_tokens`、`cache_write_tokens` 或 `cache_type`。这次前缀已经被隐式缓存打中，所以不能把「没有额外效果」写成显式缓存无效，也不能写成有效。`cache.mode` 因此默认 `off`。`auto` 是可选开关，订阅 CLI 本身不在订阅模式里注入。
3. 网关接受 `developer` 角色、`max_completion_tokens`、身体里的 `metadata`、内容分片上的 `cache_control`，都是 200。代理仍然不主动发送 `metadata`。
4. `stream_options.include_usage: true` 时，usage 帧紧挨在 `data: [DONE]` 前面。
5. 请求里没有思考字段时，模型默认会想。关掉需要 `enable_thinking: false`。`thinking_budget` 等于 `max_tokens`（131072）返回 200。代理默认仍按网关报错文案的严格不等式把预算收到 `limit-1`。这次相等能过，不改变这个默认，因为报错文案仍然是 `must be greater than`。
6. 原生 `POST /responses` 是 403，`permission_error`，`code` 为 `endpoint_not_available`。原生 `POST /messages` 是 404，身体 `{"detail":"Not Found"}`。探针把 400、404、405，以及 403 且 JSON `code`（顶层或 `error.code`）等于 `endpoint_not_available`，记成该模型不支持原生路由。其他 403 不记，下一次请求还会探。
7. `GET /models` 不需要 Authorization 也能 200。代理自己的 `/v1/models` 仍要本地 Bearer，出站仍带订阅 token。
8. 401 身体里的 code 有 `PROXY_TOKEN_INVALID` 和 `PROXY_TOKEN_MISSING`。代理继续只看 HTTP 401，不分支这两个 code。
9. 一次 refresh 轮换了 `refresh_token`，`expires_in` 为 900。

### 仍未测

1. 三种 User-Agent 对 `POST https://auth.qwen.ai/api/oauth/token`（故意无效的 refresh，预期 400 而不是 405 HTML）和 `GET /models`：`curl/8.x`、`qwen-sub-proxy/<version> (linux; amd64)`、`QwenCode/0.0.0 (linux; amd64)`。诚实 UA 是否过 WAF 还没记。
2. `GET /models` 的完整 JSON：id 列表、`context_window_tokens`、`input_modalities`，有没有未建模的输出上限或思考字段，以及会不会 30x。
3. 同一条短聊天的思考矩阵里，还缺：只带 `reasoning_effort`、两者都带。流里有没有 `reasoning_content` 也还没按这组对照记下来。不带思考字段时默认会想，这一点已经看到。
4. `qwen4-max` 非思考 `max_tokens` 131073 是否 400，思考时 262144 是否接受。
5. 一条带两枚并行 `tool_calls` 的流式请求：增量是否按 index 分开，`finish_reason` 是否为 `tool_calls`。
6. 一张小 PNG 的 `image_url` data URL，以及一段极短视频的 `video_url`。视频若 400，Messages/Responses 转换保持 400，不降级成文字。
7. 显式缓存在前缀**尚未**被隐式命中时，会不会提高 `cached_tokens`，以及会不会关掉隐式缓存。Model Studio 写两者互斥。这次实验被隐式命中干扰了，没有隔离。
8. `qwen4` 的 `cache_control.ttl` 为 `1h` 时，订阅网关是接受还是忽略。`auto` 会按 CLI 发出这个字段，但没有 live 结果。
9. 顶层 `cached_tokens`、`prompt_tokens_details.cache_write_tokens`、`cache_type` 会不会出现。这次只看到 `prompt_tokens_details.cached_tokens`。转换层仍接受这些别名，以免以后出现时丢掉。
10. `prompt_cache_key` 或请求头 `X-DashScope-CacheControl` 是 400 还是被忽略。代理两种都不发。
11. 超过 4 个 `cache_control` 是 400，还是网关只认最后 4 个。文档说只认最后 4 个。Messages/Responses 转换会裁到最后 4 个。Chat 透传原样转发客户端标记。

探针不要做成 CI 或 `make smoke` 里自动打生产的目标。`make smoke` 仍要求人已经在本地起了代理。

## 13. 测试计划

不连外网。用 `httptest` 和录制的上游帧。

必须继续通过的现有测试：

- `TestSaveUsesRestrictivePermissions`、`TestLoadRoundTrip`、`TestEnsureLocalKeyIsStableAndPrivate`
- `TestRejectsMissingOrWrongLocalKey`、`TestPassesThroughUpstreamResponse`、`TestPassesThroughQuotaError`
- `TestRefreshesAndRetriesOnceOnUnauthorized`、`TestStreamsServerSentEvents`
- `TestModelsAreCached`、`TestHealthDoesNotLeakCredentials`
- `TestAccessTokenRefreshesExpiredToken`、`TestConcurrentAccessTokenRefreshesOnce`、`TestConcurrentForceRefreshRotatesOnce`
- `TestRefreshKeepsCurrentTokenWhenResponseOmitsIt`、`TestInvalidGrantMarksReauthentication`

新增：

| 测试 | 断言 |
|---|---|
| 配置优先级 | 同一字段在文件、环境、标志里不同，标志胜出；热更新不盖过标志 |
| 热更新 | 改文件后下一次请求看到新 `max_body_bytes`；坏 JSON 时下一次请求仍用旧值 |
| 管理认证 | client key 访问 `/admin/v1/config` 为 401；admin key 访问 `/v1/models` 为 401；响应里没有密钥子串 |
| 重定向 | 上游 302 时网关客户端返回错误，且不向上游以外的主机送出过 Authorization。用 `httptest` 记录第二个服务器是否收到 Authorization |
| 被拒 token | 文件里的 token 已经不是 401 那一枚时，refresh 端点调用次数为 0 |
| 模型 401 | `/v1/models` 收到一次 401 后恰好一次 refresh 和一次重试；第二次 401 不再打 |
| 模型 403 | 有旧缓存也不返回旧目录 |
| Chat normalize | 两条 `developer` 与一条 `system` 都还在；已有 `enable_thinking:false` 不被改成 true |
| Responses 转换 | 夹具：system、developer、user 图片、assistant 带两枚并行 function_call、两条 function_call_output、reasoning item。输出 Chat 消息条数与角色序列固定 |
| Responses SSE | 录制的 Chat 帧含 `reasoning_content` 增量、两个 tool index 的参数增量、usage、`[DONE]`。断言第 5 节的事件名顺序和 `call_id` |
| Messages 转换 | system 数组保持两块；`tool_use`/`tool_result` 不并进 user 文本；`thinking` 不进 `text` |
| Messages SSE | `thinking_delta`、`text_delta`、两个 `input_json_delta` 块、`message_delta.stop_reason=tool_use` |
| 模态 | Responses 视频输入在未启用视频映射时 400，上游处理器调用次数为 0 |
| 密钥泄漏 | 新路由的错误和访问日志夹具里塞入假 token，断言响应与日志缓冲都不包含它 |
| Loopback | `RemoteAddr` 设成非 loopback 时 403，且不调用上游 |

`make vet` 与 `go test ./...` 是合并条件。不把 live 清单自动化进 CI。

## 14. 非目标

- 不模仿官方 User-Agent，不在二进制里放 `QwenCode`。
- 不实现 PKCE，不调用 `chat.qwen.ai/api/v1/oauth2/*`。
- 不默认读取或写回 CLI 的 `subscription_credentials.json`。
- 不在 402、429、5xx 上重试推理，不为登录以外的 OAuth 做激进重试。
- 不加账号池、补全缓存、网页、systemd 单元或第三方 Go 依赖。
- 不按 dsh 的注释改默认思考字段，也不默认注入 `cache_control`。`cache.mode=auto` 是显式开关；显式标记在订阅网关上的额外命中还没证实。不发送 `X-DashScope-*`、`metadata` 或 `prompt_cache_key`。

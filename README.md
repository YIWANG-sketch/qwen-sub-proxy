# qwen-sub-proxy

**Use your [chat.qwen.ai](https://chat.qwen.ai) Plus/Pro subscription from any OpenAI-compatible client** — ZCode, Cline, Cursor, Continue, OpenCode, Roo, Aider, or your own script.

Russian version: [README.ru.md](README.ru.md)

---

## Why this exists

A chat.qwen.ai subscription (Qwen Plus / Pro) has **no API key**. The account is authorized through OAuth, and model inference is served by an OpenAI-compatible gateway at `https://api.qwen.ai/compatible-mode/v1` that expects the OAuth access token as a `Bearer` token.

Official API keys for third-party clients are only issued by other products — Alibaba Cloud ModelStudio **Coding Plan** and QwenCloud **Token Plan** (`sk-sp-…` keys). If you already pay for chat.qwen.ai, there is no supported way to point another tool at it.

`qwen-sub-proxy` closes that gap. It performs the OAuth device flow, keeps the access token alive on its own, and exposes a local endpoint: OpenAI Chat Completions (byte-for-byte by default), OpenAI Responses, and Anthropic Messages. The last two are converted to Chat Completions inside the proxy.

```
ZCode ──HTTP/OpenAI──▶ 127.0.0.1:8791 ──HTTPS/OpenAI + Bearer──▶ api.qwen.ai
                            │
                            └── OAuth device flow ──▶ auth.qwen.ai
```

This is **not** web scraping. There are no cookies, no HTML parsing, no DOM automation and no browser in the request path. The browser is used exactly once, to approve the OAuth login. Every model call goes to the official inference gateway over HTTPS.

---

## Requirements

- macOS or Linux, Go 1.26+ (to build), a chat.qwen.ai account with an active Plus or Pro subscription
- An OpenAI-compatible client

## Install

```bash
git clone https://github.com/Tozix/qwen-sub-proxy.git
cd qwen-sub-proxy
make build          # ./qwen-sub-proxy
make test           # unit tests
make vet            # go vet
```

The project uses **only the Go standard library**. There is no `go.sum` and no third-party dependency.

### 1. Authorize

```bash
./qwen-sub-proxy login
```

The command opens `https://chat.qwen.ai/authorize?user_code=…` in your browser. Approve the request; the terminal prints the plan it found:

```
authorized: plan=plus email=you@example.com
credentials stored in /Users/you/.config/qwen-sub-proxy/credentials.json
```

The device code is valid for 10 minutes. If the browser shows the regular chat instead of a confirmation page, use the URL printed by the command — it carries the user code.

### 2. Run the proxy

```bash
./qwen-sub-proxy serve
```

```
qwen-sub-proxy 0.1.0 listening on http://127.0.0.1:8791
local api key file: /Users/you/.config/qwen-sub-proxy/client-key
use it in your client as base URL http://127.0.0.1:8791/v1
```

On macOS you can let launchd keep it running:

```bash
make install        # LaunchAgent com.qwen-sub-proxy
make healthcheck    # probe the running instance
make smoke          # health + models + a real completion
make uninstall      # remove the LaunchAgent
```

The service listens on loopback only, requires a per-installation bearer key, and restarts automatically if it dies.

### 3. Point your client at it

| Setting | Value |
|---|---|
| Base URL | `http://127.0.0.1:8791/v1` |
| API key | contents of `~/.config/qwen-sub-proxy/client-key` (`./qwen-sub-proxy status` prints it) |
| Protocol | OpenAI Chat Completions. Responses clients use the same base URL and `POST /v1/responses`. Claude Code uses `POST /v1/messages` |

```bash
curl http://127.0.0.1:8791/v1/chat/completions \
  -H "Authorization: Bearer $(cat ~/.config/qwen-sub-proxy/client-key)" \
  -H "Content-Type: application/json" \
  -d '{"model":"qwen3.8-max","messages":[{"role":"user","content":"hello"}]}'
```

<details>
<summary>ZCode</summary>

Add a custom provider in **Settings → Model Provider** (or edit `~/.zcode/v2/provider_config.json`):

- Protocol: `openai-chat-completions`
- Base URL: `http://127.0.0.1:8791/v1`
- API key: the local key
- Models: `qwen3.8-max`, `qwen3.8-flash`, `qwen4.0-max-preview`
- Context window: `1000000`
- Max output tokens: `131072`
- Vision: enabled

A helper that patches the ZCode config with a backup is included:

```bash
./scripts/zcode-provider.py --apply
```
</details>

<details>
<summary>Cline / Cursor / Roo / Continue / OpenCode</summary>

All of these have an "OpenAI Compatible" provider mode. Use the base URL and key above, then add the model names from the table below. Depending on the client you may have to switch the provider to an OpenAI-compatible one instead of "OpenAI" proper.
</details>

<details>
<summary>Claude Code</summary>

Point Claude Code at `http://127.0.0.1:8791` and send the local client key as `x-api-key` or `Authorization: Bearer`. The proxy accepts `POST /v1/messages` and converts it to the subscription Chat Completions gateway. `redacted_thinking` and video inputs are rejected with 400. An officially supported alternative remains Alibaba Cloud ModelStudio Coding Plan (`https://coding.dashscope.aliyuncs.com/apps/anthropic`).
</details>

---

## Models and limits

The live catalog comes from `GET /v1/models` and is cached for 10 minutes. As of the last check:

| Model id | Context window | Input | Max output (`max_tokens`) |
|---|---|---|---|
| `qwen3.8-max` | 1,000,000 | text, image, video | 1 – 131,072 |
| `qwen3.8-flash` | 1,000,000 | text, image, video | 1 – 131,072 |
| `qwen4.0-max-preview` | 1,000,000 | text, image, video | not enforced by the gateway |

## Input formats

`POST /v1/chat/completions` is forwarded byte-for-byte unless `upstream.chat` is `normalize`. Anything the gateway understands on that route works here. `/v1/responses` and `/v1/messages` keep distinct roles, parallel tool calls, thinking and images; a modality that cannot be mapped (video, PDF, `redacted_thinking`) is `400` and is not sent upstream.

| Input | Content part | Notes |
|---|---|---|
| Text | `{"type":"text","text":"…"}` | |
| Image | `{"type":"image_url","image_url":{"url":"data:image/png;base64,…"}}` | Also accepts `https://` URLs. The gateway requires width and height greater than 10 px. |
| Video | `{"type":"video_url","video_url":{"url":"https://…"}}` | The gateway downloads the URL. |
| Audio | `{"type":"input_audio","input_audio":{"data":"…","format":"wav"}}` | |

## Request options

| Option | Behaviour |
|---|---|
| `stream: true` | Server-sent events, forwarded unbuffered — the first token reaches the client immediately |
| `max_tokens` | `1` – `131072` for the 3.8 models; the gateway rejects anything else with `invalid_parameter_error` |
| `enable_thinking: false` | Disables the reasoning pass; `reasoning_content` is then absent |
| `tools` / `tool_choice` | Function calling works and returns standard OpenAI `tool_calls` |

### Reasoning output

Qwen returns its reasoning in a **non-standard field**: `message.reasoning_content` for a full answer and `delta.reasoning_content` for a streamed chunk. It is not the OpenAI `reasoning` field, so many clients ignore it and show only the final text. That is expected, not a bug.

## Commands

| Command | What it does |
|---|---|
| `login` | Runs the OAuth device flow, stores the credentials, prints the plan. `--no-browser` skips the browser. 429/5xx lengthen the poll and honor `Retry-After` |
| `serve` | Runs the local proxy. `--host` and `--port` stay the names they have today and must be loopback |
| `status` | Shows the plan, the remaining token lifetime, the local client key, the lock method and whether the admin API is configured. It does not print the admin key |
| `models` | Prints the gateway model catalog. A 401 refreshes once and retries once |
| `logout` | Revokes the refresh token server-side and then deletes the local credentials |
| `healthcheck` | Probes a running instance. `--port` overrides the configured port |
| `admin-key` | Creates `$HOME/admin-key` (mode 0600) and prints it. `serve` never creates this file |

## Configuration

Precedence is **flags > environment > `config.json` > built-in defaults**. A missing `config.json` is normal: the process keeps the defaults below. The file is JSON (Go duration strings such as `10m`, booleans `true`/`false`/`1`/`0`/`yes`/`no`/`on`/`off`). Unknown JSON fields are rejected and the previous snapshot stays in effect.

Hot reload watches the file's mtime and size (`reload.poll_interval`, default `2s`). `SIGHUP` and `POST /admin/v1/reload` reread the file and the process environment. Flags passed at startup stay pinned. `listen.host`, `listen.port`, `paths.home`, `paths.config` and `paths.credentials` are startup values; a later change is reported as `restart_required` and does not rebind the socket.

| Field | Default | Environment | Flag |
|---|---|---|---|
| `listen.host` | `127.0.0.1` | `QWEN_SUB_PROXY_HOST` | `serve --host` |
| `listen.port` | `8791` | `QWEN_SUB_PROXY_PORT` | `serve --port` |
| client key | `$HOME/client-key`, created if missing | `QWEN_SUB_PROXY_KEY` | `--client-key-file` |
| admin key | unset, admin API off | `QWEN_SUB_PROXY_ADMIN_KEY` | `--admin-key-file` |
| home | `~/.config/qwen-sub-proxy` | `QWEN_SUB_PROXY_HOME` | `--home` |
| config file | `$HOME/config.json` | `QWEN_SUB_PROXY_CONFIG` | `--config` |
| credentials | `$HOME/credentials.json` | `QWEN_SUB_PROXY_CREDENTIALS` | `--credentials` |
| `upstream.chat` | `passthrough` | `QWEN_SUB_PROXY_CHAT_MODE` | |
| `upstream.responses` | `convert` (`probe` optional) | `QWEN_SUB_PROXY_RESPONSES_MODE` | |
| `upstream.messages` | `convert` (`probe` optional) | `QWEN_SUB_PROXY_MESSAGES_MODE` | |
| `thinking.inject` | `false` | `QWEN_SUB_PROXY_THINKING_INJECT` | |
| `thinking.default_effort` | `medium` | `QWEN_SUB_PROXY_THINKING_EFFORT` | |
| `thinking.clamp_budget` | `true` | `QWEN_SUB_PROXY_CLAMP_THINKING_BUDGET` | `serve --clamp-thinking-budget` |
| `cache.mode` | `off` | `QWEN_SUB_PROXY_CACHE_MODE` | `serve --cache-mode` |
| `cache.ttl` | `5m` | `QWEN_SUB_PROXY_CACHE_TTL` | `serve --cache-ttl` |
| `limits.apply_output_cap` | `false` | `QWEN_SUB_PROXY_APPLY_OUTPUT_CAP` | |
| `gateway.follow_redirects` | `false` | `QWEN_SUB_PROXY_FOLLOW_REDIRECTS` | |
| `oauth.refresh_leeway` | `60s` | `QWEN_SUB_PROXY_REFRESH_LEEWAY` | |
| `gateway.stream_idle_timeout` | `0` (off) | `QWEN_SUB_PROXY_STREAM_IDLE_TIMEOUT` | |
| `gateway.stream_max_lifetime` | `0` (off) | `QWEN_SUB_PROXY_STREAM_MAX_LIFETIME` | |
| `models.cache_ttl` | `10m` | `QWEN_SUB_PROXY_MODELS_TTL` | |
| `reload.poll_interval` | `2s` | `QWEN_SUB_PROXY_RELOAD_INTERVAL` | |

OAuth base URL, client id, scope, web origin and timeout, plus gateway base URL, User-Agent, header timeout, dial timeout, max body and log level, are in the same file. The full table is in [docs/implementation-plan.md](docs/implementation-plan.md). `QWEN_SUB_PROXY_LABEL` is only the launchd label used by `scripts/install.sh`.

`PUT /admin/v1/config` replaces the file. An empty `client_key` or `admin_key` in that body keeps the previous file value. The admin API requires the admin key, is localhost-only, and stays 404 while the key is empty.

| File | Contents |
|---|---|
| `~/.config/qwen-sub-proxy/credentials.json` | OAuth token pair, mode `0600`. Not the official CLI credential file |
| `~/.config/qwen-sub-proxy/client-key` | Local API key for inference, mode `0600` |
| `~/.config/qwen-sub-proxy/admin-key` | Admin key, created only by `admin-key` |
| `~/.config/qwen-sub-proxy/config.json` | Optional. Absent means defaults |

### Existing deploy

A systemd unit named `qwen-sub-proxy` that runs `serve` with `QWEN_SUB_PROXY_HOME=/opt/qwen-sub-proxy/config` keeps working: listen address `127.0.0.1:8791`, client key `/opt/qwen-sub-proxy/config/client-key`, credentials beside it. Do not add a `config.json` unless you want to change a default. No migration. The one behavior change without a config file is that the gateway client no longer follows redirects.

## Endpoints

| Method | Path | Purpose |
|---|---|---|
| `POST` | `/v1/chat/completions` | OpenAI Chat Completions. Default is a byte passthrough, streaming and non-streaming. A `thinking_budget` that is not strictly below `max_tokens` / `max_completion_tokens` is lowered to limit−1 (`thinking.clamp_budget`, default on) |
| `POST` | `/v1/responses` | OpenAI Responses, converted to Chat unless `upstream.responses=probe` finds a native 2xx |
| `POST` | `/v1/messages` | Anthropic Messages, converted the same way. Accepts `Authorization: Bearer` or `x-api-key` |
| `GET` | `/v1/models` | OpenAI model list plus gateway `context_window_tokens` and `input_modalities` when present. Cached. 401 retries once; 403 does not return a stale list; 5xx may |
| `GET` | `/health` | Plan, token lifetime, cached models — never a token or a key |
| `GET` | `/admin/v1/config` | Redacted effective config. 404 until an admin key is configured |
| `PUT` | `/admin/v1/config` | Replace `config.json`, then reload |
| `POST` | `/admin/v1/reload` | Reread the file and the environment |

## How token refresh works

- The access token is short-lived. The proxy refreshes it 60 seconds before it expires (`oauth.refresh_leeway`), and once more if the gateway answers `401`.
- The 401 retry runs only when the credential file still holds the access token the gateway rejected. If another process already rotated it, this process adopts the file and does not call the token endpoint.
- Refresh takes a cross-process lock (`credentials.json.lock`: `flock`, 60s stale, 100ms × 350, `O_NOFOLLOW`). `status` prints `credential_lock: flock` on Linux and macOS.
- A refresh rotates the token pair when the token endpoint returns a new refresh token. If that response omits the refresh token, the current one is kept. The file is written **before** the in-memory copy is replaced.
- Concurrent requests share a single refresh: a burst of parallel `401`s causes exactly one token exchange.
- Inference is not retried on 402, 429 or 5xx. The gateway client does not follow redirects unless `gateway.follow_redirects` is true.
- A failed refresh is reported to every waiting request, so a burst never turns into a storm of token calls.
- If the refresh token itself is rejected (`invalid_grant`), the proxy answers `401 reauthentication_required`, keeps the credentials on disk and reports `logged_in:false` in `/health`. Run `qwen-sub-proxy login` again.

## Troubleshooting

| Symptom | Cause and fix |
|---|---|
| `405` from `auth.qwen.ai` during login | The upstream WAF rejects the default `curl` User-Agent. The proxy always sends its own; if you scripted the flow yourself, set a non-curl `User-Agent`. |
| The browser opens the normal chat instead of a confirmation page | Use the exact URL printed by `login`; it carries the `user_code`. |
| `401 invalid_local_key` | The client sends the wrong key. Copy it from `~/.config/qwen-sub-proxy/client-key`. |
| `401 reauthentication_required` | The refresh token expired. Run `./qwen-sub-proxy login`. |
| `402 insufficient_quota` | The weekly credit of the subscription is used up. `error.quota.reset_at` carries the reset timestamp. The proxy forwards the error unchanged and never retries it. |
| `invalid_parameter_error: Range of max_tokens should be [1, 131072]` | Lower `max_tokens`. |
| `max_completion_tokens [N] must be greater than thinking_budget [M]` | The proxy now lowers `thinking_budget` to N−1 (`thinking.clamp_budget`, default on) and does not raise the max token limit. |
| Nothing arrives while streaming | Check `~/Library/Logs/qwen-sub-proxy.log` for the request status. |

## Legal and terms of service

This project is **not affiliated with Alibaba, Qwen or any of their subsidiaries**. It is an independent client of publicly reachable endpoints of a service you already pay for.

- The Qwen terms of service describe the service as for **private and non-commercial use only**, and prohibit automated or programmatic bulk extraction, circumventing rate limits, sharing account credentials and circumventing protections. This tool is meant for personal, interactive use in a single client: no account pooling, no credential sharing, no scraping, no limit circumvention.
- The proxy identifies itself honestly: `User-Agent: qwen-sub-proxy/<version> (darwin; arm64)`. It does **not** impersonate the official Qwen Code client.
- Using a subscription in a client that is not officially supported is **not an endorsed scenario**. Qwen may change its terms or block unknown clients at any time, and that risk stays with the user.
- If you want the same models with an officially supported integration, use **Alibaba Cloud ModelStudio Coding Plan** or **QwenCloud Token Plan**: they issue an `sk-sp-…` API key and their documentation explicitly lists third-party clients (Claude Code, Cline, Cursor, Codex, OpenCode, Cherry Studio, Qoder, Kilo CLI). No proxy required.

You are responsible for how you use your own subscription.

## Development

```
cmd/qwen-sub-proxy        CLI: serve | login | status | models | logout | healthcheck | admin-key
internal/config           Paths, config.json, flags/env/file merge, hot reload
internal/creds            Credential storage (0600/0700, atomic writes), local keys, flock
internal/oauth            Device flow, token exchange, refresh, userinfo, revoke, poll backoff
internal/tokenmgr         Access token lifecycle, single-flight refresh, rejected-token compare
internal/gateway          HTTP client for api.qwen.ai; redirects off by default
internal/convert          Chat normalize, Responses and Messages conversion, SSE
internal/proxy            HTTP server, admin API, probe cache
docs/protocol.md          The OAuth and gateway contract
docs/implementation-plan.md  The accepted design, including the live-token checklist
scripts/                  install.sh, uninstall.sh, smoke.sh, zcode-provider.py
```

```bash
make build && make test && make vet
```

See [PLAN.md](PLAN.md) for the design and the acceptance criteria, and [AGENTS.md](AGENTS.md) for the rules this codebase follows.

## License

[MIT](LICENSE)

# Security Policy

## Reporting a vulnerability

Please report security issues privately through GitHub's "Report a vulnerability" button on the Security tab of this repository. Do not open a public issue for a vulnerability before it has been addressed.

Include the affected version or commit, the reproduction steps and the impact you observed.

## Scope

This tool stores OAuth credentials for a chat.qwen.ai subscription on the local machine. Reports of interest include:

- the local API key being exposed to other local processes,
- credentials leaving the machine,
- the proxy binding to a non-loopback interface,
- tokens leaking into logs or HTTP responses,
- path traversal in the credential storage.

## Hardening defaults

- The server binds to `127.0.0.1` only and rejects requests whose peer address is not a loopback address. `serve` refuses a non-loopback `--host`.
- Inbound inference requires a per-installation client key, compared in constant time. `/v1/messages` also accepts `x-api-key`. The client key cannot call `/admin`.
- The admin API is off until a separate admin key is created with `qwen-sub-proxy admin-key` (or placed in `$HOME/admin-key`). It listens on the same loopback socket. The admin key cannot call inference. `GET /admin/v1/config` reports only whether a key is configured and its length.
- The credential directory is created with mode `0700` and credential files with mode `0600`. Refresh takes an `flock` on `credentials.json.lock` so a second process does not rotate the same refresh token.
- Access tokens, refresh tokens, the client key and the admin key never appear in logs, in `/health` or in `/admin/v1/config`.
- The gateway client does not follow redirects unless `gateway.follow_redirects` is turned on, so the bearer token stays on the original host.
- The outbound `User-Agent` identifies this tool honestly. A configured User-Agent that impersonates the official client is rejected and the previous value is kept.

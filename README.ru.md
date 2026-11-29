# qwen-sub-proxy

**Используй подписку [chat.qwen.ai](https://chat.qwen.ai) Plus/Pro из любого OpenAI-совместимого клиента** — ZCode, Cline, Cursor, Continue, OpenCode, Roo, Aider или из своего скрипта.

English version: [README.md](README.md)

---

## Зачем это нужно

У подписки chat.qwen.ai (Qwen Plus / Pro) **нет API-ключа**. Аккаунт авторизуется через OAuth, а inference отдаётся OpenAI-совместимым шлюзом `https://api.qwen.ai/compatible-mode/v1`, который ждёт OAuth access token в заголовке `Bearer`.

Официальные ключи для сторонних клиентов выдают только другие продукты — Alibaba Cloud ModelStudio **Coding Plan** и QwenCloud **Token Plan** (ключи `sk-sp-…`). Если подписка на chat.qwen.ai уже оплачена, штадного способа направить туда другой инструмент нет.

`qwen-sub-proxy` закрывает этот зазор: сам проходит OAuth device flow, сам поддерживает access_token в актуальном состоянии и поднимает локальный эндпоинт. Chat Completions по умолчанию уходит байт-в-байт. OpenAI Responses и Anthropic Messages собираются в Chat внутри прокси.

```
ZCode ──HTTP/OpenAI──▶ 127.0.0.1:8791 ──HTTPS/OpenAI + Bearer──▶ api.qwen.ai
                            │
                            └── OAuth device flow ──▶ auth.qwen.ai
```

Это **не** веб-скрейпинг. Ни cookie, ни парсинга HTML, ни DOM, ни браузера в пути запроса. Браузер нужен ровно один раз — чтобы подтвердить OAuth-логин. Все вызовы моделей идут на официальный inference-шлюз по HTTPS.

---

## Требования

- macOS или Linux, Go 1.26+ (для сборки), аккаунт chat.qwen.ai с активной подпиской Plus или Pro
- Любой OpenAI-совместимый клиент

## Установка

```bash
git clone https://github.com/Tozix/qwen-sub-proxy.git
cd qwen-sub-proxy
make build          # ./qwen-sub-proxy
make test           # юнит-тесты
make vet            # go vet
```

Проект использует **только стандартную библиотеку Go**: нет `go.sum`, нет внешних зависимостей.

### 1. Авторизация

```bash
./qwen-sub-proxy login
```

Команда открывает в браузере `https://chat.qwen.ai/authorize?user_code=…`. Подтверди запрос — в терминале появится найденный план:

```
authorized: plan=plus email=you@example.com
credentials stored in /Users/you/.config/qwen-sub-proxy/credentials.json
```

Код устройства живёт 10 минут. Если вместо страницы подтверждения открылся обычный чат — используй ссылку, напечатанную командой: в ней есть `user_code`.

### 2. Запуск прокси

```bash
./qwen-sub-proxy serve
```

```
qwen-sub-proxy 0.1.0 listening on http://127.0.0.1:8791
local api key file: /Users/you/.config/qwen-sub-proxy/client-key
use it in your client as base URL http://127.0.0.1:8791/v1
```

На macOS сервис можно оставить под управлением launchd:

```bash
make install        # LaunchAgent com.qwen-sub-proxy
make healthcheck    # проверка запущенного экземпляра
make smoke          # health + модели + реальный запрос
make uninstall      # удаление LaunchAgent
```

Сервис слушает только loopback, требует локальный bearer-ключ и сам перезапускается при падении.

### 3. Подключение клиента

| Параметр | Значение |
|---|---|
| Base URL | `http://127.0.0.1:8791/v1` |
| API key | содержимое `~/.config/qwen-sub-proxy/client-key` (печатает `./qwen-sub-proxy status`) |
| Протокол | OpenAI Chat Completions |

```bash
curl http://127.0.0.1:8791/v1/chat/completions \
  -H "Authorization: Bearer $(cat ~/.config/qwen-sub-proxy/client-key)" \
  -H "Content-Type: application/json" \
  -d '{"model":"qwen3.8-max","messages":[{"role":"user","content":"привет"}]}'
```

<details>
<summary>ZCode</summary>

Добавь кастомный провайдер в **Settings → Model Provider** (или отредактируй `~/.zcode/v2/provider_config.json`):

- Протокол: `openai-chat-completions`
- Base URL: `http://127.0.0.1:8791/v1`
- API key: локальный ключ
- Модели: `qwen3.8-max`, `qwen3.8-flash`, `qwen4.0-max-preview`
- Context window: `1000000`
- Max output tokens: `131072`
- Vision: включить

Готовый скрипт, который патчит конфиг ZCode с бэкапом:

```bash
./scripts/zcode-provider.py --apply
```
</details>

<details>
<summary>Cline / Cursor / Roo / Continue / OpenCode</summary>

У всех есть режим провайдера «OpenAI Compatible». Укажи base URL и ключ выше, затем добавь модели из таблицы ниже. В зависимости от клиента может понадобиться переключить провайдер с «OpenAI» на OpenAI-совместимый.
</details>

<details>
<summary>Claude Code</summary>

Укажи base URL `http://127.0.0.1:8791` и локальный ключ в `x-api-key` или `Authorization: Bearer`. Прокси принимает `POST /v1/messages` и переводит его в Chat Completions шлюза подписки. `redacted_thinking` и видео отклоняются с 400. Официально поддерживаемая альтернатива — Alibaba Cloud ModelStudio Coding Plan (`https://coding.dashscope.aliyuncs.com/apps/anthropic`).
</details>

---

## Модели и лимиты

Живой каталог берётся из `GET /v1/models` и кэшируется на 10 минут. На момент последней проверки:

| Model id | Контекст | Вход | Максимум вывода (`max_tokens`) |
|---|---|---|---|
| `qwen3.8-max` | 1 000 000 | text, image, video | 1 – 131 072 |
| `qwen3.8-flash` | 1 000 000 | text, image, video | 1 – 131 072 |
| `qwen4.0-max-preview` | 1 000 000 | text, image, video | шлюз не проверяет |

## Форматы входа

`POST /v1/chat/completions` уходит байт-в-байт, пока `upstream.chat` не равен `normalize`. `/v1/responses` и `/v1/messages` сохраняют роли, параллельные tool calls, thinking и картинки. Модальность без отображения (видео, PDF, `redacted_thinking`) — это 400, запрос на шлюз не уходит.

| Вход | Content part | Примечания |
|---|---|---|
| Текст | `{"type":"text","text":"…"}` | |
| Картинка | `{"type":"image_url","image_url":{"url":"data:image/png;base64,…"}}` | Принимаются и `https://` URL. Шлюз требует ширину и высоту больше 10 px. |
| Видео | `{"type":"video_url","video_url":{"url":"https://…"}}` | Шлюз скачивает файл по URL. |
| Аудио | `{"type":"input_audio","input_audio":{"data":"…","format":"wav"}}` | |

## Параметры запроса

| Параметр | Поведение |
|---|---|
| `stream: true` | Server-sent events без буферизации — первый токен доходит до клиента сразу |
| `max_tokens` | `1` – `131072` для моделей 3.8; шлюз отвергает остальное с `invalid_parameter_error` |
| `enable_thinking: false` | Отключает reasoning; `reasoning_content` пропадает |
| `tools` / `tool_choice` | Function calling работает, возвращаются стандартные OpenAI `tool_calls` |

### Размышления модели

Qwen возвращает reasoning в **нестандартном поле**: `message.reasoning_content` для полного ответа и `delta.reasoning_content` для потокового чанка. Это не поле OpenAI `reasoning`, поэтому многие клиенты его игнорируют и показывают только финальный текст. Так и задумано, это не баг.

## Команды

| Команда | Что делает |
|---|---|
| `login` | OAuth device flow. `--no-browser` не открывает браузер. 429/5xx удлиняют опрос и учитывают `Retry-After` |
| `serve` | Локальный прокси. `--host` и `--port` только loopback |
| `status` | План, остаток жизни токена, локальный client key, метод блокировки. Admin key не печатается: только `configured` или `disabled` |
| `models` | Каталог моделей. На 401 один refresh и один повтор |
| `logout` | Сначала отзыв refresh_token, затем удаление локальных кредов |
| `healthcheck` | Проверка запущенного экземпляра. `--port` перекрывает порт из конфигурации |
| `admin-key` | Создаёт `$HOME/admin-key` (0600) и печатает ключ. `serve` сам файл не создаёт |

## Конфигурация

Приоритет: **флаги > окружение > `config.json` > значения по умолчанию**. Отсутствие `config.json` — нормальный режим. Файл в JSON, неизвестные поля отвергаются, остаётся предыдущий снимок. Горячая перезагрузка смотрит mtime и size (по умолчанию каждые 2 с). `SIGHUP` и `POST /admin/v1/reload` перечитывают файл и окружение. Флаги, заданные при старте, горячая перезагрузка не перекрывает. Адрес, порт, home, путь конфига и путь кредов требуют перезапуска.

| Поле | По умолчанию | Окружение |
|---|---|---|
| `listen.host` / `listen.port` | `127.0.0.1:8791` | `QWEN_SUB_PROXY_HOST`, `QWEN_SUB_PROXY_PORT` |
| client key | `$HOME/client-key` | `QWEN_SUB_PROXY_KEY` |
| admin key | не задан, admin API выключен | `QWEN_SUB_PROXY_ADMIN_KEY` |
| home | `~/.config/qwen-sub-proxy` | `QWEN_SUB_PROXY_HOME` |
| `upstream.chat` | `passthrough` | `QWEN_SUB_PROXY_CHAT_MODE` |
| `upstream.responses` / `messages` | `convert` | `QWEN_SUB_PROXY_RESPONSES_MODE`, `QWEN_SUB_PROXY_MESSAGES_MODE` |
| `thinking.inject` | `false` | `QWEN_SUB_PROXY_THINKING_INJECT` |
| `thinking.clamp_budget` | `true` | `QWEN_SUB_PROXY_CLAMP_THINKING_BUDGET`（флаг `serve --clamp-thinking-budget`） |
| `cache.mode` | `off` | `QWEN_SUB_PROXY_CACHE_MODE`（флаг `serve --cache-mode`） |
| `cache.ttl` | `5m` | `QWEN_SUB_PROXY_CACHE_TTL`（флаг `serve --cache-ttl`） |
| `limits.apply_output_cap` | `false` | `QWEN_SUB_PROXY_APPLY_OUTPUT_CAP` |
| `gateway.follow_redirects` | `false` | `QWEN_SUB_PROXY_FOLLOW_REDIRECTS` |
| `oauth.refresh_leeway` | `60s` | `QWEN_SUB_PROXY_REFRESH_LEEWAY` |

Полная таблица — в [docs/implementation-plan.md](docs/implementation-plan.md). `QWEN_SUB_PROXY_LABEL` — только label launchd в `scripts/install.sh`.

Admin API на том же loopback-сокете. Пустой admin key означает 404. `PUT` с пустой строкой ключа сохраняет прежнее значение из файла.

Существующий unit `qwen-sub-proxy` с `QWEN_SUB_PROXY_HOME=/opt/qwen-sub-proxy/config` менять не нужно: порт `8791`, ключ `/opt/qwen-sub-proxy/config/client-key`. Миграции нет. Без `config.json` меняется одно: клиент шлюза больше не следует редиректам.

| Файл | Содержимое |
|---|---|
| `credentials.json` | Пара OAuth-токенов, `0600`. Это не файл официального CLI |
| `client-key` | Локальный ключ inference, `0600` |
| `admin-key` | Ключ управления, только после `admin-key` |
| `config.json` | Необязателен |

## Эндпоинты

| Метод | Путь | Назначение |
|---|---|---|
| `POST` | `/v1/chat/completions` | Chat Completions, по умолчанию байтовый passthrough |
| `POST` | `/v1/responses` | OpenAI Responses, перевод в Chat, пока `probe` не увидел нативный 2xx |
| `POST` | `/v1/messages` | Anthropic Messages. `Authorization: Bearer` или `x-api-key` |
| `GET` | `/v1/models` | Список OpenAI плюс поля шлюза, если они есть. 401 — один повтор; 403 не отдаёт старый кэш; 5xx может |
| `GET` | `/health` | План, срок токена, кэш моделей. Без токенов и ключей |
| `GET`/`PUT` | `/admin/v1/config` | Конфиг без секретов / атомарная замена файла |
| `POST` | `/admin/v1/reload` | Перечитать файл и окружение |

## Как работает обновление токена

- Access token короткоживущий. Прокси обновляет его за `oauth.refresh_leeway` (60 с) до истечения и ещё раз, если шлюз ответил `401`.
- Повтор после 401 делается только если в файле всё ещё тот access token, который шлюз отклонил. Иначе берётся то, что записал другой процесс, и token endpoint не вызывается.
- Обновление держит межпроцессный lock `credentials.json.lock` (`flock`, stale 60 с, 100 мс × 350, `O_NOFOLLOW`).
- Если ответ refresh не содержит новый refresh_token, текущий сохраняется. Файл пишется **до** подмены в памяти.
- Параллельные запросы делят одно обновление: всплеск одновременных `401` вызывает ровно один обмен токенов.
- 402, 429 и 5xx для inference не повторяются. Редиректы шлюза по умолчанию не следуются.
- Ошибка обновления возвращается всем ожидающим запросам, поэтому всплеск не превращается в шторм запросов токенов.
- Если отклонён сам refresh_token (`invalid_grant`), прокси отвечает `401 reauthentication_required`, сохраняет креды на диске и показывает `logged_in:false` в `/health`. Нужно снова выполнить `qwen-sub-proxy login`.

## Устранение неполадок

| Симптом | Причина и решение |
|---|---|
| `405` от `auth.qwen.ai` при логине | WAF отсекает дефолтный `curl` User-Agent. Прокси всегда шлёт свой; если делаешь флоу руками — поставь не-curl User-Agent. |
| Вместо страницы подтверждения открылся чат | Используй точную ссылку из вывода `login`: в ней есть `user_code`. |
| `401 invalid_local_key` | Клиент шлёт не тот ключ. Скопируй из `~/.config/qwen-sub-proxy/client-key`. |
| `401 reauthentication_required` | Истёк refresh_token. Выполни `./qwen-sub-proxy login`. |
| `402 insufficient_quota` | Исчерпан недельный кредит подписки. `error.quota.reset_at` содержит время сброса. Прокси пробрасывает ошибку без изменений и никогда её не повторяет. |
| `invalid_parameter_error: Range of max_tokens should be [1, 131072]` | Уменьши `max_tokens`. |
| `max_completion_tokens [N] must be greater than thinking_budget [M]` | Прокси опускает `thinking_budget` до N−1 (`thinking.clamp_budget`, по умолчанию включено) и не повышает лимит токенов. |
| В стриминге ничего не приходит | Посмотри `~/Library/Logs/qwen-sub-proxy.log` — там статус каждого запроса. |

## Юридические рамки и условия использования

Проект **не связан с Alibaba, Qwen и их дочерними компаниями**. Это независимый клиент публично доступных эндпоинтов сервиса, за который платишь ты.

- Условия Qwen описывают сервис как предназначенный для **частного некоммерческого использования** и запрещают автоматизированный или программный массовый сбор, обход rate limit, шаринг учётных данных и обход защит. Этот инструмент рассчитан на личное интерактивное использование в одном клиенте: без пула аккаунтов, без шаринга кредов, без скрейпинга, без обхода лимитов.
- Прокси называет себя честно: `User-Agent: qwen-sub-proxy/<version> (darwin; arm64)`. Он **не** выдаёт себя за официальный клиент Qwen Code.
- Использование подписки в неофициально поддерживаемом клиенте — **не одобренный** сценарий. Qwen может в любой момент изменить условия или заблокировать неизвестные клиенты, и этот риск остаётся на пользователе.
- Если нужны те же модели с официальной интеграцией — используй **Alibaba Cloud ModelStudio Coding Plan** или **QwenCloud Token Plan**: там выдаётся ключ `sk-sp-…`, а документация прямо перечисляет сторонние клиенты (Claude Code, Cline, Cursor, Codex, OpenCode, Cherry Studio, Qoder, Kilo CLI). Прокси не нужен.

Ответственность за то, как ты используешь свою подписку, лежит на тебе.

## Разработка

```
cmd/qwen-sub-proxy   CLI: serve | login | status | models | logout | healthcheck | admin-key
internal/config      Пути, config.json, флаги/окружение/файл, горячая перезагрузка
internal/creds       Креды (0600/0700), локальные ключи, flock
internal/oauth       Device flow, обмен, refresh, userinfo, revoke, backoff опроса
internal/tokenmgr    Access token, single-flight, сравнение отклонённого токена
internal/gateway     Клиент api.qwen.ai, редиректы по умолчанию выключены
internal/convert     Normalize Chat, перевод Responses и Messages, SSE
internal/proxy       HTTP-сервер, admin API, кэш probe
docs/protocol.md     Контракт OAuth и шлюза
docs/implementation-plan.md  Принятый дизайн и live-чеклист
scripts/             install.sh, uninstall.sh, smoke.sh, zcode-provider.py
```

```bash
make build && make test && make vet
```

Дизайн и приёмочные критерии — в [PLAN.md](PLAN.md), правила репозитория — в [AGENTS.md](AGENTS.md).

## Лицензия

[MIT](LICENSE)

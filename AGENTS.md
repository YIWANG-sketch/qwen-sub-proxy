# Workspace Instructions for qwen-sub-proxy

Локальный прокси для подписки **chat.qwen.ai (Qwen Plus/Pro)**: OpenAI Chat Completions, OpenAI Responses и Anthropic Messages. Клиенты ходят на loopback с локальным ключом, наружу уходит OAuth access token подписки.

## Назначение и структура

- `cmd/qwen-sub-proxy`: точка входа, подкоманды `serve | login | status | models | logout | healthcheck | admin-key`.
- `internal/`: пакеты по зонам ответственности:
  - `config`: пути, User-Agent, файл `config.json`, слияние флагов, переменных окружения и файла, горячая перезагрузка.
  - `creds`: OAuth-креды (директория 0700, файлы 0600, атомарная запись), локальный ключ и межпроцессный `flock` на `credentials.json.lock`.
  - `oauth`: device flow, обмен и refresh токенов, userinfo, revoke.
  - `tokenmgr`: единая выдача access_token, single-flight refresh, сравнение отклонённого токена, отметка `ErrReauthentication`.
  - `gateway`: HTTP-клиент шлюза `api.qwen.ai/compatible-mode/v1`. Редиректы по умолчанию выключены.
  - `convert`: нормализация Chat, перевод Responses и Messages в Chat и обратно, включая SSE.
  - `proxy`: HTTP-сервер — `/v1/chat/completions`, `/v1/responses`, `/v1/messages`, `/v1/models`, `/health`, `/admin/v1/*`.
- `scripts/`: `install.sh` (LaunchAgent), `uninstall.sh`, `smoke.sh`, `zcode-provider.py` (патч конфига ZCode).
- `docs/protocol.md`: контракт OAuth и шлюза.
- `docs/qwen-code-cli-parity.md`, `docs/implementation-plan.md`: сверка с Qwen Code и принятый план.

## Команды

- **Сборка**: `make build` (бинарник `./qwen-sub-proxy`).
- **Тесты**: `make test` (`go test ./...`).
- **Проверка**: `make vet` (`go vet ./...`).
- **Дымовой тест**: `make smoke` (нужен запущенный прокси).
- **Живость**: `make healthcheck`.
- **Установка в автозапуск**: `make install` (LaunchAgent `com.qwen-sub-proxy`, лог в `~/Library/Logs/qwen-sub-proxy.log`).

## Правила реализации

- **Только стандартная библиотека Go.** Внешние зависимости не допускаются, `go.sum` не должен появляться.
- **Креды не попадают в логи и в ответы.** `/health` и `/admin/v1/config` отдают только факт настройки ключа и его длину, не значение. Проверяется тестом `TestHealthDoesNotLeakCredentials`.
- **Refresh только на 401 и при истечении токена.** На 402/429/5xx повторов нет — иначе сгорает кредит и маскируется причина. Исключение: опрос device-code при логине может удлинять интервал на 429/5xx.
- **Ровно один повтор запроса** после успешного refresh. Повтор разрешён только если в файл ещё записан тот же access token, который шлюз отклонил.
- **Single-flight:** параллельные запросы при протухшем токене вызывают refresh ровно один раз (`TestConcurrentAccessTokenRefreshesOnce`).
- **SSE не буферизуется:** flush после каждого чанка или события, отмена upstream-запроса при обрыве клиента.
- **Прокси не имитирует официальный клиент.** Исходящий User-Agent — `qwen-sub-proxy/<version> (<GOOS>; <GOARCH>)`. Эта строка официального клиента в бинарнике отсутствует; значение User-Agent с ней отвергается.
- **Сервер слушает только loopback** и требует локальный Bearer-ключ (для Messages также принимается `x-api-key`). Управление слушает тот же сокет и по умолчанию выключено: нужна отдельная admin key.

## Границы использования

Прокси существует для личного интерактивного использования в одном клиенте. Никаких пулов аккаунтов, шаринга кредов, автоматизированного сбора, обхода квот и агрессивных ретраев — это прямо запрещено ToS Qwen.

## Вне границ

Не менять код ZCode. Не ставить Qwen Code. Не добавлять веб-интерфейс, пул аккаунтов, кэш completions, systemd-юнит (существующий unit `qwen-sub-proxy` не переписывается). Не трогать существующие провайдеры в `~/.zcode/v2/provider_config.json` — только добавить запись.

Протокольный перевод **входит** в задачу: `POST /v1/responses` и `POST /v1/messages` собирают Chat Completions, сохраняя роли `system` / `developer` / `user` / `assistant` / `tool`, параллельные tool calls, дельты аргументов, отдельно thinking и картинки. `POST /v1/chat/completions` по умолчанию остаётся байтовым passthrough, кроме `thinking.clamp_budget` (по умолчанию включён): если `thinking_budget` не строго меньше `max_tokens` / `max_completion_tokens`, поле бюджета опускается до limit−1, остальные байты не трогаются. Неизвестный тип вложения — это 400, а не подмена текстом.

# mcp-gpt-load

Автономный MCP-сервер (stdio) для control API GPT Load: один бинарник на Go,
типизированные tools и явная граница того, чего сервер не знает.

* **Неофициальный проект.** Не связан с авторами GPT Load, не поддерживается и не
  одобрен ими. Работает только через публичный HTTP API.
* **Зафиксированная поверхность.** Таблица маршрутов снята с GPT Load
  `v2.0.0-rc.67` (коммит `92571e687fd7ce31f5f3a7cdb667c26181bc2499`). Неизвестная
  версия upstream блокирует записи, внешние проверки и операции с секретами; чтение
  остаётся доступным.
* **Секретов нет в контексте модели.** `AUTH_KEY` берётся из переменной окружения или
  файла с правами `0600`. Reveal/download пишут в owner-only артефакты, которые читает
  только локальный CLI.
* **Никаких скрытых каналов.** Нет shell, SQL, рестартов сервиса, браузерной
  автоматизации и фоновых задач. Каждый сетевой вызов — документированный маршрут
  GPT Load с явной меткой эффекта.

## Состояние

| Область | Состояние |
|---|---|
| Транспорт | stdio (JSON-RPC по строкам; MCP `2024-11-05` … `2025-11-25` с согласованием версии, новейшая — `2025-11-25`) |
| Проверенный upstream | GPT Load `2.0.0-rc.67` |
| Tools | 115 типизированных tools над 93 control-маршрутами + process health |
| Тесты | unit + интеграция с локальным fake API, `go test ./...`, чисто под `-race` |
| Лицензия | MIT |

Это работающая реализация, а не сертификация production. Точное покрытие и честные
пробелы — в [docs/compatibility.md](docs/compatibility.md) (англ.).

## Установка

```bash
go build -trimpath -o dist/gpt-load-mcp ./cmd/gpt-load-mcp
dist/gpt-load-mcp version
```

Для сборки нужен Go 1.25+; у бинарника нет runtime-зависимостей.

## Конфигурация

```json
{
  "instances": [
    {
      "id": "prod",
      "base_url": "https://gpt-load.internal.example",
      "auth_key_env": "GPTLOAD_AUTH_KEY",
      "default": true
    }
  ],
  "policy": {
    "role": "operator",
    "allowed_probe_targets": ["127.0.0.1", "10.0.0.0/8"]
  },
  "limits": { "max_page_size": 100, "max_batch": 20 },
  "state_dir": "/var/lib/gpt-load-mcp",
  "artifacts": { "root": "/var/lib/gpt-load-mcp/artifacts", "ttl_hours": 24 },
  "journal": { "max_plans": 128, "max_plan_bytes": 262144, "max_journal_bytes": 8388608, "evidence_retention_hours": 168 }
}
```

Что проверяется при старте:

* ровно один источник ключа на инстанс (`auth_key_env` или `auth_key_file`); файл
  ключа не должен быть доступен группе/остальным;
* `http://` требуют `allow_insecure_http: true` (только для локальной разработки);
* ни один tool не принимает base URL или токен от модели;
* `policy.role`: `observer`, `operator`, `admin`, `secret-operator`.

Неизвестные ключи конфигурации отвергаются: опечатка не может тихо отключить защиту.

Секция `journal` ограничивает собственное состояние сервера: не более `max_plans`
файлов планов, каждый не больше `max_plan_bytes`, журнал не больше
`max_journal_bytes`, и `evidence_retention_hours` после истечения плана до удаления
завершённого файла плана. При достижении лимита приём закрывается (fail closed);
план, который ещё выполняется или имеет шаг с неизвестным исходом, не вытесняется.
Значения выше — значения по умолчанию.

### Подключение MCP-клиента

```json
{
  "mcpServers": {
    "gpt-load": {
      "command": "/opt/gpt-load-mcp/gpt-load-mcp",
      "args": ["serve", "--config", "/etc/gpt-load-mcp/config.json"],
      "env": { "GPTLOAD_AUTH_KEY": "…" }
    }
  }
}
```

## Роли и эффекты

Каждый tool возвращает общий конверт: `instance_id`, `operation`, `observed_at`,
`upstream_version`, `provenance`, `effect`, `data`, при необходимости `pagination`,
`completeness`, `readback`, `artifact`, `warnings`. Бизнес-ошибки — это MCP tool
errors (`isError: true`) со стабильным кодом: `ROLE_DENIED`,
`UPSTREAM_VERSION_UNVERIFIED`, `APPROVAL_REQUIRED`, `PRECONDITION_FAILED` и т.д.

| Роль | Что может |
|---|---|
| `observer` | чтение (GET-операции, route inspect, usage, логи без тел запросов) |
| `operator` | + неразрушающие изменения, внешние проверки, preview/apply change set после одобрения |
| `admin` | + разрушающие изменения (удаление групп/credentials/proxy/цен, настройки, смена канала) |
| `secret-operator` | + reveal/download секретов в артефакты |

Роли действуют только внутри MCP-сервера. GPT Load видит один общий `AUTH_KEY` и не
может связать действие с конкретным MCP-актором; журнал MCP — ближайшая замена аудиту,
но это не audit log GPT Load.

Эффекты: `read`, `upstream_mutation`, `upstream_destructive`, `external_probe`
(может тратить квоту провайдера), `secret_export` (payload не попадает в контекст
модели).

## Примеры

```text
gptload_groups_list {"page":1,"page_size":20}
gptload_route_inspect {"protocol":"openai-completions","external_model":"gpt-4.1","access_key_id":3}
gptload_usage_summary {"from_ms":1733000000000,"to_ms":1733086400000}
gptload_change_preview {"summary":"disable noisy group","steps":[{"op":"group_settings_update","group_id":7,"enabled":false}]}
# оператор на хосте: gpt-load-mcp approve <plan-id>
gptload_change_apply {"plan_id":"<plan-id>"}
gptload_operation_reconcile {"plan_id":"<plan-id>"}
```

`confirmed=true` или токен, повторённый моделью, не являются согласием человека.
Одобрение — локальное действие CLI на хосте с журналом либо явное делегирование через
`policy.allow_unapproved_apply` для headless-автоматизации.

## Секреты и артефакты

* `AUTH_KEY` не появляется в выводе, логах и ошибках.
* Модели не возвращаются: значения credentials (reveal/download/download-all), proxy
  URL с credentials, секреты access key (create/rotate/reveal), OAuth callback URL и
  материал stage.
* Они пишутся в `artifacts.root` как файлы `0600` в каталоге `0700`, с TTL, лимитом
  размера, контрольной суммой и без перехода по symlink:

```bash
gpt-load-mcp artifact list --config config.json
gpt-load-mcp artifact get <artifact-id> --config config.json
```

* Содержимое артефактов недоступно через MCP resources/tools.
* Каталог артефактов — это хранилище секретов; защищайте его как секрет.

## Чего сервер не делает

* Нет создания/удаления каналов (в rc.67 есть только `GET /api/channels`).
* Нет generic task API, восстановления БД, транзакций между ресурсами и атомарного
  rollback.
* Нет симуляции будущей маршрутизации: `route/inspect` объясняет текущий снимок.
* Нет полного leaderboard и latency-перцентилей: `/api/usage` отдаёт top-5 + `Other`.
* Нет удалённого канала одобрения: одобрение локальное или явно делегированное.
* Нет автоматического импорта конфигурации: в rc.67 нет маршрута импорта всей
  конфигурации, поэтому import — это diff/preview с типизированными планами.
* Нет управления systemd/Docker, установки обновлений, shell.

## Разработка

```bash
make test     # go test ./...
make race     # go test -race ./...
make vet
make build
make catalog  # перегенерировать docs/coverage.md
```

Тесты используют `internal/fakeapi` — локальную заглушку control API GPT Load с
конвертом rc.67, строгими allowlist параметров, семью Idempotency-Key маршрутами и
инъекцией сбоев (включая timeout-after-commit). Ни один тест не обращается к реальному
GPT Load или провайдеру.

## Безопасность

Об уязвимостях — приватно, как описано в [SECURITY.md](SECURITY.md). Остаточные риски
(общий AUTH_KEY, last-write-wins настройки, DNS rebinding в проверке адресов,
недоверенный текст логов) перечислены в [docs/security.md](docs/security.md), а не
скрыты.

## Лицензия

MIT — см. [LICENSE](LICENSE). Собранный бинарник содержит сторонние Go-модули под их
собственными лицензиями; проверенные notices и полные тексты лицензий —
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) и [LICENSES/](LICENSES/).

English: [README.md](README.md).

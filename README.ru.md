# mcp-gpt-load — MCP-сервер для GPT-Load

**Неофициальный сервер [Model Context Protocol](https://modelcontextprotocol.io) для
самостоятельно размещённого шлюза [GPT-Load](https://github.com/tbphp/gpt-load).** Он
даёт MCP-клиенту типизированный доступ к группам, credentials, proxy, access key,
логам запросов, usage и cost — и позволяет оператору менять шлюз либо прямыми
инструментами с ограничением по роли, либо через многошаговые планы, одобряемые на
хосте. `AUTH_KEY` GPT-Load не попадает в контекст модели.

[English](README.md) · Русский

[![CI](https://github.com/torch817/mcp-gpt-load/actions/workflows/ci.yml/badge.svg)](https://github.com/torch817/mcp-gpt-load/actions/workflows/ci.yml)
[![Go 1.25+](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-green)](LICENSE)
[![MCP protocol](https://img.shields.io/badge/MCP%20protocol-2024--11--05%20%E2%80%A6%202025--11--25-blue)](docs/compatibility.md)
[![status: pre-1.0](https://img.shields.io/badge/status-pre--1.0-orange)](#модель-безопасности)

> **Экспериментальный проект (pre-1.0).** Это не production-ready ПО, и оно не
> проходило независимый аудит безопасности. В коде, опубликованном в этом коммите,
> есть известные дефекты безопасности: **отменённый план изменений всё ещё может быть
> применён**, **прямая запись, ответ на которую потерян, может быть повторена и создать
> дубликат**, а **проверка исходящих адресов неполная** (например, покрыты не все формы
> endpoint Azure OpenAI, а публичные hostname не разрешаются перед использованием).
> Начинайте с `policy.role: "observer"` на тестовом шлюзе. Не давайте автономному
> агенту роль `operator` или `admin` и не включайте `policy.allow_unapproved_apply`.
> Не считайте, что какой-либо из этих дефектов исправлен в опубликованном коммите.

> **Зафиксировано на GPT-Load `v2.0.0-rc.67`.** С тех пор upstream выпустил
> `v2.0.0-rc.68`. С любой другой версией сервер работает **только на чтение**: записи,
> внешние проверки и операции с секретами завершаются с `UPSTREAM_VERSION_UNVERIFIED`;
> чтение остаётся доступным. Повторный аудит ещё не проведён.

## Для кого

- Вы запускаете GPT-Load и хотите, чтобы агент отвечал на вопросы «какая группа жжёт
  квоту», «почему эта модель сейчас не маршрутизируется» или «что случилось с этим
  запросом», не открывая панель ради каждого вопроса.
- Вы хотите выполнить ограниченное изменение (отключить группу, ротировать ключ,
  исправить цену), не отдавая агенту неограниченный admin API и общий секрет в окно
  чата, — и хотите, чтобы многошаговые изменения ждали одобрения, записанного на
  хосте.
- Вы сравниваете MCP-серверы администрирования для шлюзов (LiteLLM, New API, …) и
  хотите точно знать, что этот сервер делает, а от чего отказывается.

Это не универсальный шлюз, не GUI и не shell: сервер говорит только с HTTP API
GPT-Load.

## Быстрый старт

Для сборки нужен Go 1.25.4 (версия из `go.mod`). У бинарника нет runtime-зависимостей.
Опубликованных бинарных релизов нет — собирайте из исходников.

```bash
git clone https://github.com/torch817/mcp-gpt-load.git
cd mcp-gpt-load
go build -trimpath -o dist/gpt-load-mcp ./cmd/gpt-load-mcp
dist/gpt-load-mcp version
# gpt-load-mcp 0.1.0 (verified GPT Load release 2.0.0-rc.67)
```

Минимальная конфигурация. `policy.role` по умолчанию `observer`, поэтому первый запуск
не может изменить шлюз. `state_dir` хранит журнал планов и артефакты; путь может быть
относительным:

```json
{
  "instances": [
    {
      "id": "prod",
      "base_url": "https://gpt-load.internal.example",
      "auth_key_env": "GPTLOAD_AUTH_KEY"
    }
  ],
  "policy": { "role": "observer" },
  "state_dir": "./state"
}
```

`GPTLOAD_AUTH_KEY` — тот же `AUTH_KEY`, который использует ваш экземпляр GPT-Load.
Замените `base_url` на адрес вашего шлюза. Значение ключа хранится только в этой
переменной окружения (или в файле `0600`, указанном в `auth_key_file`), но не в
конфигурационном файле.

Проверьте связку до подключения к клиенту:

```bash
export GPTLOAD_AUTH_KEY='<your-gateway-auth-key>'
dist/gpt-load-mcp doctor --config gpt-load-mcp.json
```

```text
config.instances                   ok    1 configured
policy.role                        ok    observer
artifacts.root                     ok    owner-only directory present
journal                            ok    ./state
instance[prod].process             ok    GET /health answered
instance[prod].auth                ok    principal=admin
instance[prod].version             ok    2.0.0-rc.67
instance[prod].telemetry           ok    no dropped/failed request-log writes reported
verdict: ok (0 failed checks)
```

`doctor` завершается с ненулевым кодом при провале проверки, поэтому его можно
использовать в скрипте. Блок выше — реальный вывод на локальной заглушке API из
репозитория (`tests/manual`), а не с production-шлюза; пути, имя инстанса и строка
principal на вашем хосте будут другими.

Добавьте сервер в MCP-клиент (пути и расположение конфига — заглушки):

```json
{
  "mcpServers": {
    "gpt-load": {
      "command": "/path/to/mcp-gpt-load/dist/gpt-load-mcp",
      "args": ["serve", "--config", "/path/to/gpt-load-mcp.json"],
      "env": { "GPTLOAD_AUTH_KEY": "<provided-by-your-secret-manager>" }
    }
  }
}
```

Если клиент наследует окружение процесса, уберите `env` и экспортируйте
`GPTLOAD_AUTH_KEY` до запуска клиента. Не коммитьте реальный ключ в файл конфигурации
клиента. Клиент запускает сервер командой `serve`; она же используется по умолчанию,
если подкоманда не указана.

Все команды: `serve` (по умолчанию), `doctor`, `version`, `catalog`,
`artifact list|get|delete`, `approve`, `plans`. Для справки запускайте
`gpt-load-mcp help` (флаг `--help` не принимается).

## Попробуйте эти задачи

Сервер поставляет четыре MCP-промпта, поэтому можно начать с фразы, а не с имени tool.
Промпты — это текстовая подсказка, а не политика и не механизм одобрения.

| Промпт | Скажите что-то вроде | Какие вызовы |
|---|---|---|
| `cost_review` | «Разбери расход за последние 24 часа: какая группа и модель его создают и где не хватает данных об использовании?» | `gptload_usage_summary`, затем `gptload_usage_compare` с предыдущим окном |
| `route_audit` | «Почему `gpt-4.1` сейчас не маршрутизируется для access key 3?» | `gptload_route_inspect`, `gptload_route_matrix` |
| `investigate_failure` | «Разбери запрос `<id>`: сначала факты из логов, потом гипотезы». | `gptload_request_diagnose` (плюс `gptload_logs_list` / `gptload_log_get` для сырых записей) |
| `safe_change` | «Отключи группу 7 до завтрашнего утра — покажи preview и дождись моего одобрения». | `gptload_change_preview` → локальный `approve` → `gptload_change_apply` → `gptload_operation_reconcile` |

Чтение, которое агент может выполнить сам. Это сокращённый результат
`gptload_groups_list` на локальной заглушке API (синтетические данные):

```json
{
  "instance_id": "prod",
  "operation": "control.groups.list",
  "effect": "read",
  "upstream_version": "2.0.0-rc.67",
  "data": { "items": [
    { "id": 1, "name": "alpha", "channel_id": "openai", "credentials": 2, "enabled": true },
    { "id": 2, "name": "beta", "channel_id": "anthropic", "credentials": 0, "enabled": true }
  ] },
  "completeness": { "partial": false, "records": 2 }
}
```

Набор изменений, который требует одобрения:

```text
gptload_change_preview {"summary":"disable noisy group","steps":[{"op":"group_settings_update","group_id":7,"enabled":false}]}
# -> approval_state: pending-operator-approval, plan_id: <plan-id>

# оператор на хосте, которому принадлежит журнал:
gpt-load-mcp approve <plan-id>

gptload_change_apply {"plan_id":"<plan-id>"}
gptload_operation_reconcile {"plan_id":"<plan-id>"}
```

`confirmed=true` или токен, повторённый моделью, не являются одобрением. Одобрение —
это локальное действие CLI на хосте, которому принадлежит журнал, либо явное
делегирование через `policy.allow_unapproved_apply` для headless-автоматизации.

## Что покрывает

115 типизированных tools над 93 записями control-маршрутов зафиксированного релиза
плюс маршрут process health: информация о сервере и инстансе, группы, каналы,
обнаружение моделей, клиентский каталог и профили, цены моделей, proxy, credentials и
staged OAuth, access key, глобальные настройки и redaction, логи запросов, аналитика
usage, артефакты, change set, а также проверки clone/migration/drift.

**Две формы результата, а не одна.** 84 из 115 tools возвращают стандартный конверт:
`instance_id`, `operation`, `observed_at`, `provenance`, `effect`, `upstream_version`,
`data`, а также поля pagination, completeness, readback и warnings, когда они
применимы. Остальные 31 tool возвращают результат под конкретную задачу (28 различных
схем): change set, health и диагностика, отчёты usage, интроспекция, маршрутизация,
артефакты и локальный журнал, diff/export/preview конфигурации. Именно в этих
семействах одно поле `data` потеряло бы ответ: preview изменения возвращает `plan_id`,
`approval_state`, `steps` и `reversible`; диагностика возвращает `facts` и
`hypotheses`. Клиент не должен предполагать один конверт для всех tools.

Бизнес-ошибки уровня обработчика — это MCP tool errors (`isError: true`) со стабильным
кодом, например `ROLE_DENIED`, `UPSTREAM_VERSION_UNVERIFIED`, `APPROVAL_REQUIRED` или
`PRECONDITION_FAILED`. Нарушения схемы аргументов отклоняются до обработчика и
возвращаются как plain-text `isError` без стабильного кода, поэтому не стоит
использовать их для ветвления логики.

Роли действуют внутри этого сервера, а не в GPT-Load (который видит один общий
`AUTH_KEY` и не может связать действие с MCP-актором):

| Роль | Что может |
|---|---|
| `observer` | чтение (GET-операции, route inspect, usage, логи без тел запросов), а также локальные preview/cancel планов — планы пишутся в ограниченное локальное хранилище, не в upstream |
| `operator` | + неразрушающие изменения, внешние проверки, preview/apply change set после одобрения |
| `admin` | + разрушающие изменения (удаление групп/credentials/proxy/цен, настройки, смена канала) |
| `secret-operator` | + reveal/download credentials, access key и proxy в артефакты |

Эффекты помечаются на каждый вызов: `read`, `local` (учёт планов и артефактов, без
вызова upstream), `upstream_mutation`, `upstream_destructive`, `external_probe` (может
тратить квоту провайдера) и `secret_export` (payload не попадает в контекст модели).

## Модель безопасности

- **Секретов нет в контексте модели.** `AUTH_KEY` не появляется в выводе tools, логах
  и ошибках. Значения credentials, proxy URL с credentials, секреты access key и
  материал OAuth пишутся в файлы `0600` в каталоге `0700` с TTL, лимитами размера и
  контрольными суммами; tools возвращают метаданные и маски. Payload читается только
  локальной командой `artifact get`. Файлы артефактов доступны владельцу на хосте и не
  шифруются при хранении.
- **Никаких скрытых каналов.** Нет shell, доступа к БД, рестартов сервиса, браузерной
  автоматизации и неявных фоновых задач. Каждый сетевой вызов — документированный
  маршрут GPT-Load с меткой эффекта.
- **Многошаговые изменения — это планы.** `change_preview` записывает fingerprint
  ожидаемого состояния и возвращает `plan_id`; `change_apply` отказывается без
  одобрения, записанного на этом хосте (`APPROVAL_REQUIRED`), если не задан
  `policy.allow_unapproved_apply`; отказывается, если цель изменилась
  (`PRECONDITION_FAILED`); и пишет запись в журнал перед каждым шагом. Reconcile
  считает доказательством отсутствия только readback `NOT_FOUND`.
- **Прямые записи ограничены ролью, а не планом.** Одношаговые mutation-tools
  (создание/изменение/удаление группы, credential, proxy, access key или цены)
  выполняются сразу на настроенной роли без шага одобрения, и эти вызовы **не**
  записываются в журнал MCP. Журнал покрывает только одобрение плана, шаги плана и
  reconcile. Если нужно записанное одобрение каждого изменения, используйте change set,
  а не прямые мутации.
- **Разбор конфигурации fails closed.** Неизвестные ключи конфигурации отвергаются,
  опечатка не может тихо отключить защиту, а неизвестная версия upstream блокирует
  записи вместо догадок. Это не делает опубликованную сборку безопасной в целом — см.
  известные дефекты ниже.

**Известные дефекты опубликованного коммита.**

- `change_cancel` помечает план отменённым, но `change_apply` здесь не перепроверяет
  терминальное состояние. Отменённый план всё ещё может быть применён после одобрения.
- Прямая мутация, ответ на которую потерян, возвращает retryable-ошибку, не раскрывая
  стабильный idempotency key. Повтор может создать дубликат записи.
- Проверка исходящих адресов неполная. Публичные hostname не разрешаются перед
  использованием, и покрыты не все формы endpoint Azure OpenAI.

Это дефекты кода, опубликованного в этом коммите. Не рассматривайте отмену плана,
журнал или проверку адресов как полный контроль безопасности в этой сборке.

## Совместимость и статус

| Релиз upstream | Статус | Поведение |
|---|---|---|
| `v2.0.0-rc.67` (с префиксом `v` или без; build metadata после `+` принимается) | `supported` | полная поверхность в пределах настроенной роли |
| любой другой, включая `v2.0.0-rc.68` (текущий последний upstream) | `unknown` | только чтение; записи, внешние проверки и операции с секретами возвращают `UPSTREAM_VERSION_UNVERIFIED` |

Таблица маршрутов, формы DTO и правила идемпотентности фиксируются на релиз; новый
релиз upstream требует повторного аудита и новой записи адаптера. Режима «всегда
последняя версия» и тихого перебора маршрутов нет. Точное покрытие, internal-only
маршруты и честные пробелы — в [docs/compatibility.md](docs/compatibility.md).

Это работающая реализация, а не сертификация production. CI запускает `gofmt`,
`go vet`, `go test ./...`, `go test -race ./...`, сборку, проверку catalog и
gitleaks-сканирование истории при push в `main` и в pull request. Тесты гоняют сервер
против локальной заглушки API репозитория, а stdio-тест запускает собранный бинарник
так, как это сделал бы клиент. Зелёный CI означает, что эти проверки проходят; это не
сертификация клиента и ничего не говорит о реальном развёртывании GPT-Load. **Ни один
сторонний MCP-клиент не сертифицирован** — протокольный тест говорит на чистом
JSON-RPC, а сервер построен на официальном MCP SDK; сервер согласует MCP
`2024-11-05` … `2025-11-25` по stdio.

## Чего сервер не делает

- Нет создания/удаления каналов (зафиксированный релиз отдаёт только
  `GET /api/channels`).
- Нет generic task API, восстановления БД, транзакций между ресурсами и атомарного
  rollback.
- Нет симуляции будущей маршрутизации: `route/inspect` объясняет только текущий снимок.
- Нет полного leaderboard и latency-перцентилей: `/api/usage` отдаёт top-5 плюс
  агрегат `Other`.
- Нет удалённого канала одобрения человеком: одобрение плана локальное (или явно
  делегированное), и оно покрывает только change set — у прямых mutation-tools шага
  одобрения нет.
- Нет импорта всей конфигурации (в зафиксированном релизе такого маршрута нет), нет
  управления systemd/Docker, нет shell.

## Разработка

```bash
make test        # go test ./...
make race        # go test -race ./...
make vet
make build
make catalog     # перегенерировать docs/coverage.md
```

Тесты используют `internal/fakeapi` — локальную заглушку control API GPT-Load с
конвертом rc.67, строгими allowlist параметров, семью Idempotency-Key маршрутами и
инъекцией сбоев (включая timeout-after-commit). Ни один тест не обращается к реальному
GPT-Load или провайдеру.

## Документация, помощь, безопасность, лицензия

- Таблица покрытия: [docs/coverage.md](docs/coverage.md) · архитектура:
  [docs/architecture.md](docs/architecture.md)
- Модель безопасности и остаточные риски: [docs/security.md](docs/security.md) ·
  приватное сообщение об уязвимостях: [SECURITY.md](SECURITY.md)
- Вопросы и баги: [issues](https://github.com/torch817/mcp-gpt-load/issues)
- MIT — [LICENSE](LICENSE); сторонние notices в
  [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) и [LICENSES/](LICENSES/)

**Неофициальный проект.** Не связан с авторами GPT-Load, не поддерживается и не одобрен
ими. Сервер работает с GPT-Load только через публичный HTTP API и не содержит исходного
кода GPT-Load.

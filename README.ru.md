# mcp-gpt-load — MCP-сервер для GPT-Load

**Неофициальный сервер [Model Context Protocol](https://modelcontextprotocol.io) для
самостоятельно размещённого шлюза [GPT-Load](https://github.com/tbphp/gpt-load).** С ним
агент отвечает на рабочие вопросы — какой subscription-аккаунт ближе всего к лимиту,
какие группа и модель создают расход, почему маршрут не разрешается, — и выполняет
ограниченные изменения: показывает план, фиксирует одобрение на хосте, применяет его и
сверяет результат по readback. Операции показа credential, proxy и access key пишут
только в локальные артефакты, поэтому `AUTH_KEY` GPT-Load и сырые секреты не попадают в
контекст модели.

[English](README.md) · Русский

[![CI](https://github.com/torch817/mcp-gpt-load/actions/workflows/ci.yml/badge.svg)](https://github.com/torch817/mcp-gpt-load/actions/workflows/ci.yml)
[![Go 1.25+](https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white)](go.mod)
[![License: MIT](https://img.shields.io/badge/license-MIT-green)](LICENSE)
[![MCP protocol](https://img.shields.io/badge/MCP%20protocol-2024--11--05%20%E2%80%A6%202025--11--25-blue)](docs/compatibility.md)
[![GPT Load MCP on Glama](https://glama.ai/mcp/servers/torch817/mcp-gpt-load/badges/score.svg)](https://glama.ai/mcp/servers/torch817/mcp-gpt-load)
[![status: pre-1.0](https://img.shields.io/badge/status-pre--1.0-orange)](#модель-безопасности)

> **Экспериментальный проект (pre-1.0).** Не production-ready; внешнего аудита
> безопасности и сертификации нет. Известные ограничения: проверка исходящих адресов не
> выполняет DNS-разрешение публичных hostname, поэтому DNS rebinding не предотвращается;
> URL managed proxy может измениться между проверкой и соединением; прямые одношаговые
> мутации журналируются, но шага одобрения у них нет. Выбирайте режим осознанно: `observer` —
> только чтение и аналитика, `operator` — неразрушающие изменения и проверки, `admin` —
> управление шлюзом, включая удаление (110 из 116 tools), `secret-operator` — полная
> поверхность (116, включая шесть secret-scope tools показа, экспорта и OAuth). Сохраняйте
> и approval-гейт MCP-клиента: роль или флаг делегирования задают режим, а не разрешение
> на конкретную живую запись. Подробности — в разделе «Модель безопасности».

> **Поддерживаемый upstream: GPT-Load `v2.0.0-rc.67`, `v2.0.0-rc.68` и `v2.0.0-rc.69`.**
> rc.68 и rc.69 приняты, потому что их control route table байт-в-байт совпадает с rc.67
> (93 записи); отличия control-plane — аддитивные `header_rules.default` и `https` как
> схема outbound-прокси. Любая другая версия, включая `rc.70`, работает только на
> чтение: записи, проверки и операции с секретами возвращают `UPSTREAM_VERSION_UNVERIFIED`.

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

### Загрузка (Linux amd64)

В [релизе v0.1.3](https://github.com/torch817/mcp-gpt-load/releases/tag/v0.1.3) есть
готовый бинарник, README, лицензия и скилл для агента. Проверьте архив до распаковки и
запуска:

```bash
curl -fL -O https://github.com/torch817/mcp-gpt-load/releases/download/v0.1.3/gpt-load-mcp_0.1.3_linux_amd64.tar.gz
curl -fL -O https://github.com/torch817/mcp-gpt-load/releases/download/v0.1.3/SHA256SUMS
sha256sum -c SHA256SUMS
tar -xzf gpt-load-mcp_0.1.3_linux_amd64.tar.gz
./gpt-load-mcp version
# gpt-load-mcp 0.1.3 (verified GPT Load release 2.0.0-rc.67; supported releases: 2.0.0-rc.67, 2.0.0-rc.68, 2.0.0-rc.69)
```

Бинарник статический (`CGO_ENABLED=0`) и не требует runtime-зависимостей. Для других
платформ собирайте из исходников.

### Сборка из исходников

Нужен Go 1.25.4 (версия из `go.mod`).

```bash
git clone https://github.com/torch817/mcp-gpt-load.git
cd mcp-gpt-load
make build VERSION=0.1.3
dist/gpt-load-mcp version
# gpt-load-mcp 0.1.3 (verified GPT Load release 2.0.0-rc.67; supported releases: 2.0.0-rc.67, 2.0.0-rc.68, 2.0.0-rc.69)
```

`make build` собирает статический бинарник в `dist/gpt-load-mcp`; `VERSION` — также
значение по умолчанию в Makefile.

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

Этот пример — осознанно read-only установка. `observer` также является значением по
умолчанию, поэтому пропущенная роль не может менять шлюз. Выберите режим и зафиксируйте
его:

- **Observer / аналитика:** оставьте `policy.role: "observer"`. Чтение, usage, логи и
  route inspect работают; любая запись, внешняя проверка и операция с секретом
  возвращает `ROLE_DENIED`.
- **Полное управление шлюзом:** задайте `policy.role: "admin"`. Доступны 110 из 116
  tools — все не-секретные операции, включая удаление групп, credential, proxy и цен,
  изменение настроек и канала. Шесть secret-scope tools (показ, скачивание, экспорт всех
  и завершение OAuth) намеренно недоступны; для них нужен `secret-operator` — строгий
  superset, который также даёт удаление.
- **Все 116 (операции с секретами):** задайте `policy.role: "secret-operator"` по
  [`examples/config.secret-operator.example.json`](examples/config.secret-operator.example.json).
  Все шесть secret-scope tools становятся доступны; значение по-прежнему попадает только
  в `0600`-артефакт внутри `0700`-корня, а `artifact get` — единственный путь чтения.
  Секретный путь покрыт `tests/stdio` на локальной заглушке API.
- **`operator`** — средний уровень, а не «полный admin»: он добавляет неразрушающие
  изменения и проверки, но не может удалять объекты, менять глобальные настройки
  (`gptload_settings_update`) или канал группы, или удалять access key и цены.
  `gptload_group_settings_update` доступен operator.

При любой роли сохраняйте approval-гейт MCP-клиента. При Hermes `trust: untrusted` и
включённых approvals (`approvals.mode` `smart` или `manual`) tool без `readOnlyHint`
спрашивает пользователя перед каждым вызовом. При `approvals.mode: off`, в YOLO-сессии
или после запомненного Allow для отдельного tool вопроса нет, и тогда роль сервера —
единственный оставшийся гейт. Роль — локальная защита, а не замена согласию
пользователя.

Секция `journal` ограничивает собственное состояние сервера: не более `max_plans`
файлов планов размером до `max_plan_bytes` каждый, append-only журнал до
`max_journal_bytes`, а `evidence_retention_hours` задаёт, сколько времени после
истечения плана хранится файл завершённого плана. При достижении лимита приём
закрывается (fail closed); план, который ещё выполняется или содержит шаг с неизвестным
исходом, не вытесняется. Значения по умолчанию: 128 планов, 262144 байта на план,
8388608 байт журнала и 168 часов.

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
| `safe_change` | «Отключи группу 7 — покажи preview и дождись моего одобрения. Группа останется отключённой до явного включения; планировщика нет». | `gptload_change_preview` → локальный `approve` → `gptload_change_apply` → `gptload_operation_reconcile` |

Отдельного промпта для квот нет намеренно: сам tool и есть ответ. Спросите «какие
subscription-аккаунты ближе всего к лимиту 5h или 7d и какова расчётная
reference-стоимость?» — агент должен вызвать `gptload_subscription_quota`;
`gptload_subscription_accounts` — это виджет главной страницы на четыре аккаунта, и он
сам сообщает об этом в `completeness` и `warnings`.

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

Булево `confirmed=true` или токен, повторённый моделью, не являются одобрением.
Одобрение — это локальное CLI-действие на хосте, которому принадлежит журнал, либо явное
делегирование через `policy.allow_unapproved_apply` для headless-автоматизации. Такое
делегирование убирает только CLI-шаг для change set; approval-гейт клиента существует
отдельно и продолжает действовать там, где в хосте включены approvals — например,
Hermes `trust: untrusted` при `approvals.mode` `smart`/`manual` спрашивает перед
`gptload_change_apply`, а `approvals.mode: off` или YOLO вопрос пропускают.

## Что покрывает

116 типизированных tools над 93 записями control-маршрутов зафиксированного релиза плюс
маршрут process health. Это 115 прежних имён плюс аддитивный инвентарь
`gptload_subscription_quota`: информация о сервере и инстансе, группы, каналы,
обнаружение моделей, клиентский каталог и профили, цены моделей, proxy, credentials и
staged OAuth, access key, глобальные настройки и redaction, логи запросов, аналитика
usage, артефакты, change set, а также проверки clone/migration/drift.

**Две формы результата, а не одна.** 85 из 116 tools возвращают стандартный конверт:
`instance_id`, `operation`, `observed_at`, `provenance`, `effect`, `upstream_version`,
`data`, а также поля pagination, completeness, readback и warnings, когда они
применимы. Остальные 31 tool возвращают результат под конкретную задачу (28 различных
схем): change set, health и диагностика, отчёты usage, интроспекция, маршрутизация,
артефакты и локальный журнал, diff/export/preview конфигурации. Именно в этих
семействах одно поле `data` потеряло бы ответ: preview изменения возвращает `plan_id`,
`approval_state`, `steps` и `reversible`; диагностика возвращает `facts` и
`hypotheses`. Клиент не должен предполагать один конверт для всех tools.

Размер discovery-кадра ограничен: сумма per-tool JSON в `tools/list` — 277 947 байт
(около 271 KiB) вместо 993 159 байт; основное сокращение дало удаление никогда не
заполнявшегося поля `Envelope.report` из 84 output-схем. Поле удалено, а
`usage_report.report` остаётся required и заполняется. У каждого tool по-прежнему есть
output schema, 115 прежних имён не изменились, а аддитивный tool учтён отдельно.
Бюджетный тест падает, если общий размер превышает 300 KB, любая из 85 envelope-схем —
3 000 байт, или схема usage — 10 000 байт.

Бизнес-ошибки уровня обработчика — это MCP tool errors (`isError: true`) со стабильным
кодом, например `ROLE_DENIED`, `UPSTREAM_VERSION_UNVERIFIED`, `APPROVAL_REQUIRED` или
`PRECONDITION_FAILED`. Нарушения схемы аргументов отклоняются до обработчика и
возвращаются как plain-text `isError` без стабильного кода, поэтому не стоит
использовать их для ветвления логики.

Роли действуют внутри этого сервера, а не в GPT-Load. У самого GPT-Load два
control-principal: `AUTH_KEY` — полный admin на всех control-маршрутах, и access key —
**только GET на семи self-scoped control-маршрутах** (`/api/auth/session`, `/api/home`,
`/api/home/statistics`, `/api/models`, `/api/usage`, `/api/logs`,
`/api/logs/:request_id`), а также **data-plane credential для inference**, который
тратит квоту и пишет usage-логи. Этот сервер принимает только `auth_key_env` /
`auth_key_file` и всегда отправляет `AUTH_KEY`; типа credential для access key у него
нет. Поэтому `observer` — локальная защита, а не upstream least privilege: observer-
установка всё равно предъявляет upstream admin-ключ и не позволяет связать действие с
MCP-актором.

| Роль | Что может |
|---|---|
| `observer` | чтение (GET-операции, route inspect, usage, логи без тел запросов), а также локальные preview/cancel планов — планы пишутся в ограниченное локальное хранилище, не в upstream |
| `operator` | + неразрушающие изменения, внешние проверки, preview/apply change set после одобрения |
| `admin` | + разрушающие изменения (удаление групп/credentials/proxy/цен, настройки, смена канала) |
| `secret-operator` | + reveal/download credentials, access key и proxy в артефакты |

Список tools **не** фильтруется по роли: сервер объявляет все 116 tools при любой роли
и блокирует сам вызов. При `admin` доступны 110; шесть всё ещё отклоняются:
`proxy_reveal`, `access_key_reveal`, `credential_reveal`, `credential_export`,
`credentials_export_all` и `stage_oauth_complete`. `secret-operator` — строгий
superset, а не аддитивный режим «admin плюс секреты». Сам `gptload_log_get` доступен при
любой роли, но тело запроса дополнительно требует `secret-operator`. При этом admin всё
равно может создавать и ротировать access key: одноразовый секрет попадает в артефакт
`0600`, модель видит только маску, но эффект вызова — `secret_export`, и артефакт
доступен локальному оператору.

Эффекты помечаются на каждый вызов: `read`, `local` (учёт планов и артефактов, без
вызова upstream), `upstream_mutation`, `upstream_destructive`, `external_probe` (может
тратить квоту провайдера) и `secret_export` (payload не попадает в контекст модели).

### Квоты подписок и расчётная стоимость

`gptload_subscription_accounts` — это **виджет главной страницы** GPT Load, а не
инвентарь аккаунтов: upstream ограничивает его четырьмя subscription-аккаунтами, у
которых был хотя бы один успешный запрос за последние 24 часа, с дедупликацией по
идентичности credential. Теперь результат честно помечен `partial`/`truncated`, содержит
`home_view_limit: 4` и `selection_window_seconds: 86400`, предупреждает, что короткий или
пустой список — не инвентарь, и указывает на полный tool. E-mail аккаунта, proxy и
остальной account payload удалены; остаются id, маски, статусы, окна квот и счётчики
reset credit.

`gptload_subscription_quota` — полный read-only путь:

1. `GET /api/groups?connection_type=subscription` до `total_pages`, с учётом
   возвращённого `page_size` (локальный `limits.max_page_size: 50` уменьшает запрос, но
   не обрезает инвентарь молча);
2. `GET /api/groups/:id/credentials?page_size=…` по всем страницам каждой
   subscription-группы (rc.67 принимает только 20/50/100; локальный лимит между
   значениями понижается до допустимого, ниже 20 — отклоняется локально);
3. по одному `GET /api/groups/:id/credentials/:credential_id` на credential, потому что
   только detail-маршрут заполняет `observed_usage.estimated_reference_cost_nano_usd`;
4. одна запись на `credential_id` (id записи, который возвращает collection-маршрут;
   это единственная доказанная идентичность), оба членства сохраняются, если один id
   встречается в двух группах, самое свежее наблюдение на окно, затем свёртка по
   записям credential.

Гарантии payload:

- **Идентичность — `credential_id`, а не display-маска.** Маршруты чтения отдают id
  записи credential (глобальный первичный ключ таблицы credentials) и сокращённую
  display-маску. Разные записи могут иметь одну маску, поэтому равные маски никогда не
  объединяются. Если две записи делят маску, `identity_ambiguity` равен `true`, обе
  остаются в `accounts`, `same_display_as_credential_ids` называет пару, а возможное
  число различных upstream-аккаунтов ограничено
  (`distinct_accounts_lower_bound`..`upper_bound`); публикуемое число — это
  `credential_records`, точное число различных аккаунтов не заявляется. Запись без
  `credential_id` остаётся отдельной и попадает в `unverified_identity_records`, из-за
  чего `distinct_record_count_exact: false`. Маршруты не отдают upstream-account
  fingerprint, поэтому инструмент его не выдумывает. `inventory.complete` по-прежнему
  означает, что прочитаны все страницы; `partial` конверта также становится true при
  неоднозначной идентичности или записи без id, потому что агрегат аккаунтов тогда
  ограничен, а не точен.
- **Идентичность окна — `window_seconds`.** rc.67 выводит `label_key` из имени поля в
  ответе, поэтому окно на 604800 секунд может прийти как `id: "primary",
  label_key: "session"`; `is_primary` означает «самое нагруженное окно», а не
  «пятичасовое». Upstream-идентификаторы сохраняются для аудита, `window_kind` равен
  `5h`, `7d`, `custom` или `unknown` по длительности, а
  `label_conflicts_with_seconds` фиксирует противоречие.
- **Отсутствие — не ноль.** Нет `window_seconds`, `used`, `remaining` или стоимости —
  остаётся `null`; настоящий ноль остаётся `0`. Reset credits равны `null` без
  наблюдения, а расхождение между двумя членствами одного аккаунта отдаётся как
  неизвестное.
- **Полнота доказывается, а не предполагается.** Считается каждая страница; сбой
  страницы, `total_items`, не совпавший с собранным количеством, лимит
  `max_credentials` или непрочитанная группа помечают инвентарь неполным и называют
  причину. Сбой detail-чтения оставляет процентный инвентарь полным, но помечает
  покрытие стоимости неполным. На `max_credentials` остаток текущей группы не выдаётся
  за общий итог: `omitted_credentials` равен `null`,
  `omitted_credentials_complete` равен `false`, `omitted_credentials_lower_bound` —
  известный остаток, а `unread_groups` называет непрочитанные группы. Лишняя страница
  сверх лимита не запрашивается только ради их размера.
- **Проценты — это процентные пункты.** Свёртка по окну суммирует `used_percent` по
  записям credential и отдаёт `coverage_ratio`; она не переводит это в токены и не
  утверждает, что у всех аккаунтов одинаковая ёмкость.
- **Стоимость — по окнам и не счёт.** `estimated_reference_cost_nano_usd` — целое
  значение в nano-USD, которое GPT Load считает по таблице цен для usage за полные часы
  окна, вместе с `data_complete`, `usage_complete` и `pricing_complete`. Окна 5h и 7d
  покрывают один и тот же трафик, поэтому строки раздельные и их нельзя складывать.
  `billed_api_cost` содержит `not_derived`: квота подписки не выставляется как счёт, а
  оценки `/api/usage` используют ту же таблицу цен, а не инвойс. Сумма по окну — по
  записям credential (`aggregation_basis: credential_records`). Полнота и точность
  разделены: `estimated_cost.complete` означает, что прочитан весь запрошенный инвентарь
  и все нужные detail-запросы удались (`scope_complete`, `detail_complete` и
  `partial_reasons`), а `record_sum_exact` строки говорит только об арифметике по
  прочитанным записям. `exact` строки — это точность числа различных аккаунтов для всего
  инвентаря: усечённый инвентарь, неудавшаяся страница, неудавшийся detail-запрос
  (`lower_bound`), коллизия масок (`identity_ambiguity` с
  `distinct_account_lower_bound_nano_usd`) или запись без id (`identity_unverified`, без
  числовой границы) дают `exact: false`, не отбрасывая нативную сумму по записям.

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
- **Многошаговые изменения — это планы, а не транзакции.** `change_preview` записывает
  fingerprint ожидаемого состояния для читаемых целей и возвращает `plan_id`;
  `change_apply` отказывается без одобрения, записанного на этом хосте
  (`APPROVAL_REQUIRED`), если не задан `policy.allow_unapproved_apply`, и пишет запись в
  журнал перед каждым шагом. Эта настройка — явное делегирование: она убирает только
  дополнительный шаг `gpt-load-mcp approve <plan-id>` вне чата и не отключает
  approval-гейт самого MCP-клиента. Отмена терминальна, и план может быть захвачен только одним
  apply. Перед выполнением шага apply повторно читает читаемую цель и отказывает с
  `PRECONDITION_FAILED`, если записанный при preview fingerprint больше не совпадает;
  неудачное чтение перед записью даёт `PRECONDITION_READ_FAILED` /
  `PRECONDITION_UNAVAILABLE`, и шаг не отправляется, поэтому изменение, сделанное после
  preview, не перезаписывается молча. Это чтение-затем-запись, а не атомарный CAS:
  параллельная правка всё ещё может попасть между проверкой и записью. У шага создания
  нет прежнего объекта, поэтому нет и fingerprint. Reconcile сообщает, что показало
  чтение; отсутствие доказывает только чтение `NOT_FOUND`.
- **Каждая попытка мутации пишется в журнал.** Одношаговые mutation-tools
  (создание/изменение/удаление группы, credential, proxy, access key или цены)
  выполняются сразу на настроенной роли без плана и без серверного шага одобрения.
  Общая граница `invoke` после всех локальных проверок и непосредственно перед отправкой
  добавляет durable `intent` (fsync), затем ровно одну терминальную фазу: `applied`,
  `failed` при определённом отказе или `unknown` с `may_have_applied` при потерянном /
  неоднозначном ответе. Если intent записать нельзя, запрос не отправляется; если нельзя
  записать терминальную фазу, вызов возвращает `OUTCOME_UNKNOWN`, никогда не success.
  Чтения и readback после мутации не журналируются. Mutation id возвращается в
  `meta.mutation_id` или в details ошибки; `gptload_operation_get` и
  `gptload_operation_reconcile` принимают его, reconcile только читает и может добавить
  evidence-запись `mutation.reconcile`, не повторяя операцию. Журнал хранит только ids,
  коды, хеши, artifact id/hash и имена/sha256 multipart-файлов — без тел, заголовков,
  секретов и upstream-сообщений. Корреляция шагов плана идёт через ту же границу, поэтому
  шаг логируется ровно один раз на фазу. «Без шага одобрения» относится только к
  серверу: пока в хосте включены approvals, гейт MCP-клиента действует, и при Hermes
  `trust: untrusted` с `approvals.mode` `smart`/`manual` пользователь подтверждает
  вызов до того, как он дойдёт до сервера. Если нужно записанное одобрение каждого
  изменения, используйте change set, а не прямые мутации.
- **Разбор конфигурации fails closed.** Неизвестные ключи конфигурации отвергаются,
  опечатка не может тихо отключить защиту, а неизвестная версия upstream блокирует
  записи вместо догадок. Это не делает эту сборку безопасной в целом — см.
  известные ограничения ниже.

**Известные ограничения.**

- Проверка исходящих адресов работает по литералам и является чтением-перед-записью, а не
  гарантией. Публичные hostname не разрешаются перед использованием, поэтому имя может
  разрешиться в metadata- или private-адрес в момент соединения (DNS rebinding), и
  политика этого не увидит. Managed proxy (`proxy_id`) или изменение каталога proxy в
  обход сервера может изменить эффективный URL между чтением каталога при проверке и
  соединением. Оба случая остаются открытыми.
- Прямые одношаговые мутации по-прежнему без шага одобрения, но журналируются: intent
  до отправки и одна терминальная фаза с возвращённым mutation id. Если журнал не может
  записать intent, отправка блокируется; сбой терминальной записи возвращается как
  unknown. Журнал — не одобрение и не транзакция.
- Применение плана захватывается один раз на журнал, но файл плана, скопированный на
  другой хост, выходит за рамки этого захвата; у шагов `group_create` к тому же нет
  fingerprint ожидаемого состояния, потому что нет прежнего объекта для сравнения.
  Считайте восстановленное или скопированное хранилище планов новым намерением и делайте
  preview заново.

Не рассматривайте проверку адресов, вердикт reconcile или локальный журнал как полный
контроль безопасности в этой сборке.

## Совместимость и статус

| Релиз upstream | Статус | Поведение |
|---|---|---|
| `v2.0.0-rc.67` (с префиксом `v` или без; build metadata после `+` принимается) | `supported` | полная поверхность в пределах настроенной роли |
| `v2.0.0-rc.68` (то же правило `+`) | `supported` | полная поверхность; принят по audit-записи: control route table байт-в-байт совпадает с rc.67 (93 маршрута), `header_rules.default` аддитивен |
| `v2.0.0-rc.69` (то же правило `+`) | `supported` | полная поверхность; та же таблица (93 маршрута, ни одного изменённого non-test файла в `internal/control/`) плюс `https` как схема outbound-прокси |
| любой другой, включая `v2.0.0-rc.70`, `v2.0.0-rc.69x` и `v2.0.0-rc.69.1` | `unknown` | только чтение; записи, внешние проверки и операции с секретами возвращают `UPSTREAM_VERSION_UNVERIFIED` |

Таблица маршрутов, формы DTO и правила идемпотентности фиксируются на релиз; новый
релиз upstream требует повторного аудита и новой записи в `compat.SupportedReleases`.
Режима «всегда последняя версия», wildcard и тихого перебора маршрутов нет. Точное
покрытие, internal-only маршруты и честные пробелы — в
[docs/compatibility.md](docs/compatibility.md); воспроизводимая процедура аудита — в
[docs/compatibility-runbook.md](docs/compatibility-runbook.md).

Код поддерживает полную поверхность из 116 tools под `secret-operator`, а `tests/stdio`
прогоняет все шесть secret-операций и доступность OAuth только на локальной заглушке API.
Этот репозиторий не меняет роль на хосте; примеры конфигурации — отправная точка.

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
make build VERSION=0.1.3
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
- Скилл для агента: [skills/gpt-load-mcp/SKILL.md](skills/gpt-load-mcp/SKILL.md) —
  универсальные инструкции по чтению и plan-first изменениям; скопируйте каталог в папку
  skills вашего MCP-клиента, чтобы загрузить его
- Вопросы и баги: [issues](https://github.com/torch817/mcp-gpt-load/issues)
- MIT — [LICENSE](LICENSE); сторонние notices в
  [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) и [LICENSES/](LICENSES/)

**Неофициальный проект.** Не связан с авторами GPT-Load, не поддерживается и не одобрен
ими. Сервер работает с GPT-Load только через публичный HTTP API и не содержит исходного
кода GPT-Load.

# SPEC-02 — Архитектура интеграции (Telegram-рассылки)

Этап 3 из 6. Код не писался, существующие файлы не менялись.

## 0. Принятые решения (итог Этапов 1–2)

| Вопрос | Решение |
|---|---|
| Где код | Новый пакет `internal/broadcast` и отдельные файлы веб-слоя; точки подключения в существующем коде минимальны (раздел 9) |
| Рестарт | Один контролируемый рестарт `attendance.service` допустим: БД и сессии сохраняются |
| Учащиеся / Выбывшие | `NOT archived` / `archived`; «Все» = оба; всегда только с привязанным Telegram |
| Права | **admin**: создаёт, отменяет, повторяет, удаляет. **teacher**: только смотрит (список, прогресс, результаты). Без новых ролей |
| Журнал | Запись в существующий `audit_log` на каждое действие |
| Логи 24 ч | Таблица `broadcast_attempts` с очисткой по TTL 24 ч (не файлы) |
| После удаления | `broadcast_delivered` хранит «кто уже получил» для живых цепочек |
| Разметка | `**жирный**`, `*курсив*`, `__подчёркнутый__`, `~~зачёркнутый~~`, `` `моно` ``, `[текст](url)`, `- пункт` |
| Повторы | Одна активная рассылка на цепочку |
| Документация | Основные README и runbook не трогаем; всё — в `docs/telegram-broadcasts/` |

## 1. Выбор: встроенный модуль, не отдельный сервис

Рассмотрено два варианта.

| | Встроенный модуль (выбран) | Отдельный процесс/сервис |
|---|---|---|
| Админка | В общем `layout.html`, единая авторизация и CSRF | Свой порт и дубль авторизации (читать `staff_sessions`), вне вкладок |
| Токен бота | Уже доступен процессу | Нужен свой `LoadCredential`, второй юнит |
| Лимит Telegram | Один процесс, один лимитер | Два процесса, лимиты не координируются |
| Рестарт | Один, принят | Всё равно нужен, если UI в панели |
| Сопровождение | Один бинарник, один юнит | Два бинарника/юнита, миграции из двух процессов |

Отдельный сервис усложняет проект и не убирает рестарт. Встраиваем, но изолируем: пакет `broadcast` не импортирует `web`, `core`, `hours` и не меняет их поведение; отключается настройкой без пересборки (раздел 8).

## 2. Границы модулей

```text
internal/broadcast/        новое
  schema.go                SQL миграции 4 (строка-константа)
  audience.go              выборка аудитории и её хэш
  markup.go                Markdown -> Telegram HTML, проверка URL, длина
  store.go                 создание, отмена, удаление, повтор, чтение (без HTTP)
  worker.go                очередь, лимитер, повторы, восстановление, TTL логов
  limiter.go               токен-бакет и глобальная пауза
  classify.go              ошибка Telegram -> категория
  *_test.go

internal/bot/api_html.go   новое: (*API).SendHTML, с точной классификацией сетевых ошибок
internal/web/broadcasts.go новое: обработчики
internal/web/templates/broadcasts*.html   новые: список, форма, предпросмотр, карточка
internal/i18n/broadcast.go новое: ключи en+ru, добавляются в общую карту через init()
```

Поток зависимостей: `web → broadcast → store`, `broadcast → bot` (только интерфейс `Sender`). `bot` о рассылках ничего не знает.

## 3. Интеграция с существующей системой

Все точки подключения (подробно в разделе 9):

1. `store.go`: **одна строка** в массиве `migrations` — ссылка на `broadcast.Schema` (строка-константа лежит в новом файле пакета `store`, чтобы не было цикла импорта: `internal/store/schema_broadcast.go`).
2. `app.go`: создаётся `broadcast.Service` (если бот включён) и запускается `go svc.Run(ctx)` рядом с `a.Bot.Run`.
3. `server.go`: поле `Broadcast *broadcast.Service` и регистрация маршрутов `/admin/broadcasts*`.
4. `layout.html`: ссылка на вкладку.
5. Остальное — только новые файлы.

Что не трогаем: `core/*` (включая `engine.go`, `checkin.go`, `enroll.go`), `token/`, `web/auth.go`, `web/pc.go`, `platform/client.go`, `agent/`, `bot.Telegram` и `bot.SendMessage`, события `events`, `replay`.

`events` и `replay`: рассылки не посещаемость, в `events` не пишутся (прецедент — таблица `points`). `TestReplayReproducesState` не затрагивается.

## 4. Схема данных (миграция 4, только `CREATE`)

```sql
CREATE TABLE broadcasts (
  id               INTEGER PRIMARY KEY,
  created_at       INTEGER NOT NULL,          -- серверное время, мс
  created_by       TEXT    NOT NULL,          -- логин admin
  format           TEXT    NOT NULL CHECK (format IN ('plain','markdown')),
  text_src         TEXT    NOT NULL,          -- как набрал админ
  text_html        TEXT    NOT NULL,          -- результат конвертера (что уйдёт в Telegram)
  audience_kind    TEXT    NOT NULL CHECK (audience_kind IN ('student','group','all','active','left')),
  audience_arg     TEXT    NOT NULL DEFAULT '',  -- id студента или имя группы
  status           TEXT    NOT NULL CHECK (status IN ('queued','sending','cancelling','cancelled','sent','partial')),
  cancel_requested INTEGER NOT NULL DEFAULT 0,
  confirm_key      TEXT    NOT NULL UNIQUE,   -- защита от двойного подтверждения
  parent_id        INTEGER REFERENCES broadcasts(id) ON DELETE SET NULL,
  root_id          INTEGER NOT NULL,          -- цепочка повторов; без FK
  total            INTEGER NOT NULL,
  started_at       INTEGER,
  finished_at      INTEGER,
  stop_reason      TEXT    NOT NULL DEFAULT ''  -- например 'markup_error'
);
CREATE INDEX broadcasts_created ON broadcasts(created_at);
CREATE INDEX broadcasts_status  ON broadcasts(status);
CREATE INDEX broadcasts_root    ON broadcasts(root_id);

CREATE TABLE broadcast_recipients (
  broadcast_id    INTEGER NOT NULL REFERENCES broadcasts(id) ON DELETE CASCADE,
  student_id      INTEGER NOT NULL REFERENCES students(id),
  chat_id         INTEGER NOT NULL,           -- снимок tg_user_id на момент постановки
  seq             INTEGER NOT NULL,           -- порядок внутри рассылки
  status          TEXT    NOT NULL CHECK (status IN ('queued','sending','sent','failed','unknown','cancelled')),
  attempts        INTEGER NOT NULL DEFAULT 0,
  next_attempt_at INTEGER NOT NULL DEFAULT 0,
  reason          TEXT    NOT NULL DEFAULT '', -- ключ i18n: blocked, chat_gone, markup, telegram_down, unknown_result ...
  updated_at      INTEGER NOT NULL,
  PRIMARY KEY (broadcast_id, student_id)
);
CREATE INDEX broadcast_recipients_queue ON broadcast_recipients(status, next_attempt_at);

-- Технический журнал с TTL 24 ч (замена файловых логов).
CREATE TABLE broadcast_attempts (
  id           INTEGER PRIMARY KEY,
  at           INTEGER NOT NULL,
  broadcast_id INTEGER NOT NULL,              -- без FK: переживает удаление рассылки до TTL
  student_id   INTEGER NOT NULL,
  attempt      INTEGER NOT NULL,
  outcome      TEXT    NOT NULL,              -- sent, retry, failed, unknown
  code         INTEGER NOT NULL DEFAULT 0,    -- код Telegram/HTTP
  detail       TEXT    NOT NULL DEFAULT ''    -- описание ошибки без URL и токена
);
CREATE INDEX broadcast_attempts_at ON broadcast_attempts(at);

-- Кто уже получил (по цепочке). Пишется в той же транзакции, что и статус 'sent'.
CREATE TABLE broadcast_delivered (
  root_id    INTEGER NOT NULL,
  student_id INTEGER NOT NULL,
  PRIMARY KEY (root_id, student_id)
);
```

Правила целостности:

* `chat_id` берётся снимком при постановке в очередь; перед отправкой привязка не перепроверяется (требование 3.2). Если Telegram отвечает ошибкой — ошибка фиксируется.
* Удаление рассылки: в одной транзакции удалить её (получатели уходят каскадом, у дочерних `parent_id` → NULL); затем, если в `broadcasts` не осталось ни одной с таким `root_id`, удалить `broadcast_delivered` этой цепочки.
* Массовое удаление: все **неактивные** рассылки, затем осиротевшие `broadcast_delivered`.
* Никакой текст или имя студента не пишутся в `broadcast_attempts`.
* Миграция чисто аддитивная; старые таблицы не изменяются. Откат бинарника на `attendance.prev` безопасен: он не знает про версию 4 и просто пропускает цикл миграций.

Настройки в существующей таблице `settings`: `broadcast_enabled` (по умолчанию `0`), `broadcast_rate` (по умолчанию `25`). Новых ключей `attendance.conf` нет (в конфиге неизвестные ключи — ошибка, поэтому его не расширяем).

## 5. Статусы

Рассылка: `queued` Ожидает отправки · `sending` Отправляется · `cancelling` Отменяется · `cancelled` Отменена · `sent` Отправлена · `partial` Завершена с ошибками.
Получатель: `queued`, `sending`, `sent`, `failed`, `unknown`, `cancelled`.

Завершение рассылки: когда не осталось получателей в `queued`/`sending`. Если все `sent` — `sent`; иначе `partial` (есть `failed` или `unknown`); если была отмена — `cancelled`.

```mermaid
stateDiagram-v2
    [*] --> queued: подтверждение
    queued --> sending: воркер взял первого получателя
    queued --> cancelling: отмена (admin)
    sending --> cancelling: отмена (admin)
    sending --> sent: все получатели sent
    sending --> partial: есть failed или unknown
    cancelling --> cancelled: воркер дошёл до флага
    sent --> [*]
    partial --> [*]
    cancelled --> [*]
```

Из `partial` и `cancelled` можно создать **новую** рассылку-повтор (не меняя исходную). `queued` без получателей (все уже получили) не создаётся.

## 6. Потоки

### 6.1. Общая архитектура

```mermaid
flowchart LR
  subgraph proc[процесс attendance serve]
    web[web: /admin/broadcasts*] --> svc[broadcast.Service]
    svc --> db[(SQLite)]
    wrk[broadcast.Worker] --> db
    wrk --> lim[лимитер 25/с + пауза 429]
    lim --> api[bot.API.SendHTML]
    bot[существующий бот: getUpdates, ответы] --> db
  end
  adm[admin/teacher в браузере] -->|htmx, раз в 2 с| web
  api --> tg[(Telegram Bot API)]
  bot --> tg
```

### 6.2. Создание рассылки (двухшаговое, с защитой от двойного подтверждения)

```mermaid
sequenceDiagram
  participant A as Admin
  participant W as web
  participant S as broadcast.Service
  participant D as SQLite
  A->>W: POST /preview (текст, формат, аудитория)
  W->>S: Render(text) и Audience(kind,arg)
  S-->>W: HTML, ошибки разметки/URL, список id, хэш, число
  alt ошибка разметки или URL
    W-->>A: форма с ошибкой, отправка заблокирована
  else
    W-->>A: предпросмотр, число, hidden: текст, аудитория, хэш, confirm_key
  end
  A->>W: POST /confirm (те же поля)
  W->>S: Create(...)
  S->>D: BEGIN IMMEDIATE
  S->>D: есть confirm_key? да, вернуть существующую
  S->>D: заново выбрать аудиторию, сравнить хэш
  alt хэш изменился
    S-->>W: ErrAudienceChanged
    W-->>A: новый предпросмотр с новым числом, нужно подтвердить заново
  else
    S->>D: INSERT broadcasts, recipients (chat_id), audit_log
    S->>D: COMMIT
    S-->>W: id
    W-->>A: redirect на карточку (прогресс)
  end
```

Двойной клик и повтор POST: второй запрос находит `confirm_key` и возвращает ту же рассылку. Дополнительно `admin.js` блокирует кнопку при отправке формы.

### 6.3. Отправка (воркер)

Один воркер, одна горутина. Ожидание: сигнал о новой рассылке или тикер 1 с.

```mermaid
flowchart TD
  start([цикл воркера]) --> en{broadcast_enabled = 1?}
  en -- нет --> idle[пауза 1 с] --> start
  en -- да --> pause{активна глобальная пауза 429?}
  pause -- да --> idle
  pause -- нет --> claim[tx: найти старейшую рассылку и первого получателя queued с next_attempt_at <= now]
  claim --> any{нашёл?}
  any -- нет --> fin[завершить рассылки без получателей в очереди] --> idle
  any -- да --> cr{cancel_requested?}
  cr -- да --> canc[получатели queued -> cancelled, рассылка -> cancelled] --> start
  cr -- нет --> mark[получатель -> sending, attempts+1, в той же tx] --> wait[лимитер: ждать токен]
  wait --> send[SendHTML вне транзакции]
  send --> res[classify]
  res --> rec[tx: статус получателя, строка в broadcast_attempts, при sent: broadcast_delivered]
  rec --> start
```

Принципы:

* HTTP-вызов выполняется **вне** транзакции; транзакции короткие.
* Порядок FIFO: `ORDER BY broadcasts.id, recipients.seq`. Получатель с будущим `next_attempt_at` пропускается, воркер идёт к следующему; ожидание повтора не блокирует остальных и не блокирует другие рассылки.
* Ошибка получателя никогда не останавливает воркер.
* Лимитер: токен-бакет `broadcast_rate` (по умолчанию 25/с, burst 5). Значение читается из `settings` раз в секунду, можно менять без рестарта.
* `broadcast_enabled = 0`: воркер ничего не отправляет, данные сохраняются (это рычаг отката без рестарта).

### 6.4. Обработка ошибок

```mermaid
flowchart TD
  r[ответ SendHTML] --> ok{ok?}
  ok -- да --> sent[sent, broadcast_delivered]
  ok -- нет --> k{что пришло}
  k -- 429 retry_after --> p[глобальная пауза retry_after+1 с; получатель назад в queued, попытка не считается]
  k -- 403 бот заблокирован / деактивирован --> f1[failed: blocked, без повтора]
  k -- 400 чат не найден --> f2[failed: chat_gone]
  k -- 400 разбор разметки --> f3[failed: markup; остановить рассылку, остальные failed: markup, stop_reason=markup_error]
  k -- 5xx --> t{attempts < 4?}
  k -- отказ соединения / DNS до отправки --> t
  t -- да --> bo[queued, next_attempt_at = now + 2/5/15 с]
  t -- нет --> f4[failed: telegram_down]
  k -- таймаут, обрыв после отправки, нечитаемый ответ --> u[unknown: без автоповтора]
  k -- прочий 4xx --> f5[failed: rejected]
```

«До 3 автоматических повторов» = до 4 попыток на получателя. Строка `broadcast_attempts` пишется на каждую попытку. Краткая причина на экране — ключ i18n (en/ru); технические подробности (код, описание) только в `broadcast_attempts` (TTL 24 ч) и в `slog` без токена и без персональных данных.

### 6.5. Повторная отправка

```mermaid
sequenceDiagram
  participant A as Admin
  participant W as web
  participant S as Service
  participant D as SQLite
  A->>W: Повторить (из карточки partial/cancelled), можно изменить текст и аудиторию
  W->>S: PlanRetry(parent, text?, audience?)
  S->>D: есть активная рассылка в цепочке root_id?
  alt есть
    S-->>W: отказ: повтор уже в работе
  else
    S->>D: аудитория минус broadcast_delivered(root_id)
    S-->>W: число, разбивка (failed, unknown, cancelled, новые), предпросмотр
    W-->>A: подтверждение, для unknown предупреждение «мог уже получить»
    A->>W: подтвердить (confirm_key)
    W->>S: Create(parent, ...), как в 6.2, BEGIN IMMEDIATE, хэш, UNIQUE
  end
```

Состав повтора: все получатели исходной аудитории (или новой, если её изменили) **минус** `broadcast_delivered(root_id)`. Новые студенты добавляются естественно. Постоянно недоставимые (`blocked`) включаются тоже, но в подтверждении показываются отдельной строкой.

### 6.6. Отмена

```mermaid
sequenceDiagram
  participant A as Admin
  participant W as web
  participant D as SQLite
  participant K as Worker
  A->>W: POST /{id}/cancel
  W->>D: status queued/sending -> cancelling (или сразу cancelled, если ни один получатель не sending), cancel_requested=1, audit_log
  K->>D: следующий claim видит cancel_requested
  K->>D: queued получатели -> cancelled, рассылка -> cancelled
  Note over K: получатель в состоянии sending (в полёте) доводится до итога; максимум одно сообщение
```

Отмена идемпотентна. Позиция в очереди пересчитывается из состояния БД.

### 6.7. Восстановление после сбоя или рестарта

```mermaid
flowchart TD
  s([старт Service.Run]) --> q1[UPDATE recipients SET status=unknown, reason=unknown_result WHERE status=sending]
  q1 --> q2[записать строки в broadcast_attempts, outcome=unknown]
  q2 --> q3[рассылки cancelling без sending продолжить отмену]
  q3 --> loop[цикл воркера 6.3]
```

Получатели `queued` продолжают отправку; уже `sent` не трогаются; `unknown` не повторяются автоматически.

## 7. Markdown и предпросмотр

* `format = markdown` или `plain`. Для `plain` весь текст экранируется как есть.
* Конвертер `markup.Render(src) (html string, visibleLen int, err error)`: токенизатор для `** * __ ~~ ` [ ]( )`, `- ` в начале строки, `\` экранирует служебный символ. Всё прочее экранируется (`& < >`). Выход содержит только `<b> <i> <u> <s> <code> <a href>`.
* Ошибка (незакрытая или перекрёстная пометка, пустая ссылка, плохой URL, > 4096) возвращается с позицией; кнопка «Отправить» не отображается.
* Длина считается по видимому тексту после разбора в единицах UTF-16 (как Telegram, с запасом).
* URL: только `http`/`https`, непустой хост, без пробелов и управляющих символов, ≤ 2048 символов.
* Предпросмотр рендерится на сервере **тем же** `text_html`, который затем отправляется; в шаблон он попадает через whitelist-санитайзер (не `template.HTML` напрямую), CSP не нарушается (никаких inline-стилей: предпросмотр оформляется классами в `dash.css`).
* Списки отправляются как строки `• пункт` (Telegram не имеет разметки списков).

## 8. Отключение и откат (кратко; подробно — SPEC-03)

| Что | Как |
|---|---|
| Остановить отправку без рестарта | `broadcast_enabled = 0` (переключатель на странице admin) |
| Скрыть функцию | убрать вкладку = откат бинарника на `attendance.prev` и рестарт |
| Данные | таблицы остаются; бэкап ночной |
| Незавершённые рассылки при откате | остаются `queued`/`sending` в БД; старый бинарник их не трогает; при возврате на новую версию продолжаются, `sending` → `unknown` |

## 9. Изменения существующих файлов (полный список)

| Файл | Изменение | Размер |
|---|---|---|
| `internal/store/store.go` | в `migrations` добавить элемент `schemaBroadcast` | 1 строка |
| `internal/store/schema_broadcast.go` | новый файл с константой SQL | новый |
| `internal/app/app.go` | создать `broadcast.Service`, `go svc.Run(ctx)` | ~6 строк |
| `internal/web/server.go` | поле `Broadcast`, регистрация маршрутов | ~16 строк |
| `internal/web/templates/layout.html` | ссылка на вкладку, подключение `broadcast.js` не нужно | 1 строка |
| `internal/web/static/dash.css` | классы предпросмотра и статусов | небольшой блок |
| `internal/i18n/*` | новый файл `broadcast.go` с ключами (init добавляет в общую карту) | новый |

Все остальные файлы — новые. Файлы из списка «читать построчно» не затронуты.

## 10. Маршруты

| Метод и путь | Доступ | Назначение |
|---|---|---|
| `GET /admin/broadcasts` | staff | история, пагинация по 20, фильтр периода `from`/`to`, баннер последних завершённых |
| `GET /admin/broadcasts/new` | admin | форма |
| `POST /admin/broadcasts/preview` | admin | проверка и предпросмотр |
| `POST /admin/broadcasts/confirm` | admin | создание |
| `GET /admin/broadcasts/{id}` | staff | карточка: статус, счётчики, повторы |
| `GET /admin/broadcasts/{id}/progress` | staff | htmx-фрагмент, обновление 2 с |
| `GET /admin/broadcasts/{id}/recipients` | staff | страница получателей (серверная пагинация), причина ошибки в раскрывающемся блоке |
| `POST /admin/broadcasts/{id}/cancel` | admin | отмена |
| `POST /admin/broadcasts/{id}/retry` и `/retry/confirm` | admin | повтор (6.5) |
| `POST /admin/broadcasts/{id}/delete` | admin | удаление одной (без подтверждения); активную нельзя |
| `POST /admin/broadcasts/delete-all` | admin | массовое удаление неактивных, с подтверждением |
| `POST /admin/broadcasts/enable` | admin | переключатель `broadcast_enabled` |
| `GET /admin/broadcasts/students?q=` | admin | htmx-поиск студента с Telegram для аудитории «один ученик» |

Действия возвращаются на исходную страницу через поле `return`, как везде. Teacher получает 403 на admin-маршрутах (существующее поведение `s.admin`).

## 11. Журнал

`store.Audit(actor, action, target, details)`:
`broadcast.create`, `broadcast.cancel`, `broadcast.retry`, `broadcast.delete`, `broadcast.delete_all`, `broadcast.enable`/`disable`. `target = broadcast:<id>`; в `details` аудитория и число получателей, **без текста сообщения и без имён**.

## 12. Позиция в очереди и итоговое уведомление

* Позиция = 1 + число рассылок с `status IN ('queued','sending','cancelling')` и меньшим `id`, показывается для `queued`. Время ожидания не считается.
* Итог: на карточке завершённой рассылки показывается блок со статистикой (отправлено, ошибок, неизвестных, отменено). На странице списка показывается баннер для рассылок, завершённых за последние 15 минут. Ничего не пишется при просмотре (teacher остаётся read-only).

## 13. Тестовая стратегия (подробно — SPEC-04/05)

Тесты первыми, ожидаемые значения считаются вручную: `markup` (таблица вход→выход, ошибки, длина), состав аудитории и хэш, вычитание `broadcast_delivered`, одновременное создание (два горутины, один `confirm_key`), автомат состояний, `sending → unknown` при старте, отмена в очереди и в процессе, классификация ошибок с фейковым Telegram (429, 403, 400-parse, 5xx, таймаут), лимитер на фейковых часах, TTL логов, удаление и `broadcast_delivered`, неутечка токена в ошибках `SendHTML` (аналог `TestTokenNeverInErrors`), нагрузочный тест 500 получателей при параллельных записях сканов.

## 14. Что остаётся вне этой архитектуры

* Гарантия «ровно одна доставка» (невозможна; см. SPEC-01, 1.2).
* Файловые логи (заменены таблицей).
* Платные рассылки Telegram (не нужны).

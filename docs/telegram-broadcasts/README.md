# Рассылки в Telegram (временная документация, ветка `broadcasts`)

Вкладка **Рассылки** админки: массовые сообщения ученикам через существующего бота.

* Код: `internal/broadcast` (очередь и отправка), `internal/web/broadcasts.go` + шаблоны `broadcast*.html`, `internal/bot/api_html.go`, `internal/i18n/broadcast.go`, схема `internal/store/schema_broadcast.go` (миграция 4, только новые таблицы).
* Маршруты: `/admin/broadcasts` (список), `/new`, `/preview`, `/confirm`, `/{id}`, `/{id}/progress`, `/{id}/retry`, `/{id}/cancel`, `/{id}/delete`, `/delete-all`, `/enable`, `/students`.
* Настройки: `broadcast_enabled` (по умолчанию выключено), `broadcast_rate` (по умолчанию 25/с).
* Права: admin - всё, teacher - только просмотр. Нет новых зависимостей.
* Запуск локально: `make dev` (данные invented; реальный бот не нужен, вкладка покажет «недоступно» без токена). Тесты: `go test ./...`, `make race`, `make smoke`.

## Документы

| Файл | О чём |
|---|---|
| HANDOFF.md | передача работы: с чего начать внедрение на сервере |
| SPEC-00 | аудит проекта |
| SPEC-01 | осуществимость (Telegram API и лимиты) |
| SPEC-02 | архитектура |
| SPEC-03 | интеграция в production, миграция, откат |
| SPEC-04 | план реализации |
| SPEC-05 | тестирование, найденные проблемы, остаточные риски |
| SPEC-06 | эксплуатация |

Основная документация (README*, runbook, decisions.md) не менялась; при переносе в `main` её нужно обновить на en/ru/kk (правило проекта).

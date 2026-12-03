package i18n

// Texts of the Broadcasts tab (internal/web/broadcasts.go). They join the
// main table at start, so every key still needs both languages.
func init() {
	for k, v := range broadcastMessages {
		if _, dup := messages[k]; dup {
			panic("i18n: duplicate key " + k)
		}
		messages[k] = v
	}
}

var broadcastMessages = map[string][2]string{
	"nav.broadcasts": {"Broadcasts", "Рассылки"},

	"bc.title":         {"Telegram broadcasts", "Рассылки в Telegram"},
	"bc.intro":         {"One message to a group of students through the attendance bot. Only students with a linked Telegram receive it.", "Одно сообщение группе учеников через бота посещаемости. Получают только ученики с привязанным Telegram."},
	"bc.unavailable":   {"The Telegram bot is switched off on this server, so broadcasts are not available.", "Telegram-бот на этом сервере выключен, поэтому рассылки недоступны."},
	"bc.new":           {"New broadcast", "Новая рассылка"},
	"bc.new_title":     {"New broadcast", "Новая рассылка"},
	"bc.repeat_title":  {"Repeat of broadcast #%d", "Повтор рассылки №%d"},
	"bc.none":          {"No broadcasts in this period.", "Рассылок за этот период нет."},
	"bc.sending_on":    {"Sending is on", "Отправка включена"},
	"bc.sending_off":   {"Sending is off: broadcasts wait in the queue and nothing is sent.", "Отправка выключена: рассылки ждут в очереди, ничего не уходит."},
	"bc.turn_on":       {"Turn sending on", "Включить отправку"},
	"bc.turn_off":      {"Turn sending off", "Выключить отправку"},
	"bc.delete_all":    {"Delete all results", "Удалить все результаты"},
	"bc.delete_all_q":  {"Delete the results of all finished broadcasts? Messages already sent in Telegram stay there. Broadcasts that are still waiting or sending are kept.", "Удалить результаты всех завершённых рассылок? Уже отправленные сообщения в Telegram останутся. Ожидающие и отправляющиеся рассылки не будут удалены."},
	"bc.finished_note": {"Broadcast #%d finished: %d sent, %d with errors.", "Рассылка №%d завершена: отправлено %d, с ошибками %d."},
	"bc.col_audience":  {"Audience", "Аудитория"},
	"bc.col_status":    {"Status", "Статус"},
	"bc.col_result":    {"Sent", "Отправлено"},
	"bc.col_by":        {"Created by", "Создал"},
	"bc.queue_pos":     {"#%d in the queue", "%d-я в очереди"},
	"bc.repeat_of":     {"Repeat of #%d", "Повтор №%d"},
	"bc.of":            {"%d of %d", "%d из %d"},

	// Audiences
	"bc.aud":               {"Who gets it", "Кому"},
	"bc.aud.student":       {"One student", "Один ученик"},
	"bc.aud.group":         {"One group", "Одна группа"},
	"bc.aud.all":           {"Everyone (students and leavers)", "Все (учащиеся и выбывшие)"},
	"bc.aud.active":        {"Students", "Учащиеся"},
	"bc.aud.left":          {"Leavers", "Выбывшие"},
	"bc.aud_n":             {"%s (%d)", "%s (%d)"},
	"bc.aud_label.student": {"Student: %s", "Ученик: %s"},
	"bc.aud_label.group":   {"Group %s", "Группа %s"},
	"bc.aud_label.all":     {"Everyone", "Все"},
	"bc.aud_label.active":  {"Students", "Учащиеся"},
	"bc.aud_label.left":    {"Leavers", "Выбывшие"},
	"bc.pick_group":        {"Choose a group", "Выберите группу"},
	"bc.search":            {"Search by name", "Поиск по имени"},
	"bc.pick_student":      {"Type a name, then choose the student", "Введите имя и выберите ученика"},
	"bc.no_match":          {"Nobody with Telegram matches.", "Нет подходящих учеников с Telegram."},
	"bc.only_linked":       {"Students without a linked Telegram are not listed.", "Ученики без привязанного Telegram не показаны."},

	// The form
	"bc.text":         {"Message", "Сообщение"},
	"bc.format":       {"Format", "Формат"},
	"bc.fmt.markdown": {"Markdown", "Markdown"},
	"bc.fmt.plain":    {"Plain text", "Обычный текст"},
	"bc.syntax":       {"Markup: **bold**  *italic*  __underline__  ~~strikethrough~~  `monospace`  [text](https://address)  lines starting with \"- \" are list items. Put a backslash before a character to show it as it is (\\*). Up to 4096 characters. No pictures, files or buttons.", "Разметка: **жирный**  *курсив*  __подчёркнутый__  ~~зачёркнутый~~  `моноширинный`  [текст](https://адрес)  строки, начинающиеся с «- », — пункты списка. Обратная косая черта перед символом выводит его как есть (\\*). До 4096 символов. Без картинок, файлов и кнопок."},
	"bc.preview_btn":  {"Preview", "Предпросмотр"},
	"bc.preview":      {"Preview", "Предпросмотр"},
	"bc.preview_note": {"This is how the text will look. Nothing is sent yet.", "Так будет выглядеть текст. Пока ничего не отправлено."},
	"bc.will_get":     {"%d people will receive this message: %s.", "Это сообщение получат %d чел.: %s."},
	"bc.confirm_btn":  {"Send to %d people", "Отправить %d чел."},
	"bc.changed":      {"The audience changed while you were reading: now %d people. Check the preview and confirm again.", "Состав аудитории изменился: теперь %d чел. Проверьте предпросмотр и подтвердите снова."},
	"bc.left_out":     {"%d already received it and are left out.", "%d уже получили сообщение и исключены."},
	"bc.breakdown":    {"Of them: %d could not be reached (%d blocked the bot), %d with an unknown result, %d not tried, %d new.", "Из них: %d не удалось отправить (из них %d заблокировали бота), %d с неизвестным результатом, %d не пробовали, %d новых."},
	"bc.unknown_warn": {"People with an unknown result may already have received the message: they could get it twice.", "Те, у кого результат неизвестен, возможно, уже получили сообщение: они могут получить его дважды."},

	// Markup errors (%d is the character where the problem is)
	"bc.err.empty_text":    {"Write a message.", "Напишите сообщение."},
	"bc.err.unclosed":      {"The mark that starts at character %d is never closed. To show * or _ as they are, put a backslash before them.", "Пометка, которая начинается на символе %d, не закрыта. Чтобы показать * или _ как есть, поставьте перед ними обратную косую черту."},
	"bc.err.crossed":       {"Marks cross at character %d. Close the inner mark before the outer one.", "На символе %d пометки пересекаются. Закрывайте внутреннюю пометку раньше внешней."},
	"bc.err.empty_style":   {"There is nothing inside the marks at character %d.", "На символе %d внутри пометки ничего нет."},
	"bc.err.unclosed_code": {"The ` at character %d is never closed.", "Символ ` на позиции %d не закрыт."},
	"bc.err.bad_link":      {"The link at character %d is not finished: it must look like [text](https://address).", "Ссылка на символе %d не закончена: она должна выглядеть как [текст](https://адрес)."},
	"bc.err.bad_url":       {"The address of the link at character %d is not valid: it must start with http:// or https:// and have a host.", "Адрес ссылки на символе %d неверный: он должен начинаться с http:// или https:// и содержать имя сайта."},
	"bc.err.empty_label":   {"The link at character %d has no text.", "У ссылки на символе %d нет текста."},
	"bc.err.too_long":      {"The message is longer than 4096 characters.", "Сообщение длиннее 4096 символов."},
	"bc.err.no_recipients": {"Nobody to send to: no student in this audience has a linked Telegram (or all of them already received it).", "Отправлять некому: ни у кого из этой аудитории нет привязанного Telegram (или все уже получили сообщение)."},
	"bc.err.chain_busy":    {"A repeat of this broadcast is already waiting or being sent. Wait for it to finish or cancel it.", "Повтор этой рассылки уже ожидает или отправляется. Дождитесь его завершения или отмените."},
	"bc.err.bad_input":     {"Choose who gets the message.", "Выберите, кому отправить сообщение."},
	"bc.err.not_found":     {"No such broadcast.", "Такой рассылки нет."},
	"bc.err.active":        {"A broadcast that is waiting or being sent cannot be deleted. Cancel it first.", "Ожидающую или отправляющуюся рассылку удалить нельзя. Сначала отмените её."},
	"bc.err.not_active":    {"This broadcast is already finished.", "Эта рассылка уже завершена."},

	// Statuses
	"bc.st.queued":     {"Waiting to be sent", "Ожидает отправки"},
	"bc.st.sending":    {"Sending", "Отправляется"},
	"bc.st.cancelling": {"Cancelling", "Отменяется"},
	"bc.st.cancelled":  {"Cancelled", "Отменена"},
	"bc.st.sent":       {"Sent", "Отправлена"},
	"bc.st.partial":    {"Finished with errors", "Завершена с ошибками"},
	"bc.rs.queued":     {"Waiting", "Ожидает"},
	"bc.rs.sending":    {"Sending", "Отправляется"},
	"bc.rs.sent":       {"Sent", "Отправлено"},
	"bc.rs.failed":     {"Error", "Ошибка"},
	"bc.rs.unknown":    {"Result unknown", "Результат неизвестен"},
	"bc.rs.cancelled":  {"Not sent (cancelled)", "Не отправлено (отмена)"},

	// Why a message failed
	"bc.reason.blocked":        {"The student blocked the bot or left Telegram.", "Ученик заблокировал бота или покинул Telegram."},
	"bc.reason.chat_gone":      {"Telegram has no such chat. The student may have deleted the account.", "В Telegram нет такого чата. Возможно, ученик удалил аккаунт."},
	"bc.reason.markup":         {"Telegram could not read the text. Check the markup.", "Telegram не смог прочитать текст. Проверьте разметку."},
	"bc.reason.telegram_down":  {"Telegram did not accept the message after 4 attempts.", "Telegram не принял сообщение после 4 попыток."},
	"bc.reason.unknown_result": {"The answer from Telegram was lost: the message may have been delivered. It is not sent again by itself.", "Ответ Telegram потерян: сообщение могло быть доставлено. Автоматически оно не повторяется."},
	"bc.reason.rejected":       {"Telegram refused the message.", "Telegram отказался принять сообщение."},
	"bc.why":                   {"Why?", "Почему?"},
	"bc.stopped_markup":        {"Stopped after the first error: Telegram could not read the text, so it would fail for everyone.", "Остановлена после первой ошибки: Telegram не смог прочитать текст, поэтому он не прочитался бы ни у кого."},

	// The card
	"bc.back":            {"← All broadcasts", "← Все рассылки"},
	"bc.card":            {"Broadcast #%d", "Рассылка №%d"},
	"bc.created":         {"Created %s by %s", "Создана %s, автор: %s"},
	"bc.recipients":      {"Recipients", "Получатели"},
	"bc.count_total":     {"Recipients", "Получателей"},
	"bc.count_sent":      {"Sent", "Отправлено"},
	"bc.count_failed":    {"Errors", "Ошибок"},
	"bc.count_unknown":   {"Unknown", "Неизвестно"},
	"bc.count_cancelled": {"Not sent", "Не отправлено"},
	"bc.count_waiting":   {"Waiting", "Ожидает"},
	"bc.summary":         {"Finished: %d sent, %d errors, %d with unknown result, %d not sent.", "Завершено: отправлено %d, ошибок %d, результат неизвестен %d, не отправлено %d."},
	"bc.message":         {"Message", "Сообщение"},
	"bc.cancel_btn":      {"Cancel", "Отменить"},
	"bc.cancel_q":        {"Cancel this broadcast? Messages already sent stay sent; the rest will not be sent.", "Отменить рассылку? Уже отправленные сообщения останутся, остальные не будут отправлены."},
	"bc.delete_btn":      {"Delete", "Удалить"},
	"bc.retry_btn":       {"Repeat unsent…", "Повторить неотправленные…"},
	"bc.history":         {"Repeats", "Повторы"},
	"bc.original":        {"Repeat of broadcast", "Повтор рассылки"},
	"bc.original_gone":   {"The original broadcast was deleted.", "Исходная рассылка удалена."},
	"bc.attempts":        {"Attempts", "Попытки"},
	"bc.filter_all":      {"All recipients", "Все получатели"},
	"bc.show":            {"Show", "Показать"},
	"bc.since":           {"from", "с"},
	"bc.until":           {"to", "по"},
	"bc.reset":           {"Reset", "Сбросить"},
	"bc.read_only":       {"You can look at broadcasts, but only an admin can send or change them.", "Рассылки можно смотреть, но отправлять и менять их может только администратор."},

	// Flash messages
	"bc.f.created":     {"Broadcast #%d is queued.", "Рассылка №%d поставлена в очередь."},
	"bc.f.cancelled":   {"Broadcast #%d is cancelled.", "Рассылка №%d отменена."},
	"bc.f.cancelling":  {"Broadcast #%d is being cancelled: the message that is on its way will be finished first.", "Рассылка №%d отменяется: сначала дойдёт сообщение, которое уже отправляется."},
	"bc.f.deleted":     {"Broadcast #%d is deleted.", "Рассылка №%d удалена."},
	"bc.f.deleted_all": {"%d broadcasts deleted.", "Удалено рассылок: %d."},
	"bc.f.on":          {"Sending is on.", "Отправка включена."},
	"bc.f.off":         {"Sending is off.", "Отправка выключена."},
}

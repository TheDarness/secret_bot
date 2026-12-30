package telegram

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"secretbot/internal/crypto"
	"secretbot/internal/domain"
	"secretbot/internal/logsafe"
	"secretbot/internal/service"
)

// Тексти повідомлень. Для всіх «не знайдено / прострочено / вже прочитано» — один і той самий текст.
const (
	msgNotFound  = "Помилка: секрет не знайдено або термін його дії вичерпано"
	msgBlocked   = "Забагато невдалих спроб. Доступ заблоковано на 10 хвилин"
	msgBadCode   = "Помилка: код має містити рівно 20 символів (латиниця та цифри)"
	msgTooLong   = "Помилка: довжина секрету перевищує ліміт (максимум 4096 символів). Скоротіть текст або надішліть /cancel для скасування"
	msgEmpty     = "Помилка: секрет не може бути порожнім. Надішліть текст або /cancel"
	msgBadTTL    = "Помилка: час життя має бути від 1 хвилини до 24 годин (1440 хв). Введіть число хвилин, наприклад 90, або у форматі 30m / 2h. Або /cancel"
	msgCancelled = "Створення секрету скасовано"
	msgNothing   = "Немає активної операції для скасування"
	msgNoSession = "Сесію не знайдено. Почніть спочатку командою /new"
	msgInternal  = "Сталася внутрішня помилка. Спробуйте пізніше"
	msgBusy      = "Сервіс тимчасово перевантажений. Спробуйте пізніше"
	msgRevoked   = "Секрет відкликано та видалено"
	msgChooseTTL = "Оберіть, скільки часу секрет буде доступний:"
	// #nosec G101 -- хибне спрацювання (реєстр SAST-01): це текст підказки користувачу, а не облікові дані.
	msgAskSecret = "Надішліть текст секрету (до 4096 символів). Для скасування — /cancel"
	msgAskCustom = "Введіть час життя секрету: від 1 хвилини до 24 годин (1440 хв). Наприклад 90, 30m або 2h. Для скасування — /cancel"
	msgHelp      = "Я передаю секрети одноразовим кодом.\n\n" +
		"/new — створити секрет\n" +
		"/get <код> — показати секрет за кодом (лише один раз)\n" +
		"/revoke <код> — видалити свій непрочитаний секрет\n" +
		"/cancel — скасувати створення секрету"
	msgHint = "Не розумію це повідомлення. Надішліть /new, щоб створити секрет, або /get <код>, щоб отримати його. Довідка — /help"
)

// Gateway — інтерфейсний шар: розбір команд і callback-кнопок, формування відповідей.
// Не містить криптографічної чи облікової логіки.
type Gateway struct {
	API   API
	Svc   *service.Service
	Log   *slog.Logger
	After func(d time.Duration, f func()) // time.AfterFunc за замовчуванням; підміняється в тестах
	// CodeDeleteDelay — затримка видалення повідомлення з кодом після прочитання.
	CodeDeleteDelay time.Duration
}

func NewGateway(api API, svc *service.Service, log *slog.Logger) *Gateway {
	return &Gateway{
		API: api, Svc: svc, Log: log,
		After:           func(d time.Duration, f func()) { time.AfterFunc(d, f) },
		CodeDeleteDelay: domain.CodeMessageDeleteDelay,
	}
}

// HandleUpdate — точка входу для poller-а.
func (g *Gateway) HandleUpdate(ctx context.Context, u Update) {
	switch {
	case u.CallbackQuery != nil:
		g.handleCallback(ctx, u.CallbackQuery)
	case u.Message != nil && u.Message.From != nil && u.Message.Text != "":
		g.handleMessage(ctx, u.Message)
	}
}

// ---------- Повідомлення ----------

func parseCommand(text string) (cmd, arg string) {
	if !strings.HasPrefix(text, "/") {
		return "", ""
	}
	fields := strings.Fields(text)
	cmd = strings.ToLower(fields[0])
	if i := strings.Index(cmd, "@"); i > 0 {
		cmd = cmd[:i]
	}
	if len(fields) > 1 {
		arg = fields[1]
	}
	return cmd, arg
}

func (g *Gateway) handleMessage(ctx context.Context, m *Message) {
	start := time.Now()
	uid, chatID := m.From.ID, m.Chat.ID
	cmd, arg := parseCommand(m.Text)
	st := g.Svc.State(uid)

	// Під час введення TTL/тексту будь-що, крім /cancel, — це дані, а не команда.
	if (st == service.StateAwaitingSecret || st == service.StateAwaitingCustomTTL) && cmd != "/cancel" {
		g.handleInput(ctx, m, st)
		g.logCmd("input", uid, start, nil)
		return
	}

	var err error
	switch cmd {
	case "/start", "/help":
		g.send(ctx, chatID, msgHelp)
	case "/new":
		if err = g.Svc.StartNew(uid); err != nil {
			g.send(ctx, chatID, msgQuota())
		} else {
			g.sendTTLChoice(ctx, chatID)
		}
	case "/cancel":
		if g.Svc.Cancel(uid) {
			g.send(ctx, chatID, msgCancelled)
		} else {
			g.send(ctx, chatID, msgNothing)
		}
	case "/get":
		err = g.handleGet(ctx, uid, chatID, arg)
	case "/revoke":
		err = g.handleRevoke(ctx, uid, chatID, arg)
	default:
		g.send(ctx, chatID, msgHint)
	}
	g.logCmd(logName(cmd), uid, start, err)
}

// logName повертає безпечну мітку команди для журналу: текст користувача туди не потрапляє
// (інакше довга або керівна команда засмічує журнал).
func logName(cmd string) string {
	switch cmd {
	case "":
		return "text"
	case "/start", "/help", "/new", "/get", "/revoke", "/cancel":
		return cmd
	default:
		return "unknown"
	}
}

func msgQuota() string {
	return fmt.Sprintf("Досягнуто ліміту активних секретів (%d). Дочекайтесь прочитання або видаліть зайві командою /revoke <код>", domain.MaxActiveSecretsPerUser)
}

func (g *Gateway) handleInput(ctx context.Context, m *Message, st service.State) {
	uid, chatID := m.From.ID, m.Chat.ID
	if st == service.StateAwaitingCustomTTL {
		ttl, err := g.Svc.SubmitCustomTTL(uid, m.Text)
		if err != nil {
			g.send(ctx, chatID, msgBadTTL)
			return
		}
		g.send(ctx, chatID, fmt.Sprintf("Час життя: %s. %s", humanTTL(ttl), msgAskSecret))
		return
	}

	// Текст секрету.
	created, err := g.Svc.CreateSecret(uid, chatID, []byte(m.Text))
	if err != nil {
		switch {
		case errors.Is(err, domain.ErrTextTooLong):
			g.send(ctx, chatID, msgTooLong)
		case errors.Is(err, domain.ErrEmptySecret):
			g.send(ctx, chatID, msgEmpty)
		case errors.Is(err, domain.ErrInvalidState):
			g.send(ctx, chatID, msgNoSession)
		case errors.Is(err, domain.ErrQuotaExceeded):
			g.send(ctx, chatID, msgQuota())
		case errors.Is(err, domain.ErrStorageFull):
			g.send(ctx, chatID, msgBusy)
		default:
			g.send(ctx, chatID, msgInternal)
		}
		return
	}
	// Бот може видаляти повідомлення: прибираємо повідомлення з відкритим секретом.
	_ = g.API.DeleteMessage(ctx, chatID, m.MessageID)

	exp := created.ExpiresAt.UTC().Format("02.01.2006 15:04")
	html := fmt.Sprintf("Секрет збережено. Одноразовий код:\n\n<code>%s</code>\n\nДійсний до %s (UTC). Передайте код отримувачу — він зможе прочитати секрет лише один раз командою /get &lt;код&gt;. "+
		"Скасувати до прочитання: /revoke &lt;код&gt;.", created.Code, exp)
	msgID, err := g.API.SendMessage(ctx, chatID, html, SendOptions{ParseMode: "HTML"})
	if err != nil {
		g.Log.Warn("failed to send code message, retrying as plain text", "user_id", logsafe.MaskUserID(uid), "error", err.Error())
		plain := fmt.Sprintf("Секрет збережено. Одноразовий код:\n\n%s\n\nДійсний до %s (UTC). Отримувач читає командою /get <код>, скасувати — /revoke <код>.", created.Code, exp)
		msgID, err = g.API.SendMessage(ctx, chatID, plain, SendOptions{})
	}
	if err != nil {
		g.Log.Warn("failed to deliver code, secret discarded", "user_id", logsafe.MaskUserID(uid), "error", err.Error())
		_, _ = g.Svc.Revoke(uid, created.Code)
		g.send(ctx, chatID, "Не вдалося надіслати код. Секрет не збережено — спробуйте ще раз: /new")
		return
	}
	if !g.Svc.AttachCodeMessage(created.Code, msgID) {
		// Секрет уже встигли прочитати — повідомлення з кодом видаляємо за стандартним таймером.
		g.scheduleDelete(chatID, msgID)
	}
}

func (g *Gateway) handleGet(ctx context.Context, uid, chatID int64, code string) error {
	if code == "" {
		g.send(ctx, chatID, "Використання: /get <код>")
		return nil
	}
	res, err := g.Svc.Reveal(uid, code)
	if err != nil {
		g.send(ctx, chatID, userMessage(err))
		return err
	}
	// Запис уже видалено зі сховища — лише тепер відправляємо відкритий текст.
	text := string(res.Plaintext)
	crypto.Wipe(res.Plaintext)
	g.send(ctx, chatID, fmt.Sprintf("Секрет у наступному повідомленні буде видалено з цього чату через %d с. Скопіюйте його зараз.", int(g.CodeDeleteDelay/time.Second)))
	sid, serr := g.API.SendMessage(ctx, chatID, text, SendOptions{})
	if serr != nil {
		g.Log.Warn("failed to deliver secret; it is lost by design", "user_id", logsafe.MaskUserID(uid))
	} else {
		g.scheduleDelete(chatID, sid) // удалить выданный секрет у получателя
	}

	// Повідомляємо відправника та плануємо автовидалення повідомлення з кодом (60 с).
	if res.ChatID != 0 {
		_, _ = g.API.SendMessage(ctx, res.ChatID, fmt.Sprintf("Ваш секрет прочитано. Повідомлення з кодом буде видалено через %d с.", int(g.CodeDeleteDelay/time.Second)), SendOptions{})
		if res.CodeMessageID != 0 {
			g.scheduleDelete(res.ChatID, res.CodeMessageID)
		}
	}
	return nil
}

func (g *Gateway) handleRevoke(ctx context.Context, uid, chatID int64, code string) error {
	if code == "" {
		g.send(ctx, chatID, "Використання: /revoke <код>")
		return nil
	}
	rec, err := g.Svc.Revoke(uid, code)
	if err != nil {
		g.send(ctx, chatID, userMessage(err))
		return err
	}
	if rec.CodeMessageID != 0 {
		_ = g.API.DeleteMessage(ctx, rec.ChatID, rec.CodeMessageID)
	}
	g.send(ctx, chatID, msgRevoked)
	return nil
}

// ---------- Callback-кнопки ----------

func (g *Gateway) sendTTLChoice(ctx context.Context, chatID int64) {
	kb := &InlineKeyboard{Rows: [][]InlineButton{
		{{Text: "5 хвилин", CallbackData: "ttl:300"}, {Text: "1 година", CallbackData: "ttl:3600"}, {Text: "24 години", CallbackData: "ttl:86400"}},
		{{Text: "Свій час", CallbackData: "ttl:custom"}},
		{{Text: "Скасувати", CallbackData: "cancel"}},
	}}
	_, _ = g.API.SendMessage(ctx, chatID, msgChooseTTL, SendOptions{Keyboard: kb})
}

func (g *Gateway) handleCallback(ctx context.Context, q *CallbackQuery) {
	start := time.Now()
	uid := q.From.ID
	var chatID int64
	if q.Message != nil {
		chatID = q.Message.Chat.ID
	} else {
		chatID = uid
	}
	_ = g.API.AnswerCallbackQuery(ctx, q.ID, "")

	var err error
	switch {
	case q.Data == "cancel":
		if g.Svc.Cancel(uid) {
			g.send(ctx, chatID, msgCancelled)
		} else {
			g.send(ctx, chatID, msgNothing)
		}
	case q.Data == "ttl:custom":
		if err = g.Svc.AskCustomTTL(uid); err != nil {
			g.send(ctx, chatID, msgNoSession)
		} else {
			g.send(ctx, chatID, msgAskCustom)
		}
	case strings.HasPrefix(q.Data, "ttl:"):
		secs, perr := strconv.Atoi(strings.TrimPrefix(q.Data, "ttl:"))
		if perr != nil {
			err = domain.ErrInvalidTTL
			g.send(ctx, chatID, msgNoSession)
			break
		}
		if err = g.Svc.SelectTTL(uid, time.Duration(secs)*time.Second); err != nil {
			g.send(ctx, chatID, msgNoSession)
		} else {
			g.send(ctx, chatID, fmt.Sprintf("Час життя: %s. %s", humanTTL(time.Duration(secs)*time.Second), msgAskSecret))
		}
	}
	g.logCmd("callback", uid, start, err)
}

// ---------- Допоміжне ----------

func (g *Gateway) send(ctx context.Context, chatID int64, text string) {
	if _, err := g.API.SendMessage(ctx, chatID, text, SendOptions{}); err != nil {
		g.Log.Warn("send failed", "error", err.Error())
	}
}

func (g *Gateway) scheduleDelete(chatID, msgID int64) {
	g.After(g.CodeDeleteDelay, func() {
		_ = g.API.DeleteMessage(context.Background(), chatID, msgID)
	})
}

func (g *Gateway) logCmd(cmd string, uid int64, start time.Time, err error) {
	res := "ok"
	if err != nil {
		res = err.Error() // лише сентинел-помилки, без даних
	}
	g.Log.Info("handled", "cmd", cmd, "user_id", logsafe.MaskUserID(uid),
		"ms", time.Since(start).Milliseconds(), "result", res)
	if errors.Is(err, domain.ErrRateLimitExceeded) {
		g.Log.Warn("rate limiter triggered", "user_id", logsafe.MaskUserID(uid))
	}
}

// userMessage перетворює внутрішню помилку на безпечний текст для користувача.
func userMessage(err error) string {
	switch {
	case errors.Is(err, domain.ErrRateLimitExceeded):
		return msgBlocked
	case errors.Is(err, domain.ErrInvalidCode):
		return msgBadCode
	case errors.Is(err, domain.ErrUnauthorizedRevoke),
		errors.Is(err, domain.ErrSecretNotFound),
		errors.Is(err, domain.ErrTTLAlreadyExpired):
		return msgNotFound
	default:
		return msgInternal
	}
}

func humanTTL(d time.Duration) string {
	switch {
	case d%time.Hour == 0:
		return fmt.Sprintf("%d год", int(d/time.Hour))
	default:
		return fmt.Sprintf("%d хв", int(d/time.Minute))
	}
}

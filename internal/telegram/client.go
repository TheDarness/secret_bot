// Package telegram — мінімальний клієнт Bot API (без зовнішніх залежностей),
// long polling та шлюз (BotGateway) із розбором команд.
package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	DefaultBaseURL = "https://api.telegram.org"
	PollTimeoutSec = 30
	HTTPTimeout    = 35 * time.Second // 30 с long polling + 5 с запасу

	// maxResponseBytes — верхня межа тіла відповіді Bot API (100 оновлень по ≤ 4 КіБ тексту
	// із службовими полями — десятки КіБ). Понад ліміт відповідь вважається недійсною.
	maxResponseBytes = 8 << 20
)

// ---------- Типи Bot API ----------

type User struct {
	ID int64 `json:"id"`
}
type Chat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}
type Message struct {
	MessageID int64  `json:"message_id"`
	From      *User  `json:"from"`
	Chat      Chat   `json:"chat"`
	Text      string `json:"text"`
}
type CallbackQuery struct {
	ID      string   `json:"id"`
	From    User     `json:"from"`
	Message *Message `json:"message"`
	Data    string   `json:"data"`
}
type Update struct {
	UpdateID      int64          `json:"update_id"`
	Message       *Message       `json:"message"`
	CallbackQuery *CallbackQuery `json:"callback_query"`
}

type InlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data"`
}
type InlineKeyboard struct {
	Rows [][]InlineButton `json:"inline_keyboard"`
}

type SendOptions struct {
	ParseMode string
	Keyboard  *InlineKeyboard
}

// APIError — помилка, повернена Telegram; RetryAfter заповнюється для HTTP 429.
type APIError struct {
	Code        int
	Description string
	RetryAfter  int
}

func (e *APIError) Error() string {
	return fmt.Sprintf("telegram api error %d: %s", e.Code, e.Description)
}

// API — інтерфейс для підміни в тестах (mock без мережі, CL-08).
type API interface {
	SendMessage(ctx context.Context, chatID int64, text string, opts SendOptions) (int64, error)
	DeleteMessage(ctx context.Context, chatID, messageID int64) error
	AnswerCallbackQuery(ctx context.Context, id, text string) error
}

// ---------- Клієнт ----------

type Client struct {
	token   string
	baseURL string
	http    *http.Client
}

func NewClient(token, baseURL string) *Client {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{token: token, baseURL: strings.TrimRight(baseURL, "/"), http: &http.Client{Timeout: HTTPTimeout}}
}

type apiResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	ErrorCode   int             `json:"error_code"`
	Description string          `json:"description"`
	Parameters  struct {
		RetryAfter int `json:"retry_after"`
	} `json:"parameters"`
}

// sanitize прибирає токен із тексту помилки (url.Error містить повний URL із токеном).
func (c *Client) sanitize(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(strings.ReplaceAll(err.Error(), c.token, "***"))
}

func (c *Client) call(ctx context.Context, method string, payload, out any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+c.token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return c.sanitize(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return c.sanitize(err)
	}
	defer resp.Body.Close()

	var r apiResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&r); err != nil {
		return &APIError{Code: resp.StatusCode, Description: "invalid response from telegram"}
	}
	if !r.OK {
		code := r.ErrorCode
		if code == 0 {
			code = resp.StatusCode
		}
		return &APIError{Code: code, Description: r.Description, RetryAfter: r.Parameters.RetryAfter}
	}
	if out != nil && len(r.Result) > 0 {
		return json.Unmarshal(r.Result, out)
	}
	return nil
}

func (c *Client) GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error) {
	var ups []Update
	err := c.call(ctx, "getUpdates", map[string]any{
		"offset": offset, "timeout": timeoutSec,
		"allowed_updates": []string{"message", "callback_query"},
	}, &ups)
	return ups, err
}

// BotInfo — несекретні відомості про бота з getMe.
type BotInfo struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

// GetMe перевіряє токен і доступність Bot API (не змінює стан).
func (c *Client) GetMe(ctx context.Context) (BotInfo, error) {
	var b BotInfo
	err := c.call(ctx, "getMe", map[string]any{}, &b)
	return b, err
}

func (c *Client) SendMessage(ctx context.Context, chatID int64, text string, opts SendOptions) (int64, error) {
	p := map[string]any{"chat_id": chatID, "text": text}
	if opts.ParseMode != "" {
		p["parse_mode"] = opts.ParseMode
	}
	if opts.Keyboard != nil {
		p["reply_markup"] = opts.Keyboard
	}
	var m Message
	if err := c.call(ctx, "sendMessage", p, &m); err != nil {
		return 0, err
	}
	return m.MessageID, nil
}

func (c *Client) DeleteMessage(ctx context.Context, chatID, messageID int64) error {
	return c.call(ctx, "deleteMessage", map[string]any{"chat_id": chatID, "message_id": messageID}, nil)
}

func (c *Client) AnswerCallbackQuery(ctx context.Context, id, text string) error {
	return c.call(ctx, "answerCallbackQuery", map[string]any{"callback_query_id": id, "text": text}, nil)
}

type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

func (c *Client) SetMyCommands(ctx context.Context, cmds []BotCommand) error {
	return c.call(ctx, "setMyCommands", map[string]any{"commands": cmds}, nil)
}

// ---------- Long polling ----------

type Updater interface {
	GetUpdates(ctx context.Context, offset int64, timeoutSec int) ([]Update, error)
}

type Poller struct {
	Client  Updater
	Handler func(ctx context.Context, u Update)
	Log     interface {
		Warn(msg string, args ...any)
	}
	// Sleep можна підмінити в тестах.
	Sleep func(ctx context.Context, d time.Duration)
	// OnSuccess викликається після кожного успішного getUpdates (сигнал готовності залежності).
	OnSuccess func()
}

func defaultSleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// Run крутить цикл getUpdates до скасування ctx.
// 429 → пауза retry_after; інші помилки → експоненційна пауза 1, 2, 4 с (далі 4 с).
func (p *Poller) Run(ctx context.Context) {
	sleep := p.Sleep
	if sleep == nil {
		sleep = defaultSleep
	}
	var offset, lastID int64
	backoff := time.Second
	for ctx.Err() == nil {
		ups, err := p.Client.GetUpdates(ctx, offset, PollTimeoutSec)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			var apiErr *APIError
			if errors.As(err, &apiErr) && apiErr.Code == http.StatusTooManyRequests {
				d := time.Duration(apiErr.RetryAfter) * time.Second
				if d <= 0 {
					d = time.Second
				}
				p.warn("telegram rate limit, pausing polling", "retry_after_s", int(d/time.Second))
				sleep(ctx, d)
				continue
			}
			p.warn("getUpdates failed, retrying", "error", err.Error(), "backoff_s", int(backoff/time.Second))
			sleep(ctx, backoff)
			if backoff < 4*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = time.Second
		if p.OnSuccess != nil {
			p.OnSuccess()
		}
		for _, u := range ups {
			if u.UpdateID <= lastID { // ідемпотентність: повторні оновлення ігноруємо
				continue
			}
			lastID = u.UpdateID
			offset = u.UpdateID + 1
			p.Handler(ctx, u)
		}
	}
}

func (p *Poller) warn(msg string, args ...any) {
	if p.Log != nil {
		p.Log.Warn(msg, args...)
	}
}

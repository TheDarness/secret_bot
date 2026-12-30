// Package fakegram — локальний тестовий транспорт: імітація Telegram Bot API по HTTP.
// Використовується E2E-тестами та навантажувальним генератором, щоб бот працював
// без справжнього токена й без виходу в мережу.
package fakegram

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"secretbot/internal/telegram"
)

// Message — те, що бот надіслав користувачеві (sendMessage).
type Message struct {
	ID          int64
	ChatID      int64
	Text        string
	ParseMode   string
	HasKeyboard bool
	At          time.Time // момент отримання сервером (монотонний годинник)
}

type Deletion struct{ ChatID, MessageID int64 }

type Server struct {
	srv   *httptest.Server
	token string

	mu       sync.Mutex
	pending  []telegram.Update
	nextID   int64
	inbox    map[int64]chan Message
	deleted  []Deletion
	calls    map[string]int
	dropped  int
	wake     chan struct{}
	ready    chan struct{}
	readyOne sync.Once
}

// New піднімає сервер, який приймає запити лише з указаним токеном.
func New(token string) *Server {
	s := &Server{
		token: token, nextID: 1000,
		inbox: map[int64]chan Message{}, calls: map[string]int{},
		wake: make(chan struct{}, 1), ready: make(chan struct{}),
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	return s
}

func (s *Server) URL() string { return s.srv.URL }
func (s *Server) Close()      { s.srv.Close() }

// WaitReady чекає першого getUpdates від бота (готовність процесу), з обмеженням часу.
func (s *Server) WaitReady(timeout time.Duration) error {
	select {
	case <-s.ready:
		return nil
	case <-time.After(timeout):
		return errors.New("bot did not start polling in time")
	}
}

func (s *Server) newID() int64 { s.nextID++; return s.nextID }

// Say імітує текстове повідомлення користувача (приватний чат: chat id == user id).
func (s *Server) Say(user int64, text string) int64 {
	s.mu.Lock()
	mid := s.newID()
	s.pending = append(s.pending, telegram.Update{UpdateID: s.newID(), Message: &telegram.Message{
		MessageID: mid, From: &telegram.User{ID: user}, Chat: telegram.Chat{ID: user, Type: "private"}, Text: text}})
	s.mu.Unlock()
	s.signal()
	return mid
}

// Press імітує натискання inline-кнопки.
func (s *Server) Press(user int64, data string) {
	s.mu.Lock()
	s.pending = append(s.pending, telegram.Update{UpdateID: s.newID(), CallbackQuery: &telegram.CallbackQuery{
		ID: "cb", From: telegram.User{ID: user}, Data: data,
		Message: &telegram.Message{MessageID: 1, Chat: telegram.Chat{ID: user, Type: "private"}}}})
	s.mu.Unlock()
	s.signal()
}

func (s *Server) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Server) box(chat int64) chan Message {
	if c, ok := s.inbox[chat]; ok {
		return c
	}
	c := make(chan Message, 4096)
	s.inbox[chat] = c
	return c
}

// Next повертає наступне повідомлення бота в чат або помилку за тайм-аутом.
func (s *Server) Next(chat int64, timeout time.Duration) (Message, error) {
	s.mu.Lock()
	c := s.box(chat)
	s.mu.Unlock()
	select {
	case m := <-c:
		return m, nil
	case <-time.After(timeout):
		return Message{}, errors.New("timeout waiting for bot reply")
	}
}

func (s *Server) Deleted() []Deletion {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Deletion(nil), s.deleted...)
}

func (s *Server) Calls(method string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[method]
}

// Dropped — кількість повідомлень, що не вмістилися в буфер inbox (має бути 0).
func (s *Server) Dropped() int { s.mu.Lock(); defer s.mu.Unlock(); return s.dropped }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	// Шлях: /bot<TOKEN>/<method>
	parts := strings.SplitN(strings.TrimPrefix(r.URL.Path, "/"), "/", 2)
	if len(parts) != 2 || parts[0] != "bot"+s.token {
		writeJSON(w, 401, map[string]any{"ok": false, "error_code": 401, "description": "Unauthorized"})
		return
	}
	method := parts[1]
	s.mu.Lock()
	s.calls[method]++
	s.mu.Unlock()

	var body struct {
		Offset      int64           `json:"offset"`
		ChatID      int64           `json:"chat_id"`
		MessageID   int64           `json:"message_id"`
		Text        string          `json:"text"`
		ParseMode   string          `json:"parse_mode"`
		ReplyMarkup json.RawMessage `json:"reply_markup"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	switch method {
	case "getUpdates":
		s.readyOne.Do(func() { close(s.ready) })
		deadline := time.After(300 * time.Millisecond)
		for {
			s.mu.Lock()
			kept := s.pending[:0]
			for _, u := range s.pending {
				if u.UpdateID >= body.Offset {
					kept = append(kept, u)
				}
			}
			s.pending = kept
			out := append([]telegram.Update(nil), kept...)
			s.mu.Unlock()
			if len(out) > 0 {
				writeJSON(w, 200, map[string]any{"ok": true, "result": out})
				return
			}
			select {
			case <-s.wake:
			case <-deadline:
				writeJSON(w, 200, map[string]any{"ok": true, "result": []telegram.Update{}})
				return
			case <-r.Context().Done():
				return
			}
		}
	case "sendMessage":
		s.mu.Lock()
		id := s.newID()
		m := Message{ID: id, ChatID: body.ChatID, Text: body.Text, ParseMode: body.ParseMode,
			HasKeyboard: len(body.ReplyMarkup) > 0, At: time.Now()}
		select {
		case s.box(body.ChatID) <- m:
		default:
			s.dropped++
		}
		s.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true, "result": map[string]any{"message_id": id, "chat": map[string]any{"id": body.ChatID}}})
	case "deleteMessage":
		s.mu.Lock()
		s.deleted = append(s.deleted, Deletion{body.ChatID, body.MessageID})
		s.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true, "result": true})
	default: // answerCallbackQuery, setMyCommands, ...
		writeJSON(w, 200, map[string]any{"ok": true, "result": true})
	}
}

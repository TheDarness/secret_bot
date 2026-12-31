// Package fakegram — локальний тестовий транспорт: імітація Telegram Bot API по HTTP.
// Використовується E2E-тестами, навантажувальним генератором і DAST-раннером, щоб бот
// працював без справжнього токена й без виходу в мережу.
package fakegram

import (
	"encoding/json"
	"errors"
	"fmt"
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

// Fault — керована відмова транспорту для перевірки стійкості бота.
type Fault struct {
	Mode       string // "500", "429", "drop", "garbage", "huge"
	Count      int    // скільки запитів зачепити (0 = не діє)
	RetryAfter int    // для "429"
	Bytes      int    // для "huge": розмір тексту в одному оновленні
}

type pendingUpdate struct {
	u     telegram.Update
	force bool // доставляти, навіть якщо id < offset (імітація повторної доставки)
}

type Server struct {
	srv   *httptest.Server
	token string

	mu       sync.Mutex
	pending  []pendingUpdate
	nextID   int64
	inbox    map[int64]chan Message
	deleted  []Deletion
	calls    map[string]int
	faults   map[string]*Fault
	dropped  int
	wake     chan struct{}
	ready    chan struct{}
	readyOne sync.Once
}

// New піднімає сервер, який приймає запити лише з указаним токеном.
func New(token string) *Server {
	s := &Server{
		token: token, nextID: 1000,
		inbox: map[int64]chan Message{}, calls: map[string]int{}, faults: map[string]*Fault{},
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

// SetFault вмикає відмову для методу Bot API (наприклад, "sendMessage" або "getUpdates").
func (s *Server) SetFault(method string, f Fault) {
	s.mu.Lock()
	s.faults[method] = &f
	s.mu.Unlock()
}

// SayRaw будує оновлення з текстовим повідомленням, ставить його в чергу та повертає,
// щоб тест міг повторно доставити те саме оновлення (Replay).
func (s *Server) SayRaw(user int64, text string) telegram.Update {
	s.mu.Lock()
	mid := s.newID()
	u := telegram.Update{UpdateID: s.newID(), Message: &telegram.Message{
		MessageID: mid, From: &telegram.User{ID: user}, Chat: telegram.Chat{ID: user, Type: "private"}, Text: text}}
	s.pending = append(s.pending, pendingUpdate{u: u})
	s.mu.Unlock()
	s.signal()
	return u
}

// Say імітує текстове повідомлення користувача (приватний чат: chat id == user id).
func (s *Server) Say(user int64, text string) int64 { return s.SayRaw(user, text).Message.MessageID }

// PressRaw — те саме для натискання inline-кнопки; повертає оновлення.
func (s *Server) PressRaw(user int64, data string) telegram.Update {
	s.mu.Lock()
	u := telegram.Update{UpdateID: s.newID(), CallbackQuery: &telegram.CallbackQuery{
		ID: "cb", From: telegram.User{ID: user}, Data: data,
		Message: &telegram.Message{MessageID: 1, Chat: telegram.Chat{ID: user, Type: "private"}}}}
	s.pending = append(s.pending, pendingUpdate{u: u})
	s.mu.Unlock()
	s.signal()
	return u
}

func (s *Server) Press(user int64, data string) { s.PressRaw(user, data) }

// Replay повторно доставляє вже оброблене оновлення з тим самим update_id.
func (s *Server) Replay(u telegram.Update) {
	s.mu.Lock()
	s.pending = append(s.pending, pendingUpdate{u: u, force: true})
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

// Drain повертає всі повідомлення, що вже надійшли в чат (без очікування).
func (s *Server) Drain(chat int64) []Message {
	s.mu.Lock()
	c := s.box(chat)
	s.mu.Unlock()
	var out []Message
	for {
		select {
		case m := <-c:
			out = append(out, m)
		default:
			return out
		}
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

// takeFault повертає відмову для методу, якщо вона ще діє, і зменшує лічильник.
func (s *Server) takeFault(method string) *Fault {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.faults[method]
	if f == nil || f.Count <= 0 {
		return nil
	}
	f.Count--
	c := *f
	return &c
}

func (s *Server) applyFault(w http.ResponseWriter, f *Fault) {
	switch f.Mode {
	case "500":
		writeJSON(w, 500, map[string]any{"ok": false, "error_code": 500, "description": "Internal Server Error"})
	case "429":
		writeJSON(w, 429, map[string]any{"ok": false, "error_code": 429, "description": "Too Many Requests",
			"parameters": map[string]any{"retry_after": f.RetryAfter}})
	case "drop":
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	case "garbage":
		w.WriteHeader(200)
		_, _ = w.Write([]byte("<<< not json >>>"))
	case "huge":
		// Потокова відповідь: валідний JSON з одним оновленням, текст якого має f.Bytes байтів.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		_, _ = fmt.Fprint(w, `{"ok":true,"result":[{"update_id":9000001,"message":{"message_id":1,"from":{"id":1},"chat":{"id":1,"type":"private"},"text":"`)
		chunk := []byte(strings.Repeat("a", 64*1024))
		for sent := 0; sent < f.Bytes; sent += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
		_, _ = fmt.Fprint(w, `"}}]}`)
	}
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

	if method == "getUpdates" {
		s.readyOne.Do(func() { close(s.ready) })
	}
	if f := s.takeFault(method); f != nil {
		s.applyFault(w, f)
		return
	}

	switch method {
	case "getUpdates":
		deadline := time.After(300 * time.Millisecond)
		for {
			s.mu.Lock()
			var out []telegram.Update
			kept := s.pending[:0]
			for _, p := range s.pending {
				switch {
				case p.force:
					out = append(out, p.u) // повторна доставка: один раз, незалежно від offset
				case p.u.UpdateID >= body.Offset:
					out = append(out, p.u)
					kept = append(kept, p)
				}
			}
			s.pending = kept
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
	case "getMe":
		writeJSON(w, 200, map[string]any{"ok": true, "result": map[string]any{"id": 777000, "is_bot": true, "username": "fakegram_bot"}})
	case "deleteMessage":
		s.mu.Lock()
		s.deleted = append(s.deleted, Deletion{body.ChatID, body.MessageID})
		s.mu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true, "result": true})
	default: // answerCallbackQuery, setMyCommands, ...
		writeJSON(w, 200, map[string]any{"ok": true, "result": true})
	}
}

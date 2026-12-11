package telegram

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testToken = "123456:TEST_TOKEN_abc-DEF"

// mock-сервер Telegram: віддає заготовлені відповіді по черзі, запам'ятовує запити.
type mockTelegram struct {
	mu        sync.Mutex
	responses []func(w http.ResponseWriter)
	paths     []string
	bodies    []map[string]any
}

func (m *mockTelegram) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var body map[string]any
	_ = json.NewDecoder(r.Body).Decode(&body)
	m.paths = append(m.paths, r.URL.Path)
	m.bodies = append(m.bodies, body)
	if len(m.responses) == 0 {
		_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
		return
	}
	f := m.responses[0]
	m.responses = m.responses[1:]
	f(w)
}

func okUpdates(ids ...int64) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		ups := []map[string]any{}
		for _, id := range ids {
			ups = append(ups, map[string]any{"update_id": id, "message": map[string]any{
				"message_id": id, "from": map[string]any{"id": 1}, "chat": map[string]any{"id": 1, "type": "private"}, "text": "hi"}})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": ups})
	}
}

func tooMany(retryAfter int) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after ` +
			string(rune('0'+retryAfter)) + `","parameters":{"retry_after":` + string(rune('0'+retryAfter)) + `}}`))
	}
}

func TestClientTimeoutsMatchSpec(t *testing.T) {
	c := NewClient(testToken, "")
	if c.http.Timeout != 35*time.Second || PollTimeoutSec != 30 {
		t.Fatalf("want http timeout 35s and poll timeout 30s, got %v / %d", c.http.Timeout, PollTimeoutSec)
	}
}

func TestGetUpdatesSendsTimeoutAndOffset(t *testing.T) {
	m := &mockTelegram{responses: []func(http.ResponseWriter){okUpdates(10)}}
	srv := httptest.NewServer(m)
	defer srv.Close()
	c := NewClient(testToken, srv.URL)
	ups, err := c.GetUpdates(context.Background(), 5, 30)
	if err != nil || len(ups) != 1 || ups[0].UpdateID != 10 {
		t.Fatalf("%v %v", ups, err)
	}
	if m.paths[0] != "/bot"+testToken+"/getUpdates" {
		t.Fatalf("path %s", m.paths[0])
	}
	if m.bodies[0]["timeout"].(float64) != 30 || m.bodies[0]["offset"].(float64) != 5 {
		t.Fatalf("body %v", m.bodies[0])
	}
}

// NFR-06: на 429 опитування призупиняється рівно на retry_after.
func TestPollerPausesOn429(t *testing.T) {
	m := &mockTelegram{responses: []func(http.ResponseWriter){tooMany(3), okUpdates(1)}}
	srv := httptest.NewServer(m)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var sleeps []time.Duration
	var handled []int64
	p := &Poller{
		Client: NewClient(testToken, srv.URL),
		Handler: func(_ context.Context, u Update) {
			handled = append(handled, u.UpdateID)
			cancel()
		},
		Sleep: func(_ context.Context, d time.Duration) { sleeps = append(sleeps, d) },
	}
	p.Run(ctx)
	if len(sleeps) != 1 || sleeps[0] != 3*time.Second {
		t.Fatalf("expected one pause of 3s, got %v", sleeps)
	}
	if len(handled) != 1 || handled[0] != 1 {
		t.Fatalf("polling must resume after pause: %v", handled)
	}
}

func TestPollerExponentialBackoffOnNetworkErrors(t *testing.T) {
	m := &mockTelegram{}
	for i := 0; i < 4; i++ {
		m.responses = append(m.responses, func(w http.ResponseWriter) {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":500,"description":"boom"}`))
		})
	}
	m.responses = append(m.responses, okUpdates(1))
	srv := httptest.NewServer(m)
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	var sleeps []time.Duration
	p := &Poller{
		Client:  NewClient(testToken, srv.URL),
		Handler: func(context.Context, Update) { cancel() },
		Sleep:   func(_ context.Context, d time.Duration) { sleeps = append(sleeps, d) },
	}
	p.Run(ctx)
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 4 * time.Second}
	if len(sleeps) != len(want) {
		t.Fatalf("sleeps %v", sleeps)
	}
	for i := range want {
		if sleeps[i] != want[i] {
			t.Fatalf("sleeps %v want %v", sleeps, want)
		}
	}
}

// Ідемпотентність: повторне оновлення з тим самим update_id обробляється один раз.
func TestPollerIgnoresDuplicateUpdates(t *testing.T) {
	m := &mockTelegram{responses: []func(http.ResponseWriter){okUpdates(1, 2), okUpdates(2, 3)}}
	srv := httptest.NewServer(m)
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var handled []int64
	p := &Poller{Client: NewClient(testToken, srv.URL), Handler: func(_ context.Context, u Update) {
		handled = append(handled, u.UpdateID)
		if u.UpdateID == 3 {
			cancel()
		}
	}}
	p.Run(ctx)
	if len(handled) != 3 || handled[0] != 1 || handled[1] != 2 || handled[2] != 3 {
		t.Fatalf("handled %v", handled)
	}
	// offset у другому запиті = last+1.
	if m.bodies[1]["offset"].(float64) != 3 {
		t.Fatalf("offset %v", m.bodies[1]["offset"])
	}
}

// NFR-04: токен не потрапляє в текст помилки (url.Error містить повний URL).
func TestErrorsDoNotLeakBotToken(t *testing.T) {
	c := NewClient(testToken, "http://127.0.0.1:1") // порт закритий
	_, err := c.GetUpdates(context.Background(), 0, 0)
	if err == nil {
		t.Fatal("expected network error")
	}
	if strings.Contains(err.Error(), testToken) || strings.Contains(err.Error(), "TEST_TOKEN") {
		t.Fatalf("bot token leaked in error: %v", err)
	}
}

func TestSendMessageAndDelete(t *testing.T) {
	m := &mockTelegram{responses: []func(http.ResponseWriter){
		func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":77}}`)) },
		func(w http.ResponseWriter) { _, _ = w.Write([]byte(`{"ok":true,"result":true}`)) },
	}}
	srv := httptest.NewServer(m)
	defer srv.Close()
	c := NewClient(testToken, srv.URL)
	id, err := c.SendMessage(context.Background(), 5, "hello", SendOptions{ParseMode: "HTML"})
	if err != nil || id != 77 {
		t.Fatalf("%d %v", id, err)
	}
	if m.bodies[0]["parse_mode"] != "HTML" || m.bodies[0]["chat_id"].(float64) != 5 {
		t.Fatalf("%v", m.bodies[0])
	}
	if err := c.DeleteMessage(context.Background(), 5, 77); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(m.paths[1], "/deleteMessage") {
		t.Fatal(m.paths[1])
	}
}

func TestAPIErrorIsTyped(t *testing.T) {
	m := &mockTelegram{responses: []func(http.ResponseWriter){tooMany(7)}}
	srv := httptest.NewServer(m)
	defer srv.Close()
	_, err := NewClient(testToken, srv.URL).GetUpdates(context.Background(), 0, 0)
	ae, ok := err.(*APIError)
	if !ok || ae.Code != 429 || ae.RetryAfter != 7 {
		t.Fatalf("%#v", err)
	}
}

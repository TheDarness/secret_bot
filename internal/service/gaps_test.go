package service

import (
	"errors"
	"testing"
	"time"

	"secretbot/internal/domain"
	"secretbot/internal/ratelimit"
	"secretbot/internal/storage"
)

type failingCrypto struct {
	encErr, genErr error
}

func (f failingCrypto) Encrypt(p []byte) ([]byte, error) {
	if f.encErr != nil {
		return nil, f.encErr
	}
	return append([]byte("enc:"), p...), nil
}
func (f failingCrypto) Decrypt(b []byte) ([]byte, error) { return b[4:], nil }
func (f failingCrypto) GenerateCode(int64) (string, error) {
	if f.genErr != nil {
		return "", f.genErr
	}
	return "AAAAAAAAAAAAAAAAAAAA", nil
}

// Відмова шифрування: помилка віддається, у сховищі нічого немає, буфер секрету затертий.
func TestCreateSecretEncryptionFailureStoresNothing(t *testing.T) {
	boom := errors.New("cipher unavailable")
	repo := storage.New()
	svc := New(failingCrypto{encErr: boom}, repo, ratelimit.New(), nil)
	mustStart(t, svc, 1)
	_ = svc.SelectTTL(1, time.Hour)
	buf := []byte("secret-to-lose")
	if _, err := svc.CreateSecret(1, 1, buf); !errors.Is(err, boom) {
		t.Fatalf("want encryption error, got %v", err)
	}
	if repo.Len() != 0 {
		t.Fatal("nothing may be stored after encryption failure")
	}
	for _, b := range buf {
		if b != 0 {
			t.Fatal("plaintext buffer must be wiped even on failure")
		}
	}
}

func TestCreateSecretCodeGenerationFailureStoresNothing(t *testing.T) {
	boom := errors.New("rng unavailable")
	repo := storage.New()
	svc := New(failingCrypto{genErr: boom}, repo, ratelimit.New(), nil)
	mustStart(t, svc, 1)
	_ = svc.SelectTTL(1, time.Hour)
	if _, err := svc.CreateSecret(1, 1, []byte("x")); !errors.Is(err, boom) {
		t.Fatalf("got %v", err)
	}
	if repo.Len() != 0 {
		t.Fatal("no record without a code")
	}
}

func TestAskCustomTTLRequiresActiveChoice(t *testing.T) {
	e := newEnv(t)
	if err := e.svc.AskCustomTTL(1); err != domain.ErrInvalidState {
		t.Fatalf("got %v", err)
	}
}

// FR-08: невалідний формат у /revoke — відмова й облік спроби (anti-enumeration).
func TestRevokeMalformedCodeCountsAsFailure(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		if _, err := e.svc.Revoke(9, "bad"); err != domain.ErrInvalidCode {
			t.Fatalf("got %v", err)
		}
	}
	if _, err := e.svc.Revoke(9, "bad"); err != domain.ErrRateLimitExceeded {
		t.Fatalf("6th attempt must be blocked, got %v", err)
	}
}

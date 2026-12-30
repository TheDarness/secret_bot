// Package domain містить спільні сутності, константи та типізовані помилки.
package domain

import (
	"errors"
	"time"
)

const (
	// MaxSecretRunes — ліміт тексту секрету (ліміт повідомлення Telegram Bot API).
	MaxSecretRunes = 4096

	MinTTL     = time.Minute
	MaxTTL     = 24 * time.Hour
	DefaultTTL = time.Hour

	// Структура коду: [тег відправника][випадкова частина].
	CodeTagLen    = 4
	CodeRandomLen = 16
	CodeLen       = CodeTagLen + CodeRandomLen

	// MinEntropyBits — мінімальний поріг ентропії (вимога NFR-01 — строго більше).
	MinEntropyBits = 64

	Base62Alphabet = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

	// Rate Limiter.
	MaxFailedAttempts = 5
	AttemptWindow     = 60 * time.Second
	BlockDuration     = 10 * time.Minute

	// Квоти (ЛР №11, DAST-05): захист від виснаження пам'яті.
	MaxActiveSecretsPerUser = 20
	MaxTotalSecrets         = 10_000 // межа, під яку виміряно NFR-08 (10 000 записів ≈ 164 МБ)

	// SessionIdleTimeout — через скільки неактивності діалог створення скидається.
	SessionIdleTimeout = 15 * time.Minute

	// CodeMessageDeleteDelay — через скільки після прочитання видаляється повідомлення з кодом.
	CodeMessageDeleteDelay = 60 * time.Second
)

// Типізовані сентинел-помилки.
var (
	ErrSecretNotFound     = errors.New("secret not found")
	ErrTTLAlreadyExpired  = errors.New("secret ttl already expired")
	ErrRateLimitExceeded  = errors.New("rate limit exceeded")
	ErrTextTooLong        = errors.New("secret text too long")
	ErrEmptySecret        = errors.New("secret text is empty")
	ErrUnauthorizedRevoke = errors.New("revoke by non-author")
	ErrInvalidCode        = errors.New("invalid code format")
	ErrInvalidTTL         = errors.New("invalid ttl")
	ErrInvalidState       = errors.New("invalid dialog state")
	ErrCodeCollision      = errors.New("code collision")
	ErrDecrypt            = errors.New("decryption failed")
	ErrQuotaExceeded      = errors.New("active secrets quota exceeded")
	ErrStorageFull        = errors.New("storage capacity reached")
)

// Record — запис у сховищі. Відкритого тексту та коду тут немає.
type Record struct {
	Blob          []byte // nonce || ciphertext || tag
	CreatedAt     time.Time
	ExpiresAt     time.Time
	SenderID      int64 // для авторизації /revoke
	ChatID        int64 // чат, куди бот надсилав код
	CodeMessageID int64 // повідомлення з кодом (для автовидалення)
}

// IsValidCodeFormat перевіряє довжину та алфавіт Base62.
func IsValidCodeFormat(code string) bool {
	if len(code) != CodeLen {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		if !ok {
			return false
		}
	}
	return true
}

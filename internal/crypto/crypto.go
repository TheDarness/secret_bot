// Package crypto — AES-256-GCM, генерація кодів Base62, SHA-256.
package crypto

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strconv"

	"secretbot/internal/domain"
)

const KeySize = 32

type Engine struct {
	aead cipher.AEAD
	key  []byte
}

// NewEngine створює рушій з 32-байтним ключем (ключ копіюється).
func NewEngine(key []byte) (*Engine, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("master key must be %d bytes, got %d", KeySize, len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	k := make([]byte, KeySize)
	copy(k, key)
	return &Engine{aead: aead, key: k}, nil
}

// Encrypt повертає nonce(12) || ciphertext || tag(16). Вхідний plaintext НЕ затирається.
func (e *Engine) Encrypt(plaintext []byte) ([]byte, error) {
	nonce := make([]byte, e.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return e.aead.Seal(nonce, nonce, plaintext, nil), nil
}

// Decrypt розшифровує блок; будь-яке спотворення дає domain.ErrDecrypt.
func (e *Engine) Decrypt(blob []byte) ([]byte, error) {
	ns := e.aead.NonceSize()
	if len(blob) < ns+e.aead.Overhead() {
		return nil, domain.ErrDecrypt
	}
	pt, err := e.aead.Open(nil, blob[:ns], blob[ns:], nil)
	if err != nil {
		return nil, domain.ErrDecrypt
	}
	return pt, nil
}

// SenderTag — детермінований 4-символьний тег, прив'язаний до ID відправника
// (HMAC-SHA256 з майстер-ключем, тому ID з коду не відновлюється).
func (e *Engine) SenderTag(senderID int64) string {
	mac := hmac.New(sha256.New, e.key)
	mac.Write([]byte("sender-tag:" + strconv.FormatInt(senderID, 10)))
	sum := mac.Sum(nil)
	tag := make([]byte, domain.CodeTagLen)
	for i := range tag {
		tag[i] = domain.Base62Alphabet[int(sum[i])%62]
	}
	return string(tag)
}

// GenerateCode: тег відправника + 16 випадкових символів Base62 (crypto/rand).
func (e *Engine) GenerateCode(senderID int64) (string, error) {
	rnd, err := randomBase62(domain.CodeRandomLen)
	if err != nil {
		return "", err
	}
	return e.SenderTag(senderID) + rnd, nil
}

// randomBase62 — рівномірний вибір символів (rejection sampling, без modulo bias).
func randomBase62(n int) (string, error) {
	const limit = 248 // 62*4
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if b >= limit {
				continue
			}
			out = append(out, domain.Base62Alphabet[int(b)%62])
			if len(out) == n {
				break
			}
		}
	}
	return string(out), nil
}

// HashCode — SHA-256 коду у hex (64 символи); ключ запису у сховищі.
func HashCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

// EntropyBits — ентропія n символів Base62.
func EntropyBits(n int) float64 { return float64(n) * math.Log2(62) }

// Wipe затирає байтовий зріз нулями (best effort).
func Wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// ParseKeyHex розбирає ключ із 64 hex-символів.
func ParseKeyHex(s string) ([]byte, error) {
	k, err := hex.DecodeString(s)
	if err != nil {
		return nil, errors.New("MASTER_SECRET_KEY must be hex-encoded")
	}
	if len(k) != KeySize {
		return nil, fmt.Errorf("MASTER_SECRET_KEY must decode to %d bytes (64 hex chars)", KeySize)
	}
	return k, nil
}

// Package config читає BOT_TOKEN та MASTER_SECRET_KEY зі змінних середовища.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"strings"

	"secretbot/internal/crypto"
)

type Config struct {
	BotToken  string
	MasterKey []byte
}

// LoadDotEnv зчитує KEY=VALUE з файлу (якщо він є), не перезаписуючи вже задані змінні.
func LoadDotEnv(path string) error {
	f, err := os.Open(path) // #nosec G304 -- шлях задає розробник (єдиний виклик — літерал ".env" у cmd/bot), не користувацький ввід; реєстр SAST-02
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.Trim(strings.TrimSpace(v), `"'`)
		if _, exists := os.LookupEnv(k); !exists {
			if err := os.Setenv(k, v); err != nil {
				return fmt.Errorf("%s: invalid variable name on line %d", path, lineNo) // значення не друкуємо
			}
		}
	}
	return sc.Err()
}

// FromEnv перевіряє наявність змінних; за відсутності — інформативна помилка (значення не друкуються).
func FromEnv() (*Config, error) {
	token := strings.TrimSpace(os.Getenv("BOT_TOKEN"))
	if token == "" {
		return nil, errors.New("environment variable BOT_TOKEN is not set")
	}
	keyHex := strings.TrimSpace(os.Getenv("MASTER_SECRET_KEY"))
	if keyHex == "" {
		return nil, errors.New("environment variable MASTER_SECRET_KEY is not set (expected 64 hex chars, e.g. `openssl rand -hex 32`)")
	}
	key, err := crypto.ParseKeyHex(keyHex)
	if err != nil {
		return nil, err
	}
	return &Config{BotToken: token, MasterKey: key}, nil
}

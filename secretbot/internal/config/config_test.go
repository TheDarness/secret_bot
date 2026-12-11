package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFromEnvMissingVariables(t *testing.T) {
	t.Setenv("BOT_TOKEN", "")
	t.Setenv("MASTER_SECRET_KEY", "")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "BOT_TOKEN") {
		t.Fatalf("want BOT_TOKEN error, got %v", err)
	}
	t.Setenv("BOT_TOKEN", "123456:TESTTOKEN")
	if _, err := FromEnv(); err == nil || !strings.Contains(err.Error(), "MASTER_SECRET_KEY") {
		t.Fatalf("want MASTER_SECRET_KEY error, got %v", err)
	}
}

func TestFromEnvBadKeyDoesNotEchoValue(t *testing.T) {
	t.Setenv("BOT_TOKEN", "123456:TESTTOKEN")
	t.Setenv("MASTER_SECRET_KEY", "not-hex-SUPERSECRET")
	_, err := FromEnv()
	if err == nil || strings.Contains(err.Error(), "SUPERSECRET") {
		t.Fatalf("error must exist and must not leak the value: %v", err)
	}
}

func TestFromEnvOK(t *testing.T) {
	t.Setenv("BOT_TOKEN", "123456:TESTTOKEN")
	t.Setenv("MASTER_SECRET_KEY", strings.Repeat("42", 32))
	cfg, err := FromEnv()
	if err != nil || len(cfg.MasterKey) != 32 || cfg.BotToken == "" {
		t.Fatalf("unexpected: %v %+v", err, cfg)
	}
}

func TestLoadDotEnv(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".env")
	_ = os.WriteFile(p, []byte("# comment\nDOTENV_A=\"one\"\nDOTENV_B=two\nDOTENV_KEEP=file\n"), 0o600)
	os.Unsetenv("DOTENV_A")
	os.Unsetenv("DOTENV_B")
	t.Setenv("DOTENV_KEEP", "env")
	if err := LoadDotEnv(p); err != nil {
		t.Fatal(err)
	}
	defer os.Unsetenv("DOTENV_A")
	defer os.Unsetenv("DOTENV_B")
	if os.Getenv("DOTENV_A") != "one" || os.Getenv("DOTENV_B") != "two" || os.Getenv("DOTENV_KEEP") != "env" {
		t.Fatal("dotenv parsing wrong")
	}
	if err := LoadDotEnv(filepath.Join(t.TempDir(), "missing")); err != nil {
		t.Fatal("missing .env must not be an error")
	}
}

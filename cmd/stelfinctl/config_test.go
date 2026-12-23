package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
)

// checkEnv is a complete, valid environment whose secrets are distinctive
// enough that finding one in the output can only be a leak. The database URL
// points nowhere: config check must not need to reach it.
func checkEnv(t *testing.T) map[string]string {
	t.Helper()
	env := map[string]string{
		"STELFIN_BASE_URL":             "https://stelfin.example",
		"STELFIN_DATABASE_URL":         "postgres://stelfin@db.invalid:5432/stelfin",
		"STELFIN_TREASURY_SEED":        keypair.MustRandom().Seed(),
		"STELFIN_ASSET_ISSUER":         keypair.MustRandom().Address(),
		"STELFIN_CONFIRM_TOKEN_SECRET": "confirmsecret-9d1f6a3c7e20b845f1c96e0a2d7b4c13",
		"STELFIN_WEBAUTH_SEED":         keypair.MustRandom().Seed(),
		"STELFIN_TELEGRAM_BOT_TOKEN":   "424242:telegramtoken-b71c0e95fa2d",
		"STELFIN_TELEGRAM_WEBHOOK_SECRET": strings.Repeat("w", 8) +
			"webhooksecret-5e8a1f0c3b9d7246",
		"ANTHROPIC_API_KEY": "sk-ant-apikey-6c2e9b1d4f7a0835",
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
	return env
}

func TestConfigCheckPrintsTheRedactedConfig(t *testing.T) {
	env := checkEnv(t)

	var out, errOut bytes.Buffer
	if code := configCommand([]string{"check"}, &out, &errOut); code != 0 {
		t.Fatalf("exit %d, want 0; stderr: %s", code, errOut.String())
	}
	if errOut.Len() != 0 {
		t.Errorf("a valid environment wrote to stderr: %s", errOut.String())
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	keys := make([]string, len(lines))
	for i, l := range lines {
		k, _, ok := strings.Cut(l, "=")
		if !ok {
			t.Fatalf("line %q is not key=value", l)
		}
		keys[i] = k
	}
	if !slices.IsSorted(keys) {
		t.Errorf("keys are not sorted: %v", keys)
	}
	for _, want := range []string{"base_url=https://stelfin.example", "network=testnet", "telegram=true", "web_auth=true"} {
		if !slices.Contains(lines, want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}

	for _, name := range []string{
		"STELFIN_TREASURY_SEED", "STELFIN_CONFIRM_TOKEN_SECRET", "STELFIN_WEBAUTH_SEED",
		"STELFIN_TELEGRAM_BOT_TOKEN", "STELFIN_TELEGRAM_WEBHOOK_SECRET", "ANTHROPIC_API_KEY",
	} {
		secret := env[name]
		if secret == "" {
			t.Fatalf("test bug: %s is empty and would match anything", name)
		}
		if strings.Contains(out.String(), secret) {
			t.Errorf("config check printed the value of %s:\n%s", name, out.String())
		}
	}
}

func TestConfigCheckReportsAnInvalidEnvironment(t *testing.T) {
	checkEnv(t)
	t.Setenv("STELFIN_BASE_URL", "")
	t.Setenv("STELFIN_NETWORK", "moonnet")

	var out, errOut bytes.Buffer
	if code := configCommand([]string{"check"}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if out.Len() != 0 {
		t.Errorf("an invalid environment printed a configuration:\n%s", out.String())
	}
	if !strings.Contains(errOut.String(), "STELFIN_NETWORK") {
		t.Errorf("the error does not name the bad variable: %s", errOut.String())
	}

	// Every missing required variable, in one pass.
	t.Setenv("STELFIN_NETWORK", "")
	errOut.Reset()
	if code := configCommand([]string{"check"}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d with a missing variable, want 1", code)
	}
	if !strings.Contains(errOut.String(), "STELFIN_BASE_URL") {
		t.Errorf("the error does not name the missing variable: %s", errOut.String())
	}
}

func TestConfigCheckUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"show"}, {"check", "extra"}} {
		var errOut bytes.Buffer
		if code := configCommand(args, &bytes.Buffer{}, &errOut); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
		if !strings.Contains(errOut.String(), "config check") {
			t.Errorf("%v: usage does not mention config check: %s", args, errOut.String())
		}
	}
}

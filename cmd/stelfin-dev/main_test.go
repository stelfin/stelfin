package main

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func TestClearPlaceholders(t *testing.T) {
	t.Run("unsets literal .env.example placeholders and logs", func(t *testing.T) {
		t.Setenv("STELFIN_TREASURY_SEED", "S...")
		t.Setenv("STELFIN_ASSET_ISSUER", "G...")

		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
		clearPlaceholders(log)

		if got := os.Getenv("STELFIN_TREASURY_SEED"); got != "" {
			t.Fatalf("STELFIN_TREASURY_SEED = %q, want empty", got)
		}
		if got := os.Getenv("STELFIN_ASSET_ISSUER"); got != "" {
			t.Fatalf("STELFIN_ASSET_ISSUER = %q, want empty", got)
		}
		out := buf.String()
		if !strings.Contains(out, "STELFIN_TREASURY_SEED") || !strings.Contains(out, "STELFIN_ASSET_ISSUER") {
			t.Fatalf("expected log output to mention cleared variables, got %q", out)
		}
	})

	t.Run("preserves non-placeholder values", func(t *testing.T) {
		const seed = "SBEXAMPLEVALIDSEEDVALUE"
		const issuer = "GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5"
		t.Setenv("STELFIN_TREASURY_SEED", seed)
		t.Setenv("STELFIN_ASSET_ISSUER", issuer)

		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
		clearPlaceholders(log)

		if got := os.Getenv("STELFIN_TREASURY_SEED"); got != seed {
			t.Fatalf("STELFIN_TREASURY_SEED = %q, want %q", got, seed)
		}
		if got := os.Getenv("STELFIN_ASSET_ISSUER"); got != issuer {
			t.Fatalf("STELFIN_ASSET_ISSUER = %q, want %q", got, issuer)
		}
		if buf.Len() != 0 {
			t.Fatalf("expected no log output for real values, got %q", buf.String())
		}
	})
}

package app

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestWarnUnknownVariables(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))

	warnUnknownVariables(log, []string{
		"STELFIN_MAX_DAILLY=5000",
		"STELFIN_MAX_PAYMENT=100",
		"STELFIN_ENTIRELY_MADE_UP=1",
		"HOME=/root",
	})

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want one warning per unknown variable (2), got %d:\n%s", len(lines), buf.String())
	}
	if l := lines[0]; !strings.Contains(l, "level=WARN") ||
		!strings.Contains(l, "variable=STELFIN_ENTIRELY_MADE_UP") || strings.Contains(l, "did you mean") {
		t.Errorf("warning for a name with no close match: %s", l)
	}
	if l := lines[1]; !strings.Contains(l, "level=WARN") ||
		!strings.Contains(l, "variable=STELFIN_MAX_DAILLY") ||
		!strings.Contains(l, "did you mean STELFIN_MAX_DAILY?") ||
		!strings.Contains(l, "suggestion=STELFIN_MAX_DAILY") {
		t.Errorf("warning for STELFIN_MAX_DAILLY does not name STELFIN_MAX_DAILY: %s", l)
	}
	if strings.Contains(buf.String(), "5000") {
		t.Error("a warning echoed a variable's value; only names may be logged")
	}
}

func TestWarnUnknownVariablesQuietWhenAllKnown(t *testing.T) {
	var buf bytes.Buffer
	warnUnknownVariables(slog.New(slog.NewTextHandler(&buf, nil)), []string{"STELFIN_NETWORK=testnet", "PATH=/bin"})
	if buf.Len() != 0 {
		t.Fatalf("expected no warnings, got:\n%s", buf.String())
	}
}

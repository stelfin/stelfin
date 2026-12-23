package ingestion

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stelfin/stelfin/ledger/store"
)

// scriptedSource fails until recoverAt on the clock it shares with the test.
type scriptedSource struct {
	clock     *time.Time
	recoverAt time.Time
}

func (s scriptedSource) Name() string { return "scripted" }

func (s scriptedSource) Fetch(context.Context, string, uint) ([]Record, error) {
	if s.clock.Before(s.recoverAt) {
		return nil, errors.New("endpoint unreachable")
	}
	return nil, nil
}

func TestASourceThatKeepsFailingIsWarnedAboutAgain(t *testing.T) {
	var logs bytes.Buffer
	in, err := New(store.New(testPool), testPool, Config{Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if err != nil {
		t.Fatalf("new ingester: %v", err)
	}

	start := time.Unix(1_700_000_000, 0)
	clock := start
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var warnedAt []time.Duration
	seen := 0
	in.now = func() time.Time { return clock }
	in.wait = func(context.Context, time.Duration) error {
		if n := strings.Count(logs.String(), "still failing"); n > seen {
			seen = n
			warnedAt = append(warnedAt, clock.Sub(start))
		}
		if strings.Contains(logs.String(), "reading its source again") {
			cancel()
			return ctx.Err()
		}
		clock = clock.Add(time.Minute)
		return nil
	}

	err = in.Run(ctx, scriptedSource{clock: &clock, recoverAt: start.Add(70 * time.Minute)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run: %v", err)
	}
	want := []time.Duration{5 * time.Minute, 35 * time.Minute, 65 * time.Minute}
	if len(warnedAt) != len(want) {
		t.Fatalf("warned at %v, want %v", warnedAt, want)
	}
	for i := range want {
		if warnedAt[i] != want[i] {
			t.Errorf("warned at %v, want %v", warnedAt, want)
		}
	}
	if n := strings.Count(logs.String(), "reading its source again"); n != 1 {
		t.Errorf("%d recovery lines", n)
	}
}

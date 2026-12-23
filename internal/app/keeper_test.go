package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stelfin/stelfin/api"
)

// Every outcome of a pass is said, and a failing one does not end the loop.
func TestKeepContractsAliveReportsEveryPass(t *testing.T) {
	log, out := logged()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	passes := 0
	keepContractsAlive(ctx, func(context.Context) ([]api.Kept, error) {
		passes++
		switch passes {
		case 1:
			return nil, errors.New("rpc is down")
		case 2:
			return []api.Kept{{What: "code", Problem: "no funds"}, {What: "treasury"}}, nil
		}
		cancel()
		return nil, nil
	}, time.Millisecond, log)

	if passes != 3 {
		t.Fatalf("passes = %d, want 3", passes)
	}
	for _, line := range []string{"could not check", "rpc is down", "was not extended", "extended the treasury contract"} {
		if !strings.Contains(out.String(), line) {
			t.Errorf("nothing said %q:\n%s", line, out)
		}
	}
}

// A deployment with no configuration says why and starts nothing.
func TestRunRefusesAnUnconfiguredDeployment(t *testing.T) {
	for _, name := range []string{"STELFIN_DATABASE_URL", "STELFIN_BASE_URL", "STELFIN_TREASURY_SEED"} {
		t.Setenv(name, "")
	}
	log, _ := logged()
	if err := Run(log); err == nil {
		t.Fatal("started with no configuration")
	}
}

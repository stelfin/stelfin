package settlement

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	protocol "github.com/stellar/go-stellar-sdk/protocols/rpc"
)

// busyRPC is an RPC endpoint that refuses the first simulations it is sent, with
// the code and message given, and answers the ones after. It is a real HTTP
// server because what is being tested is how a refusal survives the RPC client.
func busyRPC(t *testing.T, refusals int32, code int, message string) (string, *atomic.Int32) {
	t.Helper()
	var asked atomic.Int32
	answer := protocol.SimulateTransactionResponse{
		TransactionDataXDR: footprint(t, 12_345),
		MinResourceFee:     12_345,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID json.RawMessage `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": req.ID}
		if asked.Add(1) <= refusals {
			reply["error"] = map[string]any{"code": code, "message": message}
		} else {
			reply["result"] = answer
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(reply)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &asked
}

func shortWaits(t *testing.T) {
	t.Helper()
	before := simulateWaits
	simulateWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { simulateWaits = before })
}

func TestSimulateAsksAgainWhileTheEndpointIsBusy(t *testing.T) {
	const full = "preflight queue full; retry later"

	for name, tc := range map[string]struct {
		refusals  int32
		code      int
		wantAsked int32
		wantErr   bool
		wantBusy  bool
	}{
		"busy, then free":          {refusals: 2, code: -32004, wantAsked: 3},
		"busy throughout":          {refusals: 100, code: -32004, wantAsked: 4, wantErr: true, wantBusy: true},
		"any other error is final": {refusals: 100, code: -32603, wantAsked: 1, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			shortWaits(t)
			url, asked := busyRPC(t, tc.refusals, tc.code, full)
			client, err := sorobanClient(t, &fakeRPC{}).DialSoroban(url, nil)
			if err != nil {
				t.Fatalf("DialSoroban: %v", err)
			}
			_, err = client.Simulate(context.Background(), contractCall(t))
			if (err != nil) != tc.wantErr {
				t.Errorf("error = %v, want one: %v", err, tc.wantErr)
			}
			if errors.Is(err, ErrTryAgainLater) != tc.wantBusy {
				t.Errorf("error = %v, want ErrTryAgainLater: %v", err, tc.wantBusy)
			}
			if got := asked.Load(); got != tc.wantAsked {
				t.Errorf("asked %d times, want %d", got, tc.wantAsked)
			}
		})
	}
}

// A person who has stopped waiting is not kept waiting by the endpoint.
func TestSimulateStopsAskingWhenTheCallerDoes(t *testing.T) {
	url, _ := busyRPC(t, 100, -32004, "preflight queue full; retry later")
	client, err := sorobanClient(t, &fakeRPC{}).DialSoroban(url, nil)
	if err != nil {
		t.Fatalf("DialSoroban: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	if _, err := client.Simulate(ctx, contractCall(t)); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want the caller's deadline", err)
	}
	if took := time.Since(began); took > 900*time.Millisecond {
		t.Errorf("went on for %s after the caller gave up", took)
	}
}

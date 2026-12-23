package ingestion

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/protocols/horizon/base"
	"github.com/stellar/go-stellar-sdk/protocols/horizon/operations"

	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

// flakySource fails a set number of times and then has nothing to say.
type flakySource struct{ failures int }

func (s *flakySource) Name() string { return "flaky" }

func (s *flakySource) Fetch(context.Context, string, uint) ([]Record, error) {
	if s.failures > 0 {
		s.failures--
		return nil, errors.New("endpoint unreachable")
	}
	return nil, nil
}

func TestRunBacksOffSaysSoOnceAndRecovers(t *testing.T) {
	var logs bytes.Buffer
	in, err := New(store.New(testPool), testPool, Config{
		PollInterval: 7 * time.Second,
		Logger:       slog.New(slog.NewTextHandler(&logs, nil)),
	})
	must(t, err, "new ingester")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var waits []time.Duration
	in.wait = func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		if d == 7*time.Second {
			cancel()
			return ctx.Err()
		}
		return nil
	}

	if err := in.Run(ctx, &flakySource{failures: 4}); !errors.Is(err, context.Canceled) {
		t.Fatalf("run: %v", err)
	}
	if len(waits) != 5 {
		t.Fatalf("waits = %v, want four backoffs and a poll", waits)
	}
	for n, full := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second} {
		if waits[n] < full/2 || waits[n] > full {
			t.Errorf("wait %d = %s, want within [%s, %s]", n, waits[n], full/2, full)
		}
	}
	for line, want := range map[string]int{"cannot read its source": 1, "reading its source again": 1} {
		if got := strings.Count(logs.String(), line); got != want {
			t.Errorf("%q logged %d times, want %d", line, got, want)
		}
	}
}

func TestSleepStopsWithTheContext(t *testing.T) {
	if err := sleep(context.Background(), time.Millisecond); err != nil {
		t.Errorf("sleep: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleep(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Errorf("sleep on a cancelled context: %v", err)
	}
}

func TestJitterStaysInTheUpperHalf(t *testing.T) {
	const d = 8 * time.Second
	for range 1000 {
		if got := jitter(d); got < d/2 || got > d {
			t.Fatalf("jitter(%s) = %s", d, got)
		}
	}
}

func opBase(id string) operations.Base {
	p := payment(id, "", "", "0")
	return p.Base
}

func pathPayment(id, from, to, received string, to4 base.Asset) operations.Payment {
	p := payment(id, from, to, received)
	p.Asset = to4
	return p
}

func TestPathPaymentMovements(t *testing.T) {
	from, to := keypair.MustRandom().Address(), keypair.MustRandom().Address()
	usdc := base.Asset{Type: "credit_alphanum4", Code: "USDC", Issuer: testIssuer}
	xlm := base.Asset{Type: "native"}

	for name, c := range map[string]struct {
		from, to   string
		sent, got  base.Asset
		strictSend bool
	}{
		"strict receive":           {from: from, to: to, sent: xlm, got: usdc},
		"strict send":              {from: from, to: to, sent: usdc, got: xlm, strictSend: true},
		"same asset in and out":    {from: from, to: to, sent: usdc, got: usdc},
		"a treasury paying itself": {from: from, to: from, sent: xlm, got: usdc, strictSend: true},
	} {
		p := pathPayment("path", c.from, c.to, "5.0000000", c.got)
		var op operations.Operation = operations.PathPayment{
			Payment: p, SourceAmount: "9.0000000",
			SourceAssetType: c.sent.Type, SourceAssetCode: c.sent.Code, SourceAssetIssuer: c.sent.Issuer,
		}
		if c.strictSend {
			op = operations.PathPaymentStrictSend{
				Payment: p, SourceAmount: "9.0000000",
				SourceAssetType: c.sent.Type, SourceAssetCode: c.sent.Code, SourceAssetIssuer: c.sent.Issuer,
			}
		}
		record, err := recordOf(op)
		must(t, err, name)
		want := []Movement{
			{From: c.from, Counterparty: c.to, AssetType: c.sent.Type, AssetCode: c.sent.Code, AssetIssuer: c.sent.Issuer, Amount: money.MustParse("9")},
			{To: c.to, Counterparty: c.from, AssetType: c.got.Type, AssetCode: c.got.Code, AssetIssuer: c.got.Issuer, Amount: money.MustParse("5")},
		}
		if len(record.Movements) != 2 || record.Movements[0] != want[0] || record.Movements[1] != want[1] {
			t.Errorf("%s: movements = %+v", name, record.Movements)
		}
	}

	bad := pathPayment("bad", from, to, "not a number", usdc)
	if _, err := recordOf(operations.PathPayment{Payment: bad, SourceAmount: "1"}); err == nil {
		t.Error("an unreadable amount was accepted")
	}
	good := pathPayment("bad", from, to, "1", usdc)
	if _, err := recordOf(operations.PathPaymentStrictSend{Payment: good, SourceAmount: "x"}); err == nil {
		t.Error("an unreadable source amount was accepted")
	}
}

// Both legs of a swap post, each against the org's counterparty.
func TestIngestingASwapBooksBothLegs(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	f.horizon.pages = map[string]operations.OperationsPage{"": page(
		payment("fund", keypair.MustRandom().Address(), f.userAddr, "100.0000000"),
		operations.PathPaymentStrictSend{
			Payment: pathPayment("swap", f.userAddr, f.userAddr, "25.0000000",
				base.Asset{Type: "native"}),
			SourceAmount: "40.0000000", SourceAssetType: "credit_alphanum4",
			SourceAssetCode: "USDC", SourceAssetIssuer: testIssuer,
		},
	)}

	_, err := f.ing.Once(ctx, f.src)
	must(t, err, "ingest")

	if got := f.balance(t); got != money.MustParse("60") {
		t.Errorf("USDC = %s, want 60", got)
	}
	xlm, err := f.store.Ledger().EnsureAsset(ctx, "XLM", "")
	must(t, err, "XLM")
	held, err := f.store.Balance(ctx, f.org, f.member, xlm)
	must(t, err, "balance")
	if held != money.MustParse("25") {
		t.Errorf("XLM = %s, want 25", held)
	}
}

func TestMergingAWatchedAccountStopsWatchingIt(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	f.horizon.pages = map[string]operations.OperationsPage{"": page(
		payment("fund", keypair.MustRandom().Address(), f.userAddr, "10.0000000"),
		operations.AccountMerge{Base: opBase("merge"), Account: f.userAddr, Into: keypair.MustRandom().Address()},
		operations.AccountMerge{Base: opBase("stranger"), Account: keypair.MustRandom().Address()},
	)}

	n, err := f.ing.Once(ctx, f.src)
	must(t, err, "ingest")
	if n != 3 {
		t.Fatalf("consumed %d records, want 3", n)
	}
	if _, ok, err := f.store.TrackedAddress(ctx, f.userAddr); err != nil || ok {
		t.Errorf("still tracked: %v %v", ok, err)
	}
	// Horizon does not say how much a merge swept, so nothing is invented.
	if got := f.balance(t); got != money.MustParse("10") {
		t.Errorf("balance = %s, want 10", got)
	}
}

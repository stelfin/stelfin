package ingestion

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stellar/go-stellar-sdk/clients/horizonclient"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/protocols/horizon/base"
	"github.com/stellar/go-stellar-sdk/protocols/horizon/operations"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/internal/pgtest"
	"github.com/stelfin/stelfin/ledger"
	"github.com/stelfin/stelfin/ledger/store"
)

// testPGPort must differ from every other package's: `go test ./...` runs
// packages in parallel and two Postgres servers cannot share a port.
const testPGPort = 54330

var testPool *pgxpool.Pool

func TestMain(m *testing.M) {
	db, err := pgtest.Start(testPGPort, ledger.Migrate)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testPool = db.Pool

	code := m.Run()

	if err := db.Stop(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

// fakeHorizon serves canned pages keyed by the cursor requested.
type fakeHorizon struct {
	pages map[string]operations.OperationsPage
	err   error

	requested []string
}

func (f *fakeHorizon) Operations(req horizonclient.OperationRequest) (operations.OperationsPage, error) {
	f.requested = append(f.requested, req.Cursor)
	if f.err != nil {
		return operations.OperationsPage{}, f.err
	}
	return f.pages[req.Cursor], nil
}

func page(records ...operations.Operation) operations.OperationsPage {
	var p operations.OperationsPage
	p.Embedded.Records = records
	return p
}

var testIssuer = keypair.MustRandom().Address()

// payment builds a successful USDC payment operation. The paging token doubles
// as the operation id so cursor assertions read clearly.
func payment(id, from, to, amount string) operations.Payment {
	p := operations.Payment{From: from, To: to, Amount: amount}
	p.ID = id
	p.PT = id
	p.TransactionSuccessful = true
	p.TransactionHash = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	p.LedgerCloseTime = time.Unix(1700000000, 0)
	p.Asset = base.Asset{Type: "credit_alphanum4", Code: "USDC", Issuer: testIssuer}
	return p
}

type fixture struct {
	ing      *Ingester
	src      Source
	store    *store.Store
	horizon  *fakeHorizon
	org      ledger.OrgID
	usdc     ledger.AssetID
	member   ledger.AccountID
	userAddr string
	external ledger.AccountID
}

// newOrg creates a tenant for one test.
func newOrg(t *testing.T, s *store.Store, suffix string) store.Org {
	t.Helper()
	h := fnv.New64a()
	_, _ = h.Write([]byte(t.Name() + suffix))
	org, err := s.CreateOrg(context.Background(), store.CreateOrgParams{
		Slug:        fmt.Sprintf("t-%016x", h.Sum64()),
		DisplayName: t.Name() + suffix,
		Network:     "testnet",
		Channel:     chat.Telegram,
		SpaceID:     fmt.Sprintf("%d%s", h.Sum64(), suffix),
	})
	must(t, err, "create org")
	return org
}

func newFixture(t *testing.T, pages map[string]operations.OperationsPage) *fixture {
	t.Helper()
	ctx := context.Background()

	db := store.New(testPool)
	usdc, err := db.Ledger().EnsureAsset(ctx, "USDC", testIssuer)
	must(t, err, "ensure USDC")

	org := newOrg(t, db, "")
	member, err := db.EnsureAccount(ctx, org.ID, ledger.AccountMember, t.Name(), "member "+t.Name())
	must(t, err, "ensure member")
	external, err := db.EnsureAccount(ctx, org.ID, ledger.AccountExternal, "", "external")
	must(t, err, "ensure external")

	h := &fakeHorizon{pages: pages}
	ing, err := New(db, testPool, Config{PageSize: 200})
	must(t, err, "new ingester")
	// The source is named per test so each gets an independent cursor.
	src, err := NewOperationsSource(h, t.Name())
	must(t, err, "new source")

	addr := keypair.MustRandom().Address()
	must(t, ing.Track(ctx, org.ID, addr, member, store.RoleMember), "track member address")

	return &fixture{
		ing: ing, src: src, store: db, horizon: h, org: org.ID, usdc: usdc,
		member: member, userAddr: addr, external: external,
	}
}

func (f *fixture) balance(t *testing.T) money.Stroops {
	t.Helper()
	b, err := f.store.Balance(context.Background(), f.org, f.member, f.usdc)
	must(t, err, "balance")
	return b
}

func TestIngestDeposit(t *testing.T) {
	f := newFixture(t, nil)
	stranger := keypair.MustRandom().Address()
	f.horizon.pages = map[string]operations.OperationsPage{
		"": page(payment("op1", stranger, f.userAddr, "100.0000000")),
	}

	n, err := f.ing.Once(context.Background(), f.src)
	must(t, err, "ingest")
	if n != 1 {
		t.Fatalf("consumed %d records, want 1", n)
	}
	if got, want := f.balance(t), money.MustParse("100"); got != want {
		t.Errorf("user balance = %s, want %s", got, want)
	}

	ext, err := f.store.Balance(context.Background(), f.org, f.external, f.usdc)
	must(t, err, "external balance")
	if ext.Sign() != -1 {
		t.Errorf("external balance = %s, want negative: value entered the system", ext)
	}
}

// TestIngestBooksAMuxedPaymentToItsAccount: the operations are decoded from
// Horizon's own JSON, because which field holds the account and which the muxed
// address is the thing being checked.
func TestIngestBooksAMuxedPaymentToItsAccount(t *testing.T) {
	f := newFixture(t, nil)
	stranger := keypair.MustRandom().Address()
	muxed := func(address string) string {
		m, err := xdr.MuxedAccountFromAccountId(address, 7)
		must(t, err, "muxed account")
		return m.Address()
	}
	operation := func(id string, kind xdr.OperationType, extra string) operations.Operation {
		op, err := operations.UnmarshalOperation(int32(kind), []byte(fmt.Sprintf(`{
			"id": %q, "paging_token": %q, "transaction_successful": true,
			"created_at": "2023-11-14T22:13:20Z",
			"transaction_hash": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			"asset_type": "credit_alphanum4", "asset_code": "USDC", "asset_issuer": %q, %s
		}`, id, id, testIssuer, extra)))
		must(t, err, "decode operation")
		return op
	}
	to := fmt.Sprintf(`"from": %q, "to": %q, "to_muxed": %q, "to_muxed_id": "7"`, stranger, f.userAddr, muxed(f.userAddr))
	from := fmt.Sprintf(`"from": %q, "from_muxed": %q, "from_muxed_id": "7", "to": %q`, f.userAddr, muxed(f.userAddr), stranger)
	f.horizon.pages = map[string]operations.OperationsPage{
		"": page(
			operation("mx1", xdr.OperationTypePayment, `"amount": "100.0000000", `+to),
			operation("mx2", xdr.OperationTypePathPaymentStrictSend,
				`"amount": "20.0000000", "source_amount": "5.0000000", "source_asset_type": "native", `+to),
			operation("mx3", xdr.OperationTypePayment, `"amount": "30.0000000", `+from),
		),
	}

	_, err := f.ing.Once(context.Background(), f.src)
	must(t, err, "ingest")
	if got, want := f.balance(t), money.MustParse("90"); got != want {
		t.Errorf("balance = %s, want %s", got, want)
	}
}

func TestIngestWithdrawal(t *testing.T) {
	f := newFixture(t, nil)
	stranger := keypair.MustRandom().Address()
	f.horizon.pages = map[string]operations.OperationsPage{
		"":     page(payment("w-in", stranger, f.userAddr, "50.0000000")),
		"w-in": page(payment("w-out", f.userAddr, stranger, "20.0000000")),
	}

	_, err := f.ing.Once(context.Background(), f.src)
	must(t, err, "ingest deposit")
	_, err = f.ing.Once(context.Background(), f.src)
	must(t, err, "ingest withdrawal")

	if got, want := f.balance(t), money.MustParse("30"); got != want {
		t.Errorf("balance = %s, want %s", got, want)
	}
}

// TestIngestInternalSend: when both sides are ours, nothing crosses the system
// boundary and the external account must not move.
func TestIngestInternalSend(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()

	other, err := f.store.EnsureAccount(ctx, f.org, ledger.AccountMember, t.Name()+"/other", "other")
	must(t, err, "ensure other user")
	otherAddr := keypair.MustRandom().Address()
	must(t, f.ing.Track(ctx, f.org, otherAddr, other, store.RoleMember), "track other")

	stranger := keypair.MustRandom().Address()
	f.horizon.pages = map[string]operations.OperationsPage{
		"":     page(payment("s-in", stranger, f.userAddr, "80.0000000")),
		"s-in": page(payment("s-mv", f.userAddr, otherAddr, "30.0000000")),
	}

	extBefore, err := f.store.Balance(ctx, f.org, f.external, f.usdc)
	must(t, err, "external before")

	_, err = f.ing.Once(ctx, f.src)
	must(t, err, "ingest deposit")
	extAfterDeposit, err := f.store.Balance(ctx, f.org, f.external, f.usdc)
	must(t, err, "external after deposit")

	_, err = f.ing.Once(ctx, f.src)
	must(t, err, "ingest internal send")

	if got, want := f.balance(t), money.MustParse("50"); got != want {
		t.Errorf("sender balance = %s, want %s", got, want)
	}
	otherBal, err := f.store.Balance(ctx, f.org, other, f.usdc)
	must(t, err, "recipient balance")
	if want := money.MustParse("30"); otherBal != want {
		t.Errorf("recipient balance = %s, want %s", otherBal, want)
	}

	extAfterSend, err := f.store.Balance(ctx, f.org, f.external, f.usdc)
	must(t, err, "external after send")
	if extAfterSend != extAfterDeposit {
		t.Errorf("external moved by %s on an internal transfer; it should not move at all",
			extAfterSend-extAfterDeposit)
	}
	if extAfterDeposit == extBefore {
		t.Error("external did not move on a deposit; value must be seen entering the system")
	}
}

// TestIngestSkipsUntrackedButAdvances: a payment between two strangers is not
// ours to record, but the cursor must still move or the stream wedges on it
// forever.
func TestIngestSkipsUntrackedButAdvances(t *testing.T) {
	f := newFixture(t, nil)
	a, b := keypair.MustRandom().Address(), keypair.MustRandom().Address()
	f.horizon.pages = map[string]operations.OperationsPage{
		"": page(payment("stranger-op", a, b, "1000.0000000")),
	}

	n, err := f.ing.Once(context.Background(), f.src)
	must(t, err, "ingest")
	if n != 1 {
		t.Fatalf("consumed %d records, want 1", n)
	}
	if got := f.balance(t); !got.IsZero() {
		t.Errorf("balance = %s, want 0: this payment was not ours", got)
	}
	if cursor := f.cursor(t); cursor != "stranger-op" {
		t.Errorf("cursor = %q, want %q: an unrecognised record must not wedge the stream", cursor, "stranger-op")
	}
}

func TestIngestSkipsFailedTransaction(t *testing.T) {
	f := newFixture(t, nil)
	stranger := keypair.MustRandom().Address()
	failed := payment("failed-op", stranger, f.userAddr, "100.0000000")
	failed.TransactionSuccessful = false
	f.horizon.pages = map[string]operations.OperationsPage{"": page(failed)}

	_, err := f.ing.Once(context.Background(), f.src)
	must(t, err, "ingest")
	if got := f.balance(t); !got.IsZero() {
		t.Errorf("balance = %s, want 0: a failed transaction moved no money", got)
	}
}

// TestReplayDoesNotDoublePost simulates the crash window that at-least-once
// delivery creates: the ledger write committed but the cursor never advanced,
// so the same page arrives again.
func TestReplayDoesNotDoublePost(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	stranger := keypair.MustRandom().Address()
	f.horizon.pages = map[string]operations.OperationsPage{
		"":       page(payment("dup-op", stranger, f.userAddr, "100.0000000")),
		"dup-op": {},
	}

	_, err := f.ing.Once(ctx, f.src)
	must(t, err, "first ingest")

	// Rewind the cursor by hand: exactly what a crash between the post and the
	// cursor write would leave behind.
	_, err = testPool.Exec(ctx, `UPDATE ingestion_cursors SET cursor = '' WHERE stream = $1`, t.Name())
	must(t, err, "rewind cursor")

	_, err = f.ing.Once(ctx, f.src)
	must(t, err, "replayed ingest")

	if got, want := f.balance(t), money.MustParse("100"); got != want {
		t.Errorf("balance = %s, want %s: the replay posted the payment twice", got, want)
	}
}

func TestCursorAdvancesAcrossPages(t *testing.T) {
	f := newFixture(t, nil)
	stranger := keypair.MustRandom().Address()
	f.horizon.pages = map[string]operations.OperationsPage{
		"": page(
			payment("op-a", stranger, f.userAddr, "10.0000000"),
			payment("op-b", stranger, f.userAddr, "20.0000000"),
		),
		"op-b": page(payment("op-c", stranger, f.userAddr, "30.0000000")),
		"op-c": {},
	}

	ctx := context.Background()
	for i := 0; i < 3; i++ {
		if _, err := f.ing.Once(ctx, f.src); err != nil {
			t.Fatalf("ingest round %d: %v", i, err)
		}
	}

	if got, want := f.balance(t), money.MustParse("60"); got != want {
		t.Errorf("balance = %s, want %s", got, want)
	}
	if cursor := f.cursor(t); cursor != "op-c" {
		t.Errorf("cursor = %q, want %q", cursor, "op-c")
	}
	// Each round must resume where the last stopped, not restart.
	want := []string{"", "op-b", "op-c"}
	if len(f.horizon.requested) != len(want) {
		t.Fatalf("requested cursors %v, want %v", f.horizon.requested, want)
	}
	for i := range want {
		if f.horizon.requested[i] != want[i] {
			t.Errorf("request %d used cursor %q, want %q", i, f.horizon.requested[i], want[i])
		}
	}
}

// TestCursorHoldsAtAFailedRecord is the property that makes at-least-once safe:
// if a record cannot be posted, the cursor must not move past it, or that
// payment is lost silently.
func TestCursorHoldsAtAFailedRecord(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	stranger := keypair.MustRandom().Address()

	// A payment of nothing is not something the network produces, and a
	// record that says so cannot be posted.
	f.horizon.pages = map[string]operations.OperationsPage{
		"": page(
			payment("good-op", stranger, f.userAddr, "5.0000000"),
			payment("bad-op", f.userAddr, stranger, "0.0000000"),
		),
	}

	_, err := f.ing.Once(ctx, f.src)
	if err == nil {
		t.Fatal("expected an error: a record moving nothing cannot post")
	}
	if cursor := f.cursor(t); cursor != "good-op" {
		t.Errorf("cursor = %q, want %q: it must not advance past the record that failed", cursor, "good-op")
	}
}

// kinds lists the kinds of entry in a workspace's books, oldest first.
func (f *fixture) kinds(t *testing.T) []string {
	t.Helper()
	rows, err := testPool.Query(context.Background(),
		`SELECT kind FROM ledger_transactions WHERE org_id = $1 ORDER BY id`, int64(f.org))
	must(t, err, "list entries")
	defer rows.Close()
	var out []string
	for rows.Next() {
		var kind string
		must(t, rows.Scan(&kind), "scan kind")
		out = append(out, kind)
	}
	return out
}

// TestMoneyHeldBeforeTheBooksBeganIsAnOpeningBalance is the case every real
// member is: somebody links a wallet that already has money in it, and spends
// some.
//
// The books have never seen that money arrive, and an account in them may not
// go negative, so the payment could not be recorded — and a record that cannot
// be recorded holds the cursor. That stopped ingestion for the whole source,
// which is every workspace's, for good. The network let the wallet pay; what
// was short was the books.
func TestMoneyHeldBeforeTheBooksBeganIsAnOpeningBalance(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	stranger := keypair.MustRandom().Address()

	// The first thing these books ever see this wallet do is spend.
	f.horizon.pages = map[string]operations.OperationsPage{
		"":       page(payment("spend", f.userAddr, stranger, "20.0000000")),
		"spend":  page(payment("income", stranger, f.userAddr, "7.0000000")),
		"income": page(payment("spend-again", f.userAddr, stranger, "10.0000000")),
	}

	for _, step := range []string{"the payment", "what came after it", "a second overdraw"} {
		if _, err := f.ing.Once(ctx, f.src); err != nil {
			t.Fatalf("%s: %v", step, err)
		}
	}
	// Not stopped: the cursor is past all three.
	if cursor := f.cursor(t); cursor != "spend-again" {
		t.Fatalf("cursor = %q; ingestion did not get past a wallet that had money before it was linked", cursor)
	}

	// Twenty it must have held, shown by its spending twenty. Then seven
	// arrived where the books could see, and ten went: three more it must
	// have held. Each written down as what it is, and nothing else invented.
	want := []string{"opening", "withdrawal", "deposit", "opening", "withdrawal"}
	if got := f.kinds(t); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the books read %v, want %v", got, want)
	}
	var opened int64
	must(t, testPool.QueryRow(ctx, `
		SELECT COALESCE(sum(e.amount), 0)
		  FROM ledger_entries e JOIN ledger_transactions x ON x.id = e.transaction_id
		 WHERE x.org_id = $1 AND x.kind = 'opening' AND e.account_id = $2`,
		int64(f.org), int64(f.member)).Scan(&opened), "sum openings")
	if got, want := money.Stroops(opened), money.MustParse("23"); got != want {
		t.Errorf("opening balances come to %s, want %s", got, want)
	}
	if got := f.balance(t); got != 0 {
		t.Errorf("the wallet's balance in the books is %s; it has spent all it was seen to hold", got)
	}
	// What crossed the boundary is what the network showed crossing it: 30
	// out, 7 in. The opening balances are the other side of that, not extra.
	ext, err := f.store.Balance(ctx, f.org, f.external, f.usdc)
	must(t, err, "external balance")
	if ext != 0 {
		t.Errorf("the outside world's balance is %s, want it to net to zero", ext)
	}

	// Read again from the start, nothing is booked twice.
	must(t, f.ing.saveCursor(ctx, f.src.Name(), ""), "rewind")
	for range 3 {
		if _, err := f.ing.Once(ctx, f.src); err != nil {
			t.Fatalf("replay: %v", err)
		}
	}
	if got := f.kinds(t); len(got) != len(want) {
		t.Errorf("after a replay the books read %v", got)
	}
}

// And between two accounts in one workspace: the one that pays is opened, the
// one that is paid is simply paid.
func TestAnOpeningBalanceForAPaymentInsideAWorkspace(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()

	treasury, err := f.store.EnsureAccount(ctx, f.org, ledger.AccountTreasury, "", "ops")
	must(t, err, "ensure treasury")
	treasuryAddr := keypair.MustRandom().Address()
	must(t, f.ing.Track(ctx, f.org, treasuryAddr, treasury, store.RoleTreasury), "track treasury")

	// A member puts forty into the treasury, from a wallet these books have
	// never seen paid.
	f.horizon.pages = map[string]operations.OperationsPage{
		"": page(payment("put-in", f.userAddr, treasuryAddr, "40.0000000")),
	}
	if _, err := f.ing.Once(ctx, f.src); err != nil {
		t.Fatalf("ingest: %v", err)
	}
	if got := f.kinds(t); fmt.Sprint(got) != "[opening send]" {
		t.Errorf("the books read %v, want an opening balance and then the payment", got)
	}
	held, err := f.store.Balance(ctx, f.org, treasury, f.usdc)
	must(t, err, "treasury balance")
	if held != money.MustParse("40") || f.balance(t) != 0 {
		t.Errorf("treasury holds %s and the member %s; want 40 and nothing", held, f.balance(t))
	}
}

func TestIngestNativeAsset(t *testing.T) {
	f := newFixture(t, nil)
	stranger := keypair.MustRandom().Address()
	native := payment("xlm-op", stranger, f.userAddr, "3.5000000")
	native.Asset = base.Asset{Type: "native"}
	f.horizon.pages = map[string]operations.OperationsPage{"": page(native)}

	must(t, mustErr(f.ing.Once(context.Background(), f.src)), "ingest native")

	xlm, err := f.store.Ledger().EnsureAsset(context.Background(), "XLM", "")
	must(t, err, "resolve XLM")
	got, err := f.store.Balance(context.Background(), f.org, f.member, xlm)
	must(t, err, "xlm balance")
	if want := money.MustParse("3.5"); got != want {
		t.Errorf("XLM balance = %s, want %s", got, want)
	}
}

func TestFetchErrorIsReported(t *testing.T) {
	f := newFixture(t, nil)
	f.horizon.err = errors.New("horizon unavailable")

	if _, err := f.ing.Once(context.Background(), f.src); err == nil {
		t.Fatal("expected the fetch error to surface")
	}
}

func (f *fixture) cursor(t *testing.T) string {
	t.Helper()
	var cursor string
	err := testPool.QueryRow(context.Background(),
		`SELECT cursor FROM ingestion_cursors WHERE stream = $1`, t.Name(),
	).Scan(&cursor)
	must(t, err, "read cursor")
	return cursor
}

func mustErr(_ int, err error) error { return err }

func must(t *testing.T, err error, what string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// TestPaymentBetweenTenantsIsRecordedTwice is the multi-tenant case, and the
// one a single-tenant ingester gets silently wrong.
//
// Two DAOs both bank here, and one pays the other. That is not one transaction
// touching both sets of books — the database refuses that, and rightly, because
// one org's journal would then contain another org's account. It is a
// withdrawal from the sender's org and a deposit into the recipient's, each
// balanced against its own counterparty account, sharing one idempotency key
// because the key is unique per org rather than globally.
func TestPaymentBetweenTenantsIsRecordedTwice(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()

	// A second tenant with its own member and its own tracked address.
	other := newOrg(t, f.store, "/other-tenant")
	otherMember, err := f.store.EnsureAccount(ctx, other.ID, ledger.AccountMember, "them", "them")
	must(t, err, "ensure the other org's member")
	otherAddr := keypair.MustRandom().Address()
	must(t, f.ing.Track(ctx, other.ID, otherAddr, otherMember, store.RoleMember), "track")

	// Fund the sender so the withdrawal does not drive them negative.
	f.horizon.pages = map[string]operations.OperationsPage{
		"": page(payment("cross-seed", keypair.MustRandom().Address(), f.userAddr, "100.0000000")),
	}
	_, err = f.ing.Once(ctx, f.src)
	must(t, err, "seed")

	f.horizon.pages = map[string]operations.OperationsPage{
		"cross-seed": page(payment("cross-1", f.userAddr, otherAddr, "40.0000000")),
	}
	_, err = f.ing.Once(ctx, f.src)
	must(t, err, "ingest a payment between tenants")

	if got, want := f.balance(t), money.MustParse("60"); got != want {
		t.Errorf("sender balance = %s, want %s", got, want)
	}
	recipient, err := f.store.Balance(ctx, other.ID, otherMember, f.usdc)
	must(t, err, "recipient balance")
	if want := money.MustParse("40"); recipient != want {
		t.Errorf("recipient balance = %s, want %s", recipient, want)
	}

	// Each org's counterparty carries its own side, and neither carries the
	// other's: the sender's org saw value leave, the recipient's saw it arrive.
	senderExternal, err := f.store.Balance(ctx, f.org, f.external, f.usdc)
	must(t, err, "sender external")
	if want := money.MustParse("-60"); senderExternal != want {
		t.Errorf("sender's external = %s, want %s", senderExternal, want)
	}
	otherExternal, err := f.store.EnsureAccount(ctx, other.ID, ledger.AccountExternal, "", "external")
	must(t, err, "other external account")
	recipientExternal, err := f.store.Balance(ctx, other.ID, otherExternal, f.usdc)
	must(t, err, "recipient external")
	if want := money.MustParse("-40"); recipientExternal != want {
		t.Errorf("recipient's external = %s, want %s", recipientExternal, want)
	}
}

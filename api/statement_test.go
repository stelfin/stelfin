package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger"
	"github.com/stelfin/stelfin/ledger/store"
)

var (
	statementFrom  = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	statementUntil = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
)

func TestStatementTokenRoundTrips(t *testing.T) {
	value := StatementToken(42, statementFrom, statementUntil)
	id, from, until, ok := statementTarget(value)
	if !ok || id != 42 || !from.Equal(statementFrom) || !until.Equal(statementUntil) {
		t.Fatalf("%q read back as %d, %s, %s, %v", value, id, from, until, ok)
	}

	// Anything that is not exactly what StatementToken writes names nothing:
	// above all a challenge hash, which is what a link token usually carries.
	for _, v := range []string{
		strings.Repeat("ab", 32),
		"setup:42",
		"statement:42",
		"statement:42:1:2:3",
		"statement:0:1:2",
		"statement:-4:1:2",
		"statement:042:1:2",
		"statement:42:1:+2",
		"statement:42:x:2",
		"",
	} {
		if _, _, _, ok := statementTarget(v); ok {
			t.Errorf("%q was read as a statement", v)
		}
	}
}

func TestStatementPeriodIsBounded(t *testing.T) {
	for _, c := range []struct {
		from, until time.Time
		ok          bool
	}{
		{statementFrom, statementUntil, true},
		{statementFrom, statementFrom.AddDate(1, 0, 0), true},
		{statementFrom, statementFrom, false},
		{statementUntil, statementFrom, false},
		{statementFrom, statementFrom.AddDate(1, 0, 3), false},
	} {
		if err := CheckStatementPeriod(c.from, c.until); (err == nil) != c.ok {
			t.Errorf("%s to %s: %v", c.from, c.until, err)
		}
	}
}

func TestStatementCSVReadsAsWritten(t *testing.T) {
	st := store.Statement{
		Treasury: store.Treasury{Label: "Ops / Payroll!", Address: keypair.MustRandom().Address()},
		From:     statementFrom,
		Until:    statementUntil,
		Assets: []store.StatementAsset{{
			Code: "USDC", Issuer: "GISSUER",
			Opening: money.MustParse("1000"),
			Closing: money.MustParse("850.5"),
			Lines: []store.StatementLine{
				{
					Kind: ledger.TxDeposit, OccurredAt: statementFrom,
					Amount: money.MustParse("250.5"), Balance: money.MustParse("1250.5"),
					Counterparty: "outside this workspace", ExternalRef: "aa",
					CounterpartyAddress: "GOUTSIDE", Memo: "=1+1",
				},
				{
					Kind: ledger.TxSend, OccurredAt: statementFrom.Add(36 * time.Hour),
					Amount: money.MustParse("-400"), Balance: money.MustParse("850.5"),
					Counterparty: `=HYPERLINK("https://evil.example","ada")`, Proposal: 7, ExternalRef: "bb",
				},
			},
		}},
	}
	var b strings.Builder
	if err := WriteStatementCSV(&b, st); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{
		"date_utc,asset,asset_issuer,what,money_in,money_out,balance,counterparty,proposal,transaction_hash,counterparty_address,memo",
		"2026-11-01T00:00:00Z,USDC,GISSUER,opening balance,,,1000.0000000,,,,,",
		"2026-11-01T00:00:00Z,USDC,GISSUER,received,250.5000000,,1250.5000000,outside this workspace,,aa,GOUTSIDE,'=1+1",
		`2026-11-02T12:00:00Z,USDC,GISSUER,paid,,400.0000000,850.5000000,"'=HYPERLINK(""https://evil.example"",""ada"")",#7,bb,,`,
		"2026-12-01T00:00:00Z,USDC,GISSUER,closing balance,,,850.5000000,,,,,",
		"",
	}, "\n")
	if b.String() != want {
		t.Errorf("CSV:\n%s\nwant:\n%s", b.String(), want)
	}

	// The last day covered, not the instant after it.
	if got := statementFilename(st); got != "stelfin-ops-payroll-2026-11-01-to-2026-11-30.csv" {
		t.Errorf("file name %q", got)
	}
}

// statementServer is a workspace with an admin, a watched treasury that has
// moved money, and a server to fetch its statement from.
type statementServer struct {
	*treasuryFixture
	srv      *Server
	treasury store.Treasury
	member   store.MemberID
}

func newStatementServer(t *testing.T, name string) *statementServer {
	t.Helper()
	ctx := context.Background()
	f := newTreasuryFixture(t, name)

	tr, err := f.store.LinkTreasury(ctx, store.LinkTreasuryParams{
		Org: f.scope.Org, Kind: store.TreasuryClassic,
		Address: f.treasury.Address(), Label: "main",
		Low: 1, Medium: 1, High: 1,
	})
	if err != nil {
		t.Fatalf("link treasury: %v", err)
	}
	if _, err := f.store.WatchLinkedTreasuries(ctx); err != nil {
		t.Fatal(err)
	}
	tracked, ok, err := f.store.TrackedAddress(ctx, tr.Address)
	if err != nil || !ok {
		t.Fatalf("treasury not watched: %v", err)
	}
	external, err := f.store.EnsureAccount(ctx, f.scope.Org, ledger.AccountExternal, "", "external")
	if err != nil {
		t.Fatal(err)
	}
	usdc, err := f.store.Ledger().EnsureAsset(ctx, "USDC", testIssuer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Post(ctx, ledger.PostRequest{
		Org: f.scope.Org, IdempotencyKey: "statement-deposit-" + name, Kind: ledger.TxDeposit,
		OccurredAt: statementFrom.Add(time.Hour),
		Postings: []ledger.Posting{
			{Account: external, Asset: usdc, Amount: -money.MustParse("75")},
			{Account: tracked.Account, Asset: usdc, Amount: money.MustParse("75")},
		},
	}); err != nil {
		t.Fatal(err)
	}

	member, ok, err := f.store.MemberByIdentity(ctx, f.scope.Org, chat.Telegram, f.user)
	if err != nil || !ok {
		t.Fatalf("member: %v", err)
	}
	if err := f.store.GrantRole(ctx, f.scope.Org, member.ID, chat.RoleAdmin, member.ID); err != nil {
		t.Fatal(err)
	}

	srv := newServer(t, &fixture{svc: f.svc}, keypair.MustRandom())
	return &statementServer{treasuryFixture: f, srv: srv, treasury: tr, member: member.ID}
}

func (f *statementServer) fetch(t *testing.T, scope Scope, expires time.Time) *httptest.ResponseRecorder {
	t.Helper()
	link, err := f.srv.IssueStatementLink(scope, f.treasury.ID, statementFrom, statementUntil, expires)
	if err != nil {
		t.Fatalf("IssueStatementLink: %v", err)
	}
	if !strings.HasPrefix(link, "https://stelfin.example/statement#") {
		t.Fatalf("link %q", link)
	}
	_, token, _ := strings.Cut(link, "#")
	return f.fetchWith(t, token)
}

func (f *statementServer) fetchWith(t *testing.T, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/statement", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return do(t, f.srv, req)
}

func TestAnAdminDownloadsAStatement(t *testing.T) {
	f := newStatementServer(t, "statement-admin")

	rec := f.fetch(t, f.scope, time.Now().Add(5*time.Minute))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	h := rec.Header()
	if h.Get("Content-Type") != "text/csv; charset=utf-8" ||
		h.Get("Content-Disposition") != `attachment; filename="stelfin-main-2026-11-01-to-2026-11-30.csv"` ||
		h.Get("Cache-Control") != "no-store" {
		t.Errorf("headers %v", h)
	}
	body := rec.Body.String()
	for _, want := range []string{
		",USDC," + testIssuer + ",opening balance,,,0.0000000,",
		",received,75.0000000,,75.0000000,outside this workspace,",
		",closing balance,,,75.0000000,",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("statement lacks %q:\n%s", want, body)
		}
	}
}

func TestAStatementIsOnlyAnAdmins(t *testing.T) {
	f := newStatementServer(t, "statement-roles")
	ctx := context.Background()

	// Somebody who is not an admin, holding a link minted for them anyway.
	outsider := Scope{Org: f.scope.Org, OwnerRef: "telegram:not-a-member"}
	if rec := f.fetch(t, outsider, time.Now().Add(5*time.Minute)); rec.Code != http.StatusForbidden {
		t.Errorf("a stranger: %d", rec.Code)
	}

	// An admin whose role is taken away after the link was given.
	issued, err := f.srv.IssueStatementLink(f.scope, f.treasury.ID, statementFrom, statementUntil, time.Now().Add(5*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.RevokeRole(ctx, f.scope.Org, f.member, chat.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	_, token, _ := strings.Cut(issued, "#")
	if rec := f.fetchWith(t, token); rec.Code != http.StatusForbidden {
		t.Errorf("an admin no longer: %d", rec.Code)
	}
}

func TestAStatementLinkIsRefusedOutsideItsUse(t *testing.T) {
	f := newStatementServer(t, "statement-links")

	if rec := f.fetchWith(t, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: %d", rec.Code)
	}
	if rec := f.fetch(t, f.scope, time.Now().Add(-time.Second)); rec.Code != http.StatusUnauthorized {
		t.Errorf("expired: %d", rec.Code)
	}

	// A link token for proving an address is not a statement.
	challenge, err := f.srv.IssueLinkLink(f.scope, strings.Repeat("ab", 32), time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	_, token, _ := strings.Cut(challenge, "#")
	if rec := f.fetchWith(t, token); rec.Code != http.StatusNotFound {
		t.Errorf("a challenge link: %d", rec.Code)
	}

	// And a statement link is not a challenge: the signing page finds nothing.
	statement, err := f.srv.IssueStatementLink(f.scope, f.treasury.ID, statementFrom, statementUntil, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	_, token, _ = strings.Cut(statement, "#")
	req := httptest.NewRequest(http.MethodGet, "/v1/link", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if rec := do(t, f.srv, req); rec.Code == http.StatusOK {
		t.Errorf("a statement link opened the signing page: %s", rec.Body)
	}

	// Another workspace's treasury, named in a link for this one.
	other := newStatementServer(t, "statement-links-other")
	foreign, err := f.srv.IssueStatementLink(f.scope, other.treasury.ID, statementFrom, statementUntil, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	_, token, _ = strings.Cut(foreign, "#")
	if rec := f.fetchWith(t, token); rec.Code != http.StatusNotFound {
		t.Errorf("another workspace's treasury: %d", rec.Code)
	}
}

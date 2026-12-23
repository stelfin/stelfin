package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/network"

	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/connector"
	"github.com/stelfin/stelfin/identity"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/internal/pgtest"
	"github.com/stelfin/stelfin/ledger"
	"github.com/stelfin/stelfin/ledger/store"
	"github.com/stelfin/stelfin/settlement"
)

// testPGPort is this package's own Postgres port. `go test ./...` runs packages
// in parallel, so every package that needs a database must claim a distinct one.
const testPGPort = 54334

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

// fakeReplier records replies instead of sending them.
type fakeReplier struct {
	mu   sync.Mutex
	sent []chat.Reply
}

func (r *fakeReplier) Send(_ context.Context, _ chat.Conversation, _ chat.Actor, m chat.Reply) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, m)
	return nil
}

func (r *fakeReplier) replies() []chat.Reply {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]chat.Reply(nil), r.sent...)
}

func (r *fakeReplier) only(t *testing.T) chat.Reply {
	t.Helper()
	sent := r.replies()
	if len(sent) != 1 {
		t.Fatalf("sent %d replies, want 1", len(sent))
	}
	return sent[0]
}

// fakeSender records the free-text messages routed to the payment path.
type fakeSender struct {
	mu    sync.Mutex
	calls []api.Scope
	// sentences are the words HandleSend was given, which have to be exactly
	// what the person wrote and nothing of the command around them.
	sentences  []string
	linked     []string
	treasuries []string
	// treasuryErr is what PrepareTreasuryLink returns, so a test can stand in
	// for an account that cannot be proved at all.
	treasuryErr error
	challenges  *identity.Challenges

	// db is here so the fake writes real proposal rows. The commands under test
	// read them back through the store — one open per treasury, the listing,
	// resolving "the open one" — and a fake that only remembered its own map
	// would let those pass without the constraints that make them true.
	db *store.Store
	// executeErr is what ExecuteProposal returns, so a test can stand in for a
	// treasury whose sequence moved.
	executeErr error

	// What the balance, trustline and swap commands are given back, and what
	// they asked for. market is what a swap's quote says it would bring.
	balances     *api.BalanceReport
	balanceAsked []string
	assetErr     error
	market       money.Stroops
	quoted       int
	swaps        []api.SwapParams
	executed     []store.ProposalID
	reclaimErr   error
	reclaimed    []string

	// What the connector commands are given back, and what they asked for.
	observation connector.Observation
	readErr     error
	proposeErr  error
	draftTo     string
	selectors   []string
	grantsAsked []string
	// policiesAsked is every policy put to a treasury's signers, in order.
	policiesAsked []store.ApprovalRules
	// payErr, when set, is what ProposePayment returns.
	payErr      error
	contractErr error
	invoked     []string

	// A treasury held by a contract, as far as the commands can see one.
	chain chainFake
}

func (f *fakeSender) HandleSend(
	_ context.Context, scope api.Scope, m chat.Inbound, _ api.Replier, _ api.Linker,
) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, scope)
	f.sentences = append(f.sentences, m.Args)
	return nil
}

// PrepareLink records challenge requests. The real one talks to SEP-10; what
// the router is responsible for is refusing before it gets there.
func (f *fakeSender) PrepareLink(
	_ context.Context, _ api.Scope, _ store.IdentityID, address string,
) (*api.LinkChallenge, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.linked = append(f.linked, address)
	return &api.LinkChallenge{
		Address: address, XDR: "AAAAAgAAAAA=", Hash: "cafe",
		NetworkPassphrase: network.TestNetworkPassphrase,
	}, nil
}

// PrepareTreasuryLink records treasury challenge requests. The weight
// arithmetic is the real one's job; the router's is deciding who may ask.
func (f *fakeSender) PrepareTreasuryLink(
	_ context.Context, _ api.Scope, _ store.IdentityID, address string,
) (*api.LinkChallenge, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.treasuryErr != nil {
		return nil, f.treasuryErr
	}
	f.treasuries = append(f.treasuries, address)
	return &api.LinkChallenge{
		Address: address, XDR: "AAAAAgAAAAA=", Hash: "beef",
		NetworkPassphrase: network.TestNetworkPassphrase,
		Purpose:           store.PurposeLinkTreasury,
	}, nil
}

func (f *fakeSender) provedTreasuries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.treasuries...)
}

var fakeProposalSeq int64

// ProposePayment writes a real proposal row against a placeholder envelope. The
// envelope is not the point here — the routing, the refusals and the messages
// are — and the real builder is exercised in api's own tests against a fake
// Horizon.
func (f *fakeSender) ProposePayment(
	ctx context.Context, scope api.Scope, p api.ProposePaymentParams,
) (*api.ProposalView, error) {
	f.mu.Lock()
	fakeProposalSeq++
	n := fakeProposalSeq
	payErr := f.payErr
	f.mu.Unlock()
	if payErr != nil {
		return nil, payErr
	}

	digest := sha256.Sum256([]byte(fmt.Sprintf("pay %d", n)))
	proposal, err := f.db.CreateProposal(ctx, store.CreateProposalParams{
		Org: scope.Org, Treasury: p.Treasury, Kind: "payment",
		XDR:         fmt.Sprintf("AAAAAgAAenvelope%d", n),
		Hash:        fmt.Sprintf("%064x", n),
		SourceSeq:   4_000_000 + n,
		Description: fmt.Sprintf("pay\t%s\t%d", p.Destination, p.Amount),
		Digest:      digest[:],
		Amount:      p.Amount,
		CreatedBy:   p.CreatedBy,
		ExpiresAt:   time.Now().Add(72 * time.Hour),
	})
	if err != nil {
		return nil, err
	}
	return f.viewOf(ctx, scope, proposal)
}

// open records a proposal of the given kind the way the service would, so that
// what the chat layer does next — the link, the reply, the open-proposal slot —
// is exercised against a real row.
func (f *fakeSender) open(
	ctx context.Context, scope api.Scope, treasury store.TreasuryID, kind string, by store.MemberID,
) (*api.ProposalView, error) {
	f.mu.Lock()
	fakeProposalSeq++
	n := fakeProposalSeq
	f.mu.Unlock()

	digest := sha256.Sum256([]byte(fmt.Sprintf("%s %d", kind, n)))
	proposal, err := f.db.CreateProposal(ctx, store.CreateProposalParams{
		Org: scope.Org, Treasury: treasury, Kind: kind,
		XDR:         fmt.Sprintf("AAAAAgAAenvelope%d", n),
		Hash:        fmt.Sprintf("%064x", n),
		SourceSeq:   4_000_000 + n,
		Description: fmt.Sprintf("%s\t%d", kind, n),
		Digest:      digest[:],
		CreatedBy:   by,
		ExpiresAt:   time.Now().Add(72 * time.Hour),
	})
	if err != nil {
		return nil, err
	}
	return f.viewOf(ctx, scope, proposal)
}

func (f *fakeSender) Balances(_ context.Context, _ api.Scope, treasuries bool, linked string) (*api.BalanceReport, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.balanceAsked = append(f.balanceAsked, fmt.Sprintf("treasuries=%v linked=%s", treasuries, linked))
	if f.balances == nil {
		return &api.BalanceReport{}, nil
	}
	out := *f.balances
	if !treasuries {
		out.Treasuries = nil
	}
	return &out, nil
}

func (f *fakeSender) ProposeTrust(
	ctx context.Context, scope api.Scope, treasury store.TreasuryID, asset string, by store.MemberID,
) (*api.ProposalView, string, error) {
	if f.assetErr != nil {
		return nil, "", f.assetErr
	}
	view, err := f.open(ctx, scope, treasury, "trustline", by)
	return view, asset, err
}

func (f *fakeSender) ProposeUntrust(
	ctx context.Context, scope api.Scope, treasury store.TreasuryID, asset string, by store.MemberID,
) (*api.ProposalView, string, error) {
	return f.ProposeTrust(ctx, scope, treasury, asset, by)
}

func (f *fakeSender) quote(amount money.Stroops, from, to string) *api.SwapQuote {
	return &api.SwapQuote{FromName: strings.ToUpper(from), ToName: strings.ToUpper(to), Send: amount, Receive: f.market}
}

func (f *fakeSender) QuoteSwap(
	_ context.Context, _ api.Scope, _ store.TreasuryID, amount money.Stroops, from, to string,
) (*api.SwapQuote, error) {
	if f.assetErr != nil {
		return nil, f.assetErr
	}
	f.mu.Lock()
	f.quoted++
	f.mu.Unlock()
	return f.quote(amount, from, to), nil
}

func (f *fakeSender) ProposeSwap(
	ctx context.Context, scope api.Scope, p api.SwapParams,
) (*api.ProposalView, *api.SwapQuote, money.Stroops, error) {
	if f.assetErr != nil {
		return nil, nil, 0, f.assetErr
	}
	f.mu.Lock()
	f.swaps = append(f.swaps, p)
	f.mu.Unlock()
	quote := f.quote(p.Amount, p.From, p.To)
	floor := p.Minimum
	if floor == 0 {
		floor = quote.Receive - quote.Receive*money.Stroops(p.SlippageBps)/10_000
	}
	view, err := f.open(ctx, scope, p.Treasury, "dex", p.CreatedBy)
	return view, quote, floor, err
}

func (f *fakeSender) LoadProposal(
	ctx context.Context, scope api.Scope, id store.ProposalID,
) (*api.ProposalView, error) {
	proposal, err := f.db.Proposal(ctx, scope.Org, id)
	if err != nil {
		return nil, err
	}
	return f.viewOf(ctx, scope, proposal)
}

// viewOf reports a 2-of-2 treasury with nobody having signed, which is the
// state every one of these commands has to be readable in.
func (f *fakeSender) viewOf(
	ctx context.Context, scope api.Scope, proposal store.Proposal,
) (*api.ProposalView, error) {
	treasury, err := f.db.Treasury(ctx, scope.Org, proposal.Treasury)
	if err != nil {
		return nil, err
	}
	return &api.ProposalView{
		Proposal: proposal,
		Treasury: treasury,
		Need:     2,
		Have:     0,
		Missing:  []string{"GSIGNER-ONE", "GSIGNER-TWO"},
	}, nil
}

func (f *fakeSender) CancelProposal(
	ctx context.Context, scope api.Scope, id store.ProposalID, by store.MemberID, admin bool,
) (store.Proposal, error) {
	p, err := f.db.Proposal(ctx, scope.Org, id)
	if err != nil {
		return store.Proposal{}, err
	}
	if p.Status != store.ProposalOpen {
		return p, fmt.Errorf("%w: %d is %s", store.ErrProposalClosed, id, p.Status)
	}
	if !admin && p.CreatedBy != by {
		return p, api.ErrNotYoursToCancel
	}
	if err := f.db.ResolveProposal(ctx, p.Org, id, store.ProposalCancelled, "", "withdrawn", 0); err != nil {
		return p, err
	}
	p.Status = store.ProposalCancelled
	return p, nil
}

func (f *fakeSender) ExecuteProposal(
	ctx context.Context, scope api.Scope, id store.ProposalID, _ store.IdentityID,
) (*settlement.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.executeErr != nil {
		return nil, f.executeErr
	}
	f.executed = append(f.executed, id)
	_ = ctx
	_ = scope
	return &settlement.Result{Hash: fmt.Sprintf("%064x", int64(id)), Ledger: 42}, nil
}

// PrepareReclaim stands in for the hand-back builder. reclaimErr is how a test
// says the account still holds something, or was never provisioned.
func (f *fakeSender) PrepareReclaim(
	_ context.Context, _ api.Scope, address string,
) (*api.Reclaim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reclaimErr != nil {
		return nil, f.reclaimErr
	}
	f.reclaimed = append(f.reclaimed, address)
	return &api.Reclaim{
		Address:     address,
		Destination: "GSPONSOR",
		Releasing:   money.MustParse("1.5"),
		XDR:         "AAAAAgAAAAA=",
		Hash:        fmt.Sprintf("%064x", len(f.reclaimed)),
	}, nil
}

// Challenges reports whether linking is available at all. A fake with none
// configured is how a deployment without a web-auth key behaves.
func (f *fakeSender) Challenges() *identity.Challenges { return f.challenges }

func (f *fakeSender) linkedAddresses() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.linked...)
}

func (f *fakeSender) sent() []api.Scope {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]api.Scope(nil), f.calls...)
}

// fakeAdmins answers the platform-authority question.
type fakeAdmins struct {
	admin bool
	err   error
}

func (f fakeAdmins) IsSpaceAdmin(context.Context, chat.Conversation, chat.Actor) (bool, error) {
	return f.admin, f.err
}

// stubLinker mints predictable links.
type stubLinker struct{}

func (stubLinker) IssueConfirmLink(_ api.Scope, hash string, _ time.Time) (string, error) {
	return "https://stelfin.example/confirm#" + hash, nil
}

func (stubLinker) IssueEnrollLink(scope api.Scope, _ time.Time) (string, error) {
	return "https://stelfin.example/enroll#" + scope.OwnerRef, nil
}

func (stubLinker) IssueLinkLink(_ api.Scope, hash string, _ time.Time) (string, error) {
	return "https://stelfin.example/link#" + hash, nil
}

func (stubLinker) IssueReclaimLink(_ api.Scope, hash string, _ time.Time) (string, error) {
	return "https://stelfin.example/reclaim#" + hash, nil
}

func (stubLinker) IssueCallLink(_ api.Scope, hash string, _ time.Time) (string, error) {
	return "https://stelfin.example/call#" + hash, nil
}

func (stubLinker) IssueStatementLink(
	_ api.Scope, treasury store.TreasuryID, from, until, _ time.Time,
) (string, error) {
	return "https://stelfin.example/statement#" + api.StatementToken(treasury, from, until), nil
}

func (stubLinker) IssueApproveLink(_ api.Scope, id store.ProposalID, _ time.Time) (string, error) {
	return fmt.Sprintf("https://stelfin.example/approve#%d", id), nil
}

type harness struct {
	svc    *Service
	store  *store.Store
	sender *fakeSender
	out    *fakeReplier
}

func newHarness(t *testing.T, admin bool) *harness {
	t.Helper()
	db := store.New(testPool)
	challenges, err := identity.New(identity.Config{
		Seed:              keypair.MustRandom().Seed(),
		HomeDomain:        "stelfin.test",
		WebAuthDomain:     "stelfin.test",
		NetworkPassphrase: network.TestNetworkPassphrase,
	})
	if err != nil {
		t.Fatalf("challenges: %v", err)
	}
	sender := &fakeSender{challenges: challenges, db: db}
	svc, err := New(Config{
		Store: db, Sender: sender, Admins: fakeAdmins{admin: admin}, Network: "testnet",
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return &harness{svc: svc, store: db, sender: sender, out: &fakeReplier{}}
}

func (h *harness) handle(t *testing.T, m chat.Inbound) error {
	t.Helper()
	return h.svc.Handle(context.Background(), m, h.out, stubLinker{})
}

var msgSeq int

// message builds an inbound message in a group.
func message(space, command, args string) chat.Inbound {
	msgSeq++
	return chat.Inbound{
		DedupeID: fmt.Sprintf("telegram:%d", msgSeq),
		Actor: chat.Actor{
			Channel: chat.Telegram, UserID: "42", Handle: "ada",
		},
		Conversation: chat.Conversation{Channel: chat.Telegram, SpaceID: space},
		Command:      command,
		Args:         args,
		ReceivedAt:   time.Now(),
	}
}

// TestARoomThatNeverAskedIsNotAnswered is the tenancy rule at its most
// consequential.
//
// The bot has been added somewhere nobody ran setup. There is no org to be a
// member of and no books to read, and ordinary conversation there gets no reply
// at all — not an error, not an explanation. Answering would be talking to a
// room that never asked, in a group that may not have wanted the bot in the
// first place. A command meant for some other bot is the same thing.
func TestARoomThatNeverAskedIsNotAnswered(t *testing.T) {
	h := newHarness(t, true)

	for _, m := range []chat.Inbound{
		message("-999001", "", "send 5000 to ada"),
		message("-999001", "", "lunch at one?"),
		message("-999001", "weather", "lagos"),
	} {
		if err := h.handle(t, m); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	if got := len(h.out.replies()); got != 0 {
		t.Fatalf("replied %d times in a space with no org", got)
	}
	if got := len(h.sender.sent()); got != 0 {
		t.Fatalf("routed %d messages to the payment path in a space with no org", got)
	}
}

// TestACommandBeforeSetupIsToldWhatComesFirst: someone who types a command at
// the bot has asked, and silence told them it was broken. On Discord it was
// worse than silence, because the interaction had already been deferred and
// the spinner never stopped.
func TestACommandBeforeSetupIsToldWhatComesFirst(t *testing.T) {
	for _, name := range []string{"whoami", "help", "pay", commandStart} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, true)
			if err := h.handle(t, message("-999010", name, "")); err != nil {
				t.Fatalf("handle: %v", err)
			}
			reply := h.out.only(t)
			if !strings.Contains(reply.Text, "/setup") {
				t.Errorf("reply does not say what has to happen first:\n%s", reply.Text)
			}
			if !reply.Ephemeral {
				t.Error("the reply was addressed to the room, not to whoever asked")
			}
			if got := len(h.sender.sent()); got != 0 {
				t.Errorf("routed %d messages to the payment path in a space with no org", got)
			}
		})
	}
}

// TestADirectMessageIsIntroduced: the bot sends people to a direct message —
// "open a chat with me, press Start" — and used to ignore the Start it had
// asked for, along with everything else typed there.
func TestADirectMessageIsIntroduced(t *testing.T) {
	for name, m := range map[string]chat.Inbound{
		"start":     message("700001", commandStart, ""),
		"help":      message("700001", "help", ""),
		"free text": message("700001", "", "hello?"),
		"a command": message("700001", "pay", "5 to ada"),
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, true)
			m.Conversation.IsDM = true
			if err := h.handle(t, m); err != nil {
				t.Fatalf("handle: %v", err)
			}
			body := h.out.only(t).Text
			for _, want := range []string{"/setup", "group", "testnet", "never hold"} {
				if !strings.Contains(body, want) {
					t.Errorf("introduction does not mention %q:\n%s", want, body)
				}
			}
			if got := len(h.sender.sent()); got != 0 {
				t.Errorf("a direct message reached the payment path %d times", got)
			}
		})
	}
}

// TestAnAnswerBeforeSetupIsGivenOnce: a platform's retry of the same delivery
// must not tell the same person twice.
func TestAnAnswerBeforeSetupIsGivenOnce(t *testing.T) {
	h := newHarness(t, true)

	m := message("-999011", "whoami", "")
	for range 2 {
		if err := h.handle(t, m); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}
	if got := len(h.out.replies()); got != 1 {
		t.Fatalf("replied %d times to one delivery, want 1", got)
	}
}

// TestStartMeansHelpInAWorkspace: /start is what Telegram sends when somebody
// opens a chat with a bot, and what people type at one they have not met.
func TestStartMeansHelpInAWorkspace(t *testing.T) {
	h := newHarness(t, true)
	if err := h.handle(t, message("-999012", commandSetup, "Acme DAO")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-999012", commandStart, "")); err != nil {
		t.Fatalf("start: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "/whoami") {
		t.Errorf("/start did not list what can be done here:\n%s", body)
	}
}

// TestUnregisteredSpaceCostsNothing: with no org, nothing is claimed either. A
// message that was ignored must not consume its delivery id, or setup could
// never run after a stray message from the same delivery.
func TestUnregisteredSpaceCostsNothing(t *testing.T) {
	h := newHarness(t, true)

	m := message("-999002", "", "lunch at one?")
	if err := h.handle(t, m); err != nil {
		t.Fatalf("handle: %v", err)
	}

	var claimed int
	if err := testPool.QueryRow(context.Background(),
		`SELECT count(*) FROM processed_messages WHERE id = $1`, m.DedupeID).Scan(&claimed); err != nil {
		t.Fatalf("count claims: %v", err)
	}
	if claimed != 0 {
		t.Error("an ignored message consumed its delivery id")
	}
}

func TestSetupCreatesAWorkspace(t *testing.T) {
	h := newHarness(t, true)
	ctx := context.Background()

	if err := h.handle(t, message("-999003", commandSetup, "Acme DAO")); err != nil {
		t.Fatalf("setup: %v", err)
	}

	body := h.out.only(t).Text
	if !strings.Contains(body, "Acme DAO") {
		t.Errorf("reply does not name the workspace:\n%s", body)
	}

	org, ok, err := h.store.OrgForSpace(ctx, chat.Telegram, "-999003")
	if err != nil || !ok {
		t.Fatalf("org for space: %v (found %v)", err, ok)
	}
	if org.DisplayName != "Acme DAO" || org.Network != "testnet" {
		t.Fatalf("org = %+v", org)
	}

	// Whoever set it up is its first admin: somebody has to be, and the
	// alternative is a workspace nobody can administer.
	member, ok, err := h.store.MemberByIdentity(ctx, org.ID, chat.Telegram, "42")
	if err != nil || !ok {
		t.Fatalf("member: %v (found %v)", err, ok)
	}
	role, err := h.store.EffectiveRole(ctx, org.ID, member.ID, chat.Telegram, nil)
	if err != nil {
		t.Fatalf("effective role: %v", err)
	}
	if role != chat.RoleAdmin {
		t.Errorf("the person who ran setup holds %s, want admin", role)
	}
}

// TestSetupNeedsPlatformAuthority: setup runs before any org role can exist, so
// its gate is authority over the space itself.
func TestSetupNeedsPlatformAuthority(t *testing.T) {
	h := newHarness(t, false)

	if err := h.handle(t, message("-999004", commandSetup, "Not Mine")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "administrator") {
		t.Errorf("reply does not explain the refusal:\n%s", body)
	}

	if _, ok, err := h.store.OrgForSpace(context.Background(), chat.Telegram, "-999004"); err != nil || ok {
		t.Fatal("a workspace was created by someone with no authority over the space")
	}
}

// TestSetupRefusesWhenAuthorityCannotBeEstablished: not knowing must fail
// closed. Refusing a command is recoverable; creating a workspace for the wrong
// person is not.
func TestSetupRefusesWhenAuthorityCannotBeEstablished(t *testing.T) {
	db := store.New(testPool)
	svc, err := New(Config{
		Store: db, Sender: &fakeSender{},
		Admins:  fakeAdmins{admin: true, err: errors.New("platform unreachable")},
		Network: "testnet",
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	out := &fakeReplier{}

	if err := svc.Handle(context.Background(),
		message("-999005", commandSetup, "Acme"), out, stubLinker{}); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if _, ok, err := db.OrgForSpace(context.Background(), chat.Telegram, "-999005"); err != nil || ok {
		t.Fatal("a workspace was created while authority was unknown")
	}
}

func TestSetupTwiceIsANoOp(t *testing.T) {
	h := newHarness(t, true)

	if err := h.handle(t, message("-999006", commandSetup, "First")); err != nil {
		t.Fatalf("first setup: %v", err)
	}
	if err := h.handle(t, message("-999006", commandSetup, "Second")); err != nil {
		t.Fatalf("second setup: %v", err)
	}

	replies := h.out.replies()
	if len(replies) != 2 {
		t.Fatalf("got %d replies, want 2", len(replies))
	}
	if !strings.Contains(replies[1].Text, "already set up") {
		t.Errorf("second setup was not reported as a no-op:\n%s", replies[1].Text)
	}

	org, _, err := h.store.OrgForSpace(context.Background(), chat.Telegram, "-999006")
	if err != nil {
		t.Fatalf("org for space: %v", err)
	}
	if org.DisplayName != "First" {
		t.Errorf("the workspace was renamed to %q by a second setup", org.DisplayName)
	}
}

func TestSetupRefusesInADirectMessage(t *testing.T) {
	h := newHarness(t, true)

	m := message("999007", commandSetup, "Acme")
	m.Conversation.IsDM = true
	if err := h.handle(t, m); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "direct message") {
		t.Errorf("reply does not explain:\n%s", body)
	}
}

func TestSetupNeedsAName(t *testing.T) {
	h := newHarness(t, true)
	if err := h.handle(t, message("-999008", commandSetup, "   ")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "call this workspace") {
		t.Errorf("reply does not ask for a name:\n%s", body)
	}
}

// TestClaimedExactlyOnce: platforms retry, and one instruction must not become
// two of anything.
func TestClaimedExactlyOnce(t *testing.T) {
	h := newHarness(t, true)
	if err := h.handle(t, message("-999009", commandSetup, "Acme")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	h.out = &fakeReplier{}

	m := message("-999009", "whoami", "")
	for i := 0; i < 3; i++ {
		if err := h.handle(t, m); err != nil {
			t.Fatalf("delivery %d: %v", i, err)
		}
	}
	if got := len(h.out.replies()); got != 1 {
		t.Fatalf("replied %d times to 3 deliveries of one message", got)
	}
}

// TestConcurrentDeliveriesActOnce: two retries arriving together must not both
// win the claim.
func TestConcurrentDeliveriesActOnce(t *testing.T) {
	h := newHarness(t, true)
	if err := h.handle(t, message("-999010", commandSetup, "Acme")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	h.out = &fakeReplier{}

	m := message("-999010", "whoami", "")
	const workers = 8
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := h.svc.Handle(context.Background(), m, h.out, stubLinker{}); err != nil {
				t.Errorf("handle: %v", err)
			}
		}()
	}
	wg.Wait()

	if got := len(h.out.replies()); got != 1 {
		t.Errorf("replied %d times to %d concurrent deliveries, want 1", got, workers)
	}
}

// TestDedupeIsChannelScoped: the same numeric id on two platforms is two
// different messages from two different people.
func TestDedupeIsChannelScoped(t *testing.T) {
	h := newHarness(t, true)
	if err := h.handle(t, message("-999011", commandSetup, "Acme")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	h.out = &fakeReplier{}

	// Ids chosen not to collide with the generated ones: the point is that the
	// same number on two platforms is two messages, not that any number is free.
	base := message("-999011", "whoami", "")
	for _, id := range []string{"telegram:same-number-7", "discord:same-number-7"} {
		m := base
		m.DedupeID = id
		if err := h.handle(t, m); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
	if got := len(h.out.replies()); got != 2 {
		t.Errorf("replied %d times to two messages from different platforms, want 2", got)
	}
}

func TestMessageWithNoDedupeIDIsRefused(t *testing.T) {
	h := newHarness(t, true)
	m := message("-999012", "whoami", "")
	m.DedupeID = ""

	if err := h.handle(t, m); err == nil {
		t.Fatal("a message with no delivery id was accepted")
	}
	if got := len(h.out.replies()); got != 0 {
		t.Errorf("replied %d times to a message that should not have been processed", got)
	}
}

// TestFreeTextGoesToThePaymentPath, scoped to the org the space belongs to.
func TestFreeTextGoesToThePaymentPath(t *testing.T) {
	h := newHarness(t, true)
	if err := h.handle(t, message("-999013", commandSetup, "Acme")); err != nil {
		t.Fatalf("setup: %v", err)
	}

	if err := h.handle(t, message("-999013", "", "send 5000 to ada")); err != nil {
		t.Fatalf("free text: %v", err)
	}

	sent := h.sender.sent()
	if len(sent) != 1 {
		t.Fatalf("routed %d messages to the payment path, want 1", len(sent))
	}
	org, _, err := h.store.OrgForSpace(context.Background(), chat.Telegram, "-999013")
	if err != nil {
		t.Fatalf("org for space: %v", err)
	}
	if sent[0].Org != org.ID || sent[0].OwnerRef != "telegram:42" {
		t.Errorf("scope = %+v, want the space's org and the actor's ref", sent[0])
	}
}

func TestUnknownCommandIsExplained(t *testing.T) {
	h := newHarness(t, true)
	if err := h.handle(t, message("-999014", commandSetup, "Acme")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-999014", "launch", "")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "/help") {
		t.Errorf("reply does not point anywhere useful:\n%s", body)
	}
	if got := len(h.sender.sent()); got != 0 {
		t.Error("an unknown command fell through to the payment path")
	}
}

// TestEveryReplyIsEphemeral is the group-chat rule. Replies carry authority
// links or quote someone's own instruction back at them; neither belongs in a
// room several hundred people can read.
func TestEveryReplyIsEphemeral(t *testing.T) {
	h := newHarness(t, true)

	for _, m := range []chat.Inbound{
		message("-999015", commandSetup, "Acme"),
		message("-999015", "whoami", ""),
		message("-999015", "help", ""),
		message("-999015", "nonsense", ""),
	} {
		if err := h.handle(t, m); err != nil {
			t.Fatalf("handle: %v", err)
		}
	}

	replies := h.out.replies()
	if len(replies) == 0 {
		t.Fatal("no replies to check")
	}
	for i, r := range replies {
		if !r.Ephemeral {
			t.Errorf("reply %d was not ephemeral:\n%s", i, r.Text)
		}
	}
}

// TestSuspendedWorkspaceMovesNoMoney: a suspended tenant keeps its history
// readable and its payment path closed.
func TestSuspendedWorkspaceMovesNoMoney(t *testing.T) {
	h := newHarness(t, true)
	ctx := context.Background()
	if err := h.handle(t, message("-999016", commandSetup, "Acme")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	org, _, err := h.store.OrgForSpace(ctx, chat.Telegram, "-999016")
	if err != nil {
		t.Fatalf("org for space: %v", err)
	}
	if _, err := testPool.Exec(ctx,
		`UPDATE orgs SET status = 'suspended' WHERE id = $1`, int64(org.ID)); err != nil {
		t.Fatalf("suspend: %v", err)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-999016", "", "send 5000 to ada")); err != nil {
		t.Fatalf("handle: %v", err)
	}
	if got := len(h.sender.sent()); got != 0 {
		t.Fatal("a suspended workspace reached the payment path")
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "suspended") {
		t.Errorf("reply does not say why:\n%s", body)
	}
}

func TestWhoamiReportsWhereYouStand(t *testing.T) {
	h := newHarness(t, true)
	if err := h.handle(t, message("-999017", commandSetup, "Acme DAO")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-999017", "whoami", "")); err != nil {
		t.Fatalf("whoami: %v", err)
	}
	body := h.out.only(t).Text
	for _, want := range []string{"Acme DAO", "telegram:42", "admin", "not linked"} {
		if !strings.Contains(body, want) {
			t.Errorf("reply does not mention %q:\n%s", want, body)
		}
	}
	// The distinction the whole model rests on has to be said, not implied.
	if !strings.Contains(body, "on chain") {
		t.Errorf("reply does not distinguish a role from a signature:\n%s", body)
	}
}

func TestSlugify(t *testing.T) {
	for name, want := range map[string]string{
		"Acme DAO":          "acme-dao-999",
		"  Spaces   Here  ": "spaces-here-999",
		// Anything outside [a-z0-9] is a separator, including letters this
		// function cannot render. A name reducing to nothing still has to
		// produce a usable slug, and the space id makes it unique.
		"Ünïcödé": "n-c-d-999",
		"":        "dao-999",
		"!!!":     "dao-999",
		"A very long name that runs well past the limit": "a-very-long-name-that-ru-999",
	} {
		if got := slugify(name, "-999"); got != want {
			t.Errorf("slugify(%q) = %q, want %q", name, got, want)
		}
	}
}

// TestSlugsAreUniquePerSpace: two DAOs both called "Treasury" are ordinary, and
// the slug is a unique key.
func TestSlugsAreUniquePerSpace(t *testing.T) {
	a := slugify("Treasury", "-1001")
	b := slugify("Treasury", "-1002")
	if a == b {
		t.Fatalf("two spaces produced the same slug: %q", a)
	}
}

func TestNewValidatesConfig(t *testing.T) {
	db := store.New(testPool)
	full := Config{Store: db, Sender: &fakeSender{}, Admins: fakeAdmins{}, Network: "testnet"}

	for name, mutate := range map[string]func(*Config){
		"no store":    func(c *Config) { c.Store = nil },
		"no sender":   func(c *Config) { c.Sender = nil },
		"no admins":   func(c *Config) { c.Admins = nil },
		"bad network": func(c *Config) { c.Network = "futurenet" },
	} {
		cfg := full
		mutate(&cfg)
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The connector methods of the fake write real rows, for the same reason
// ProposePayment does: the commands read them back through the store, and a
// fake that kept its own map would let them pass without the constraints that
// make them true. What is faked is everything outside the database — the
// connector itself, and the signing.

func (f *fakeSender) SheetsAccount() string { return "stelfin@example.iam.gserviceaccount.com" }

func (f *fakeSender) RegisterConnector(
	ctx context.Context, scope api.Scope, by store.MemberID, name, kind string,
) (store.Connector, error) {
	switch kind {
	case store.ConnectorSheets, store.ConnectorMCP, store.ConnectorWebhook:
	default:
		return store.Connector{}, api.ErrConnectorKind
	}
	if strings.ToLower(name) != name || strings.ContainsAny(name, " _") {
		return store.Connector{}, api.ErrConnectorName
	}
	return f.db.RegisterConnector(ctx, store.RegisterConnectorParams{
		Org: scope.Org, Name: name, Kind: kind, Ready: kind == store.ConnectorSheets, CreatedBy: by,
	})
}

func (f *fakeSender) PrepareGrant(
	ctx context.Context, scope api.Scope, _ store.IdentityID, _ store.MemberID,
	name string, treasury store.TreasuryID, perHour int,
) (*api.GrantRequest, error) {
	row, err := f.db.ConnectorByName(ctx, scope.Org, name)
	if err != nil {
		return nil, err
	}
	if !row.Ready {
		return nil, api.ErrConnectorNotReady
	}
	if perHour == 0 {
		perHour = api.DefaultGrantRate
	}
	tr, err := f.db.Treasury(ctx, scope.Org, treasury)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.grantsAsked = append(f.grantsAsked, fmt.Sprintf("%s@%d", name, perHour))
	f.mu.Unlock()
	return &api.GrantRequest{
		Challenge: &api.LinkChallenge{Hash: strings.Repeat("c", 64)},
		Connector: row, Treasury: tr, PerHour: perHour,
		Statement: "stelfin-connector-grant-1\nconnector\t" + name + "\nmay\tread.range\n" +
			fmt.Sprintf("rate\t%d calls an hour\n", perHour) + "surface\tabc\n",
	}, nil
}

// Policy reads what the store holds, as the api would.
func (f *fakeSender) Policy(ctx context.Context, scope api.Scope, treasury store.TreasuryID) (*api.PolicyState, error) {
	tr, err := f.db.Treasury(ctx, scope.Org, treasury)
	if err != nil {
		return nil, err
	}
	state := &api.PolicyState{Treasury: tr, Asset: "USDC"}
	p, err := f.db.PolicyInForce(ctx, scope.Org, treasury)
	if errors.Is(err, store.ErrNoPolicy) {
		return state, nil
	}
	if err != nil {
		return nil, err
	}
	state.Policy = &p
	state.PayableFrom, err = f.db.PayableFrom(ctx, treasury)
	return state, err
}

// PreparePolicy checks the rules as the api would and records them.
func (f *fakeSender) PreparePolicy(
	ctx context.Context, scope api.Scope, _ store.IdentityID, _ store.MemberID,
	treasury store.TreasuryID, rules store.ApprovalRules,
) (*api.PolicyRequest, error) {
	rules, err := api.NormaliseRules(rules)
	if err != nil {
		return nil, err
	}
	tr, err := f.db.Treasury(ctx, scope.Org, treasury)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	f.policiesAsked = append(f.policiesAsked, rules)
	f.mu.Unlock()
	return &api.PolicyRequest{
		Challenge: &api.LinkChallenge{Hash: strings.Repeat("d", 64)},
		Treasury:  tr, Version: 1, Rules: rules,
		Statement: "stelfin-approval-policy-1\ntreasury\t" + tr.Address + "\nversion\t1\noutside\t" + rules.Outside + "\n",
	}, nil
}

func (f *fakeSender) ReadConnector(
	ctx context.Context, scope api.Scope, name, selector string,
) (connector.Observation, store.Connector, error) {
	row, err := f.db.ConnectorByName(ctx, scope.Org, name)
	if err != nil {
		return connector.Observation{}, store.Connector{}, err
	}
	if f.readErr != nil {
		return connector.Observation{}, row, f.readErr
	}
	f.mu.Lock()
	f.selectors = append(f.selectors, selector)
	f.mu.Unlock()
	return f.observation, row, nil
}

func (f *fakeSender) DraftPayroll(
	ctx context.Context, scope api.Scope, by store.MemberID, name, selector, memo string,
) (store.Draft, error) {
	row, err := f.db.ConnectorByName(ctx, scope.Org, name)
	if err != nil {
		return store.Draft{}, err
	}
	if f.readErr != nil {
		return store.Draft{}, f.readErr
	}
	f.mu.Lock()
	f.selectors = append(f.selectors, selector)
	f.mu.Unlock()
	return f.db.SaveDraft(ctx, store.Draft{
		Org: scope.Org, Connector: row.ID, Selector: selector, Memo: memo,
		Rows: []store.DraftRow{
			{Line: 2, Amount: "100.0000000", Destination: f.draftTo, SaidAmount: "100", SaidDestination: f.draftTo},
			{Line: 3, Amount: "50.5000000", Destination: f.draftTo, SaidAmount: "50.50", SaidDestination: f.draftTo},
		},
		Total: 1_505_000_000, CreatedBy: by,
	})
}

func (f *fakeSender) ProposeDraft(
	ctx context.Context, scope api.Scope, id store.DraftID, treasury store.TreasuryID, by store.MemberID,
) (*api.ProposalView, store.Draft, error) {
	draft, err := f.db.OpenDraft(ctx, scope.Org, id)
	if err != nil {
		return nil, store.Draft{}, err
	}
	if f.proposeErr != nil {
		return nil, draft, f.proposeErr
	}
	view, err := f.ProposePayment(ctx, scope, api.ProposePaymentParams{
		Treasury: treasury, Destination: f.draftTo, Amount: draft.Total, CreatedBy: by,
	})
	if err != nil {
		return nil, draft, err
	}
	if err := f.db.ResolveDraft(ctx, scope.Org, id, "proposed", view.Proposal.ID); err != nil {
		return view, draft, err
	}
	return view, draft, nil
}

func (f *fakeSender) AllowContract(
	ctx context.Context, scope api.Scope, by store.MemberID, address, label string,
) (store.AllowedContract, error) {
	if f.contractErr != nil {
		return store.AllowedContract{}, f.contractErr
	}
	return f.db.AllowContract(ctx, store.AllowedContract{
		Org: scope.Org, Label: label, Address: address, Executable: "stellar_asset",
	}, by)
}

func (f *fakeSender) ProposeInvoke(
	ctx context.Context, scope api.Scope, treasury store.TreasuryID,
	label, function, arguments string, by store.MemberID,
) (*api.ProposalView, error) {
	if _, err := f.db.AllowedContractByLabel(ctx, scope.Org, label); err != nil {
		return nil, err
	}
	if f.contractErr != nil {
		return nil, f.contractErr
	}
	f.mu.Lock()
	f.invoked = append(f.invoked, label+"."+function+" "+arguments)
	f.mu.Unlock()
	return f.ProposePayment(ctx, scope, api.ProposePaymentParams{
		Treasury: treasury, Destination: f.draftTo, Amount: 1, CreatedBy: by,
	})
}

func (f *fakeSender) ProposeRestore(
	ctx context.Context, scope api.Scope, treasury store.TreasuryID,
	label, function, arguments string, by store.MemberID,
) (*api.ProposalView, error) {
	if _, err := f.db.AllowedContractByLabel(ctx, scope.Org, label); err != nil {
		return nil, err
	}
	if f.contractErr != nil {
		return nil, f.contractErr
	}
	return f.ProposePayment(ctx, scope, api.ProposePaymentParams{
		Treasury: treasury, Destination: f.draftTo, Amount: 1, CreatedBy: by,
	})
}

// harnessWithout is a harness for a deployment missing some of what it could
// have been given.
func harnessWithout(t *testing.T, u Unavailable) *harness {
	t.Helper()
	h := newHarness(t, true)
	svc, err := New(Config{
		Store: h.store, Sender: h.sender, Admins: fakeAdmins{admin: true},
		Network: "testnet", Unavailable: u,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	h.svc = svc
	return h
}

func offered(cmds []chat.Command) map[string]bool {
	out := make(map[string]bool, len(cmds))
	for _, c := range cmds {
		out[c.Name] = true
	}
	return out
}

// TestACommandTheDeploymentCannotServeIsNotOffered: somebody reads the menu to
// find out what they can do. An entry that can only answer "not on this
// deployment" is a wrong answer to that, and there used to be nine of them on a
// deployment with the defaults.
func TestACommandTheDeploymentCannotServeIsNotOffered(t *testing.T) {
	everything := offered(newHarness(t, true).svc.Commands())

	cases := map[string]struct {
		without Unavailable
		gone    []string
	}{
		"no connectors":     {Unavailable{Connectors: true}, []string{"connector", "connectors", "read", "payroll"}},
		"no contract calls": {Unavailable{ContractCalls: true}, []string{"contract", "contracts", "invoke", "restore"}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := harnessWithout(t, c.without)
			got := offered(h.svc.Commands())

			gone := make(map[string]bool, len(c.gone))
			for _, cmd := range c.gone {
				gone[cmd] = true
				if !everything[cmd] {
					t.Fatalf("/%s is not a command at all; the test is checking nothing", cmd)
				}
				if got[cmd] {
					t.Errorf("/%s is published to the platforms, and can do nothing here", cmd)
				}
			}
			// And nothing else went with them.
			for cmd := range everything {
				if !gone[cmd] && !got[cmd] {
					t.Errorf("/%s was withdrawn too, and needs none of what is missing", cmd)
				}
			}

			space := fmt.Sprintf("-43%04d", len(name)+len(c.gone))
			if err := h.handle(t, message(space, commandSetup, "Acme DAO")); err != nil {
				t.Fatalf("setup: %v", err)
			}

			// Not in /help,
			h.out = &fakeReplier{}
			if err := h.handle(t, message(space, "help", "")); err != nil {
				t.Fatalf("help: %v", err)
			}
			help := h.out.only(t).Text
			for _, cmd := range c.gone {
				if strings.Contains(help, "/"+cmd+" ") {
					t.Errorf("/help lists /%s:\n%s", cmd, help)
				}
			}

			// and answered like any other command that does not exist, rather
			// than with a refusal that implies it might work tomorrow.
			h.out = &fakeReplier{}
			if err := h.handle(t, message(space, c.gone[0], "")); err != nil {
				t.Fatalf("/%s: %v", c.gone[0], err)
			}
			if body := h.out.only(t).Text; !strings.Contains(body, "I don't know /"+c.gone[0]) {
				t.Errorf("reply to a command this deployment lacks:\n%s", body)
			}
		})
	}
}

// TestWithNoModelASentenceIsStillRead: no model used to mean no sentences, and
// then that /send was withdrawn and a sentence was told so. Neither is needed.
// The one form a payment can always be written in is read with no model at
// all, so nothing is hidden, and what changes is only what /help promises a
// sentence can be.
func TestWithNoModelASentenceIsStillRead(t *testing.T) {
	h := harnessWithout(t, Unavailable{Model: true})
	if !offered(h.svc.Commands())["send"] {
		t.Fatal("/send is withdrawn on a deployment with no model, and it does not need one")
	}
	if err := h.handle(t, message("-430901", commandSetup, "Acme DAO")); err != nil {
		t.Fatalf("setup: %v", err)
	}

	h.out = &fakeReplier{}
	if err := h.handle(t, message("-430901", "", "send 5 to ada")); err != nil {
		t.Fatalf("free text: %v", err)
	}
	if got := len(h.sender.sent()); got != 1 {
		t.Errorf("the sentence reached the payment path %d times, want 1", got)
	}

	h.out = &fakeReplier{}
	if err := h.handle(t, message("-430901", "help", "")); err != nil {
		t.Fatalf("help: %v", err)
	}
	body := h.out.only(t).Text
	if strings.Contains(body, "Or just tell me what you want to send") {
		t.Errorf("/help promises a sentence in any words, with nothing to read one:\n%s", body)
	}
	if !strings.Contains(body, "send 5 to") {
		t.Errorf("/help does not say how a sentence has to be written here:\n%s", body)
	}

	// With a model the invitation is the wider one.
	h = newHarness(t, true)
	if err := h.handle(t, message("-430902", commandSetup, "Acme DAO")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	h.out = &fakeReplier{}
	if err := h.handle(t, message("-430902", "help", "")); err != nil {
		t.Fatalf("help: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "Or just tell me what you want to send") {
		t.Errorf("/help no longer mentions free text where a model reads it:\n%s", body)
	}
}

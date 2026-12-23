package core

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/ledger/store"
)

// payMessage builds a /pay with its options filled in, which is how it arrives
// from Discord. Telegram delivers the same command as text; see
// TestPayReadsItsArgumentsFromText.
func payMessage(space, amount, to string) chat.Inbound {
	m := message(space, "pay", "")
	m.Options = map[string]string{"amount": amount, "to": to}
	return m
}

// proposerIn sets a space up, links a treasury, and gives the speaker the role
// /pay needs.
func proposerIn(t *testing.T, h *harness, space string) (store.Org, store.Treasury) {
	t.Helper()
	org := setUpWorkspace(t, h, space)
	tr := treasuryFor(t, h, org)
	grantRole(t, h, org, "42", chat.RoleProposer)
	h.out = &fakeReplier{}
	return org, tr
}

func TestPayOpensAProposalAndHandsOutALink(t *testing.T) {
	h := newHarness(t, true)
	_, tr := proposerIn(t, h, "-420001")
	to := keypair.MustRandom().Address()

	if err := h.handle(t, payMessage("-420001", "250", to)); err != nil {
		t.Fatalf("pay: %v", err)
	}

	body := h.out.only(t).Text
	if !strings.Contains(body, "/approve#") {
		t.Errorf("reply does not carry a signing link:\n%s", body)
	}
	// The two things the proposer has to pass on: everyone else asks for their
	// own link, and anyone can submit once it has the weight.
	if !strings.Contains(body, "/approve ") {
		t.Errorf("reply does not tell other signers how to get a link:\n%s", body)
	}
	if !strings.Contains(body, "/execute ") {
		t.Errorf("reply does not say how it gets submitted:\n%s", body)
	}

	open, ok, err := h.store.OpenProposal(context.Background(), tr.Org, tr.ID)
	if err != nil || !ok {
		t.Fatalf("open proposal: %v (found %v)", err, ok)
	}
	if open.Kind != "payment" {
		t.Errorf("kind = %q", open.Kind)
	}
}

// TestPayTakesAMuxedAddress: exchanges hand these out as deposit addresses, and
// the whole of it has to reach the proposal.
func TestPayTakesAMuxedAddress(t *testing.T) {
	h := newHarness(t, true)
	_, tr := proposerIn(t, h, "-420046")
	const to = "MCATS5YOVB6ROX2WUNKGNQ2MP3GMXDMKSG2O4N5CLX3A6W4PZGZZJ7777777777774ZU2"

	if err := h.handle(t, message("-420046", "pay", "10 to "+to)); err != nil {
		t.Fatalf("pay: %v", err)
	}
	open, ok, err := h.store.OpenProposal(context.Background(), tr.Org, tr.ID)
	if err != nil || !ok {
		t.Fatalf("open proposal: %v (found %v)", err, ok)
	}
	if !strings.Contains(open.Description, to) {
		t.Errorf("proposed %q, which does not pay %s", open.Description, to)
	}
}

// TestPayReadsItsArgumentsFromText: Telegram has no structured options, so a
// /pay that read only those could answer nothing but its own usage line there.
func TestPayReadsItsArgumentsFromText(t *testing.T) {
	h := newHarness(t, true)
	_, tr := proposerIn(t, h, "-429001")
	to := keypair.MustRandom().Address()

	if err := h.handle(t, message("-429001", "pay", "250 to "+to+" march invoice")); err != nil {
		t.Fatalf("pay: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "/approve#") {
		t.Fatalf("reply does not carry a signing link:\n%s", body)
	}
	if _, ok, err := h.store.OpenProposal(context.Background(), tr.Org, tr.ID); err != nil || !ok {
		t.Fatalf("open proposal: %v (found %v)", err, ok)
	}
}

func TestPayArguments(t *testing.T) {
	cases := map[string]struct {
		args string
		want map[string]string
	}{
		"positional":        {"250 GABC", map[string]string{"amount": "250", "to": "GABC"}},
		"with to":           {"250 to GABC", map[string]string{"amount": "250", "to": "GABC"}},
		"with a memo":       {"250 GABC march invoice", map[string]string{"amount": "250", "to": "GABC", "memo": "march invoice"}},
		"named":             {"amount:250 to:GABC", map[string]string{"amount": "250", "to": "GABC"}},
		"named, any order":  {"to:GABC amount:250", map[string]string{"amount": "250", "to": "GABC"}},
		"named memo":        {"250 GABC memo:for the audit", map[string]string{"amount": "250", "to": "GABC", "memo": "for the audit"}},
		"a named treasury":  {"250 GABC treasury:ops", map[string]string{"amount": "250", "to": "GABC", "treasury": "ops"}},
		"nothing":           {"", map[string]string{}},
		"an amount, alone":  {"250", map[string]string{"amount": "250"}},
		"to with no target": {"250 to", map[string]string{"amount": "250"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := payArguments(chat.Inbound{Command: "pay", Args: tc.args})
			if fmt.Sprint(got) != fmt.Sprint(tc.want) {
				t.Errorf("payArguments(%q) = %v, want %v", tc.args, got, tc.want)
			}
		})
	}

	// Structured options win outright: a platform that delivers them has
	// already said what each value is.
	got := payArguments(chat.Inbound{
		Options: map[string]string{"amount": "5", "to": "GDEF"}, Args: "999 GABC",
	})
	if got["amount"] != "5" || got["to"] != "GDEF" {
		t.Errorf("options did not take precedence: %v", got)
	}
}

// TestPaySaysWhyASecondProposalIsRefused: two open envelopes from one account
// reserve the same sequence number, so whichever executes first silently kills
// the other. That is worth explaining rather than reporting as a conflict.
func TestPaySaysWhyASecondProposalIsRefused(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420002")
	to := keypair.MustRandom().Address()

	if err := h.handle(t, payMessage("-420002", "10", to)); err != nil {
		t.Fatalf("pay: %v", err)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, payMessage("-420002", "20", to)); err != nil {
		t.Fatalf("second pay: %v", err)
	}
	body := h.out.only(t).Text
	if !strings.Contains(body, "sequence number") {
		t.Errorf("refusal does not say why one at a time:\n%s", body)
	}
	if !strings.Contains(body, "already has proposal #") {
		t.Errorf("refusal does not name the open one:\n%s", body)
	}
}

// TestCancelFreesTheTreasury is the lock-out, closed. One account holds one open
// proposal, so a mistyped /pay used to block every later one until its window
// ran out — and the refusal said "or cancel it" when nothing could.
func TestCancelFreesTheTreasury(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420020")
	to := keypair.MustRandom().Address()

	if err := h.handle(t, payMessage("-420020", "1000", to)); err != nil {
		t.Fatalf("pay: %v", err)
	}
	h.out = &fakeReplier{}

	// The refusal names the way out.
	if err := h.handle(t, payMessage("-420020", "100", to)); err != nil {
		t.Fatalf("second pay: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "/cancel ") {
		t.Fatalf("the refusal does not say how to withdraw the open one:\n%s", body)
	}

	h.out = &fakeReplier{}
	if err := h.handle(t, message("-420020", "cancel", "")); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "withdrawn") {
		t.Fatalf("reply:\n%s", body)
	}

	h.out = &fakeReplier{}
	if err := h.handle(t, payMessage("-420020", "100", to)); err != nil {
		t.Fatalf("pay after cancelling: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "/approve#") {
		t.Fatalf("a new proposal was not opened after cancelling:\n%s", body)
	}
}

// TestCancelIsForWhoeverMadeItOrAnAdmin: taking back your own mistake should
// need nobody's permission, and taking back somebody else's should need
// standing in the workspace.
func TestCancelIsForWhoeverMadeItOrAnAdmin(t *testing.T) {
	h := newHarness(t, true)
	org, _ := proposerIn(t, h, "-420021")
	grantRole(t, h, org, "77", chat.RoleProposer)

	if err := h.handle(t, payMessage("-420021", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}

	// Another proposer: no.
	other := message("-420021", "cancel", "")
	other.Actor.UserID, other.Actor.Handle = "77", "bo"
	h.out = &fakeReplier{}
	if err := h.handle(t, other); err != nil {
		t.Fatalf("cancel by another proposer: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "an admin") || strings.Contains(body, "withdrawn") {
		t.Fatalf("a proposer withdrew somebody else's proposal, or was not told who can:\n%s", body)
	}

	// Whoever set the workspace up is its admin, and made this one besides.
	h.out = &fakeReplier{}
	if err := h.handle(t, message("-420021", "cancel", "")); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "withdrawn") {
		t.Fatalf("reply:\n%s", body)
	}

	// And once is enough.
	h.out = &fakeReplier{}
	if err := h.handle(t, message("-420021", "cancel", "")); err != nil {
		t.Fatalf("cancel twice: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "Nothing is open") {
		t.Fatalf("reply to a second cancel:\n%s", body)
	}
}

// TestExecuteSaysWhatTheNetworkObjectedTo: "it failed" leaves a room of signers
// guessing. The reason is the only thing anybody can act on, and whether the
// proposal is still open decides who does what next.
func TestExecuteSaysWhatTheNetworkObjectedTo(t *testing.T) {
	cases := map[string]struct {
		err  *api.RefusedError
		want []string
		not  []string
	}{
		"spent, the treasury is short": {
			err:  &api.RefusedError{Transaction: "tx_failed", Operations: []string{"op_underfunded"}, Closed: true},
			want: []string{"does not hold enough", "is closed", "propose it again"},
			not:  []string{"still open"},
		},
		"spent, no trustline": {
			err:  &api.RefusedError{Transaction: "tx_failed", Operations: []string{"op_no_trust"}, Closed: true},
			want: []string{"no trustline", "is closed"},
		},
		"not spent, the signer set changed": {
			err:  &api.RefusedError{Transaction: "tx_bad_auth"},
			want: []string{"signers or thresholds have changed", "still open", "/execute"},
			not:  []string{"is closed"},
		},
		"not spent, no XLM for the fee": {
			err:  &api.RefusedError{Transaction: "tx_insufficient_balance"},
			want: []string{"transaction fee", "still open"},
		},
		"a code nobody has put into words": {
			err:  &api.RefusedError{Transaction: "tx_failed", Operations: []string{"op_cross_self"}, Closed: true},
			want: []string{"op_cross_self"},
		},
	}
	space := 420030
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			space++
			id := fmt.Sprintf("-%d", space)
			h := newHarness(t, true)
			proposerIn(t, h, id)
			if err := h.handle(t, payMessage(id, "10", keypair.MustRandom().Address())); err != nil {
				t.Fatalf("pay: %v", err)
			}
			h.sender.executeErr = c.err
			h.out = &fakeReplier{}

			if err := h.handle(t, message(id, "execute", "")); err != nil {
				t.Fatalf("execute returned an error, so the member would be told nothing useful: %v", err)
			}
			body := h.out.only(t).Text
			for _, want := range c.want {
				if !strings.Contains(body, want) {
					t.Errorf("reply does not mention %q:\n%s", want, body)
				}
			}
			for _, not := range c.not {
				if strings.Contains(body, not) {
					t.Errorf("reply says %q, which is not true here:\n%s", not, body)
				}
			}
		})
	}
}

func TestPayNeedsATreasuryFirst(t *testing.T) {
	h := newHarness(t, true)
	org := setUpWorkspace(t, h, "-420003")
	grantRole(t, h, org, "42", chat.RoleProposer)
	h.out = &fakeReplier{}

	if err := h.handle(t, payMessage("-420003", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "/link-treasury") {
		t.Errorf("reply does not say what to do first:\n%s", body)
	}
}

func TestPayRefusesWhatItCannotSend(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420004")

	for name, m := range map[string]chat.Inbound{
		"no amount":      payMessage("-420004", "", keypair.MustRandom().Address()),
		"no destination": payMessage("-420004", "10", ""),
		"bad amount":     payMessage("-420004", "a lot", keypair.MustRandom().Address()),
		"zero":           payMessage("-420004", "0", keypair.MustRandom().Address()),
		"mistyped muxed": payMessage("-420004", "10", "MCATS5YOVB6ROX2WUNKGNQ2MP3GMXDMKSG2O4N5CLX3A6W4PZGZZJ7777777777774ZU3"),
		"not an account": payMessage("-420004", "10", "CA3D5KRYM6CB7OWQ6TWYRR3Z4T7GNZLKERYNZGGA5SOAOPIFY6YQGAXE"),
	} {
		t.Run(name, func(t *testing.T) {
			h.out = &fakeReplier{}
			if err := h.handle(t, m); err != nil {
				t.Fatalf("pay: %v", err)
			}
			if body := h.out.only(t).Text; strings.Contains(body, "/approve#") {
				t.Fatalf("a bad request produced a signing link:\n%s", body)
			}
		})
	}

	// And nothing was opened by any of them.
	list, err := h.store.Proposals(context.Background(), h.orgOf(t, "-420004").ID, 10)
	if err != nil {
		t.Fatalf("proposals: %v", err)
	}
	if len(list) != 0 {
		t.Fatalf("%d proposal(s) opened by requests that should have been refused", len(list))
	}
}

// TestApproveIsNotGatedOnAPlatformRole: the account's signer list decides
// whether a signature counts. A platform role standing in for that is the bug
// that loses a treasury, so this hands out a link to anyone the org knows.
func TestApproveIsNotGatedOnAPlatformRole(t *testing.T) {
	h := newHarness(t, true)
	org, _ := proposerIn(t, h, "-420005")

	if err := h.handle(t, payMessage("-420005", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}

	grantRole(t, h, org, "77", chat.RoleObserver)
	h.out = &fakeReplier{}

	if err := h.handle(t, messageFrom("77", "-420005", "approve", "")); err != nil {
		t.Fatalf("approve: %v", err)
	}
	body := h.out.only(t).Text
	if !strings.Contains(body, "/approve#") {
		t.Errorf("an observer was not given a link:\n%s", body)
	}
	if !strings.Contains(body, "0 of 2") {
		t.Errorf("reply does not say where the proposal stands:\n%s", body)
	}
}

// TestApproveWithNoNumberFindsTheOpenOne: a treasury can only have one open, so
// naming it adds nothing but a chance to mistype it.
func TestApproveWithNoNumberFindsTheOpenOne(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420006")

	if err := h.handle(t, payMessage("-420006", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}
	open, ok, err := h.store.OpenProposal(context.Background(),
		h.orgOf(t, "-420006").ID, h.treasuryOf(t, "-420006").ID)
	if err != nil || !ok {
		t.Fatalf("open proposal: %v (found %v)", err, ok)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-420006", "approve", "")); err != nil {
		t.Fatalf("approve: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, fmt.Sprintf("#%d", open.ID)) {
		t.Errorf("reply does not name the open proposal:\n%s", body)
	}
}

func TestApproveRefusesAProposalFromAnotherWorkspace(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420007")
	proposerIn(t, h, "-420008")

	if err := h.handle(t, payMessage("-420007", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}
	open, _, err := h.store.OpenProposal(context.Background(),
		h.orgOf(t, "-420007").ID, h.treasuryOf(t, "-420007").ID)
	if err != nil {
		t.Fatalf("open proposal: %v", err)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-420008", "approve", fmt.Sprint(open.ID))); err != nil {
		t.Fatalf("approve: %v", err)
	}
	body := h.out.only(t).Text
	if !strings.Contains(body, "no proposal") {
		t.Errorf("another workspace's proposal was not refused:\n%s", body)
	}
	if strings.Contains(body, "/approve#") {
		t.Fatalf("another workspace's proposal produced a signing link:\n%s", body)
	}
}

// TestExecuteExplainsAMovedSequence is the silent killer of multisig said out
// loud: no set of signatures can make that envelope valid again, and the member
// needs to know nothing was paid twice.
func TestExecuteExplainsAMovedSequence(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420009")

	if err := h.handle(t, payMessage("-420009", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}
	h.sender.executeErr = fmt.Errorf("%w: it moved", api.ErrSequenceMoved)
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-420009", "execute", "")); err != nil {
		t.Fatalf("execute: %v", err)
	}
	body := h.out.only(t).Text
	for _, want := range []string{"sequence number", "nothing is lost", "/pay"} {
		if !strings.Contains(body, want) {
			t.Errorf("reply does not mention %q:\n%s", want, body)
		}
	}
}

func TestExecuteNamesWhoIsStillMissing(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420010")

	if err := h.handle(t, payMessage("-420010", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}
	h.sender.executeErr = fmt.Errorf("%w: 0 of 2", api.ErrNotEnoughSignatures)
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-420010", "execute", "")); err != nil {
		t.Fatalf("execute: %v", err)
	}
	body := h.out.only(t).Text
	// A weight alone leaves the channel guessing which of five people to chase.
	if !strings.Contains(body, "GSIGNER-ONE") || !strings.Contains(body, "GSIGNER-TWO") {
		t.Errorf("reply does not name who is missing:\n%s", body)
	}
}

func TestExecuteReportsTheTransaction(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420011")

	if err := h.handle(t, payMessage("-420011", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-420011", "execute", "")); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "ledger 42") {
		t.Errorf("reply does not report the transaction:\n%s", body)
	}
	if len(h.sender.executed) != 1 {
		t.Fatalf("executed %d proposal(s)", len(h.sender.executed))
	}
}

func TestProposalsLists(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420012")

	if err := h.handle(t, message("-420012", "proposals", "")); err != nil {
		t.Fatalf("proposals: %v", err)
	}
	if body := h.out.only(t).Text; !strings.Contains(body, "/pay") {
		t.Errorf("the empty case does not say how to start one:\n%s", body)
	}

	if err := h.handle(t, payMessage("-420012", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-420012", "proposals", "")); err != nil {
		t.Fatalf("proposals: %v", err)
	}
	body := h.out.only(t).Text
	if !strings.Contains(body, "payment · 10.00 USDC · open") {
		t.Errorf("listing does not describe the proposal:\n%s", body)
	}
}

// latestProposal is the newest proposal in org, for a test that has just made
// one.
func latestProposal(t *testing.T, h *harness, org store.Org) store.Proposal {
	t.Helper()
	list, err := h.store.Proposals(context.Background(), org.ID, 1)
	if err != nil || len(list) != 1 {
		t.Fatalf("proposals: %d, %v", len(list), err)
	}
	return list[0]
}

func TestProposalsWithANumberShowsWhatHappened(t *testing.T) {
	h := newHarness(t, true)
	ctx := context.Background()
	org, _ := proposerIn(t, h, "-420030")
	if err := h.handle(t, payMessage("-420030", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}
	p := latestProposal(t, h, org)

	// bea signs, and the deployment submits it.
	bea, err := h.store.EnsureMember(ctx, org.ID, chat.Telegram, "4242", "bea")
	if err != nil {
		t.Fatalf("bea: %v", err)
	}
	var beaIdentity store.IdentityID
	if err := testPool.QueryRow(ctx, `SELECT id FROM user_identities WHERE org_id = $1 AND member_id = $2`,
		int64(org.ID), int64(bea.ID)).Scan(&beaIdentity); err != nil {
		t.Fatalf("bea's identity: %v", err)
	}
	signer := keypair.MustRandom().Address()
	if err := h.store.AddSignature(ctx, org.ID, p.ID, store.ProposalSignature{
		Signer: signer, Signature: make([]byte, 64), Weight: 1, AddedBy: beaIdentity,
	}); err != nil {
		t.Fatalf("sign: %v", err)
	}
	if err := h.store.ResolveProposal(ctx, org.ID, p.ID, store.ProposalExecuted, strings.Repeat("ab", 32), "", 0); err != nil {
		t.Fatalf("resolve: %v", err)
	}

	for _, args := range []string{fmt.Sprint(p.ID), fmt.Sprintf("#%d", p.ID)} {
		body := h.say(t, "-420030", "proposals", args)
		mentions(t, body, fmt.Sprintf("Proposal #%d · payment · executed", p.ID), "Amount: 10",
			"created by bo", "signed by bea: "+signer, "executed by stelfin")
		created, signed, executed := strings.Index(body, "created by"), strings.Index(body, "signed by"), strings.Index(body, "executed by")
		if created >= signed || signed >= executed {
			t.Errorf("events are not in order:\n%s", body)
		}
	}

	// The Discord option says the same thing.
	m := message("-420030", "proposals", "")
	m.Options = map[string]string{"id": fmt.Sprint(p.ID)}
	h.out = &fakeReplier{}
	if err := h.handle(t, m); err != nil {
		t.Fatalf("proposals id: %v", err)
	}
	mentions(t, h.out.only(t).Text, "signed by bea")

	// Without a number it is the list it always was.
	mentions(t, h.say(t, "-420030", "proposals", ""), "Recent proposals for")
	mentions(t, h.say(t, "-420030", "proposals", "twelve"), `I couldn't read "twelve" as a proposal number.`)
}

func TestEventsThatNameNobodyAreStillSaid(t *testing.T) {
	for _, c := range []struct {
		event store.ProposalEvent
		want  string
	}{
		{store.ProposalEvent{Kind: store.EventSigned, ActorName: "bea"}, "bea"},
		{store.ProposalEvent{Kind: store.EventExpired}, "stelfin"},
		{store.ProposalEvent{Kind: store.EventExecuted}, "stelfin"},
		{store.ProposalEvent{Kind: store.EventSigned, Actor: 9}, "someone no longer here"},
		{store.ProposalEvent{Kind: store.EventCreated}, "someone no longer here"},
		{store.ProposalEvent{Kind: store.EventCancelled, Detail: "withdrawn by member #5"}, ""},
	} {
		if got := eventActor(c.event); got != c.want {
			t.Errorf("%+v: %q, want %q", c.event, got, c.want)
		}
	}
}

// TestAProposalNumberFromAnotherWorkspaceIsNotThere: a number is not a secret,
// and somebody in one workspace typing another's must learn nothing from it,
// not even that it exists.
func TestAProposalNumberFromAnotherWorkspaceIsNotThere(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-420031")
	theirs, _ := proposerIn(t, h, "-420032")
	if err := h.handle(t, payMessage("-420032", "10", keypair.MustRandom().Address())); err != nil {
		t.Fatalf("pay: %v", err)
	}
	foreign := latestProposal(t, h, theirs)

	got := h.say(t, "-420031", "proposals", fmt.Sprint(foreign.ID))
	want := fmt.Sprintf("There's no proposal #%d here.", foreign.ID)
	if got != want {
		t.Errorf("another workspace's proposal: %q, want %q", got, want)
	}
	if got, want := h.say(t, "-420031", "proposals", "999999999"), "There's no proposal #999999999 here."; got != want {
		t.Errorf("a missing proposal: %q, want %q", got, want)
	}
}

// TestAFailedCommandIsNotSilence: an error that reaches only the log looks,
// from the chat, exactly like a bot that is not there. The member is told it
// failed and that nothing changed — and none of the error's own text, which can
// carry addresses and upstream URLs.
func TestAFailedCommandIsNotSilence(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-429002")
	to := keypair.MustRandom().Address()
	if err := h.handle(t, payMessage("-429002", "10", to)); err != nil {
		t.Fatalf("pay: %v", err)
	}
	h.out = &fakeReplier{}

	h.sender.executeErr = errors.New(`load account GABC: Get "https://horizon.example/accounts/GABC": TLS handshake timeout`)
	// The message's request ID, as the server gives it one.
	ctx := api.WithRequestID(context.Background(), "7f3a2c19d0e4b5a6")
	err := h.svc.Handle(ctx, message("-429002", "execute", ""), h.out, stubLinker{})
	if err == nil {
		t.Fatal("the failure was swallowed; it has to reach the log")
	}

	body := h.out.only(t).Text
	if !strings.Contains(body, "Nothing was sent or changed") {
		t.Errorf("reply does not say what state things are in:\n%s", body)
	}
	// A reference the person can quote, which finds the line the error is
	// logged with.
	if !strings.HasSuffix(body, "Reference: 7f3a2c19") {
		t.Errorf("reply does not end with the message's reference:\n%s", body)
	}
	for _, leak := range []string{"horizon.example", "GABC", "TLS"} {
		if strings.Contains(body, leak) {
			t.Errorf("reply leaks %q from the internal error:\n%s", leak, body)
		}
	}
}

func TestProposalsNamesTheTreasuryWhenThereAreSeveral(t *testing.T) {
	h := newHarness(t, true)
	org, first := proposerIn(t, h, "-420013")
	second, err := h.store.LinkTreasury(context.Background(), store.LinkTreasuryParams{
		Org: org.ID, Kind: store.TreasuryClassic,
		Address: keypair.MustRandom().Address(), Label: "grants",
		Low: 1, Medium: 1, High: 1,
	})
	if err != nil {
		t.Fatalf("link treasury: %v", err)
	}
	// One that moves none of the deployment's asset, as a trustline does.
	if _, err := h.store.CreateProposal(context.Background(), store.CreateProposalParams{
		Org: org.ID, Treasury: second.ID, Kind: "trustline",
		XDR: "AAAAtrust", Hash: fmt.Sprintf("%064x", 420013), SourceSeq: 1,
		Description: "trust", Digest: make([]byte, 32),
		CreatedBy: grantRole(t, h, org, "43", chat.RoleProposer), ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("create proposal: %v", err)
	}
	h.out = &fakeReplier{}

	if err := h.handle(t, message("-420013", "proposals", "")); err != nil {
		t.Fatalf("proposals: %v", err)
	}
	body := h.out.only(t).Text
	if !strings.Contains(body, "trustline · grants · open") {
		t.Errorf("listing should name the treasury and no amount (not %s):\n%s", first.Label, body)
	}
}

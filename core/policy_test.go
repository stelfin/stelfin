package core

import (
	"context"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

var policySeq int

// policyInForce puts rules in force on a treasury through the store, as a
// signed statement would.
func policyInForce(t *testing.T, h *harness, org store.Org, tr store.Treasury, version int, rules store.ApprovalRules) {
	t.Helper()
	ctx := context.Background()
	policySeq++
	hash := hex.EncodeToString([]byte(fmt.Sprintf("%032d", policySeq)))
	member, ok, err := h.store.MemberByIdentity(ctx, org.ID, chat.Telegram, "42")
	if err != nil || !ok {
		t.Fatalf("member: %v (found %v)", err, ok)
	}
	identity, err := h.store.IdentityFor(ctx, org.ID, chat.Telegram, "42")
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	if err := h.store.SaveChallenge(ctx, store.Challenge{
		Hash: hash, Org: org.ID, Identity: identity, Purpose: store.PurposeSetPolicy,
		Address: tr.Address, XDR: "AAAA", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("save challenge: %v", err)
	}
	if err := h.store.RequestPolicy(ctx, store.RequestPolicyParams{
		Org: org.ID, Treasury: tr.ID, Version: version, Rules: rules, Statement: "s",
		StatementDigest: strings.Repeat("e", 64), ChallengeHash: hash, RequestedBy: member.ID,
	}); err != nil {
		t.Fatalf("request policy: %v", err)
	}
	if _, err := h.store.ConsumePolicyChallenge(ctx, org.ID, hash, tr.Address, "SIGNED", []string{"GA", "GB"}); err != nil {
		t.Fatalf("put policy in force: %v", err)
	}
}

func TestPolicyWithNoneSaysSoAndWhereRulesWouldBeEnforced(t *testing.T) {
	h := newHarness(t, true)
	adminWithTreasury(t, h, "-510001")

	body := said(t, h, message("-510001", "policy", ""))
	for _, want := range []string{"main has no approval policy", "The network does not know these rules", "/policy tier 10000 signers 2"} {
		if !strings.Contains(body, want) {
			t.Errorf("reply does not say %q:\n%s", want, body)
		}
	}
}

func TestPolicyShowsTheRulesInForce(t *testing.T) {
	h := newHarness(t, true)
	org, tr := adminWithTreasury(t, h, "-510002")
	acme := keypair.MustRandom().Address()
	policyInForce(t, h, org, tr, 1, store.ApprovalRules{
		Tiers:   []store.PolicyTier{{Above: money.MustParse("10000"), Signers: 2}, {Above: money.MustParse("50000"), Signers: 3, Role: chat.RoleAdmin}},
		Payees:  []store.PolicyPayee{{Name: "acme", Address: acme}},
		Outside: store.OutsideRefuse,
		Hold:    48 * time.Hour,
	})

	// Anyone with a role can read the rules they are held to.
	grantRole(t, h, org, "99", chat.RoleObserver)
	body := said(t, h, messageFrom("99", "-510002", "policy", ""))
	for _, want := range []string{
		"version 1", "signed by 2 of its signers",
		"over 10,000.00 USDC needs 2 different signers.",
		"over 50,000.00 USDC needs 3 different signers and a signer with the admin role.",
		"not on the payee list is refused", "waits 2 days",
		"acme " + acme + ", payable from",
		"The network does not know these rules",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reply does not say %q:\n%s", want, body)
		}
	}
}

func TestPolicyChangesAreAskedForByAnAdminOnly(t *testing.T) {
	h := newHarness(t, true)
	org, _ := adminWithTreasury(t, h, "-510003")
	grantRole(t, h, org, "99", chat.RoleApprover)

	body := said(t, h, messageFrom("99", "-510003", "policy", "outside refuse"))
	if !strings.Contains(body, "needs the admin role") {
		t.Errorf("refusal does not say why:\n%s", body)
	}
	if n := len(h.sender.policiesAsked); n != 0 {
		t.Fatalf("a non-admin put %d policies to the signers", n)
	}
}

// TestAPolicyChangeIsPutToTheSigners: an admin asks, and the change goes to
// the signers as the whole policy, built on the version in force.
func TestAPolicyChangeIsPutToTheSigners(t *testing.T) {
	h := newHarness(t, true)
	org, tr := adminWithTreasury(t, h, "-510004")
	acme := keypair.MustRandom().Address()
	policyInForce(t, h, org, tr, 1, store.ApprovalRules{
		Payees: []store.PolicyPayee{{Name: "acme", Address: acme}}, Outside: store.OutsideRefuse,
	})

	body := said(t, h, message("-510004", "policy", "tier 10000 signers 2 role admin"))
	for _, want := range []string{
		"asks the signers of main to ask 2 different signers and a signer with the admin role for a payment over 10,000.00",
		"/link#", "nothing changes until they have signed",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reply does not say %q:\n%s", want, body)
		}
	}
	asked := h.sender.policiesAsked
	if len(asked) != 1 {
		t.Fatalf("asked %d policies, want 1", len(asked))
	}
	got := asked[0]
	if len(got.Tiers) != 1 || got.Tiers[0].Signers != 2 || got.Tiers[0].Role != chat.RoleAdmin ||
		got.Tiers[0].Above != money.MustParse("10000") {
		t.Errorf("tiers = %+v", got.Tiers)
	}
	// The rest of the policy in force is carried, not dropped.
	if len(got.Payees) != 1 || got.Payees[0].Address != acme || got.Outside != store.OutsideRefuse {
		t.Errorf("the change dropped the policy it was built on: %+v", got)
	}

	for text, check := range map[string]func(store.ApprovalRules) bool{
		"payee add bolt " + keypair.MustRandom().Address(): func(r store.ApprovalRules) bool { return len(r.Payees) == 2 },
		"payee remove acme": func(r store.ApprovalRules) bool { return len(r.Payees) == 0 },
		"outside extra":     func(r store.ApprovalRules) bool { return r.Outside == store.OutsideExtra },
		"hold 12h":          func(r store.ApprovalRules) bool { return r.Hold == 12*time.Hour },
		"hold none":         func(r store.ApprovalRules) bool { return r.Hold == 0 },
	} {
		h.sender.policiesAsked = nil
		said(t, h, message("-510004", "policy", text))
		if len(h.sender.policiesAsked) != 1 || !check(h.sender.policiesAsked[0]) {
			t.Errorf("%q asked %+v", text, h.sender.policiesAsked)
		}
	}
}

func TestPolicySaysWhatItCannotRead(t *testing.T) {
	h := newHarness(t, true)
	org, tr := adminWithTreasury(t, h, "-510005")
	acme := keypair.MustRandom().Address()
	policyInForce(t, h, org, tr, 1, store.ApprovalRules{Payees: []store.PolicyPayee{{Name: "acme", Address: acme}}})

	for text, want := range map[string]string{
		"tier lots signers 2":     `couldn't read "lots" as an amount`,
		"tier 100 signers":        "needs a value",
		"tier 100 role proposer":  "an admin or an approver",
		"tier 100 signers 30":     "between 1 and 20 signers",
		"outside sometimes":       `I don't know "sometimes"`,
		"hold 3w":                 `couldn't read "3w" as a wait`,
		"hold 200d":               "between none and 90 days",
		"payee add bolt GABC":     "isn't a Stellar account",
		"payee add acme2 " + acme: "is already listed as acme",
		"payee remove nobody":     `no payee called "nobody"`,
		"rename everything":       `don't know the change "rename"`,
	} {
		h.sender.policiesAsked = nil
		body := said(t, h, message("-510005", "policy", text))
		if !strings.Contains(body, want) {
			t.Errorf("%q: reply does not say %q:\n%s", text, want, body)
		}
		if len(h.sender.policiesAsked) != 0 {
			t.Errorf("%q was put to the signers", text)
		}
	}
}

func TestPolicyLeavesAContractTreasuryToItsContract(t *testing.T) {
	h := newHarness(t, true)
	org := setUpWorkspace(t, h, "-510006")
	identity, err := h.store.IdentityFor(context.Background(), org.ID, chat.Telegram, "42")
	if err != nil {
		t.Fatalf("identity: %v", err)
	}
	if _, err := h.store.AddContractTreasury(context.Background(), org.ID, someContract(), "vault", identity); err != nil {
		t.Fatalf("add contract treasury: %v", err)
	}
	body := said(t, h, message("-510006", "policy", "outside refuse"))
	if !strings.Contains(body, "held by a contract") {
		t.Errorf("reply does not say the contract decides:\n%s", body)
	}
	if len(h.sender.policiesAsked) != 0 {
		t.Fatal("a policy was asked for a contract treasury")
	}
}

func TestPaySaysWhatThePolicyRefused(t *testing.T) {
	h := newHarness(t, true)
	org, _ := proposerIn(t, h, "-510007")
	_ = org
	to := keypair.MustRandom().Address()

	h.sender.payErr = fmt.Errorf("%w: %s", api.ErrPayeeNotListed, to)
	body := said(t, h, message("-510007", "pay", "250 to "+to))
	if !strings.Contains(body, "isn't on main's payee list") || strings.Contains(body, "/approve#") {
		t.Errorf("reply to an unlisted payee:\n%s", body)
	}

	h.sender.payErr = &api.PayeeOnHoldError{
		Payee: store.PolicyPayee{Name: "acme", Address: to}, Until: time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC),
	}
	body = said(t, h, message("-510007", "pay", "250 to "+to))
	if !strings.Contains(body, "acme was added to main's payee list recently and can be paid from 10 Dec 2026 09:30 UTC") {
		t.Errorf("reply to a payee on hold:\n%s", body)
	}
}

func TestExecuteSaysWhatThePolicyStillNeeds(t *testing.T) {
	h := newHarness(t, true)
	proposerIn(t, h, "-510008")
	said(t, h, message("-510008", "pay", "250 to "+keypair.MustRandom().Address()))

	h.sender.executeErr = &api.PolicyError{Check: &api.PolicyCheck{
		Signers: 3, HaveSigners: 2, Role: chat.RoleAdmin,
	}}
	body := said(t, h, message("-510008", "execute", ""))
	for _, want := range []string{
		"was not submitted", "approval policy asks for more: 3 different signers, and has 2, and a signer with the admin role",
		"signatures it has are kept",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("reply does not say %q:\n%s", want, body)
		}
	}
}

func TestParseHold(t *testing.T) {
	for text, want := range map[string]time.Duration{
		"none": 0, "0": 0, "off": 0, "1d": 24 * time.Hour, "2D": 48 * time.Hour, "12h": 12 * time.Hour,
	} {
		if got, err := parseHold(text); err != nil || got != want {
			t.Errorf("parseHold(%q) = %s, %v; want %s", text, got, err, want)
		}
	}
	for _, bad := range []string{"", "d", "2", "-1d", "1.5d", "2w", "1dh"} {
		if _, err := parseHold(bad); err == nil {
			t.Errorf("parseHold(%q) read a wait", bad)
		}
	}
}

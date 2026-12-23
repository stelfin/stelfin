package core

import (
	"context"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/chat"
)

// TestPayResolvesANameTheSpeakerSaved: the autocomplete puts a saved name in
// "to", so /pay has to turn it into the address.
func TestPayResolvesANameTheSpeakerSaved(t *testing.T) {
	h := newHarness(t, true)
	org, tr := proposerIn(t, h, "-420077")
	address := keypair.MustRandom().Address()
	owner := chat.Actor{Channel: chat.Telegram, UserID: "42"}.Ref()
	if err := h.store.SaveBeneficiary(context.Background(), org.ID, owner, "mum", address); err != nil {
		t.Fatalf("save: %v", err)
	}

	if err := h.handle(t, payMessage("-420077", "10", "Mum")); err != nil {
		t.Fatalf("pay: %v", err)
	}
	open, ok, err := h.store.OpenProposal(context.Background(), org.ID, tr.ID)
	if err != nil || !ok {
		t.Fatalf("open proposal: %v (found %v)", err, ok)
	}
	if !strings.Contains(open.Description, address) {
		t.Errorf("proposed %q, which does not pay %s", open.Description, address)
	}
}

// TestPayDoesNotReadAnotherMembersNames: the same word in somebody else's list
// is not an address this speaker chose.
func TestPayDoesNotReadAnotherMembersNames(t *testing.T) {
	h := newHarness(t, true)
	org, tr := proposerIn(t, h, "-420078")
	other := chat.Actor{Channel: chat.Telegram, UserID: "99"}.Ref()
	if err := h.store.SaveBeneficiary(context.Background(), org.ID, other, "mum", keypair.MustRandom().Address()); err != nil {
		t.Fatalf("save: %v", err)
	}

	if err := h.handle(t, payMessage("-420078", "10", "mum")); err != nil {
		t.Fatalf("pay: %v", err)
	}
	if _, ok, err := h.store.OpenProposal(context.Background(), org.ID, tr.ID); err != nil || ok {
		t.Fatalf("a proposal was opened from another member's name (%v)", err)
	}
}

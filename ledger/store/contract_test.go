package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestAllowedContracts(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "contract-a")
	other := newTenant(t, s, "contract-b")

	want := AllowedContract{
		Org: tn.org.ID, Label: "vault", Address: contractAddress(t),
		Executable: "wasm", WasmHash: strings.Repeat("ab", 32),
	}
	saved, err := s.AllowContract(ctx, want, tn.member.ID)
	must(t, err, "allow")

	for name, find := range map[string]func() (AllowedContract, error){
		"label":   func() (AllowedContract, error) { return s.AllowedContractByLabel(ctx, tn.org.ID, "vault") },
		"address": func() (AllowedContract, error) { return s.AllowedContractByAddress(ctx, tn.org.ID, want.Address) },
	} {
		got, err := find()
		must(t, err, "find by "+name)
		if got != saved || got.Executable != want.Executable || got.WasmHash != want.WasmHash {
			t.Errorf("by %s: got %+v, saved %+v", name, got, saved)
		}
	}
	if _, err := s.AllowContract(ctx, want, tn.member.ID); !errors.Is(err, ErrContractExists) {
		t.Errorf("allowing it twice: %v", err)
	}

	// Another workspace sees none of it and can remove none of it.
	if _, err := s.AllowedContractByLabel(ctx, other.org.ID, "vault"); !errors.Is(err, ErrContractNotAllowed) {
		t.Errorf("another org found it by label: %v", err)
	}
	if _, err := s.AllowedContractByAddress(ctx, other.org.ID, want.Address); !errors.Is(err, ErrContractNotAllowed) {
		t.Errorf("another org found it by address: %v", err)
	}
	theirs, err := s.AllowedContracts(ctx, other.org.ID)
	must(t, err, "list other")
	if len(theirs) != 0 {
		t.Errorf("another org lists %+v", theirs)
	}
	if err := s.DisallowContract(ctx, other.org.ID, "vault"); !errors.Is(err, ErrContractNotAllowed) {
		t.Errorf("another org removed it: %v", err)
	}

	list, err := s.AllowedContracts(ctx, tn.org.ID)
	must(t, err, "list")
	if len(list) != 1 || list[0] != saved {
		t.Errorf("list = %+v", list)
	}

	must(t, s.DisallowContract(ctx, tn.org.ID, "vault"), "disallow")
	if _, err := s.AllowedContractByLabel(ctx, tn.org.ID, "vault"); !errors.Is(err, ErrContractNotAllowed) {
		t.Errorf("found after disallowing: %v", err)
	}
	if err := s.DisallowContract(ctx, tn.org.ID, "vault"); !errors.Is(err, ErrContractNotAllowed) {
		t.Errorf("disallowing twice: %v", err)
	}
}

func TestContractStoreReportsAFailedDatabase(t *testing.T) {
	s := New(testPool)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	for name, call := range map[string]func() error{
		"allow":    func() error { _, err := s.AllowContract(ctx, AllowedContract{}, 1); return err },
		"find":     func() error { _, err := s.AllowedContractByLabel(ctx, 1, "x"); return err },
		"list":     func() error { _, err := s.AllowedContracts(ctx, 1); return err },
		"disallow": func() error { return s.DisallowContract(ctx, 1, "x") },
	} {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

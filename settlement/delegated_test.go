package settlement

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
	protocol "github.com/stellar/go-stellar-sdk/protocols/rpc"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"
)

var updateDelegated = flag.Bool("update-delegated", false, "rewrite the delegated auth golden file")

const delegatedGolden = "testdata/delegated_two_members.txt"

// Fixed keys, so the golden file is the same on every run.
func fixedKey(t *testing.T, b byte) *keypair.Full {
	t.Helper()
	var seed [32]byte
	seed[0] = b
	k, err := keypair.FromRawSeed(seed)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func fixedContract(t *testing.T, b byte) string {
	t.Helper()
	var id [32]byte
	id[0] = b
	address, err := strkey.Encode(strkey.VersionByteContract, id[:])
	if err != nil {
		t.Fatal(err)
	}
	return address
}

// recorded is what simulation returns: the account's entry, unsigned.
func recorded(t *testing.T, account string) *Simulation {
	t.Helper()
	sc, err := contractScAddress(account)
	if err != nil {
		t.Fatal(err)
	}
	target, err := contractScAddress(fixedContract(t, 9))
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := xdr.MarshalBase64(addressEntry(sc, 1, 0, xdr.ScVal{Type: xdr.ScValTypeScvVoid},
		xdr.SorobanAuthorizedInvocation{Function: xdr.SorobanAuthorizedFunction{
			Type:       xdr.SorobanAuthorizedFunctionTypeSorobanAuthorizedFunctionTypeContractFn,
			ContractFn: &xdr.InvokeContractArgs{ContractAddress: target, FunctionName: "transfer"},
		}}))
	if err != nil {
		t.Fatal(err)
	}
	return &Simulation{Auth: []string{encoded}}
}

func twoMembers(t *testing.T) (DelegatedRequest, *keypair.Full, *keypair.Full) {
	t.Helper()
	ada, bea := fixedKey(t, 1), fixedKey(t, 2)
	account := fixedContract(t, 1)
	return DelegatedRequest{
		Simulation: recorded(t, account), Account: account,
		ContextRuleIDs: []uint32{3},
		RuleSigners:    []string{ada.Address(), bea.Address()},
		Members:        []string{ada.Address(), bea.Address()},
		Nonce:          42, ExpirationLedger: 1000, CurrentLedger: 900,
	}, ada, bea
}

func TestDelegatedAuthForTwoMembersIsGolden(t *testing.T) {
	req, _, _ := twoMembers(t)
	got, err := testClient(&accountFake{}).BuildDelegatedAuth(req)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, e := range got.Entries {
		encoded, err := xdr.MarshalBase64(e)
		if err != nil {
			t.Fatal(err)
		}
		b.WriteString("entry " + encoded + "\n")
	}
	for _, m := range got.Members {
		b.WriteString("preimage " + m.Preimage + "\nhash " + hex.EncodeToString(m.Hash[:]) + "\n")
	}
	if *updateDelegated {
		if err := os.WriteFile(delegatedGolden, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(delegatedGolden)
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("got:\n%s\nwant:\n%s", b.String(), want)
	}
}

func TestDelegatedAuthRefusals(t *testing.T) {
	c := testClient(&accountFake{})
	for name, change := range map[string]struct {
		edit func(*DelegatedRequest)
		want error
	}{
		"expired":        {func(r *DelegatedRequest) { r.ExpirationLedger = 899 }, ErrAuthExpired},
		"expiring now":   {func(r *DelegatedRequest) { r.ExpirationLedger = 900 }, ErrAuthExpired},
		"not a signer":   {func(r *DelegatedRequest) { r.RuleSigners = r.RuleSigners[:1] }, ErrNotARuleSigner},
		"listed twice":   {func(r *DelegatedRequest) { r.Members = []string{r.Members[0], r.Members[0]} }, nil},
		"no members":     {func(r *DelegatedRequest) { r.Members = nil }, nil},
		"no simulation":  {func(r *DelegatedRequest) { r.Simulation = nil }, nil},
		"rule id count":  {func(r *DelegatedRequest) { r.ContextRuleIDs = []uint32{1, 2} }, nil},
		"wrong account":  {func(r *DelegatedRequest) { r.Account = fixedContract(t, 7) }, nil},
		"nothing asked":  {func(r *DelegatedRequest) { r.Simulation = &Simulation{} }, nil},
		"not a contract": {func(r *DelegatedRequest) { r.Account = r.Members[0] }, nil},
	} {
		req, _, _ := twoMembers(t)
		change.edit(&req)
		_, err := c.BuildDelegatedAuth(req)
		if err == nil || (change.want != nil && !errors.Is(err, change.want)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSignaturesAreCheckedAndSuppliedAuthIsKept(t *testing.T) {
	rpc := &fakeRPC{sim: protocol.SimulateTransactionResponse{TransactionDataXDR: "data", MinResourceFee: 100}}
	c := sorobanClient(t, rpc)
	req, ada, bea := twoMembers(t)
	auth, err := c.BuildDelegatedAuth(req)
	if err != nil {
		t.Fatal(err)
	}
	tx := contractCall(t)

	if _, _, err := c.SimulateWithAuth(context.Background(), tx, auth); !errors.Is(err, ErrAuthIncomplete) {
		t.Errorf("unsigned: %v", err)
	}
	sign := func(k *keypair.Full, m MemberAuth) []byte {
		sig, err := k.Sign(m.Hash[:])
		if err != nil {
			t.Fatal(err)
		}
		return sig
	}
	if err := auth.Attach(ada.Address(), sign(bea, auth.Members[0])); err == nil {
		t.Error("somebody else's signature was attached")
	}
	if err := auth.Attach(fixedKey(t, 8).Address(), nil); !errors.Is(err, ErrNotARuleSigner) {
		t.Errorf("a stranger: %v", err)
	}
	for i, k := range []*keypair.Full{ada, bea} {
		if err := auth.Attach(k.Address(), sign(k, auth.Members[i])); err != nil {
			t.Fatal(err)
		}
	}

	rebuilt, sim, err := c.SimulateWithAuth(context.Background(), tx, auth)
	if err != nil {
		t.Fatal(err)
	}
	if sim.MinResourceFee != 100 {
		t.Errorf("fee = %s", sim.MinResourceFee)
	}
	if got := len(rebuilt.Operations()[0].(*txnbuild.InvokeHostFunction).Auth); got != 3 {
		t.Errorf("%d entries on the call, want 3", got)
	}
	if got := len(tx.Operations()[0].(*txnbuild.InvokeHostFunction).Auth); got != 0 {
		t.Errorf("the original call gained %d entries", got)
	}
	if rebuilt.SequenceNumber() != tx.SequenceNumber() {
		t.Errorf("sequence moved from %d to %d", tx.SequenceNumber(), rebuilt.SequenceNumber())
	}
	if _, _, err := c.SimulateWithAuth(context.Background(), rebuilt, auth); !errors.Is(err, ErrAuthSupplied) {
		t.Errorf("replacing supplied auth: %v", err)
	}
}

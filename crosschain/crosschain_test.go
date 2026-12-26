package crosschain

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/contracts/smartaccount"
	"github.com/stelfin/stelfin/contracts/treasuryabi"
)

// What the helper answered for 3 USDC to Base on testnet, on 26 December 2026.
const (
	treasury = "CAOGA5OJVF6NSY2AIQGHMEAZK63URPU7VNOVCREVOCMX4JT7CJ235J72"
	friend   = "base:0x9f1b2c3d4e5f60718293a4b5c6d7e8f901234567"
	answered = "AAAAEQAAAAEAAAALAAAADwAAAAZhbW91bnQAAAAAAAoAAAAAAAAAAAAAAAABycOAAAAADwAAABphcHByb3ZhbF9leHBpcmF0aW9uX2xlZGdlcgAAAAAAAwBidvAAAAAPAAAACGRlYWRsaW5lAAAABQAAAABrL7XmAAAADwAAABJkZXN0aW5hdGlvbl9kb21haW4AAAAAAAMAAAAGAAAADwAAAAdtYXhfZmVlAAAAAAoAAAAAAAAAAAAAAAAACHQ4AAAADwAAAA9tYXhfd3JhcHBlcl9mZWUAAAAACgAAAAAAAAAAAAAAAAAIdDgAAAAPAAAAFm1pbl9maW5hbGl0eV90aHJlc2hvbGQAAAAAAAMAAAfQAAAADwAAAA5taW50X3JlY2lwaWVudAAAAAAADQAAACAAAAAAAAAAAAAAAACfGyw9Tl9gcYKTpLXG1+j5ASNFZwAAAA8AAAAXcmVjaXBpZW50X25lZWRzX2FjY291bnQAAAAAAAAAAAAAAAAPAAAAD3JlY2lwaWVudF9vd25lcgAAAAANAAAAIAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAADwAAAAR1c2VyAAAAEgAAAAEcYHXJqXzZY0BEDHYQGVe3SL6fq11RRJVwmX4mfxJ1vg=="
	amount   = 30_000_000
	fee      = 554_040
)

func helper(t *testing.T, status int, body any) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func parsed(t *testing.T, text string) smartaccount.Recipient {
	t.Helper()
	to, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	return to
}

func TestAnAddressOnAnotherChainIsReadAndWrittenBack(t *testing.T) {
	to := parsed(t, " BASE:0x9F1b2c3d4e5f60718293a4b5c6d7e8f901234567 ")
	if to.Domain != 6 || Display(to) != friend || ChainName(to.Domain) != "Base" {
		t.Errorf("read %+v, written %s", to, Display(to))
	}
	for _, text := range []string{"base:", "base:0x12", "base:9f1b2c3d4e5f60718293a4b5c6d7e8f901234567", "solana:0x9f1b2c3d4e5f60718293a4b5c6d7e8f901234567", "GABC"} {
		var refused *RefusalError
		if _, err := Parse(text); !errors.As(err, &refused) {
			t.Errorf("%q: %v", text, err)
		}
	}
	// Somebody else's rule can list anything, and it is shown as it is.
	odd := smartaccount.Recipient{Domain: 5, Address: [32]byte{1}}
	if got := Display(odd); !strings.HasPrefix(got, "chain 5:0x01000000") || len(got) != len("chain 5:0x")+64 {
		t.Errorf("an odd one is written %s", got)
	}
}

func TestTheChainsAreTheHelpers(t *testing.T) {
	raw, err := os.ReadFile("helper/networks.mjs")
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, m := range regexp.MustCompile(`chain\("([a-z]+)"`).FindAllStringSubmatch(string(raw), -1) {
		ids[m[1]] = true
	}
	for _, c := range Chains {
		if !ids[c.ID] {
			t.Errorf("the helper has no %s", c.ID)
		}
		delete(ids, c.ID)
	}
	if len(ids) > 0 {
		t.Errorf("only the helper has %v", ids)
	}
}

func TestTheHelpersRequestIsReadBack(t *testing.T) {
	good := map[string]any{
		"domain": 6, "recipient": strings.Repeat("0", 24) + "9f1b2c3d4e5f60718293a4b5c6d7e8f901234567",
		"request": answered, "fee": strconv.Itoa(fee), "arrives": strconv.Itoa(amount - fee),
	}
	ctx := context.Background()
	got, err := helper(t, 200, good).Prepare(ctx, treasury, parsed(t, friend), amount)
	if err != nil {
		t.Fatal(err)
	}
	if got.Fee != fee || got.Arrives != amount-fee {
		t.Errorf("read %+v", got)
	}

	// The same answer, to a different question.
	other := "CBKBCGWRTE2LGLSJZV33GVAX5GI3ESSZLUCIZL2UTPCTWFIERJIXIFFG"
	for name, ask := range map[string]func() error{
		"another treasury": func() error {
			_, err := helper(t, 200, good).Prepare(ctx, other, parsed(t, friend), amount)
			return err
		},
		"another amount": func() error {
			_, err := helper(t, 200, good).Prepare(ctx, treasury, parsed(t, friend), amount+1)
			return err
		},
		"another chain": func() error {
			_, err := helper(t, 200, good).Prepare(ctx, treasury, parsed(t, strings.Replace(friend, "base", "arc", 1)), amount)
			return err
		},
		"another address": func() error {
			_, err := helper(t, 200, good).Prepare(ctx, treasury, parsed(t, friend[:len(friend)-1]+"8"), amount)
			return err
		},
	} {
		if err := ask(); !errors.Is(err, ErrNotAsked) {
			t.Errorf("%s: %v", name, err)
		}
	}

	// And the right question, answered with one thing changed.
	yes := treasuryabi.Bool(true)
	dear, err := treasuryabi.Amount(big.NewInt(amount/maxFeeShare + 1))
	if err != nil {
		t.Fatal(err)
	}
	for field, value := range map[string]xdr.ScVal{"recipient_needs_account": yes, "max_wrapper_fee": dear, "max_fee": dear} {
		var v xdr.ScVal
		if err := xdr.SafeUnmarshalBase64(answered, &v); err != nil {
			t.Fatal(err)
		}
		for i, entry := range **v.Map {
			if string(*entry.Key.Sym) == field {
				(**v.Map)[i].Val = value
			}
		}
		if _, err := readRequest(v, treasury, parsed(t, friend), amount); !errors.Is(err, ErrNotAsked) {
			t.Errorf("%s changed: %v", field, err)
		}
	}
	for name, change := range map[string]any{"arrives": strconv.Itoa(amount), "request": "AAAA"} {
		bad := map[string]any{}
		for k, v := range good {
			bad[k] = v
		}
		bad[name] = change
		if _, err := helper(t, 200, bad).Prepare(ctx, treasury, parsed(t, friend), amount); !errors.Is(err, ErrNotAsked) {
			t.Errorf("%s changed: %v", name, err)
		}
	}
}

func TestWhatTheHelperSaysIsToldApart(t *testing.T) {
	ctx := context.Background()
	var refused *RefusalError
	_, err := helper(t, 422, map[string]string{"code": "bad_address", "message": "Check it."}).Check(ctx, friend)
	if !errors.As(err, &refused) || refused.Reason != "Check it." {
		t.Errorf("a refusal: %v", err)
	}
	if _, err := helper(t, 500, nil).Check(ctx, friend); !errors.Is(err, ErrUnavailable) {
		t.Errorf("a failure: %v", err)
	}
	if _, err := helper(t, 200, map[string]any{"domain": 1, "recipient": ""}).Check(ctx, friend); !errors.Is(err, ErrNotAsked) {
		t.Errorf("another address: %v", err)
	}
	report := func(d ...Delivery) map[string]any { return map[string]any{"payments": d} }
	at, err := helper(t, 200, report(
		Delivery{State: Arrived, Chain: "Base", Domain: 6, Link: "javascript:1"}, Delivery{State: Waiting, Domain: 26},
	)).Deliveries(ctx, "ab")
	if err != nil || len(at) != 2 || at[0].State != Arrived || at[0].Link != "" || at[1].Domain != 26 {
		t.Errorf("deliveries: %+v, %v", at, err)
	}
	if _, err := helper(t, 200, report(Delivery{State: "perhaps"})).Deliveries(ctx, "ab"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("no state there is: %v", err)
	}
	for _, base := range []string{"", "helper:8090", "ftp://helper"} {
		if _, err := New(base); err == nil {
			t.Errorf("%q is an address", base)
		}
	}
}

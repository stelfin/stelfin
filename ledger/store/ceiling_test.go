package store

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"

	"github.com/stelfin/stelfin/internal/money"
)

// TestProposalsRacingCannotPassTheDailyCeiling: every one of these has a
// treasury of its own, so nothing but the ceiling stops any of them.
func TestProposalsRacingCannotPassTheDailyCeiling(t *testing.T) {
	s := New(testPool)
	ctx := context.Background()
	tn := newTenant(t, s, "ceiling-race")
	must(t, s.SetSpendPolicy(ctx, tn.org.ID, SpendPolicy{Daily: 30}), "set ceiling")

	const racers, amount = 8, money.Stroops(10)
	params := make([]CreateProposalParams, racers)
	for i := range params {
		tr, err := s.LinkTreasury(ctx, LinkTreasuryParams{
			Org: tn.org.ID, Kind: TreasuryClassic, Address: keypair.MustRandom().Address(),
			Label: fmt.Sprintf("race-%d", i), Low: 1, Medium: 1, High: 1,
		})
		must(t, err, "link treasury")
		digest := sha256.Sum256(fmt.Appendf(nil, "race %d", i))
		params[i] = CreateProposalParams{
			Org: tn.org.ID, Treasury: tr.ID, Kind: "payment",
			XDR: fmt.Sprintf("AAAAAgAArace%d", i), Hash: fmt.Sprintf("%x", digest),
			SourceSeq: int64(i + 1), Description: "race", Digest: digest[:],
			Amount: amount, CreatedBy: tn.member.ID, ExpiresAt: time.Now().Add(time.Hour),
		}
	}

	results := make([]error, racers)
	var wg sync.WaitGroup
	for i := range params {
		wg.Go(func() { _, results[i] = s.CreateProposal(ctx, params[i]) })
	}
	wg.Wait()

	accepted := 0
	for _, err := range results {
		var over *DailyCeilingError
		switch {
		case err == nil:
			accepted++
		case !errors.As(err, &over):
			t.Errorf("error = %v, want a DailyCeilingError", err)
		case over.Limit != 30 || over.Asked != 40:
			t.Errorf("refused with limit %d, asked %d; want 30 and 40", over.Limit, over.Asked)
		}
	}
	if accepted != 3 {
		t.Errorf("%d proposals of 10 accepted under a ceiling of 30, want 3", accepted)
	}
}

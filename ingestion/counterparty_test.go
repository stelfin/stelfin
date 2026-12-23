package ingestion

import (
	"context"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
	hProtocol "github.com/stellar/go-stellar-sdk/protocols/horizon"
	"github.com/stellar/go-stellar-sdk/protocols/horizon/operations"
)

func withMemo(p operations.Payment, memoType, memo string) operations.Payment {
	p.Transaction = &hProtocol.Transaction{MemoType: memoType, Memo: memo}
	return p
}

func TestTheOutsideAddressAndMemoAreKeptOnce(t *testing.T) {
	f := newFixture(t, nil)
	ctx := context.Background()
	payer, payee := keypair.MustRandom().Address(), keypair.MustRandom().Address()
	f.horizon.pages = map[string]operations.OperationsPage{"": page(
		withMemo(payment("cp1", payer, f.userAddr, "10.0000000"), "text", "invoice\x00 42"),
		withMemo(payment("cp2", f.userAddr, payee, "3.0000000"), "none", ""),
	)}

	rows := func() map[string][2]string {
		t.Helper()
		r, err := testPool.Query(ctx, `
			SELECT c.address, c.memo_type, c.memo
			  FROM ledger_counterparties c
			  JOIN ledger_transactions t ON t.id = c.transaction_id
			 WHERE t.org_id = $1`, int64(f.org))
		must(t, err, "read")
		defer r.Close()
		out := map[string][2]string{}
		for r.Next() {
			var address, memoType, memo string
			must(t, r.Scan(&address, &memoType, &memo), "scan")
			out[address] = [2]string{memoType, memo}
		}
		return out
	}

	for range 2 {
		_, err := f.ing.Once(ctx, f.src)
		must(t, err, "ingest")
		// Read the same page again, as after a crash before the cursor moved.
		_, err = testPool.Exec(ctx, `DELETE FROM ingestion_cursors WHERE stream = $1`, f.src.Name())
		must(t, err, "rewind")

		got := rows()
		if len(got) != 2 || got[payer] != [2]string{"text", "invoice 42"} || got[payee] != [2]string{} {
			t.Fatalf("side rows = %q", got)
		}
	}
}

package identity

import (
	"encoding/base64"
	"errors"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/network"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

func buildPastStatementXDR(
	t *testing.T, server *keypair.Full, treasury, digest string, minTime, maxTime int64,
	extraOps []txnbuild.Operation, seq int64, signers ...*keypair.Full,
) string {
	t.Helper()
	ops := []txnbuild.Operation{
		&txnbuild.ManageData{
			SourceAccount: treasury,
			Name:          "stelfin.test auth",
			Value:         []byte(base64.StdEncoding.EncodeToString(make([]byte, 48))),
		},
		&txnbuild.ManageData{
			SourceAccount: server.Address(),
			Name:          "web_auth_domain",
			Value:         []byte("stelfin.test"),
		},
		&txnbuild.ManageData{
			SourceAccount: server.Address(),
			Name:          StatementKey,
			Value:         []byte(digest),
		},
	}
	ops = append(ops, extraOps...)

	tx, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount:        &txnbuild.SimpleAccount{AccountID: server.Address(), Sequence: seq},
		IncrementSequenceNum: false,
		Operations:           ops,
		BaseFee:              txnbuild.MinBaseFee,
		Preconditions: txnbuild.Preconditions{
			TimeBounds: txnbuild.NewTimebounds(minTime, maxTime),
		},
	})
	if err != nil {
		t.Fatalf("NewTransaction: %v", err)
	}
	allKeys := append([]*keypair.Full{}, signers...)
	tx, err = tx.Sign(network.TestNetworkPassphrase, allKeys...)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	xdr, err := tx.Base64()
	if err != nil {
		t.Fatalf("Base64: %v", err)
	}
	return xdr
}

func TestVerifyStoredStatementSucceedsNowAndAfterExpiry(t *testing.T) {
	server := keypair.MustRandom()
	c, err := New(Config{
		Seed: server.Seed(), HomeDomain: "stelfin.test",
		WebAuthDomain: "stelfin.test", NetworkPassphrase: network.TestNetworkPassphrase,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	treasury, ada, ben := keypair.MustRandom(), keypair.MustRandom(), keypair.MustRandom()
	signers := txnbuild.SignerSummary{treasury.Address(): 1, ada.Address(): 1, ben.Address(): 1}
	statement := "stelfin-connector-grant-1\ntreasury\t" + treasury.Address() + "\n"
	digest := digestOf(statement)

	// Live challenge verifies both online and offline.
	live, err := c.BuildStatement(treasury.Address(), digest)
	if err != nil {
		t.Fatalf("BuildStatement: %v", err)
	}
	liveSigned := signedBy(t, live.XDR, ada, ben)
	got, err := VerifyStoredStatement(
		liveSigned, network.TestNetworkPassphrase, c.ServerAccount(), statement, 2, signers,
	)
	if err != nil {
		t.Fatalf("VerifyStoredStatement(live): %v", err)
	}
	want := []string{ada.Address(), ben.Address()}
	sort.Strings(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("signers = %v, want %v", got, want)
	}

	// Expired challenge (signed 30 days ago) fails VerifyStatement due to time bounds,
	// yet still verifies offline through VerifyStoredStatement without the server seed.
	past := time.Now().Add(-30 * 24 * time.Hour).UTC()
	expiredXDR := buildPastStatementXDR(
		t, server, treasury.Address(), digest,
		past.Unix(), past.Add(StatementTimeout).Unix(),
		nil, 0, server, ada, ben,
	)
	if _, err := c.VerifyStatement(expiredXDR, 2, signers, digest); !errors.Is(err, ErrChallengeFailed) {
		t.Fatalf("VerifyStatement accepted an expired challenge: %v", err)
	}
	gotExpired, err := VerifyStoredStatement(
		expiredXDR, network.TestNetworkPassphrase, server.Address(), statement, 2, signers,
	)
	if err != nil {
		t.Fatalf("VerifyStoredStatement(expired): %v", err)
	}
	if !reflect.DeepEqual(gotExpired, want) {
		t.Fatalf("expired signers = %v, want %v", gotExpired, want)
	}
}

func TestVerifyStoredStatementRefusesTampering(t *testing.T) {
	server, treasury, ada, ben, stranger := keypair.MustRandom(), keypair.MustRandom(), keypair.MustRandom(), keypair.MustRandom(), keypair.MustRandom()
	otherServer := keypair.MustRandom()
	signers := txnbuild.SignerSummary{treasury.Address(): 1, ada.Address(): 1, ben.Address(): 1}
	statement := "stelfin-connector-grant-1\ntreasury\t" + treasury.Address() + "\n"
	digest := digestOf(statement)
	past := time.Now().Add(-7 * 24 * time.Hour).UTC()
	minT, maxT := past.Unix(), past.Add(StatementTimeout).Unix()

	valid := buildPastStatementXDR(t, server, treasury.Address(), digest, minT, maxT, nil, 0, server, ada, ben)

	cases := []struct {
		name      string
		xdr       string
		network   string
		server    string
		statement string
		threshold txnbuild.Threshold
	}{
		{"changed statement", valid, network.TestNetworkPassphrase, server.Address(), statement + "extra\t1\n", 2},
		{"wrong network", valid, network.PublicNetworkPassphrase, server.Address(), statement, 2},
		{"missing one required signer", buildPastStatementXDR(t, server, treasury.Address(), digest, minT, maxT, nil, 0, server, ada), network.TestNetworkPassphrase, server.Address(), statement, 2},
		{"missing all client signers", buildPastStatementXDR(t, server, treasury.Address(), digest, minT, maxT, nil, 0, server), network.TestNetworkPassphrase, server.Address(), statement, 1},
		{"missing server signature", buildPastStatementXDR(t, server, treasury.Address(), digest, minT, maxT, nil, 0, ada, ben), network.TestNetworkPassphrase, server.Address(), statement, 2},
		{"signature from non-signer instead", buildPastStatementXDR(t, server, treasury.Address(), digest, minT, maxT, nil, 0, server, ada, stranger), network.TestNetworkPassphrase, server.Address(), statement, 2},
		{"extra signature from non-signer", buildPastStatementXDR(t, server, treasury.Address(), digest, minT, maxT, nil, 0, server, ada, ben, stranger), network.TestNetworkPassphrase, server.Address(), statement, 2},
		{"second statement entry", buildPastStatementXDR(t, server, treasury.Address(), digest, minT, maxT, []txnbuild.Operation{
			&txnbuild.ManageData{SourceAccount: server.Address(), Name: StatementKey, Value: []byte(digest)},
		}, 0, server, ada, ben), network.TestNetworkPassphrase, server.Address(), statement, 2},
		{"statement entry sourced by another account", func() string {
			tx, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
				SourceAccount:        &txnbuild.SimpleAccount{AccountID: server.Address(), Sequence: 0},
				IncrementSequenceNum: false,
				Operations: []txnbuild.Operation{
					&txnbuild.ManageData{SourceAccount: treasury.Address(), Name: "stelfin.test auth", Value: []byte(base64.StdEncoding.EncodeToString(make([]byte, 48)))},
					&txnbuild.ManageData{SourceAccount: otherServer.Address(), Name: StatementKey, Value: []byte(digest)},
				},
				BaseFee:       txnbuild.MinBaseFee,
				Preconditions: txnbuild.Preconditions{TimeBounds: txnbuild.NewTimebounds(minT, maxT)},
			})
			if err != nil {
				t.Fatalf("NewTransaction: %v", err)
			}
			tx, err = tx.Sign(network.TestNetworkPassphrase, server, otherServer, ada, ben)
			if err != nil {
				t.Fatalf("Sign: %v", err)
			}
			out, _ := tx.Base64()
			return out
		}(), network.TestNetworkPassphrase, server.Address(), statement, 2},
		{"non-zero sequence number", buildPastStatementXDR(t, server, treasury.Address(), digest, minT, maxT, nil, 1, server, ada, ben), network.TestNetworkPassphrase, server.Address(), statement, 2},
		{"non-data operation included", buildPastStatementXDR(t, server, treasury.Address(), digest, minT, maxT, []txnbuild.Operation{
			&txnbuild.BumpSequence{BumpTo: 10},
		}, 0, server, ada, ben), network.TestNetworkPassphrase, server.Address(), statement, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := VerifyStoredStatement(tc.xdr, tc.network, tc.server, tc.statement, tc.threshold, signers)
			if !errors.Is(err, ErrChallengeFailed) {
				t.Fatalf("got (%v, %v), want ErrChallengeFailed", got, err)
			}
		})
	}
}

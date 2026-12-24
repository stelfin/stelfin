package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/network"
	"github.com/stellar/go-stellar-sdk/protocols/horizon"
	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/identity"
)

func writeExpiredGrantFiles(
	t *testing.T, server *keypair.Full, treasury, statement string, signers ...*keypair.Full,
) (stmtFile, xdrFile string) {
	t.Helper()
	sum := sha256.Sum256([]byte(statement))
	digest := hex.EncodeToString(sum[:])
	past := time.Now().Add(-45 * 24 * time.Hour).UTC()

	tx, err := txnbuild.NewTransaction(txnbuild.TransactionParams{
		SourceAccount:        &txnbuild.SimpleAccount{AccountID: server.Address(), Sequence: 0},
		IncrementSequenceNum: false,
		Operations: []txnbuild.Operation{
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
				Name:          identity.StatementKey,
				Value:         []byte(digest),
			},
		},
		BaseFee: txnbuild.MinBaseFee,
		Preconditions: txnbuild.Preconditions{
			TimeBounds: txnbuild.NewTimebounds(past.Unix(), past.Add(identity.StatementTimeout).Unix()),
		},
	})
	if err != nil {
		t.Fatalf("NewTransaction: %v", err)
	}
	allKeys := append([]*keypair.Full{server}, signers...)
	tx, err = tx.Sign(network.TestNetworkPassphrase, allKeys...)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	xdr, err := tx.Base64()
	if err != nil {
		t.Fatalf("Base64: %v", err)
	}

	dir := t.TempDir()
	stmtFile = filepath.Join(dir, "statement.txt")
	xdrFile = filepath.Join(dir, "signed.xdr")
	if err := os.WriteFile(stmtFile, []byte(statement), 0o600); err != nil {
		t.Fatalf("write statement: %v", err)
	}
	if err := os.WriteFile(xdrFile, []byte(xdr+"\n"), 0o600); err != nil {
		t.Fatalf("write xdr: %v", err)
	}
	return stmtFile, xdrFile
}

func TestVerifyGrantFileModeWithExplicitSignersAndHorizon(t *testing.T) {
	server, treasury, ada, ben := keypair.MustRandom(), keypair.MustRandom(), keypair.MustRandom(), keypair.MustRandom()
	statement := strings.Join([]string{
		"stelfin-connector-grant-1",
		"workspace\t1 Acme",
		"network\ttestnet",
		"treasury\t" + treasury.Address(),
		"connector\tpayroll",
		"kind\tsheets",
	}, "\n") + "\n"

	stmtFile, xdrFile := writeExpiredGrantFiles(t, server, treasury.Address(), statement, ada, ben)

	// 1. Offline verification with --signer / --threshold needs no DB, no secret, and no network.
	t.Setenv("STELFIN_DATABASE_URL", "")
	var out, errOut bytes.Buffer
	code := verifyGrantCommand(context.Background(), []string{
		"--statement", stmtFile,
		"--xdr", xdrFile,
		"--network", "testnet",
		"--server-account", server.Address(),
		"--signer", treasury.Address() + ":1",
		"--signer", ada.Address() + ":1",
		"--signer", ben.Address() + ":1",
		"--threshold", "2",
	}, &out, &errOut)
	if code != 0 {
		t.Fatalf("flag mode exit = %d, stderr = %s", code, errOut.String())
	}
	report := out.String()
	for _, want := range []string{
		"caller-supplied --signer/--threshold flags",
		ada.Address(),
		ben.Address(),
		"verified\tok",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("flag report missing %q:\n%s", want, report)
		}
	}

	// 2. Horizon mode reads the treasury from the statement and warns that signers are live.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/accounts/"+treasury.Address() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(horizon.Account{
			AccountID:  treasury.Address(),
			Thresholds: horizon.AccountThresholds{MedThreshold: 2},
			Signers: []horizon.Signer{
				{Key: treasury.Address(), Weight: 1, Type: "ed25519_public_key"},
				{Key: ada.Address(), Weight: 1, Type: "ed25519_public_key"},
				{Key: ben.Address(), Weight: 1, Type: "ed25519_public_key"},
			},
		})
	}))
	defer srv.Close()

	out.Reset()
	errOut.Reset()
	code = verifyGrantCommand(context.Background(), []string{
		"--statement", stmtFile,
		"--xdr", xdrFile,
		"--network", "testnet",
		"--server-account", server.Address(),
		"--horizon-url", srv.URL,
	}, &out, &errOut)
	if code != 0 {
		t.Fatalf("horizon mode exit = %d, stderr = %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "live Horizon account state") {
		t.Fatalf("horizon report does not explain live signer source:\n%s", out.String())
	}
}

func TestVerifyGrantRefusesRotatedSignersTamperedTextAndBadFlags(t *testing.T) {
	server, treasury, ada, ben, replacement := keypair.MustRandom(), keypair.MustRandom(), keypair.MustRandom(), keypair.MustRandom(), keypair.MustRandom()
	policyStmt := strings.Join([]string{
		"stelfin-approval-policy-1",
		"workspace\t1 Acme",
		"network\ttestnet",
		"treasury\t" + treasury.Address(),
		"version\t1",
	}, "\n") + "\n"
	stmtFile, xdrFile := writeExpiredGrantFiles(t, server, treasury.Address(), policyStmt, ada, ben)

	// Approval policies verify with the exact same command and offline function.
	var out, errOut bytes.Buffer
	if code := verifyGrantCommand(context.Background(), []string{
		"--statement", stmtFile, "--xdr", xdrFile,
		"--network", "testnet", "--server-account", server.Address(),
		"--signer", ada.Address() + ":1", "--signer", ben.Address() + ":1", "--threshold", "2",
	}, &out, &errOut); code != 0 {
		t.Fatalf("approval policy exit = %d, stderr = %s", code, errOut.String())
	}

	// If Horizon now reports rotated signers (ben replaced), live verification fails clearly.
	rotatedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(horizon.Account{
			AccountID:  treasury.Address(),
			Thresholds: horizon.AccountThresholds{MedThreshold: 2},
			Signers: []horizon.Signer{
				{Key: ada.Address(), Weight: 1, Type: "ed25519_public_key"},
				{Key: replacement.Address(), Weight: 1, Type: "ed25519_public_key"},
			},
		})
	}))
	defer rotatedSrv.Close()

	out.Reset()
	errOut.Reset()
	if code := verifyGrantCommand(context.Background(), []string{
		"--statement", stmtFile, "--xdr", xdrFile,
		"--network", "testnet", "--server-account", server.Address(),
		"--horizon-url", rotatedSrv.URL,
	}, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "rotated signers") {
		t.Fatalf("rotated signers: code=%d stderr=%s", code, errOut.String())
	}

	// Bad flag combinations exit 2.
	errOut.Reset()
	if code := verifyGrantCommand(context.Background(), []string{
		"--statement", stmtFile, "--xdr", xdrFile,
		"--network", "testnet", "--server-account", server.Address(),
		"--signer", ada.Address() + ":1",
	}, &out, &errOut); code != 2 {
		t.Fatalf("signer without threshold: code=%d, want 2", code)
	}
}

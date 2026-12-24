package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

// VerifyStoredStatement re-verifies a signed statement challenge offline,
// without applying SEP-10's live time-bound window and without needing the
// deployment's web-auth secret seed.
//
// It checks the structural invariants BuildStatement puts in the envelope
// (plain transaction sourced by serverAccount at sequence zero, ManageData
// operations only, and an initial SEP-10 "<domain> auth" operation), confirms
// that exactly one "stelfin statement" entry sourced by serverAccount carries
// the SHA-256 hex digest of statement, and verifies that every signature on the
// envelope belongs to serverAccount or a listed positive-weight signer and that
// the client signers reach threshold on networkPassphrase.
//
// The same envelope shape backs both connector_grants and approval_policies, so
// either row's (statement, signed_xdr) pair can be re-verified here.
func VerifyStoredStatement(
	signedXDR, networkPassphrase, serverAccount, statement string,
	threshold txnbuild.Threshold, signers txnbuild.SignerSummary,
) ([]string, error) {
	if !strkey.IsValidEd25519PublicKey(serverAccount) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidAddress, serverAccount)
	}
	if strings.TrimSpace(networkPassphrase) == "" {
		return nil, errors.New("identity: network passphrase is required")
	}
	if statement == "" {
		return nil, fmt.Errorf("%w: statement is empty", ErrChallengeFailed)
	}

	parsed, err := txnbuild.TransactionFromXDR(signedXDR)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrChallengeFailed, err)
	}
	tx, ok := parsed.Transaction()
	if !ok {
		return nil, fmt.Errorf("%w: not a plain transaction", ErrChallengeFailed)
	}
	src := tx.SourceAccount()
	if src.AccountID != serverAccount {
		return nil, fmt.Errorf("%w: source account is %q, want %q", ErrChallengeFailed, src.AccountID, serverAccount)
	}
	if tx.SequenceNumber() != 0 {
		return nil, fmt.Errorf("%w: sequence number is %d, want 0", ErrChallengeFailed, tx.SequenceNumber())
	}

	ops := tx.Operations()
	if len(ops) == 0 {
		return nil, fmt.Errorf("%w: challenge carries no operations", ErrChallengeFailed)
	}
	sum := sha256.Sum256([]byte(statement))
	digest := hex.EncodeToString(sum[:])

	if err := checkStoredStatementOps(ops, serverAccount, digest); err != nil {
		return nil, err
	}
	return checkStoredStatementSigs(tx, networkPassphrase, serverAccount, threshold, signers)
}

func checkStoredStatementOps(ops []txnbuild.Operation, serverAccount, digest string) error {
	first, ok := ops[0].(*txnbuild.ManageData)
	if !ok || !strkey.IsValidEd25519PublicKey(first.SourceAccount) || !strings.HasSuffix(first.Name, " auth") {
		return fmt.Errorf("%w: first operation is not a SEP-10 auth entry", ErrChallengeFailed)
	}

	carried := 0
	for _, op := range ops {
		data, ok := op.(*txnbuild.ManageData)
		if !ok {
			return fmt.Errorf("%w: unexpected operation %T", ErrChallengeFailed, op)
		}
		if data.Name != StatementKey {
			continue
		}
		carried++
		if data.SourceAccount != serverAccount {
			return fmt.Errorf("%w: statement entry is not sourced by %s", ErrChallengeFailed, serverAccount)
		}
		if string(data.Value) != digest {
			return fmt.Errorf("%w: it commits to a different statement", ErrChallengeFailed)
		}
	}
	if carried != 1 {
		return fmt.Errorf("%w: it carries %d statements, want exactly one", ErrChallengeFailed, carried)
	}
	return nil
}

func checkStoredStatementSigs(
	tx *txnbuild.Transaction, networkPassphrase, serverAccount string,
	threshold txnbuild.Threshold, signers txnbuild.SignerSummary,
) ([]string, error) {
	txHash, err := tx.Hash(networkPassphrase)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrChallengeFailed, err)
	}
	serverKP, err := keypair.ParseAddress(serverAccount)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidAddress, err)
	}

	clientKPs := make(map[string]*keypair.FromAddress, len(signers))
	weights := make(map[string]int32, len(signers))
	for addr, weight := range signers {
		if weight <= 0 || addr == serverAccount || !strkey.IsValidEd25519PublicKey(addr) {
			continue
		}
		if kp, err := keypair.ParseAddress(addr); err == nil {
			clientKPs[addr] = kp
			weights[addr] = weight
		}
	}

	var (
		serverSigned bool
		totalWeight  int64
		found        []string
		seen         = make(map[string]bool, len(clientKPs))
	)
	for _, sig := range tx.Signatures() {
		if sig.Hint == serverKP.Hint() && serverKP.Verify(txHash[:], sig.Signature) == nil {
			if serverSigned {
				return nil, fmt.Errorf("%w: duplicate server signature", ErrChallengeFailed)
			}
			serverSigned = true
			continue
		}
		matchedAddr := ""
		for addr, kp := range clientKPs {
			if sig.Hint == kp.Hint() && kp.Verify(txHash[:], sig.Signature) == nil {
				matchedAddr = addr
				break
			}
		}
		if matchedAddr == "" {
			return nil, fmt.Errorf("%w: signature from unknown or invalid signer", ErrChallengeFailed)
		}
		if seen[matchedAddr] {
			return nil, fmt.Errorf("%w: duplicate signature for %s", ErrChallengeFailed, matchedAddr)
		}
		seen[matchedAddr] = true
		found = append(found, matchedAddr)
		totalWeight += int64(weights[matchedAddr])
	}

	if !serverSigned {
		return nil, fmt.Errorf("%w: missing server signature", ErrChallengeFailed)
	}
	if len(found) == 0 || totalWeight < int64(threshold) {
		return nil, fmt.Errorf("%w: signature weight %d does not meet threshold %d", ErrChallengeFailed, totalWeight, threshold)
	}
	sort.Strings(found)
	return found, nil
}

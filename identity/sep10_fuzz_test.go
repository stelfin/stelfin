package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stellar/go-stellar-sdk/keypair"
	"github.com/stellar/go-stellar-sdk/network"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

// fuzzKey is a key from a fixed seed, so a fuzz run's corpus means the same
// thing the next time it is replayed.
func fuzzKey(f *testing.F, b byte) *keypair.Full {
	var raw [32]byte
	for i := range raw {
		raw[i] = b
	}
	kp, err := keypair.FromRawSeed(raw)
	if err != nil {
		f.Fatal(err)
	}
	return kp
}

// carriesSignatureOf reports whether envelope carries a valid signature by address over
// its own hash on network. It is the check the readers are held to, made
// independently of them.
func carriesSignatureOf(envelope, address, passphrase string) bool {
	parsed, err := txnbuild.TransactionFromXDR(envelope)
	if err != nil {
		return false
	}
	tx, ok := parsed.Transaction()
	if !ok {
		return false
	}
	hash, err := tx.Hash(passphrase)
	if err != nil {
		return false
	}
	kp, err := keypair.ParseAddress(address)
	if err != nil {
		return false
	}
	for _, sig := range tx.Signatures() {
		if kp.Verify(hash[:], sig.Signature) == nil {
			return true
		}
	}
	return false
}

// FuzzChallengeReaderNeverPanics: Read, VerifyMember and VerifyStatement take
// a challenge a browser posted back. On any input they must not panic, and
// whatever they accept must really be signed by the server and by the key it
// is accepted for.
func FuzzChallengeReaderNeverPanics(f *testing.F) {
	server, member, impostor, cosigner := fuzzKey(f, 1), fuzzKey(f, 2), fuzzKey(f, 3), fuzzKey(f, 4)
	c, err := New(Config{
		Seed:              server.Seed(),
		HomeDomain:        "stelfin.example",
		WebAuthDomain:     "stelfin.example",
		NetworkPassphrase: network.TestNetworkPassphrase,
	})
	if err != nil {
		f.Fatalf("New: %v", err)
	}
	digest := hex.EncodeToString(func() []byte { s := sha256.Sum256([]byte("a statement")); return s[:] }())

	signWith := func(xdr string, kps ...*keypair.Full) string {
		parsed, err := txnbuild.TransactionFromXDR(xdr)
		if err != nil {
			f.Fatal(err)
		}
		tx, _ := parsed.Transaction()
		signed, err := tx.Sign(c.Network(), kps...)
		if err != nil {
			f.Fatal(err)
		}
		out, err := signed.Base64()
		if err != nil {
			f.Fatal(err)
		}
		return out
	}

	challenge, err := c.Build(member.Address())
	if err != nil {
		f.Fatal(err)
	}
	statement, err := c.BuildStatement(member.Address(), digest)
	if err != nil {
		f.Fatal(err)
	}
	for _, seed := range []string{
		"",
		"not base64",
		challenge.XDR,
		signWith(challenge.XDR, member),
		signWith(challenge.XDR, impostor),
		signWith(challenge.XDR, member, impostor),
		statement.XDR,
		signWith(statement.XDR, member),
		signWith(statement.XDR, member, cosigner),
		signWith(statement.XDR, impostor),
	} {
		f.Add(seed)
	}

	signers := txnbuild.SignerSummary{member.Address(): 1, cosigner.Address(): 1}
	passphrase := c.Network()

	// The accepting paths below are only exercised if something is accepted:
	// make sure the honest seeds are, or the property holds vacuously.
	if err := c.VerifyMember(signWith(challenge.XDR, member), member.Address()); err != nil {
		f.Fatalf("the member's own signed challenge is refused: %v", err)
	}
	if _, err := c.VerifyStatement(signWith(statement.XDR, member), 1, signers, digest); err != nil {
		f.Fatalf("the member's own signed statement is refused: %v", err)
	}

	f.Fuzz(func(t *testing.T, envelope string) {
		_, _ = c.Read(envelope)

		if err := c.VerifyMember(envelope, member.Address()); err == nil {
			if !carriesSignatureOf(envelope, c.ServerAccount(), passphrase) {
				t.Fatal("VerifyMember accepted a challenge the server did not sign")
			}
			if !carriesSignatureOf(envelope, member.Address(), passphrase) {
				t.Fatal("VerifyMember accepted a challenge the member did not sign")
			}
		}

		found, err := c.VerifyStatement(envelope, 1, signers, digest)
		if err == nil {
			if !carriesSignatureOf(envelope, c.ServerAccount(), passphrase) {
				t.Fatal("VerifyStatement accepted a statement the server did not sign")
			}
			if len(found) == 0 {
				t.Fatal("VerifyStatement met a threshold of 1 with no signer")
			}
			for _, address := range found {
				if _, listed := signers[address]; !listed {
					t.Fatalf("VerifyStatement counted %s, who is not a signer", address)
				}
				if !carriesSignatureOf(envelope, address, passphrase) {
					t.Fatalf("VerifyStatement counted %s, whose signature is not on the envelope", address)
				}
			}
		}

		storedFound, err := VerifyStoredStatement(envelope, passphrase, c.ServerAccount(), "a statement", 1, signers)
		if err == nil {
			if !carriesSignatureOf(envelope, c.ServerAccount(), passphrase) || len(storedFound) == 0 {
				t.Fatal("VerifyStoredStatement accepted an unsigned statement")
			}
		}
	})
}

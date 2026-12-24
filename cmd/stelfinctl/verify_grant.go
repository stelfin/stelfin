package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/stellar/go-stellar-sdk/network"
	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"

	"github.com/stelfin/stelfin/identity"
	"github.com/stelfin/stelfin/settlement"
)

type signerFlags []string

func (s *signerFlags) String() string { return strings.Join(*s, ",") }
func (s *signerFlags) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func verifyGrantCommand(ctx context.Context, args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("verify-grant", flag.ContinueOnError)
	fs.SetOutput(io.Discard)

	var (
		statementPath string
		xdrPath       string
		netFlag       string
		serverAccount string
		horizonURL    string
		thresholdFlag int
		rawSigners    signerFlags
	)
	fs.StringVar(&statementPath, "statement", "", "path to statement text file")
	fs.StringVar(&xdrPath, "xdr", "", "path to signed challenge XDR file")
	fs.StringVar(&netFlag, "network", "", "testnet, public, or network passphrase")
	fs.StringVar(&serverAccount, "server-account", "", "web-auth server public key (G...)")
	fs.StringVar(&horizonURL, "horizon-url", "", "Horizon URL when reading live treasury signers")
	fs.IntVar(&thresholdFlag, "threshold", -1, "required signer weight threshold (with --signer)")
	fs.Var(&rawSigners, "signer", "signer and weight as G...:weight (repeatable)")

	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		fmt.Fprintf(errOut, "stelfinctl: %v\n", errUsage)
		return 2
	}
	thresholdSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "threshold" {
			thresholdSet = true
		}
	})
	if statementPath == "" || xdrPath == "" || strings.TrimSpace(netFlag) == "" || strings.TrimSpace(serverAccount) == "" {
		fmt.Fprintf(errOut, "stelfinctl: %v\n", errUsage)
		return 2
	}
	if (len(rawSigners) > 0) != thresholdSet || (len(rawSigners) > 0 && horizonURL != "") {
		fmt.Fprintf(errOut, "stelfinctl: pass both --signer and --threshold together, or omit both to read live signers from Horizon\n")
		return 2
	}

	if err := executeVerifyGrant(ctx, verifyGrantOpts{
		statementPath: statementPath,
		xdrPath:       xdrPath,
		netFlag:       strings.TrimSpace(netFlag),
		serverAccount: strings.TrimSpace(serverAccount),
		horizonURL:    strings.TrimSpace(horizonURL),
		rawSigners:    rawSigners,
		threshold:     thresholdFlag,
		useFlagSet:    thresholdSet,
	}, out); err != nil {
		fmt.Fprintf(errOut, "stelfinctl: %v\n", err)
		return 1
	}
	return 0
}

type verifyGrantOpts struct {
	statementPath string
	xdrPath       string
	netFlag       string
	serverAccount string
	horizonURL    string
	rawSigners    []string
	threshold     int
	useFlagSet    bool
}

func executeVerifyGrant(ctx context.Context, opts verifyGrantOpts, out io.Writer) error {
	if !strkey.IsValidEd25519PublicKey(opts.serverAccount) {
		return fmt.Errorf("server account %q is not a valid Stellar address", opts.serverAccount)
	}
	passphrase, defaultHorizon, netLabel := resolveVerifyNetwork(opts.netFlag)

	stmtBytes, err := os.ReadFile(opts.statementPath)
	if err != nil {
		return fmt.Errorf("read statement: %w", err)
	}
	statement := string(stmtBytes)
	if statement == "" {
		return errors.New("statement file is empty")
	}

	xdrBytes, err := os.ReadFile(opts.xdrPath)
	if err != nil {
		return fmt.Errorf("read xdr: %w", err)
	}
	signedXDR := strings.TrimSpace(string(xdrBytes))
	if signedXDR == "" {
		return errors.New("signed XDR file is empty")
	}

	header, stmtNetwork, treasury := parseStatementFields(statement)
	if stmtNetwork != "" && (netLabel == "testnet" || netLabel == "public") && stmtNetwork != netLabel {
		return fmt.Errorf("statement names network %q, but --network is %q", stmtNetwork, netLabel)
	}

	var (
		summary    txnbuild.SignerSummary
		threshold  txnbuild.Threshold
		sourceDesc string
		fromLive   bool
	)
	if opts.useFlagSet {
		summary, threshold, err = parseSignerFlags(opts.rawSigners, opts.threshold)
		if err != nil {
			return err
		}
		sourceDesc = fmt.Sprintf(
			"caller-supplied --signer/--threshold flags (threshold %d across %d signers; historical or offline set, not queried from Horizon)",
			threshold, len(summary),
		)
	} else {
		fromLive = true
		summary, threshold, sourceDesc, err = loadHorizonSigners(ctx, treasury, passphrase, opts.horizonURL, defaultHorizon)
		if err != nil {
			return err
		}
	}

	signedBy, err := identity.VerifyStoredStatement(signedXDR, passphrase, opts.serverAccount, statement, threshold, summary)
	if err != nil {
		if fromLive {
			return fmt.Errorf("%w (checked against live Horizon signers for %s; if the treasury rotated signers after this grant was signed, pass the historical signer set with --signer and --threshold)", err, treasury)
		}
		return err
	}

	printVerifyGrantReport(out, header, statement, treasury, netLabel, passphrase, opts.serverAccount, sourceDesc, threshold, summary, signedBy)
	return nil
}

func resolveVerifyNetwork(raw string) (passphrase, defaultHorizon, label string) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "testnet":
		return network.TestNetworkPassphrase, "https://horizon-testnet.stellar.org", "testnet"
	case "public", "mainnet":
		return network.PublicNetworkPassphrase, "https://horizon.stellar.org", "public"
	case strings.ToLower(network.TestNetworkPassphrase):
		return network.TestNetworkPassphrase, "https://horizon-testnet.stellar.org", "testnet"
	case strings.ToLower(network.PublicNetworkPassphrase):
		return network.PublicNetworkPassphrase, "https://horizon.stellar.org", "public"
	default:
		return raw, "", "custom"
	}
}

func parseStatementFields(statement string) (header, stmtNetwork, treasury string) {
	lines := strings.Split(statement, "\n")
	if len(lines) > 0 {
		header = strings.TrimSpace(lines[0])
	}
	for _, line := range lines[1:] {
		key, val, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		switch key {
		case "network":
			stmtNetwork = strings.TrimSpace(val)
		case "treasury":
			treasury = strings.TrimSpace(val)
		}
	}
	return header, stmtNetwork, treasury
}

func parseSignerFlags(rawSigners []string, threshold int) (txnbuild.SignerSummary, txnbuild.Threshold, error) {
	if threshold < 0 || threshold > 255 {
		return nil, 0, fmt.Errorf("--threshold %d must be between 0 and 255", threshold)
	}
	summary := make(txnbuild.SignerSummary, len(rawSigners))
	for _, entry := range rawSigners {
		addr, rawWeight, ok := strings.Cut(strings.TrimSpace(entry), ":")
		if !ok || !strkey.IsValidEd25519PublicKey(addr) {
			return nil, 0, fmt.Errorf("--signer %q must be G...:weight", entry)
		}
		weight, err := strconv.Atoi(rawWeight)
		if err != nil || weight < 1 || weight > 255 {
			return nil, 0, fmt.Errorf("--signer %q weight must be an integer between 1 and 255", entry)
		}
		if _, dup := summary[addr]; dup {
			return nil, 0, fmt.Errorf("duplicate --signer %s", addr)
		}
		summary[addr] = int32(weight)
	}
	return summary, txnbuild.Threshold(threshold), nil
}

func loadHorizonSigners(
	ctx context.Context, treasury, passphrase, flagHorizon, defaultHorizon string,
) (txnbuild.SignerSummary, txnbuild.Threshold, string, error) {
	if !strkey.IsValidEd25519PublicKey(treasury) {
		return nil, 0, "", errors.New("statement has no valid treasury line; supply --signer and --threshold explicitly")
	}
	horizonURL := flagHorizon
	if horizonURL == "" {
		horizonURL = strings.TrimSpace(os.Getenv("STELFIN_HORIZON_URL"))
	}
	if horizonURL == "" {
		horizonURL = defaultHorizon
	}
	if horizonURL == "" {
		return nil, 0, "", errors.New("--horizon-url is required when using a custom network passphrase without --signer flags")
	}
	client, err := settlement.New(settlement.Config{
		HorizonURL:        horizonURL,
		NetworkPassphrase: passphrase,
	})
	if err != nil {
		return nil, 0, "", err
	}
	set, err := client.SignerSetOf(ctx, treasury)
	if err != nil {
		return nil, 0, "", fmt.Errorf("load signers from Horizon (%s): %w", horizonURL, err)
	}
	summary := set.Summary(treasury)
	if len(summary) == 0 {
		return nil, 0, "", fmt.Errorf("treasury %s has no Ed25519 key signers on Horizon", treasury)
	}
	threshold := txnbuild.Threshold(set.Medium)
	desc := fmt.Sprintf(
		"live Horizon account state at %s for %s (medium threshold %d across %d key signers as of now — signers may have changed since this statement was signed)",
		horizonURL, treasury, threshold, len(summary),
	)
	return summary, threshold, desc, nil
}

func printVerifyGrantReport(
	out io.Writer, header, statement, treasury, netLabel, passphrase, serverAccount, sourceDesc string,
	threshold txnbuild.Threshold, summary txnbuild.SignerSummary, signedBy []string,
) {
	sum := sha256.Sum256([]byte(statement))
	digest := hex.EncodeToString(sum[:])

	allSigners := make([]string, 0, len(summary))
	for addr, w := range summary {
		allSigners = append(allSigners, fmt.Sprintf("%s:%d", addr, w))
	}
	sort.Strings(allSigners)

	var signedParts []string
	var signedWeight int64
	for _, addr := range signedBy {
		w := summary[addr]
		signedWeight += int64(w)
		signedParts = append(signedParts, fmt.Sprintf("%s (weight %d)", addr, w))
	}

	if header != "" {
		fmt.Fprintf(out, "statement_kind\t%s\n", header)
	}
	fmt.Fprintf(out, "statement_sha256\t%s\n", digest)
	if treasury != "" {
		fmt.Fprintf(out, "treasury\t%s\n", treasury)
	}
	fmt.Fprintf(out, "network\t%s (%s)\n", netLabel, passphrase)
	fmt.Fprintf(out, "server_account\t%s\n", serverAccount)
	fmt.Fprintf(out, "signer_set_source\t%s\n", sourceDesc)
	fmt.Fprintf(out, "signer_set\t%s (threshold %d)\n", strings.Join(allSigners, ", "), threshold)
	fmt.Fprintf(out, "signed_by\t%s (total weight %d >= threshold %d)\n", strings.Join(signedParts, ", "), signedWeight, threshold)
	fmt.Fprintln(out, "verified\tok")
}

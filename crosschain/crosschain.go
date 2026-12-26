// Package crosschain is payments from a treasury to an address on another
// chain: which chains, how an address there is written, and the client for the
// helper that builds the request with Xebra's SDK.
//
// The SDK is TypeScript and this server is one static binary, so the SDK runs
// beside it, in crosschain/helper. The helper is asked and not trusted. It
// prices a payment and encodes the request the treasury makes of the bridge,
// and that request is read back here and refused unless it is the payment that
// was asked for. The member's browser reads it again, and the treasury's own
// rule, on the network, has the last word.
package crosschain

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/contracts/smartaccount"
	"github.com/stelfin/stelfin/contracts/treasuryabi"
	"github.com/stelfin/stelfin/internal/money"
)

// Chain is somewhere a payment can go.
type Chain struct {
	// ID is how the chain is written in a chat, and Name how it is said.
	ID, Name string
	// Domain is Circle's number for it.
	Domain uint32
}

// Chains are the ones the bridge on testnet sends to.
//
// Written here and not taken from the helper: a helper that said Base was some
// other number would otherwise decide where the money went. The signing page
// has its own copy, for the same reason.
var Chains = []Chain{
	{"base", "Base", 6},
	{"arc", "Arc", 26},
	{"avalanche", "Avalanche", 1},
	{"optimism", "Optimism", 2},
	{"polygon", "Polygon", 7},
}

// ErrUnavailable reports a helper, or something behind it, that did not answer.
var ErrUnavailable = errors.New("crosschain: the bridge could not be asked")

// ErrNotAsked reports a request from the helper that is not the payment it was
// asked for. Nothing is built from one.
var ErrNotAsked = errors.New("crosschain: the helper's request is not the payment it was asked for")

// RefusalError is a payment the bridge would not take, in words for whoever
// asked for it.
type RefusalError struct{ Reason string }

func (e *RefusalError) Error() string { return "crosschain: " + e.Reason }

// Names lists the chains as they are typed.
func Names() string {
	ids := make([]string, len(Chains))
	for i, c := range Chains {
		ids[i] = c.ID
	}
	return strings.Join(ids, ", ")
}

// Split takes "base:0x…" apart. ok is false for what is not written that way,
// which is any address on Stellar.
func Split(text string) (chain, address string, ok bool) {
	chain, address, ok = strings.Cut(strings.TrimSpace(text), ":")
	return strings.ToLower(chain), address, ok && chain != "" && address != ""
}

// Parse reads "base:0x…". It says nothing about whether the address is a good
// one to pay, which is for Client.Check.
func Parse(text string) (smartaccount.Recipient, error) {
	id, address, ok := Split(text)
	if !ok {
		return smartaccount.Recipient{}, &RefusalError{fmt.Sprintf("%q isn't an address on another chain. One looks like base:0x…", text)}
	}
	for _, c := range Chains {
		if c.ID != id {
			continue
		}
		raw, err := hex.DecodeString(strings.TrimPrefix(address, "0x"))
		if err != nil || len(raw) != 20 || !strings.HasPrefix(address, "0x") {
			return smartaccount.Recipient{}, &RefusalError{fmt.Sprintf("%q isn't an address on %s. One is 0x and 40 letters and digits.", address, c.Name)}
		}
		out := smartaccount.Recipient{Domain: c.Domain}
		copy(out.Address[12:], raw)
		return out, nil
	}
	return smartaccount.Recipient{}, &RefusalError{fmt.Sprintf("I can send to %s, and not to %q.", Names(), id)}
}

// Display writes a recipient as Parse reads it. One that is not of that shape,
// which only somebody else can have listed, is written out in full.
func Display(r smartaccount.Recipient) string {
	where := "chain " + strconv.FormatUint(uint64(r.Domain), 10)
	for _, c := range Chains {
		if c.Domain == r.Domain {
			where = c.ID
		}
	}
	if !bytes.Equal(r.Address[:12], make([]byte, 12)) {
		return where + ":0x" + hex.EncodeToString(r.Address[:])
	}
	return where + ":0x" + hex.EncodeToString(r.Address[12:])
}

// ChainName is what a chain is called, by Circle's number.
func ChainName(domain uint32) string {
	for _, c := range Chains {
		if c.Domain == domain {
			return c.Name
		}
	}
	return fmt.Sprintf("chain %d", domain)
}

// Client asks the helper.
type Client struct {
	base string
	http *http.Client
}

// New is a client for the helper at an address.
func New(base string) (*Client, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("crosschain: %q is not the helper's address", base)
	}
	return &Client{base: strings.TrimSuffix(base, "/"), http: &http.Client{Timeout: 30 * time.Second}}, nil
}

// maxAnswer is more than anything the helper says.
const maxAnswer = 64 << 10

func (c *Client) ask(ctx context.Context, method, path string, body, out any) error {
	var sent io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("crosschain: %w", err)
		}
		sent = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, sent)
	if err != nil {
		return fmt.Errorf("crosschain: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxAnswer))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	switch res.StatusCode {
	case http.StatusOK:
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%w: unreadable answer: %v", ErrUnavailable, err)
		}
		return nil
	case http.StatusUnprocessableEntity:
		var said struct {
			Message string `json:"message"`
		}
		if err := json.Unmarshal(raw, &said); err == nil && said.Message != "" {
			return &RefusalError{said.Message}
		}
	}
	return fmt.Errorf("%w: it answered %d", ErrUnavailable, res.StatusCode)
}

type helperRecipient struct {
	Domain    uint32 `json:"domain"`
	Recipient string `json:"recipient"`
}

func (h helperRecipient) is(to smartaccount.Recipient) bool {
	return h.Domain == to.Domain && h.Recipient == hex.EncodeToString(to.Address[:])
}

// Check asks whether an address, as it was typed, is one that money can be sent
// to: that its checksum is right when it has one, and that it is not a contract
// USDC would be lost in.
func (c *Client) Check(ctx context.Context, text string) (smartaccount.Recipient, error) {
	to, err := Parse(text)
	if err != nil {
		return to, err
	}
	chain, address, _ := Split(text)
	var got helperRecipient
	if err := c.ask(ctx, http.MethodPost, "/v1/recipient", map[string]string{"chain": chain, "address": address}, &got); err != nil {
		return to, err
	}
	if !got.is(to) {
		return to, ErrNotAsked
	}
	return to, nil
}

// Prepared is what a treasury asks of the bridge, and what it costs.
type Prepared struct {
	// Request is the bridge's one argument.
	Request xdr.ScVal
	// Fee is all of it, delivery included, and Arrives what is left.
	Fee, Arrives money.Stroops
}

// Prepare has the helper price and encode a payment, and checks that it did.
func (c *Client) Prepare(
	ctx context.Context, treasury string, to smartaccount.Recipient, amount money.Stroops,
) (*Prepared, error) {
	chain, address, _ := Split(Display(to))
	var got struct {
		helperRecipient
		Request string `json:"request"`
		Fee     string `json:"fee"`
		Arrives string `json:"arrives"`
	}
	if err := c.ask(ctx, http.MethodPost, "/v1/prepare", map[string]string{
		"user": treasury, "chain": chain, "address": address, "amount": strconv.FormatInt(int64(amount), 10),
	}, &got); err != nil {
		return nil, err
	}
	out := &Prepared{}
	if err := xdr.SafeUnmarshalBase64(got.Request, &out.Request); err != nil {
		return nil, fmt.Errorf("%w: unreadable: %v", ErrNotAsked, err)
	}
	fee, err := readRequest(out.Request, treasury, to, amount)
	if err != nil {
		return nil, err
	}
	out.Fee = fee
	arrives, err := strconv.ParseInt(got.Arrives, 10, 64)
	// The bridge leaves behind what is too small for the other chain to count,
	// which is under ten of Stellar's units.
	if err != nil || arrives > int64(amount-fee) || arrives < int64(amount-fee)-10 {
		return nil, fmt.Errorf("%w: %q would arrive of %d, after a fee of %d", ErrNotAsked, got.Arrives, amount, fee)
	}
	out.Arrives = money.Stroops(arrives)
	return out, nil
}

// maxFeeShare is the most of a payment that may go in fees: a fifth. The bridge
// lets Circle take a tenth, and takes the larger of its own fee and that.
const maxFeeShare = 5

// readRequest checks that a request is this payment, and returns the most it
// lets the bridge take.
func readRequest(v xdr.ScVal, treasury string, to smartaccount.Recipient, amount money.Stroops) (money.Stroops, error) {
	f, err := treasuryabi.Fields(v, "amount", "approval_expiration_ledger", "deadline", "destination_domain",
		"max_fee", "max_wrapper_fee", "min_finality_threshold", "mint_recipient", "recipient_needs_account",
		"recipient_owner", "user")
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrNotAsked, err)
	}
	number := func(name string) *big.Int {
		n, asErr := treasuryabi.AsAmount(f[name])
		if asErr != nil {
			err = errors.Join(err, asErr)
			return new(big.Int)
		}
		return n
	}
	user, userErr := treasuryabi.AsAddress(f["user"])
	domain, domainErr := treasuryabi.AsU32(f["destination_domain"])
	sum, delivery, fee := number("amount"), number("max_fee"), number("max_wrapper_fee")
	if err = errors.Join(err, userErr, domainErr); err != nil {
		return 0, fmt.Errorf("%w: %v", ErrNotAsked, err)
	}
	recipient, needs := f["mint_recipient"], f["recipient_needs_account"]
	most := big.NewInt(int64(amount) / maxFeeShare)
	switch {
	case user != treasury:
		return 0, fmt.Errorf("%w: it is for %s", ErrNotAsked, user)
	case sum.Cmp(big.NewInt(int64(amount))) != 0:
		return 0, fmt.Errorf("%w: it is of %s", ErrNotAsked, sum)
	case domain != to.Domain:
		return 0, fmt.Errorf("%w: it is to chain %d", ErrNotAsked, domain)
	case recipient.Bytes == nil || !bytes.Equal(*recipient.Bytes, to.Address[:]):
		return 0, fmt.Errorf("%w: it is to another address", ErrNotAsked)
	case needs.B == nil || *needs.B:
		return 0, fmt.Errorf("%w: it asks for an account to be opened", ErrNotAsked)
	case delivery.Sign() < 0 || delivery.Cmp(fee) > 0 || fee.Cmp(most) > 0:
		return 0, fmt.Errorf("%w: it offers %s in fees", ErrNotAsked, fee)
	}
	return money.Stroops(fee.Int64()), nil
}

// MaxBatch is the most payments one transaction carries to other chains.
//
// What binds is the network's cap on the events of one transaction, which five
// come to 99% of. A payment of more than about 500 USDC has a fee of the
// bridge's own beside Circle's, and so more events, and fewer of those fit:
// settlement.PrepareSmartCall counts.
const MaxBatch = 5

// The states a payment is in after it has left Stellar.
const (
	Waiting = "waiting"
	Arrived = "arrived"
	Failed  = "failed"
)

// Delivery is where a payment has got to, as Circle reports it.
type Delivery struct {
	State string `json:"state"`
	Chain string `json:"chain"`
	// Domain is Circle's number for the chain, and Address who is paid there.
	// One transaction can pay several people, and these say which this is.
	Domain  uint32 `json:"domain"`
	Address string `json:"address"`
	// Link is the transaction that delivered it, on that chain's explorer.
	Link string `json:"link"`
}

// Deliveries asks what became of the payments a Stellar transaction made. One
// that Circle has not reported yet is not among them.
func (c *Client) Deliveries(ctx context.Context, hash string) ([]Delivery, error) {
	var got struct {
		Payments []Delivery `json:"payments"`
	}
	if err := c.ask(ctx, http.MethodGet, "/v1/delivery/"+url.PathEscape(hash), nil, &got); err != nil {
		return nil, err
	}
	for i, d := range got.Payments {
		switch d.State {
		case Waiting, Arrived, Failed:
		default:
			return nil, fmt.Errorf("%w: it answered %q", ErrUnavailable, d.State)
		}
		if !strings.HasPrefix(d.Link, "https://") {
			got.Payments[i].Link = ""
		}
	}
	return got.Payments, nil
}

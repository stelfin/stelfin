// Package anchor talks to a Stellar anchor that pays out to bank accounts:
// SEP-1 to find it, SEP-10 to sign in, SEP-24 to start a withdrawal and follow
// it, SEP-38 to read the quote it was priced at.
//
// The anchor is a payee. Nothing here lets it sign or move anything: the one
// thing signed for it is a SEP-10 challenge, which is checked first to be one.
package anchor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/txnbuild"
)

const (
	callTimeout      = 20 * time.Second
	maxResponseBytes = 1 << 20
	// tokenLifetime is how long a sign-in is reused. Anchors issue for longer;
	// signing in again early costs one signature.
	tokenLifetime = 10 * time.Minute
)

// Config names the anchor and how to sign in to it.
type Config struct {
	// Domain is the anchor's home domain. A localhost URL is accepted too, for
	// tests.
	Domain            string
	NetworkPassphrase string
	// Currency is what the bank account is paid in, as SEP-38 names it, such as
	// iso4217:USD. DeliveryMethod and Country are passed to the quote when the
	// anchor asks for them.
	Currency, DeliveryMethod, Country string
	// Account is who signs in, and Sign signs as it.
	Account string
	Sign    func(*txnbuild.Transaction) (*txnbuild.Transaction, error)

	HTTPClient *http.Client
}

// Client talks to one anchor.
type Client struct {
	cfg  Config
	base string
	host string
	http *http.Client

	mu      sync.Mutex
	found   *endpoints
	token   string
	expires time.Time
}

type endpoints struct {
	auth, transfer, quotes, signingKey string
}

// New returns a Client. It makes no call: an anchor being down is not a reason
// for a deployment not to start.
func New(cfg Config) (*Client, error) {
	if cfg.Domain == "" || cfg.Currency == "" || cfg.NetworkPassphrase == "" || cfg.Account == "" || cfg.Sign == nil {
		return nil, errors.New("anchor: domain, currency, network, account and signer are required")
	}
	base := cfg.Domain
	if !strings.Contains(base, "://") {
		base = "https://" + base
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || !secure(u) {
		return nil, fmt.Errorf("anchor: %q is not a domain", cfg.Domain)
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: callTimeout}
	}
	return &Client{cfg: cfg, base: "https://" + u.Host, host: u.Host, http: client}, nil
}

func secure(u *url.URL) bool {
	local := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1"
	return u.Scheme == "https" || u.Scheme == "http" && local
}

// Domain is the anchor's home domain.
func (c *Client) Domain() string { return c.host }

// Currency is what the anchor pays the bank account in.
func (c *Client) Currency() string { return c.cfg.Currency }

func (c *Client) do(ctx context.Context, method, target, token string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	var body io.Reader
	if in != nil {
		encoded, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("anchor: encode request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return errors.New("anchor: build request")
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("anchor: %s is unreachable", c.host)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("anchor: read response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("anchor: %s answered http %d", req.URL.Path, resp.StatusCode)
	}
	if text, ok := out.(*[]byte); ok {
		*text = raw
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("anchor: decode %s: %w", req.URL.Path, err)
	}
	return nil
}

// discover reads the anchor's stellar.toml, once. The caller holds mu.
func (c *Client) discover(ctx context.Context) (*endpoints, error) {
	if c.found != nil {
		return c.found, nil
	}
	base := c.base
	if strings.HasPrefix(c.cfg.Domain, "http://") {
		base = "http://" + c.host
	}
	var raw []byte
	if err := c.do(ctx, http.MethodGet, base+"/.well-known/stellar.toml", "", nil, &raw); err != nil {
		return nil, err
	}
	values := topLevel(string(raw))
	e := &endpoints{
		auth:       values["WEB_AUTH_ENDPOINT"],
		transfer:   strings.TrimSuffix(values["TRANSFER_SERVER_SEP0024"], "/"),
		quotes:     strings.TrimSuffix(values["ANCHOR_QUOTE_SERVER"], "/"),
		signingKey: values["SIGNING_KEY"],
	}
	for _, endpoint := range []string{e.auth, e.transfer} {
		u, err := url.Parse(endpoint)
		if err != nil || u.Host == "" || !secure(u) {
			return nil, errors.New("anchor: its stellar.toml does not offer SEP-10 and SEP-24")
		}
	}
	if !strkey.IsValidEd25519PublicKey(e.signingKey) {
		return nil, errors.New("anchor: its stellar.toml has no signing key")
	}
	c.found = e
	return e, nil
}

// topLevel reads the string keys above the first table of a stellar.toml, which
// is all that is wanted of it.
func topLevel(toml string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(toml, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			break
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		value = strings.TrimSpace(value)
		if len(value) < 2 || value[0] != '"' {
			continue
		}
		if end := strings.IndexByte(value[1:], '"'); end >= 0 {
			out[strings.TrimSpace(key)] = value[1 : end+1]
		}
	}
	return out
}

// signIn returns a SEP-10 token.
func (c *Client) signIn(ctx context.Context) (*endpoints, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, err := c.discover(ctx)
	if err != nil {
		return nil, "", err
	}
	if c.token != "" && time.Now().Before(c.expires) {
		return e, c.token, nil
	}
	var challenge struct {
		Transaction string `json:"transaction"`
	}
	if err := c.do(ctx, http.MethodGet,
		e.auth+"?account="+url.QueryEscape(c.cfg.Account), "", nil, &challenge); err != nil {
		return nil, "", err
	}
	auth, err := url.Parse(e.auth)
	if err != nil {
		return nil, "", errors.New("anchor: bad auth endpoint")
	}
	// Refuses anything that could be submitted to the network: a challenge has
	// sequence zero, does nothing, and is signed by the anchor. The key that
	// signs it here also pays fees, so this is the check that matters.
	tx, client, _, _, err := txnbuild.ReadChallengeTx(
		challenge.Transaction, e.signingKey, c.cfg.NetworkPassphrase, auth.Host, []string{c.host})
	if err != nil {
		return nil, "", fmt.Errorf("anchor: its challenge is not one that can be signed: %w", err)
	}
	if client != c.cfg.Account {
		return nil, "", errors.New("anchor: its challenge names another account")
	}
	signed, err := c.cfg.Sign(tx)
	if err != nil {
		return nil, "", fmt.Errorf("anchor: sign challenge: %w", err)
	}
	envelope, err := signed.Base64()
	if err != nil {
		return nil, "", fmt.Errorf("anchor: encode challenge: %w", err)
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err := c.do(ctx, http.MethodPost, e.auth, "",
		map[string]string{"transaction": envelope}, &issued); err != nil {
		return nil, "", err
	}
	if issued.Token == "" {
		return nil, "", errors.New("anchor: it issued no token")
	}
	c.token, c.expires = issued.Token, time.Now().Add(tokenLifetime)
	return e, c.token, nil
}

// Started is a withdrawal the anchor has opened.
type Started struct {
	ID string `json:"id"`
	// URL is where the person gives the anchor the bank details and whatever
	// it must know about them. stelfin never sees any of it.
	URL string `json:"url"`
}

// StartWithdraw opens a withdrawal of amount of an asset at a quoted rate.
func (c *Client) StartWithdraw(ctx context.Context, code, issuer, amount, quoteID string) (Started, error) {
	e, token, err := c.signIn(ctx)
	if err != nil {
		return Started{}, err
	}
	in := map[string]string{
		"asset_code": code, "amount": amount,
		"quote_id": quoteID, "destination_asset": c.cfg.Currency,
	}
	if issuer != "" {
		in["asset_issuer"] = issuer
	}
	var out Started
	if err := c.do(ctx, http.MethodPost, e.transfer+"/transactions/withdraw/interactive",
		token, in, &out); err != nil {
		return Started{}, err
	}
	u, err := url.Parse(out.URL)
	if out.ID == "" || err != nil || !secure(u) {
		return Started{}, errors.New("anchor: it opened no withdrawal")
	}
	return out, nil
}

// Status values stelfin acts on. The rest are the anchor's to report.
const (
	StatusIncomplete = "incomplete"
	// StatusAwaitingPayment is the anchor waiting for the money.
	StatusAwaitingPayment = "pending_user_transfer_start"
	StatusCompleted       = "completed"
)

// Final reports a status that will not change.
func Final(status string) bool {
	switch status {
	case StatusCompleted, "refunded", "expired", "error", "no_market", "too_small", "too_large":
		return true
	}
	return false
}

// Withdrawal is the anchor's account of one.
type Withdrawal struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	AmountIn  string `json:"amount_in"`
	AmountOut string `json:"amount_out"`
	OutAsset  string `json:"amount_out_asset"`
	Fee       struct {
		Total string `json:"total"`
		Asset string `json:"asset"`
	} `json:"fee_details"`
	QuoteID string `json:"quote_id"`
	// Account, Memo and MemoType are where the money goes.
	Account  string `json:"withdraw_anchor_account"`
	Memo     string `json:"withdraw_memo"`
	MemoType string `json:"withdraw_memo_type"`
}

// Withdrawal reads one.
func (c *Client) Withdrawal(ctx context.Context, id string) (Withdrawal, error) {
	e, token, err := c.signIn(ctx)
	if err != nil {
		return Withdrawal{}, err
	}
	var out struct {
		Transaction Withdrawal `json:"transaction"`
	}
	if err := c.do(ctx, http.MethodGet, e.transfer+"/transaction?id="+url.QueryEscape(id),
		token, nil, &out); err != nil {
		return Withdrawal{}, err
	}
	if out.Transaction.ID != id {
		return Withdrawal{}, errors.New("anchor: it answered about another withdrawal")
	}
	return out.Transaction, nil
}

// Quote is a SEP-38 firm quote.
type Quote struct {
	ID         string    `json:"id"`
	ExpiresAt  time.Time `json:"expires_at"`
	TotalPrice string    `json:"total_price"`
	BuyAmount  string    `json:"buy_amount"`
	Fee        struct {
		Total string `json:"total"`
		Asset string `json:"asset"`
	} `json:"fee"`
}

// FirmQuote asks what selling amount of an asset for the bank currency pays,
// and holds the anchor to it until it expires.
func (c *Client) FirmQuote(ctx context.Context, code, issuer, amount string) (Quote, error) {
	e, token, err := c.signIn(ctx)
	if err != nil {
		return Quote{}, err
	}
	if e.quotes == "" {
		return Quote{}, errors.New("anchor: it offers no SEP-38 quotes")
	}
	sell := "stellar:native"
	if issuer != "" {
		sell = "stellar:" + code + ":" + issuer
	}
	in := map[string]string{
		"sell_asset": sell, "buy_asset": c.cfg.Currency, "sell_amount": amount,
		// SEP-38 has no context for SEP-24; the reference anchor accepts a
		// SEP-6 quote on a SEP-24 withdrawal.
		"context": "sep6",
	}
	if c.cfg.DeliveryMethod != "" {
		in["buy_delivery_method"] = c.cfg.DeliveryMethod
	}
	if c.cfg.Country != "" {
		in["country_code"] = c.cfg.Country
	}
	var out Quote
	if err := c.do(ctx, http.MethodPost, e.quotes+"/quote", token, in, &out); err != nil {
		return Quote{}, err
	}
	if out.ID == "" || out.ExpiresAt.IsZero() || out.BuyAmount == "" {
		return Quote{}, errors.New("anchor: its quote lacks an id, an amount or an expiry")
	}
	return out, nil
}

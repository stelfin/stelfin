package api

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/stellar/go-stellar-sdk/strkey"
	"github.com/stellar/go-stellar-sdk/xdr"

	"github.com/stelfin/stelfin/contracts/treasuryabi"
)

// Payee screening. The design is in docs/architecture.md.

// ErrScreeningUnavailable reports that screening is on and cannot be done, so
// nothing is let through.
var ErrScreeningUnavailable = errors.New("api: the sanctions list cannot be used")

// PayeeScreenedError reports a payee that is on the sanctions list.
type PayeeScreenedError struct {
	Address string
	// Label is the list's own note beside the address, if it has one.
	Label string
}

func (e *PayeeScreenedError) Error() string {
	return fmt.Sprintf("api: %s is on the sanctions list", e.Address)
}

// ScreeningList is a sanctions list read from a file of addresses, one a line,
// with anything after # as its label. They are Stellar addresses, or 0x ones for
// the chains a treasury can send to.
type ScreeningList struct {
	path   string
	maxAge time.Duration
	now    func() time.Time

	mu       sync.Mutex
	modified time.Time
	size     int64
	listed   map[string]string
}

// NewScreeningList reads the list, so that a deployment told to screen does not
// start when it cannot. maxAge is how old the file may be; zero is any age.
func NewScreeningList(path string, maxAge time.Duration) (*ScreeningList, error) {
	l := &ScreeningList{path: path, maxAge: maxAge, now: time.Now}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.refresh(); err != nil {
		return nil, err
	}
	return l, nil
}

// Screen refuses if any address is listed, or if the list cannot be trusted.
func (l *ScreeningList) Screen(addresses ...string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.refresh(); err != nil {
		return err
	}
	for _, a := range addresses {
		if label, ok := l.listed[accountOf(a)]; ok {
			return &PayeeScreenedError{Address: a, Label: label}
		}
	}
	return nil
}

// refresh rereads the file when it has changed. The caller holds mu.
func (l *ScreeningList) refresh() error {
	info, err := os.Stat(l.path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrScreeningUnavailable, err)
	}
	if l.maxAge > 0 && l.now().Sub(info.ModTime()) > l.maxAge {
		return fmt.Errorf("%w: it was last updated %s, longer ago than %s",
			ErrScreeningUnavailable, info.ModTime().UTC().Format(time.RFC3339), l.maxAge)
	}
	if l.listed != nil && info.ModTime().Equal(l.modified) && info.Size() == l.size {
		return nil
	}

	f, err := os.Open(l.path)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrScreeningUnavailable, err)
	}
	defer func() { _ = f.Close() }()
	listed := map[string]string{}
	lines := bufio.NewScanner(f)
	for n := 1; lines.Scan(); n++ {
		entry, label, _ := strings.Cut(lines.Text(), "#")
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		// A line that is not an address is a payee that would go unscreened,
		// so it fails the whole list rather than being skipped.
		if !screenable(entry) {
			return fmt.Errorf("%w: line %d is not an address", ErrScreeningUnavailable, n)
		}
		listed[accountOf(entry)] = strings.TrimSpace(label)
	}
	if err := lines.Err(); err != nil {
		return fmt.Errorf("%w: %w", ErrScreeningUnavailable, err)
	}
	l.listed, l.modified, l.size = listed, info.ModTime(), info.Size()
	return nil
}

// evmPattern is an address on the chains a treasury can send to. Its letters may
// be of either case, which is a checksum and not part of the address.
var evmPattern = regexp.MustCompile(`^0x[0-9a-fA-F]{40}$`)

func screenable(address string) bool {
	if evmPattern.MatchString(address) {
		return true
	}
	if strkey.IsValidEd25519PublicKey(address) || strkey.IsValidContractAddress(address) {
		return true
	}
	_, err := xdr.AddressToMuxedAccount(address)
	return err == nil
}

// accountOf is the account a payment to address reaches: a muxed address names
// the same account as the plain one under it.
func accountOf(address string) string {
	if evmPattern.MatchString(address) {
		return strings.ToLower(address)
	}
	if !strings.HasPrefix(address, "M") {
		return address
	}
	muxed, err := xdr.AddressToMuxedAccount(address)
	if err != nil {
		return address
	}
	id := muxed.ToAccountId()
	return id.Address()
}

// screen is nil on a deployment with screening off.
func (s *Service) screen(addresses ...string) error {
	if s.cfg.Screening == nil {
		return nil
	}
	return s.cfg.Screening.Screen(addresses...)
}

// screenTx screens everyone an envelope pays.
func (s *Service) screenTx(xdrEnvelope, source string) error {
	if s.cfg.Screening == nil {
		return nil
	}
	tx, err := transactionFrom(xdrEnvelope)
	if err != nil {
		return err
	}
	return s.screen(destinationsOf(tx, source)...)
}

// screenAction screens whoever a contract treasury's proposal would pay, or
// would be allowed to pay.
func (s *Service) screenAction(a treasuryabi.Action) error {
	switch {
	case a.Kind == treasuryabi.Pay && a.Payment != nil:
		return s.screen(a.Payment.To)
	case a.Kind == treasuryabi.AllowRecipient:
		return s.screen(a.Recipient)
	}
	return nil
}

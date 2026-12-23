// Package smartaccount is the Go side of a per-treasury smart account built
// from OpenZeppelin stellar-accounts: the values its context rules are made of,
// worked out from what people say.
//
// Nothing here talks to a network.
package smartaccount

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// Errors ValidUntil refuses with.
var (
	// ErrLedgerClose is a ledger close time that is zero or negative.
	ErrLedgerClose = errors.New("smartaccount: ledger close time must be positive")
	// ErrEndTooSoon is an end less than one ledger after now: no ledger closes
	// in time for the rule to be used even once.
	ErrEndTooSoon = errors.New("smartaccount: the end is less than one ledger away")
	// ErrValidUntilOverflow is an end so far away that its ledger does not fit
	// in a ledger sequence number.
	ErrValidUntilOverflow = errors.New("smartaccount: the end is past the last ledger sequence")
)

// ValidUntil returns the last ledger a rule may be used in so that it stops no
// later than end. It is the value of a context rule's valid_until, which the
// smart account compares with the ledger sequence, not with a clock: a rule
// people describe as "until Friday" has to be turned into a ledger number, and
// this is where.
//
// now is when latest, the most recent closed ledger, closed; ledgerClose is the
// time one ledger takes. Each whole ledgerClose between now and end is one more
// ledger the rule may be used in, and a part of one is not counted: the result
// rounds down, so the rule always stops at or before end and never after it.
// An end at least one ledger away is required, as is a positive ledgerClose,
// and a result that fits in a uint32.
//
// The answer is an estimate. Ledgers close about every five seconds, not
// exactly, and how long a ledger takes drifts with load and with the network's
// settings, so the ledger this returns closes around end, usually a little
// before or after it. Anything shown to a signer must say the rule stops
// "around" the date, never "at" it, and a time that matters to the minute
// does not belong in valid_until at all.
func ValidUntil(end, now time.Time, latest uint32, ledgerClose time.Duration) (uint32, error) {
	if ledgerClose <= 0 {
		return 0, fmt.Errorf("%w: %s", ErrLedgerClose, ledgerClose)
	}
	span := end.Sub(now)
	if span < ledgerClose {
		return 0, fmt.Errorf("%w: %s from now, one ledger is %s", ErrEndTooSoon, span, ledgerClose)
	}
	// Integer division of two durations is the rounding down: a ledger that
	// would close after end is not one the rule may be used in.
	ledgers := uint64(span / ledgerClose)
	if ledgers > math.MaxUint32-uint64(latest) {
		return 0, fmt.Errorf("%w: %d ledgers after %d", ErrValidUntilOverflow, ledgers, latest)
	}
	return latest + uint32(ledgers), nil
}

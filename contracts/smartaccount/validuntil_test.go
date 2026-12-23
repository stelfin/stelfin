package smartaccount

import (
	"errors"
	"math"
	"testing"
	"time"
)

func TestValidUntil(t *testing.T) {
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	const fiveSeconds = 5 * time.Second
	const latest = uint32(60_000_000)

	cases := []struct {
		name        string
		end         time.Time
		latest      uint32
		ledgerClose time.Duration
		want        uint32
		err         error
	}{
		{
			name: "exactly one ledger away is the next ledger",
			end:  now.Add(fiveSeconds), latest: latest, ledgerClose: fiveSeconds,
			want: latest + 1,
		},
		{
			name: "a whole number of ledgers away",
			end:  now.Add(time.Hour), latest: latest, ledgerClose: fiveSeconds,
			want: latest + 720,
		},
		{
			name: "part of a ledger rounds down, never up past end",
			end:  now.Add(time.Hour + 4999*time.Millisecond), latest: latest, ledgerClose: fiveSeconds,
			want: latest + 720,
		},
		{
			name: "one nanosecond short of a whole ledger still rounds down",
			end:  now.Add(2*fiveSeconds - time.Nanosecond), latest: latest, ledgerClose: fiveSeconds,
			want: latest + 1,
		},
		{
			name: "a span of a year",
			end:  now.AddDate(1, 0, 0), latest: latest, ledgerClose: fiveSeconds,
			want: latest + 365*24*720,
		},
		{
			name: "a close time that does not divide evenly",
			end:  now.Add(time.Minute), latest: latest, ledgerClose: 5500 * time.Millisecond,
			want: latest + 10, // 60s / 5.5s = 10.9
		},
		{
			name: "the result can be the last ledger sequence exactly",
			end:  now.Add(10 * fiveSeconds), latest: math.MaxUint32 - 10, ledgerClose: fiveSeconds,
			want: math.MaxUint32,
		},
		{
			name: "less than one ledger away is refused",
			end:  now.Add(fiveSeconds - time.Nanosecond), latest: latest, ledgerClose: fiveSeconds,
			err: ErrEndTooSoon,
		},
		{
			name: "an end equal to now is refused",
			end:  now, latest: latest, ledgerClose: fiveSeconds,
			err: ErrEndTooSoon,
		},
		{
			name: "an end in the past is refused",
			end:  now.Add(-time.Hour), latest: latest, ledgerClose: fiveSeconds,
			err: ErrEndTooSoon,
		},
		{
			name: "a zero close time is refused",
			end:  now.Add(time.Hour), latest: latest, ledgerClose: 0,
			err: ErrLedgerClose,
		},
		{
			name: "a negative close time is refused",
			end:  now.Add(time.Hour), latest: latest, ledgerClose: -fiveSeconds,
			err: ErrLedgerClose,
		},
		{
			name: "one ledger past the last sequence overflows",
			end:  now.Add(11 * fiveSeconds), latest: math.MaxUint32 - 10, ledgerClose: fiveSeconds,
			err: ErrValidUntilOverflow,
		},
		{
			name: "a ledger count larger than uint32 overflows even from zero",
			end:  now.AddDate(100, 0, 0), latest: 0, ledgerClose: time.Millisecond,
			err: ErrValidUntilOverflow,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := ValidUntil(c.end, now, c.latest, c.ledgerClose)
			if c.err != nil {
				if !errors.Is(err, c.err) {
					t.Fatalf("ValidUntil = (%d, %v), want error %v", got, err, c.err)
				}
				if got != 0 {
					t.Fatalf("ValidUntil returned %d alongside an error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidUntil: %v", err)
			}
			if got != c.want {
				t.Fatalf("ValidUntil = %d, want %d", got, c.want)
			}
			// The safe direction: the ledger returned closes at or before end.
			closes := now.Add(time.Duration(got-c.latest) * c.ledgerClose)
			if closes.After(c.end) {
				t.Fatalf("ledger %d closes around %s, after end %s", got, closes, c.end)
			}
		})
	}
}

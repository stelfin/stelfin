package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/ledger"
	"github.com/stelfin/stelfin/ledger/store"
)

// historyPage is how many movements one /history reply shows. Ten lines of
// about a hundred characters stay well inside the smallest limit a platform
// puts on a message (Discord's 2,000).
const historyPage = 10

// historyCounterpartyLength caps the counterparty in one line. A transaction
// with several other sides names them all, and one line is not the place for a
// list that long: /statement has every one.
const historyCounterpartyLength = 40

// historyHashLength is how much of a transaction hash a line shows: enough to
// find it in an explorer's search.
const historyHashLength = 8

var errHistoryCursor = errors.New("history: not a place to page back from")

// historyCursor is a position in a treasury's history, written so it can be
// copied out of one reply and into the next command: the time in microseconds
// (what the books keep) and the transaction, both in base 36.
func historyCursor(c store.Cursor) string {
	return strconv.FormatInt(c.OccurredAt.UnixMicro(), 36) + "-" + strconv.FormatInt(int64(c.TxID), 36)
}

func parseHistoryCursor(text string) (store.Cursor, error) {
	at, tx, ok := strings.Cut(strings.ToLower(strings.TrimSpace(text)), "-")
	if !ok {
		return store.Cursor{}, errHistoryCursor
	}
	micros, err := strconv.ParseInt(at, 36, 64)
	if err != nil || micros <= 0 {
		return store.Cursor{}, errHistoryCursor
	}
	id, err := strconv.ParseInt(tx, 36, 64)
	if err != nil || id <= 0 {
		return store.Cursor{}, errHistoryCursor
	}
	return store.Cursor{OccurredAt: time.UnixMicro(micros).UTC(), TxID: ledger.TxID(id)}, nil
}

// history answers /history: the treasury's most recent movements, newest
// first, with a cursor to page back from.
func (s *Service) history(ctx context.Context, r *request) error {
	treasury, err := s.soleTreasury(ctx, r)
	if err != nil || treasury.ID == 0 {
		return err
	}
	args, rest := named(r.msg, "treasury", "before")
	before := args["before"]
	if before == "" && len(rest) > 0 {
		before = rest[0]
	}
	var after store.Cursor
	if before != "" {
		if after, err = parseHistoryCursor(before); err != nil {
			return r.reply(ctx, fmt.Sprintf(
				"I can't page back from %q. Use the before: a /history reply ends with, or /history alone for the latest.", before))
		}
	}

	account, err := s.store.TreasuryAccount(ctx, r.org.ID, treasury.ID)
	if errors.Is(err, store.ErrNotInBooks) {
		return r.reply(ctx, fmt.Sprintf("These books do not follow %s, so there is no history of it here.", treasuryName(treasury)))
	}
	if err != nil {
		return err
	}
	rows, next, err := s.store.History(ctx, r.org.ID, store.HistoryFilter{
		Account: account, Limit: historyPage, After: after,
	})
	if err != nil {
		return err
	}
	return r.reply(ctx, historyReply(treasuryName(treasury), rows, next, !after.Zero()))
}

// historyReply words one page of a treasury's history.
func historyReply(treasury string, rows []store.HistoryRow, next store.Cursor, paged bool) string {
	if len(rows) == 0 {
		if paged {
			return fmt.Sprintf("Nothing older has moved in or out of %s.", treasury)
		}
		return fmt.Sprintf("Nothing has moved in or out of %s yet.", treasury)
	}

	var b strings.Builder
	if paged {
		fmt.Fprintf(&b, "Earlier movements of %s, newest first (UTC):\n", treasury)
	} else {
		fmt.Fprintf(&b, "Latest movements of %s, newest first (UTC):\n", treasury)
	}
	for _, row := range rows {
		b.WriteString("\n" + historyLine(row))
	}
	if !next.Zero() {
		fmt.Fprintf(&b, "\n\nOlder: /history before:%s", historyCursor(next))
	}
	return b.String()
}

// historyLine is one movement: when, in or out, how much of what, who was on
// the other side, and where to find the transaction.
func historyLine(row store.HistoryRow) string {
	direction, preposition, amount := "in", "from", row.Amount
	if row.Amount < 0 {
		direction, preposition = "out", "to"
		if neg, err := row.Amount.Neg(); err == nil {
			amount = neg
		}
	}
	line := fmt.Sprintf("· %s · %s %s %s", row.OccurredAt.UTC().Format("2 Jan 15:04"), direction, amount.Display(), row.AssetCode)
	if who := row.Counterparty; who != "" {
		if runes := []rune(who); len(runes) > historyCounterpartyLength {
			who = string(runes[:historyCounterpartyLength-1]) + "…"
		}
		line += " " + preposition + " " + who
	}
	if hash := row.ExternalRef; hash != "" {
		if len(hash) > historyHashLength {
			hash = hash[:historyHashLength]
		}
		line += " · tx " + hash
	}
	return line
}

// historyCommands are registered alongside the rest.
func (s *Service) historyCommands() []*command {
	return []*command{
		{
			name:        "history",
			description: "The treasury's latest movements in and out",
			options: []chat.Option{
				{Name: "treasury", Description: "Which treasury, if there are several", Type: chat.OptString},
				{Name: "before", Description: "Where the last reply said to page back from", Type: chat.OptString},
			},
			// The same role as /statement, for the same reason: what a treasury
			// paid and to whom is the workspace's books, which is an admin's to
			// hand on, not every member's.
			minRole: chat.RoleAdmin,
			run:     func(ctx context.Context, s *Service, r *request) error { return s.history(ctx, r) },
		},
	}
}

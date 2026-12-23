package api

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/ledger"
	"github.com/stelfin/stelfin/ledger/store"
)

// A statement of one treasury, for a finance team to reconcile against its own
// books, delivered as a CSV file through a private link.
//
// The link is a link token whose value names a treasury and a period, in the
// way a connector's set-up link names a connector. A value is looked up only
// where its own prefix says it belongs, so a token for a statement presented
// to the signing pages finds no challenge, and a token for a challenge
// presented here names no statement.
//
// Only an admin may have one, and that is checked when the file is fetched as
// well as when the link was asked for. A link lives for minutes, and somebody
// whose admin role was taken away in those minutes no longer gets the
// treasury's books from it.

// statementPrefix marks a link token's value as naming a statement.
const statementPrefix = "statement:"

// MaxStatementPeriod is the longest period one statement covers. A year and a
// day, so a year from any date fits whatever the leap years do.
const MaxStatementPeriod = 367 * 24 * time.Hour

// ErrNotAdmin reports somebody asking for what only an admin may have.
var ErrNotAdmin = errors.New("api: only an admin of this workspace can do that")

// ErrStatementPeriod reports a period a statement cannot cover.
var ErrStatementPeriod = errors.New("api: a statement covers a period of one day to a year")

// StatementToken is the value a statement link's token carries.
func StatementToken(treasury store.TreasuryID, from, until time.Time) string {
	return fmt.Sprintf("%s%d:%d:%d", statementPrefix, int64(treasury), from.UTC().Unix(), until.UTC().Unix())
}

// statementTarget reads a statement token's value back. Anything that is not
// exactly what StatementToken writes is not a statement.
func statementTarget(value string) (treasury store.TreasuryID, from, until time.Time, ok bool) {
	rest, isStatement := strings.CutPrefix(value, statementPrefix)
	if !isStatement {
		return 0, time.Time{}, time.Time{}, false
	}
	parts := strings.Split(rest, ":")
	if len(parts) != 3 {
		return 0, time.Time{}, time.Time{}, false
	}
	var n [3]int64
	for i, p := range parts {
		v, err := strconv.ParseInt(p, 10, 64)
		if err != nil || strconv.FormatInt(v, 10) != p {
			return 0, time.Time{}, time.Time{}, false
		}
		n[i] = v
	}
	if n[0] <= 0 {
		return 0, time.Time{}, time.Time{}, false
	}
	return store.TreasuryID(n[0]), time.Unix(n[1], 0).UTC(), time.Unix(n[2], 0).UTC(), true
}

// CheckStatementPeriod refuses a period no statement covers.
func CheckStatementPeriod(from, until time.Time) error {
	if !from.Before(until) || until.Sub(from) > MaxStatementPeriod {
		return ErrStatementPeriod
	}
	return nil
}

// Statement returns a treasury's statement to somebody who is an admin of its
// workspace now.
func (s *Service) Statement(
	ctx context.Context, scope Scope, treasury store.TreasuryID, from, until time.Time,
) (store.Statement, error) {
	if err := scope.check(); err != nil {
		return store.Statement{}, err
	}
	if err := CheckStatementPeriod(from, until); err != nil {
		return store.Statement{}, err
	}
	admin, err := s.isAdmin(ctx, scope)
	if err != nil {
		return store.Statement{}, err
	}
	if !admin {
		return store.Statement{}, ErrNotAdmin
	}
	return s.store.Statement(ctx, scope.Org, treasury, from, until)
}

// isAdmin reports whether the person a scope names is an admin of its org.
//
// Admin is only ever granted to a member directly, never through a platform
// role, so the platform's roles are not needed to answer this and are not
// asked for.
func (s *Service) isAdmin(ctx context.Context, scope Scope) (bool, error) {
	channel, userID, ok := strings.Cut(scope.OwnerRef, ":")
	if !ok {
		return false, nil
	}
	member, found, err := s.store.MemberByIdentity(ctx, scope.Org, chat.Channel(channel), userID)
	if err != nil || !found {
		return false, err
	}
	role, err := s.store.EffectiveRole(ctx, scope.Org, member.ID, chat.Channel(channel), nil)
	if err != nil {
		return false, err
	}
	return role.AtLeast(chat.RoleAdmin), nil
}

// statementColumns is the file's header row.
var statementColumns = []string{
	"date_utc", "asset", "asset_issuer", "what", "money_in", "money_out",
	"balance", "counterparty", "proposal", "transaction_hash",
	"counterparty_address", "memo",
}

// WriteStatementCSV writes a statement as CSV.
//
// One section per asset, each opening with the balance it started the period
// at and closing with the one it ended at, so the file reconciles on its own:
// opening plus money in minus money out is closing, line by line.
//
// Amounts are written exactly, in Stellar's seven-place form, and never as a
// float. Money in and money out are separate columns and never negative.
func WriteStatementCSV(w io.Writer, st store.Statement) error {
	out := csv.NewWriter(w)
	if err := out.Write(statementColumns); err != nil {
		return err
	}
	from := st.From.UTC().Format(time.RFC3339)
	until := st.Until.UTC().Format(time.RFC3339)
	for _, a := range st.Assets {
		if err := out.Write([]string{
			from, a.Code, a.Issuer, "opening balance", "", "", a.Opening.String(), "", "", "", "", "",
		}); err != nil {
			return err
		}
		for _, l := range a.Lines {
			in, outgoing := "", ""
			switch {
			case l.Amount.Sign() > 0:
				in = l.Amount.String()
			case l.Amount.Sign() < 0:
				paid, err := l.Amount.Neg()
				if err != nil {
					return err
				}
				outgoing = paid.String()
			}
			proposal := ""
			if l.Proposal != 0 {
				proposal = "#" + strconv.FormatInt(int64(l.Proposal), 10)
			}
			if err := out.Write([]string{
				l.OccurredAt.UTC().Format(time.RFC3339), a.Code, a.Issuer, movementWords(l.Kind),
				in, outgoing, l.Balance.String(), spreadsheetSafe(l.Counterparty),
				proposal, l.ExternalRef, l.CounterpartyAddress, spreadsheetSafe(l.Memo),
			}); err != nil {
				return err
			}
		}
		if err := out.Write([]string{
			until, a.Code, a.Issuer, "closing balance", "", "", a.Closing.String(), "", "", "", "", "",
		}); err != nil {
			return err
		}
	}
	out.Flush()
	return out.Error()
}

// movementWords names a kind of movement the way a statement reads.
func movementWords(kind ledger.TxKind) string {
	switch kind {
	case ledger.TxDeposit:
		return "received"
	case ledger.TxSend:
		return "paid"
	case ledger.TxFee:
		return "network fee"
	case ledger.TxSponsor:
		return "reserve sponsored"
	case ledger.TxReserveRelease:
		return "reserve released"
	case ledger.TxWithdrawal:
		return "withdrawn"
	case ledger.TxTrade:
		return "swapped"
	case ledger.TxOpening:
		// Money the treasury turned out to hold that these books never saw
		// arrive. Not a deposit on the day it was found.
		return "held before these books began"
	}
	return string(kind)
}

// spreadsheetSafe keeps a cell from being read as a formula.
//
// A counterparty is somebody's chosen name, and a spreadsheet that opens a
// cell beginning "=" runs it. A leading apostrophe is how spreadsheets are
// told a cell is text, and it is shown as nothing.
func spreadsheetSafe(cell string) string {
	if cell != "" && strings.ContainsRune("=+-@\t\r", rune(cell[0])) {
		return "'" + cell
	}
	return cell
}

// statementFilename names the file for the treasury and the days it covers.
func statementFilename(st store.Statement) string {
	name := st.Treasury.Label
	if name == "" {
		name = st.Treasury.Address
	}
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
		if b.Len() >= 32 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "treasury"
	}
	// The last day covered, not the instant the period ends at: a November
	// statement ends at midnight on the first of December.
	last := st.Until.UTC().Add(-time.Second)
	return fmt.Sprintf("stelfin-%s-%s-to-%s.csv", slug,
		st.From.UTC().Format("2006-01-02"), last.Format("2006-01-02"))
}

// IssueStatementLink mints the URL an admin downloads a statement through.
//
// Fragment-borne like every other link: the token never reaches the server as
// part of a URL, so it stays out of access logs, proxy logs and Referer
// headers. The page sends it in a header when it fetches the file.
func (s *Server) IssueStatementLink(
	scope Scope, treasury store.TreasuryID, from, until time.Time, expiresAt time.Time,
) (string, error) {
	if err := CheckStatementPeriod(from, until); err != nil {
		return "", err
	}
	token, err := s.linkTokens.Issue(scope, StatementToken(treasury, from, until), expiresAt)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(s.cfg.BaseURL, "/") + "/statement#" + token, nil
}

// handleStatement serves a statement as a CSV file.
func (s *Server) handleStatement(w http.ResponseWriter, r *http.Request) {
	scope, value, ok := s.authoriseLink(w, r)
	if !ok {
		return
	}
	treasury, from, until, isStatement := statementTarget(value)
	if !isStatement {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	st, err := s.svc.Statement(r.Context(), scope, treasury, from, until)
	if err != nil {
		s.writeError(w, r, err)
		return
	}

	// Written to memory first, so a failure part way through is an error
	// response rather than half a file that looks whole.
	var body strings.Builder
	if err := WriteStatementCSV(&body, st); err != nil {
		s.logFor(r.Context()).Error("write statement", "error", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/csv; charset=utf-8")
	h.Set("Content-Disposition", `attachment; filename="`+statementFilename(st)+`"`)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if _, err := io.WriteString(w, body.String()); err != nil {
		s.logFor(r.Context()).Warn("send statement", "error", err)
	}
}

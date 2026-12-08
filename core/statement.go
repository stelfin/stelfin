package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/chat"
)

// statementLinkLifetime bounds the link a statement is fetched through. The
// page keeps the file once it has it, so the link only has to last as long as
// it takes to open it.
const statementLinkLifetime = 15 * time.Minute

// errPeriod is a period this command cannot read. Its text is said to the
// person who wrote it.
var errPeriod = errors.New("period")

// statementPeriod reads the period a statement covers, as the half-open range
// [from, until) in UTC. Nothing written means last month, which is what a
// month-end close asks for.
//
//	2026-11                    a month
//	2026-Q4                    a quarter
//	2026                       a year
//	2026-11-05                 a day
//	2026-11-01 to 2026-11-30   a run of days, both ends included
//
// A period still under way ends now, so the file says what has happened and
// not what has not yet.
func statementPeriod(text string, now time.Time) (from, until time.Time, err error) {
	now = now.UTC().Truncate(time.Second)
	var words []string
	ranged := false
	for _, w := range strings.Fields(text) {
		if strings.EqualFold(w, "to") {
			ranged = true
			continue
		}
		words = append(words, w)
	}
	// A "to" promises two ends. With one missing, reading what is left as a
	// single day would be a statement of something nobody asked for.
	if ranged && len(words) != 2 {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: a run of days is two dates, like 2026-11-01 to 2026-11-30", errPeriod)
	}

	switch len(words) {
	case 0:
		this := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
		from, until = this.AddDate(0, -1, 0), this
	case 1:
		if from, until, err = onePeriod(words[0]); err != nil {
			return time.Time{}, time.Time{}, err
		}
	case 2:
		first, err1 := day(words[0])
		last, err2 := day(words[1])
		if err1 != nil || err2 != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("%w: a run of days is two dates, like 2026-11-01 to 2026-11-30", errPeriod)
		}
		if last.Before(first) {
			return time.Time{}, time.Time{}, fmt.Errorf("%w: it ends before it starts", errPeriod)
		}
		from, until = first, last.AddDate(0, 0, 1)
	default:
		return time.Time{}, time.Time{}, fmt.Errorf("%w: I read periods like 2026-11, 2026-Q4 or 2026-11-01 to 2026-11-30", errPeriod)
	}

	if !from.Before(now) {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: it has not begun yet", errPeriod)
	}
	if until.After(now) {
		until = now
	}
	if api.CheckStatementPeriod(from, until) != nil {
		return time.Time{}, time.Time{}, fmt.Errorf("%w: one statement covers at most a year", errPeriod)
	}
	return from, until, nil
}

// onePeriod reads a single word: a year, a quarter, a month or a day.
func onePeriod(word string) (from, until time.Time, err error) {
	if t, err := day(word); err == nil {
		return t, t.AddDate(0, 0, 1), nil
	}
	if t, err := time.Parse("2006-01", word); err == nil {
		return t, t.AddDate(0, 1, 0), nil
	}
	if year, q, ok := strings.Cut(strings.ToUpper(word), "-Q"); ok {
		y, errY := strconv.Atoi(year)
		n, errN := strconv.Atoi(q)
		if errY == nil && errN == nil && n >= 1 && n <= 4 && len(year) == 4 {
			start := time.Date(y, time.Month(3*(n-1)+1), 1, 0, 0, 0, 0, time.UTC)
			return start, start.AddDate(0, 3, 0), nil
		}
	}
	if len(word) == 4 {
		if y, err := strconv.Atoi(word); err == nil && y > 0 {
			start := time.Date(y, time.January, 1, 0, 0, 0, 0, time.UTC)
			return start, start.AddDate(1, 0, 0), nil
		}
	}
	return time.Time{}, time.Time{}, fmt.Errorf("%w: I read periods like 2026-11, 2026-Q4 or 2026-11-01 to 2026-11-30", errPeriod)
}

func day(word string) (time.Time, error) {
	return time.Parse("2006-01-02", word)
}

// describePeriod says a period in words, by the days it covers.
func describePeriod(from, until time.Time) string {
	last := until.Add(-time.Second)
	if until.Equal(until.Truncate(24 * time.Hour)) {
		if from.Equal(last.Truncate(24 * time.Hour)) {
			return from.Format("2 January 2006")
		}
		return from.Format("2 January 2006") + " to " + last.Format("2 January 2006")
	}
	// Cut short at now, so the end is a moment and not a whole day.
	return from.Format("2 January 2006") + " to " + until.Format("2 January 2006, 15:04") + " UTC"
}

// statement hands an admin a link to a treasury's statement for a period.
//
// Nothing is read here. The page fetches the file, and the server checks
// again that the admin who asked still is one, so a link outlives neither its
// fifteen minutes nor its asker's role. Within those it is a bearer link, like
// every other link here: whoever holds it can open it, which the reply says.
func (s *Service) statement(ctx context.Context, r *request) error {
	treasury, err := s.soleTreasury(ctx, r)
	if err != nil || treasury.ID == 0 {
		return err
	}

	text := strings.TrimSpace(r.msg.Options["period"])
	if text == "" {
		_, rest := named(r.msg, "treasury")
		text = strings.Join(rest, " ")
	}
	from, until, err := statementPeriod(text, time.Now())
	if errors.Is(err, errPeriod) {
		reason := strings.TrimPrefix(err.Error(), errPeriod.Error()+": ")
		return r.reply(ctx, fmt.Sprintf(
			"I can't make a statement for %q: %s.\n\nTry /statement for last month, or /statement 2026-11.",
			text, reason))
	}
	if err != nil {
		return err
	}

	link, err := r.links.IssueStatementLink(r.scope, treasury.ID, from, until, time.Now().Add(statementLinkLifetime))
	if err != nil {
		return err
	}
	return r.reply(ctx, fmt.Sprintf(
		"Statement of %s for %s (UTC).\n%s\n\n"+
			"Every movement in and out, with the opening and closing balance in each asset, "+
			"as a spreadsheet file. The link works for %d minutes, for anyone who has it, so don't forward it.",
		treasuryName(treasury), describePeriod(from, until), link, int(statementLinkLifetime.Minutes())))
}

// statementCommands are registered alongside the rest.
func (s *Service) statementCommands() []*command {
	return []*command{
		{
			name:        "statement",
			description: "Download the treasury's statement for a period, for reconciliation",
			options: []chat.Option{
				{Name: "period", Description: "2026-11, 2026-Q4, or 2026-11-01 to 2026-11-30. Leave out for last month", Type: chat.OptString},
				{Name: "treasury", Description: "Which treasury, if there are several", Type: chat.OptString},
			},
			// What a treasury paid and to whom is the workspace's books, which
			// is an admin's to hand to an accountant, not every member's.
			minRole: chat.RoleAdmin,
			run:     func(ctx context.Context, s *Service, r *request) error { return s.statement(ctx, r) },
		},
	}
}

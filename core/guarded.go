package core

import (
	"context"
	"fmt"
	"strings"

	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/contracts/smartaccount"
	"github.com/stelfin/stelfin/crosschain"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

// A guarded treasury from the chat: /create-treasury with alone:, then /pay,
// /rules and /deposit as for any other.
//
// What a member may pay alone is a rule in the treasury's own account, which
// the network checks. Nothing here checks it as well. A payment is built, the
// network is asked, and a refusal is put into words.

// defaultTogether is how many members a payment takes that nobody may make
// alone, when /create-treasury does not say.
const defaultTogether = 2

// signatories are the wallets of everyone here who may approve, and how many
// of those people have none. Read from the roles granted by name: a role a
// platform confers depends on who is speaking at the moment, and is not
// something to found a treasury on.
func (s *Service) signatories(ctx context.Context, r *request) (wallets []string, without int, err error) {
	everyone, err := s.store.Members(ctx, r.org.ID, 500)
	if err != nil {
		return nil, 0, err
	}
	for _, m := range everyone {
		if !m.Role.AtLeast(chat.RoleApprover) {
			continue
		}
		if !m.Member.HasAddress() {
			without++
			continue
		}
		wallets = append(wallets, m.Member.Address)
	}
	return wallets, without, nil
}

// createGuarded makes a treasury whose rules the network applies.
func (s *Service) createGuarded(
	ctx context.Context, r *request, label string, args map[string]string, recipients, beyond []string,
) error {
	for _, key := range []string{"voting", "timelock", "quorum", "approval"} {
		if _, ok := args[key]; ok {
			return r.reply(ctx, fmt.Sprintf(
				"A treasury with alone: isn't voted on, so %s: means nothing for it. "+
					"Leave out alone: for one its members vote in.", key))
		}
	}
	alone, err := money.Parse(args["alone"])
	if err != nil || alone <= 0 {
		return r.reply(ctx, amountRefusal(args["alone"], "what one member may pay alone in a day"))
	}
	together := defaultTogether
	if text, ok := args["together"]; ok {
		n, ok := smallCount(text)
		if !ok || n < 2 {
			return r.reply(ctx, fmt.Sprintf(
				"I couldn't read %q as how many members must sign together. It is 2 or more: together:2", text))
		}
		together = n
	}
	asset, err := s.sender.TreasuryAsset(args["asset"])
	if handled, failed := s.refusedOnChain(ctx, r, store.Treasury{Label: label}, err); handled || failed != nil {
		return failed
	}
	also, wrong, err := s.allowances(args["also"])
	if wrong != "" {
		return r.reply(ctx, wrong)
	}
	if handled, failed := s.refusedOnChain(ctx, r, store.Treasury{Label: label}, err); handled || failed != nil {
		return failed
	}
	wallets, without, err := s.signatories(ctx, r)
	if err != nil {
		return err
	}
	if len(wallets) < together {
		return r.reply(ctx, fmt.Sprintf(
			"That needs %d people to sign with, and %d here can. A signer is somebody with the approver "+
				"role and a wallet: /grant gives the role, and each person runs /link for the wallet.",
			together, len(wallets)))
	}
	identity, err := s.store.IdentityFor(ctx, r.org.ID, r.actor.Channel, r.actor.UserID)
	if err != nil {
		return err
	}
	state, err := s.sender.CreateGuardedTreasury(ctx, r.scope, api.CreateGuardedParams{
		Label: label, Members: wallets, Together: together, Alone: alone, Asset: asset,
		Also: also, Payees: recipients, Beyond: beyond, By: identity,
	})
	if handled, failed := s.refusedOnChain(ctx, r, store.Treasury{Label: label}, err); handled || failed != nil {
		return failed
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s is created, at\n%s\n\n", label, state.Treasury.Address)
	b.WriteString(s.describeGuarded(state))
	if without > 0 {
		fmt.Fprintf(&b, "\n\n%d approver(s) here had no wallet and were left out.", without)
	}
	b.WriteString("\n\nThe network checks every payment against these rules. stelfin is not one of the " +
		"signers, so it cannot pay anything out by itself, or change a rule. /deposit puts money in.")
	return r.reply(ctx, b.String())
}

// allowances reads also:, as in XLM=100,EURC:G…=50. wrong is what to say about
// a line that could not be read.
func (s *Service) allowances(text string) (out []api.Allowance, wrong string, err error) {
	for _, part := range strings.FieldsFunc(text, func(c rune) bool { return c == ',' || c == ';' }) {
		name, sum, ok := strings.Cut(part, "=")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Sprintf("I couldn't read %q as an asset and an amount of it. They look like also:XLM=100,EURC:G…=50", part), nil
		}
		alone, err := money.Parse(strings.TrimSpace(sum))
		if err != nil || alone <= 0 {
			return nil, amountRefusal(sum, "what one member may pay alone in a day"), nil
		}
		asset, err := s.sender.TreasuryAsset(name)
		if err != nil {
			return nil, "", err
		}
		out = append(out, api.Allowance{Asset: asset, Alone: alone})
	}
	return out, "", nil
}

// smallCount reads a count of people.
func smallCount(text string) (int, bool) {
	if len(text) == 0 || len(text) > 2 {
		return 0, false
	}
	n := 0
	for _, c := range text {
		if c < '0' || c > '9' {
			return 0, false
		}
		n = n*10 + int(c-'0')
	}
	return n, true
}

func (s *Service) describeGuarded(state *api.GuardedState) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Signers: %d", len(state.Members))
	for _, m := range state.Members {
		fmt.Fprintf(&b, "\n· %s", m)
	}
	for _, rule := range state.Rules {
		name := rule.Name
		who := "Any one of them alone may pay"
		if rule.Need != 1 {
			who = fmt.Sprintf("Any %d of them may pay", rule.Need)
		}
		left := rule.Spent.Limit - rule.Spent.InWindow
		if left < 0 {
			left = 0
		}
		fmt.Fprintf(&b, "\n\n%s up to %s %s in all, over %s", who, rule.Spent.Limit.Display(), name,
			window(rule.Spent.PeriodLedgers))
		switch {
		case !rule.Listed:
			b.WriteString(", to anybody.")
		case len(rule.Payees)+len(rule.Beyond) == 0:
			b.WriteString(", and at present to nobody.")
		default:
			b.WriteString(", and only to:")
			for _, to := range rule.Payees {
				fmt.Fprintf(&b, "\n· %s", to)
			}
			for _, to := range rule.Beyond {
				fmt.Fprintf(&b, "\n· %s (on %s)", crosschain.Display(to), crosschain.ChainName(to.Domain))
			}
		}
		fmt.Fprintf(&b, "\nLeft of that now: %s %s.", left.Display(), name)
	}
	if state.Together > 0 {
		fmt.Fprintf(&b, "\n\nAnything else, a change to these rules included, takes %d of them signing together.",
			state.Together)
	}
	if state.Unread > 0 {
		fmt.Fprintf(&b, "\n\nIt also has %d rule(s) I didn't write and can't put into words. "+
			"Look at the account itself before relying on what is above.", state.Unread)
	}
	return b.String()
}

// window says how long a number of ledgers is. A ledger closes about every
// five seconds, so it is about.
func window(ledgers uint32) string {
	if ledgers == smartaccount.DayLedgers {
		return "about a day"
	}
	return fmt.Sprintf("about %d minutes", uint64(ledgers)*5/60)
}

// payFromGuarded builds a payment for whoever asked to sign, if the treasury's
// rules let one member make it.
func (s *Service) payFromGuarded(ctx context.Context, r *request, treasury store.Treasury) error {
	if !r.member.HasAddress() {
		return s.needsWallet(ctx, r)
	}
	if parts := several(r.msg); parts != nil {
		return s.sendSeveral(ctx, r, treasury, parts)
	}
	p, ok, err := s.heldPayment(ctx, r, treasury)
	if err != nil || !ok {
		return err
	}
	if p.memo != "" {
		return r.reply(ctx, fmt.Sprintf(
			"A payment from %s can't carry a memo, so I haven't built that. Leave it out and ask again.",
			treasuryName(treasury)))
	}
	if p.beyond {
		return s.sendFromGuarded(ctx, r, treasury, p)
	}
	prepared, err := s.sender.PayGuarded(ctx, r.scope, treasury, r.member, p.asset, p.to, p.amount)
	if handled, failed := s.refusedOnChain(ctx, r, treasury, err); handled || failed != nil {
		return failed
	}
	return s.callLink(ctx, r, prepared,
		fmt.Sprintf("To pay %s from %s to\n%s", p.amount.Display(), treasuryName(treasury), p.to),
		"\n\nIts rules let you make this one alone, and the network checks them again when it is sent.")
}

// sendFromGuarded builds a payment to another chain.
func (s *Service) sendFromGuarded(ctx context.Context, r *request, treasury store.Treasury, p asked) error {
	sent, err := s.sender.SendGuarded(ctx, r.scope, treasury, r.member, []api.Outgoing{{To: p.to, Amount: p.amount}})
	if handled, failed := s.refusedOnChain(ctx, r, treasury, err); handled || failed != nil {
		return failed
	}
	return s.callLink(ctx, r, sent.PreparedCall,
		fmt.Sprintf("To send %s USDC from %s to\n%s\n\nThe bridge and delivery cost up to %s of it, so about %s arrives.",
			p.amount.Display(), treasuryName(treasury), p.to, sent.Fee.Display(), sent.Arrives.Display()),
		"\n\nIts rules let you make this one alone, and the network checks them again when it is sent. "+
			"It can't be called back once it is. The page tells you when it arrives.")
}

// several splits /pay 5 to base:0x…, 3 to arc:0x… into its payments, or answers
// nil for a line with one. A memo can have commas in it, and a line with one is
// left for whoever reads a single payment to refuse.
func several(m chat.Inbound) []string {
	extra, rest := named(m, "treasury", "asset")
	line := strings.Join(rest, " ")
	if amount, to := strings.TrimSpace(m.Options["amount"]), strings.TrimSpace(m.Options["to"]); amount != "" && to != "" {
		line = amount + " to " + to
	}
	if !strings.Contains(line, ",") || m.Options["memo"] != "" || strings.Contains(strings.ToLower(line), "memo:") {
		return nil
	}
	var parts []string
	for _, part := range strings.Split(line, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		if asset := extra["asset"]; asset != "" {
			part += " asset:" + asset
		}
		parts = append(parts, part)
	}
	return parts
}

// sendSeveral builds several payments to other chains as one, so that one
// signature makes all of them.
func (s *Service) sendSeveral(ctx context.Context, r *request, treasury store.Treasury, parts []string) error {
	var (
		payments []api.Outgoing
		total    money.Stroops
		b        strings.Builder
	)
	for _, part := range parts {
		one := *r
		one.msg.Options, one.msg.Args = nil, part
		p, ok, err := s.heldPayment(ctx, &one, treasury)
		if err != nil || !ok {
			return err
		}
		if p.memo != "" {
			return r.reply(ctx, fmt.Sprintf("I couldn't read %q as one payment. Several look like: "+
				"/pay 5 to base:0x…, 3 to arc:0x…", part))
		}
		if !p.beyond {
			return r.reply(ctx, "I can only put payments to other chains together. Those on Stellar go one at a time, "+
				"so ask for each of those by itself.")
		}
		payments = append(payments, api.Outgoing{To: p.to, Amount: p.amount})
		total += p.amount
		fmt.Fprintf(&b, "\n· %s to %s", p.amount.Display(), p.to)
	}
	sent, err := s.sender.SendGuarded(ctx, r.scope, treasury, r.member, payments)
	if handled, failed := s.refusedOnChain(ctx, r, treasury, err); handled || failed != nil {
		return failed
	}
	return s.callLink(ctx, r, sent.PreparedCall,
		fmt.Sprintf("To send %s USDC from %s, as %d payments:%s\n\nThe bridge and delivery cost up to %s of it, so about %s arrives.",
			total.Display(), treasuryName(treasury), len(payments), b.String(), sent.Fee.Display(), sent.Arrives.Display()),
		"\n\nIts rules let you make these alone, and one signature makes all of them. The network checks each one, "+
			"and if it refuses any, none is sent. They can't be called back once they are. The page tells you as each arrives.")
}

// guardRefusalText is what a guarded treasury's refusal means to the person who
// ran into it.
func guardRefusalText(code api.GuardCode, treasury store.Treasury, member store.Member) string {
	name := treasuryName(treasury)
	const more = " It would take several of its members signing together, which I can't collect from here yet."
	switch code {
	case api.GuardOverLimit:
		return fmt.Sprintf(
			"The network refused that: it is more than %s lets one member pay alone for now. "+
				"/rules shows the limit and what is left of it.", name) + more
	case api.GuardPayeeNotListed:
		return fmt.Sprintf(
			"The network refused that: the address isn't one a member of %s may pay alone. "+
				"/rules lists the ones that are.", name) + more
	case api.GuardNotSigner:
		return fmt.Sprintf(
			"Your wallet %s isn't one of the signers of %s, so the network won't take that from you. "+
				"/rules lists who they are.", member.Address, name)
	case api.GuardHistoryFull:
		return fmt.Sprintf(
			"%s has made as many separate payments as its limit can keep count of in one window. "+
				"It can pay again as the earlier ones pass out of it.", name)
	default:
		return fmt.Sprintf("The treasury's own rules refused that, with a code I don't have words for (%d).", code)
	}
}

// guardedRules shows what a guarded treasury allows, as the network has it.
func (s *Service) guardedRules(ctx context.Context, r *request, treasury store.Treasury) error {
	state, err := s.sender.GuardedTreasuryState(ctx, r.scope, treasury)
	if handled, failed := s.refusedOnChain(ctx, r, treasury, err); handled || failed != nil {
		return failed
	}
	return r.reply(ctx, fmt.Sprintf(
		"%s, at\n%s\n\n%s\n\nRead from the network just now, which is what applies them.",
		treasuryName(treasury), treasury.Address, s.describeGuarded(state)))
}

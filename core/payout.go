package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stelfin/stelfin/anchor"
	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

// Payouts is paying a bank account through an anchor.
type Payouts interface {
	StartPayout(ctx context.Context, scope api.Scope, p api.StartPayoutParams) (store.Payout, string, error)
	Payout(ctx context.Context, scope api.Scope, id int64) (store.Payout, error)
	ProposePayout(ctx context.Context, scope api.Scope, id int64, by store.MemberID) (*api.ProposalView, store.Payout, error)
}

func (s *Service) payoutCommands() []*command {
	return []*command{{
		name:        "payout",
		description: "Pay a bank account from the treasury, through an anchor",
		options: []chat.Option{
			{Name: "amount", Description: "How much to send, to start a payout", Type: chat.OptString},
			{Name: "id", Description: "The number of a payout already started", Type: chat.OptString},
			{Name: "treasury", Description: "Which treasury, when there is more than one", Type: chat.OptString},
		},
		minRole: chat.RoleProposer,
		needs:   needsPayouts,
		run:     func(ctx context.Context, s *Service, r *request) error { return s.payout(ctx, r) },
	}}
}

const payoutUsage = "Pay a bank account in two steps:\n\n" +
	"· /payout 250 starts one and gives you the anchor's form for the bank details.\n" +
	"· /payout #3 puts it to the signers once the anchor is ready."

// payout handles "/payout 250" and "/payout #3".
func (s *Service) payout(ctx context.Context, r *request) error {
	args, rest := named(r.msg, "amount", "id", "treasury")
	amount, number := args["amount"], args["id"]
	if amount == "" && number == "" && len(rest) == 1 {
		if strings.HasPrefix(rest[0], "#") {
			number = rest[0]
		} else {
			amount = rest[0]
		}
	}
	switch {
	case number != "":
		id, err := strconv.ParseInt(strings.TrimPrefix(number, "#"), 10, 64)
		if err != nil || id <= 0 {
			return r.reply(ctx, payoutUsage)
		}
		return s.proposePayout(ctx, r, id)
	case amount != "":
		return s.startPayout(ctx, r, amount)
	}
	return r.reply(ctx, payoutUsage)
}

func (s *Service) startPayout(ctx context.Context, r *request, text string) error {
	amount, err := money.Parse(text)
	if err != nil {
		return r.reply(ctx, amountRefusal(text, "an amount"))
	}
	if amount <= 0 {
		return r.reply(ctx, "A payment has to be for more than nothing.")
	}
	treasury, err := s.soleTreasury(ctx, r)
	if err != nil || treasury.ID == 0 {
		return err
	}
	if treasury.Kind == store.TreasuryContract {
		return r.reply(ctx, "Payouts are paid from an account treasury, and this one is held by a contract.")
	}
	payout, link, err := s.payouts.StartPayout(ctx, r.scope, api.StartPayoutParams{
		Treasury: treasury.ID, Amount: amount, CreatedBy: r.member.ID, From: r.msg.Conversation,
		UserID: r.actor.UserID,
	})
	var over *api.CeilingError
	if errors.As(err, &over) {
		return r.reply(ctx, overCeilingReply(over))
	}
	if err != nil {
		return s.payoutRefused(ctx, r, treasury, err)
	}
	return r.reply(ctx, fmt.Sprintf(
		"Payout #%d of %s is open with %s.\n\n"+
			"Give the anchor the bank details here. This link is yours, and stelfin never sees what you "+
			"type into it:\n%s\n\nWhen you have, run /payout #%d to see the quote and put it to the signers. "+
			"Nothing has moved.",
		payout.ID, amount.Display(), payout.Anchor, link, payout.ID))
}

func (s *Service) proposePayout(ctx context.Context, r *request, id int64) error {
	view, payout, err := s.payouts.ProposePayout(ctx, r.scope, id, r.member.ID)
	var treasury store.Treasury
	if view != nil {
		treasury = view.Treasury
	}
	if err != nil {
		if errors.Is(err, api.ErrPayoutNotReady) {
			return r.reply(ctx, fmt.Sprintf(
				"The anchor isn't waiting for payout #%d's money yet: it says %q. Finish its form, "+
					"then run /payout #%d again.", id, payout.Status, id))
		}
		return s.payoutRefused(ctx, r, treasury, err)
	}
	link, err := r.links.IssueApproveLink(r.scope, view.Proposal.ID, time.Now().Add(approveLinkLifetime))
	if err != nil {
		return err
	}
	return r.reply(ctx, fmt.Sprintf(
		"Proposal #%d, payout #%d from %s.\n\n%s\nSign by %s UTC.\n\n"+
			"It needs signing weight %d and has %d. Sign it here:\n%s\n\n"+
			"Everyone else signing runs /approve %d, and /execute %d submits it.%s",
		view.Proposal.ID, payout.ID, treasuryName(treasury), payoutTerms(payout),
		view.Proposal.ExpiresAt.UTC().Format("2 Jan 2006 15:04"),
		view.Need, view.Have, link, view.Proposal.ID, view.Proposal.ID, policyLine(view)))
}

// payoutTerms is what the anchor said it charges and pays.
func payoutTerms(p store.Payout) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Sent: %s\n", p.Amount.Display())
	if p.Receives != "" {
		fmt.Fprintf(&b, "Payee receives: %s\n", p.Receives)
	}
	if p.Fee != "" {
		fmt.Fprintf(&b, "Anchor's fee: %s\n", p.Fee)
	}
	if p.Price != "" {
		fmt.Fprintf(&b, "Quoted rate: %s, good until %s UTC\n",
			p.Price, p.QuoteExpires.Format("2 Jan 2006 15:04"))
	}
	if p.Stated != "" {
		fmt.Fprintf(&b, "Note: the anchor's own record of this payment says %s. "+
			"That differs from its quote; check before signing.\n", p.Stated)
	}
	return b.String()
}

func (s *Service) payoutRefused(ctx context.Context, r *request, treasury store.Treasury, err error) error {
	switch {
	case errors.Is(err, store.ErrNoPayout):
		return r.reply(ctx, "There's no payout with that number here.")
	case errors.Is(err, api.ErrPayoutsOff):
		return r.reply(ctx, "Bank payouts aren't set up on this deployment.")
	case errors.Is(err, api.ErrReadOnly):
		return r.reply(ctx, readOnlyReply)
	case errors.Is(err, api.ErrQuoteExpired):
		return r.reply(ctx, "The anchor's quote has expired, so nothing was proposed. "+
			"I don't ask for a new rate by myself: start again with /payout <amount>.")
	case errors.Is(err, api.ErrPayoutProposed):
		return r.reply(ctx, "That payout is already with the signers, or has been paid. /proposals shows it.")
	case errors.Is(err, api.ErrPayoutChanged):
		return r.reply(ctx, "I haven't proposed that: "+
			strings.TrimPrefix(err.Error(), api.ErrPayoutChanged.Error()+": ")+
			". Start again with /payout <amount>.")
	case errors.Is(err, store.ErrProposalAlreadyOpen):
		return r.reply(ctx, "That treasury already has a proposal open. Finish or /cancel it, then run this again.")
	}
	if reply, ok := policyRefusal(treasury, err); ok {
		return r.reply(ctx, "I haven't put that to the signers. "+reply)
	}
	return err
}

// PayoutProgress words a change in a payout's status, for the place it was
// asked for. It carries no link and nothing about the payee.
func PayoutProgress(p store.Payout) string {
	switch p.Status {
	case anchor.StatusAwaitingPayment:
		if p.Proposal == 0 {
			return fmt.Sprintf("Payout #%d: the anchor is ready. Run /payout #%d to put it to the signers.",
				p.ID, p.ID)
		}
		return fmt.Sprintf("Payout #%d: the anchor is waiting for the money. Proposal #%d pays it.", p.ID, p.Proposal)
	case anchor.StatusCompleted:
		if p.Stated != "" {
			return fmt.Sprintf("Payout #%d is complete. Its quote was %s; the anchor's record says %s.",
				p.ID, p.Receives, p.Stated)
		}
		return fmt.Sprintf("Payout #%d is complete: the anchor reports the payee was paid %s.", p.ID, p.Receives)
	}
	return fmt.Sprintf("Payout #%d: the anchor reports %q.", p.ID, p.Status)
}

package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/stellar/go-stellar-sdk/strkey"

	"github.com/stelfin/stelfin/api"
	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/money"
	"github.com/stelfin/stelfin/ledger/store"
)

// policyLinkLifetime bounds the link a policy change is signed through. As
// long as a grant's: several people pass one envelope between them.
const policyLinkLifetime = grantLinkLifetime

const policyUsage = "Change it with:\n" +
	"/policy tier 10000 signers 2\n" +
	"/policy tier 50000 role admin\n" +
	"/policy tier 10000 off\n" +
	"/policy payee add acme G…\n" +
	"/policy payee remove acme\n" +
	"/policy outside refuse (or extra, or allow)\n" +
	"/policy hold 2d (or 12h, or none)"

// enforcedNote is said wherever the rules are shown. On a classic multisig the
// network does not know them, and a person should not have to read the code
// to find that out.
const enforcedNote = "Where it is enforced: by stelfin, before it proposes or submits a payment. " +
	"The network does not know these rules, so a signer using another wallet can still sign and " +
	"submit anything the account's own thresholds allow."

// policy shows a treasury's approval policy, or puts a change to its signers.
func (s *Service) policy(ctx context.Context, r *request) error {
	treasury, err := s.soleTreasury(ctx, r)
	if err != nil || treasury.ID == 0 {
		return err
	}
	if treasury.Kind == store.TreasuryGuarded {
		return r.reply(ctx, fmt.Sprintf(
			"%s carries its rules itself, and the network applies them, so stelfin keeps no approval "+
				"policy of its own for it. /rules shows them.", treasuryName(treasury)))
	}
	if treasury.Kind != store.TreasuryClassic {
		return r.reply(ctx, fmt.Sprintf(
			"%s is held by a contract. Its members' votes and its waiting period are its rules, "+
				"and the network enforces them, so stelfin keeps no approval policy of its own for it.",
			treasuryName(treasury)))
	}

	state, err := s.sender.Policy(ctx, r.scope, treasury.ID)
	if err != nil {
		return err
	}

	text := strings.TrimSpace(r.msg.Options["change"])
	if text == "" {
		_, rest := named(r.msg, "treasury")
		text = strings.Join(rest, " ")
	}
	if text == "" {
		return r.reply(ctx, describePolicy(state)+"\n\n"+enforcedNote+"\n\n"+policyUsage)
	}

	if !r.role.AtLeast(chat.RoleAdmin) {
		return r.reply(ctx, "Asking for a change to the approval policy needs the admin role here. "+
			"The treasury's signers then decide whether it is made.")
	}
	if s.challenges == nil {
		return r.reply(ctx, "Changing the approval policy takes signatures, and signing isn't available on this deployment yet.")
	}

	var rules store.ApprovalRules
	if state.Policy != nil {
		rules = state.Policy.Rules
	}
	changed, what, err := applyPolicyChange(rules, strings.Fields(text))
	if err != nil {
		return r.reply(ctx, err.Error()+"\n\n"+policyUsage)
	}

	identity, err := s.store.IdentityFor(ctx, r.org.ID, r.actor.Channel, r.actor.UserID)
	if err != nil {
		return err
	}
	request, err := s.sender.PreparePolicy(ctx, r.scope, identity, r.member.ID, treasury.ID, changed)
	if errors.Is(err, api.ErrBadPolicy) {
		return r.reply(ctx, "That would not be a policy I can put to the signers: "+
			strings.TrimPrefix(err.Error(), api.ErrBadPolicy.Error()+": ")+".")
	}
	if err != nil {
		return err
	}
	link, err := r.links.IssueLinkLink(r.scope, request.Challenge.Hash, time.Now().Add(policyLinkLifetime))
	if err != nil {
		return err
	}
	return r.reply(ctx, fmt.Sprintf(
		"This asks the signers of %s to %s. As version %d, the whole policy reads:\n\n%s\n"+
			"It takes the signing weight a payment takes, and nothing changes until they have signed. "+
			"The page shows the policy and checks the envelope commits to exactly it:\n%s\n\n"+
			"The link expires in %d minutes. Pass the envelope from the page to the other signers, "+
			"not this link. Asking for another change before this one is signed replaces it.",
		treasuryName(treasury), what, request.Version, humanStatement(request.Statement), link,
		int(policyLinkLifetime.Minutes())))
}

// applyPolicyChange applies one change, as typed, to a copy of rules, and
// says what it does in words.
func applyPolicyChange(rules store.ApprovalRules, words []string) (store.ApprovalRules, string, error) {
	out := store.ApprovalRules{
		Tiers:   append([]store.PolicyTier(nil), rules.Tiers...),
		Payees:  append([]store.PolicyPayee(nil), rules.Payees...),
		Outside: rules.Outside,
		Hold:    rules.Hold,
	}
	if len(words) == 0 {
		return out, "", errors.New("Which change?")
	}
	switch strings.ToLower(words[0]) {
	case "tier":
		return tierChange(out, words[1:])
	case "payee":
		return payeeChange(out, words[1:])
	case "outside":
		if len(words) != 2 {
			return out, "", errors.New("Say what a payment to someone not listed gets: refuse, extra or allow.")
		}
		switch v := strings.ToLower(words[1]); v {
		case store.OutsideRefuse:
			out.Outside = v
			return out, "refuse payments to anyone not on the payee list", nil
		case store.OutsideExtra:
			out.Outside = v
			return out, "ask one more signer for a payment to anyone not on the payee list", nil
		case store.OutsideAllow:
			out.Outside = v
			return out, "treat a payment to anyone not on the payee list like any other", nil
		}
		return out, "", fmt.Errorf("I don't know %q. A payment to someone not listed can be refused, need an extra signer, or be allowed.", words[1])
	case "hold":
		if len(words) != 2 {
			return out, "", errors.New("Say how long a new payee waits, like 2d, 12h or none.")
		}
		d, err := parseHold(words[1])
		if err != nil {
			return out, "", err
		}
		out.Hold = d
		if d == 0 {
			return out, "let a new payee be paid as soon as they are listed", nil
		}
		return out, "make a new payee wait " + strings.TrimPrefix(holdWords(d), "for ") + " before they can be paid", nil
	}
	return out, "", fmt.Errorf("I don't know the change %q.", words[0])
}

func tierChange(rules store.ApprovalRules, words []string) (store.ApprovalRules, string, error) {
	if len(words) < 2 {
		return rules, "", errors.New("A tier is an amount and what a payment over it needs.")
	}
	above, err := money.Parse(words[0])
	if err != nil || above < 0 {
		return rules, "", errors.New(amountRefusal(words[0], "an amount"))
	}
	kept := rules.Tiers[:0]
	for _, t := range rules.Tiers {
		if t.Above != above {
			kept = append(kept, t)
		}
	}
	rules.Tiers = kept

	if len(words) == 2 && (strings.EqualFold(words[1], "off") || strings.EqualFold(words[1], "none")) {
		return rules, "drop the tier over " + above.Display(), nil
	}
	tier := store.PolicyTier{Above: above}
	for i := 1; i < len(words); i += 2 {
		if i+1 >= len(words) {
			return rules, "", errors.New("Each of signers and role needs a value, like signers 2 or role admin.")
		}
		switch key, value := strings.ToLower(words[i]), strings.ToLower(words[i+1]); key {
		case "signers":
			n, err := strconv.Atoi(value)
			if err != nil || n < 1 {
				return rules, "", fmt.Errorf("I couldn't read %q as a number of signers.", words[i+1])
			}
			tier.Signers = n
		case "role":
			switch value {
			case "admin":
				tier.Role = chat.RoleAdmin
			case "approver":
				tier.Role = chat.RoleApprover
			default:
				return rules, "", fmt.Errorf("A tier can ask for an admin or an approver, not %q.", words[i+1])
			}
		default:
			return rules, "", fmt.Errorf("A tier asks for signers or a role, not %q.", words[i])
		}
	}
	rules.Tiers = append(rules.Tiers, tier)
	return rules, "ask " + strings.TrimPrefix(tierNeeds(tier), "needs ") + " for a payment over " + above.Display(), nil
}

func payeeChange(rules store.ApprovalRules, words []string) (store.ApprovalRules, string, error) {
	if len(words) == 0 {
		return rules, "", errors.New("Add or remove a payee.")
	}
	switch strings.ToLower(words[0]) {
	case "add":
		if len(words) != 3 {
			return rules, "", errors.New("A payee is a one-word name and a G… address.")
		}
		name, address := strings.ToLower(words[1]), words[2]
		if !strkey.IsValidEd25519PublicKey(address) {
			return rules, "", fmt.Errorf("%q isn't a Stellar account. It needs to be a G… address.", address)
		}
		for _, p := range rules.Payees {
			if p.Name == name || p.Address == address {
				return rules, "", fmt.Errorf("%s is already listed as %s.", p.Address, p.Name)
			}
		}
		rules.Payees = append(rules.Payees, store.PolicyPayee{Name: name, Address: address})
		return rules, fmt.Sprintf("add %s (%s) to the payee list", name, address), nil
	case "remove":
		if len(words) != 2 {
			return rules, "", errors.New("Name the payee to remove.")
		}
		name := strings.ToLower(words[1])
		for i, p := range rules.Payees {
			if p.Name == name {
				rules.Payees = append(rules.Payees[:i:i], rules.Payees[i+1:]...)
				return rules, "take " + name + " off the payee list", nil
			}
		}
		return rules, "", fmt.Errorf("There's no payee called %q on the list.", words[1])
	}
	return rules, "", fmt.Errorf("Add or remove a payee, not %q.", words[0])
}

// parseHold reads a wait: a number of days or hours, or none.
func parseHold(text string) (time.Duration, error) {
	text = strings.ToLower(text)
	if text == "none" || text == "0" || text == "off" {
		return 0, nil
	}
	unit := time.Duration(0)
	switch {
	case strings.HasSuffix(text, "d"):
		unit = 24 * time.Hour
	case strings.HasSuffix(text, "h"):
		unit = time.Hour
	}
	if unit == 0 {
		return 0, fmt.Errorf("I couldn't read %q as a wait. Days or hours, like 2d or 12h, or none.", text)
	}
	n, err := strconv.Atoi(text[:len(text)-1])
	if err != nil || n < 1 {
		return 0, fmt.Errorf("I couldn't read %q as a wait. Days or hours, like 2d or 12h, or none.", text)
	}
	return time.Duration(n) * unit, nil
}

func holdWords(d time.Duration) string {
	switch {
	case d%(24*time.Hour) == 0 && d/(24*time.Hour) == 1:
		return "for 1 day"
	case d%(24*time.Hour) == 0:
		return fmt.Sprintf("for %d days", d/(24*time.Hour))
	case d/time.Hour == 1:
		return "for 1 hour"
	}
	return fmt.Sprintf("for %d hours", d/time.Hour)
}

func tierNeeds(t store.PolicyTier) string {
	var needs []string
	if t.Signers == 1 {
		needs = append(needs, "1 signer")
	} else if t.Signers > 1 {
		needs = append(needs, fmt.Sprintf("%d different signers", t.Signers))
	}
	if t.Role != chat.RoleNone {
		needs = append(needs, "a signer with the "+t.Role.String()+" role")
	}
	return "needs " + strings.Join(needs, " and ")
}

// describePolicy says a treasury's policy as it stands, in a chat reply.
func describePolicy(state *api.PolicyState) string {
	name := treasuryName(state.Treasury)
	if state.Policy == nil {
		return fmt.Sprintf("%s has no approval policy. The network's signing weight decides every payment, "+
			"and anyone can be paid.", name)
	}
	p := state.Policy
	rules := p.Rules
	var b strings.Builder
	fmt.Fprintf(&b, "Approval policy for %s, version %d, in force since %s UTC, signed by %d of its signers.\n",
		name, p.Version, p.InForceAt.Format("2 Jan 2006 15:04"), len(p.SignedBy))

	if len(rules.Tiers) == 0 {
		b.WriteString("\n· No tiers: the network's signing weight decides every amount.")
	}
	for _, t := range rules.Tiers {
		fmt.Fprintf(&b, "\n· A payment over %s %s %s.", t.Above.Display(), state.Asset, tierNeeds(t))
	}
	switch rules.Outside {
	case store.OutsideRefuse:
		b.WriteString("\n· A payment to anyone not on the payee list is refused.")
	case store.OutsideExtra:
		b.WriteString("\n· A payment to anyone not on the payee list needs one more signer than it otherwise would.")
	default:
		b.WriteString("\n· A payment to anyone not on the payee list is treated like any other.")
	}
	if rules.Hold > 0 {
		fmt.Fprintf(&b, "\n· A new payee waits %s before they can be paid.", strings.TrimPrefix(holdWords(rules.Hold), "for "))
	}

	if len(rules.Payees) == 0 {
		b.WriteString("\n\nThe payee list is empty.")
		return b.String()
	}
	b.WriteString("\n\nPayees:")
	now := time.Now()
	for _, payee := range rules.Payees {
		when := "payable now"
		if from, ok := state.PayableFrom[payee.Address]; !ok || now.Before(from) {
			when = "payable from " + from.UTC().Format("2 Jan 15:04") + " UTC"
		}
		fmt.Fprintf(&b, "\n· %s %s, %s", payee.Name, payee.Address, when)
	}
	return b.String()
}

// policyRefusal words what a treasury's policy says about a payment, for a
// chat reply. ok is false for an error that is not the policy's.
func policyRefusal(treasury store.Treasury, err error) (reply string, ok bool) {
	var hold *api.PayeeOnHoldError
	var short *api.PolicyError
	if reply, ok := screeningRefusal(err); ok {
		return reply, true
	}
	switch {
	case errors.As(err, &hold):
		return fmt.Sprintf(
			"%s was added to %s's payee list recently and can be paid from %s UTC. The wait is the "+
				"treasury's approval policy, so a payee added by mistake can be caught before any money moves.",
			hold.Payee.Name, treasuryName(treasury), hold.Until.UTC().Format("2 Jan 2006 15:04")), true
	case errors.Is(err, api.ErrPayeeNotListed):
		return fmt.Sprintf(
			"That address isn't on %s's payee list, and its approval policy refuses payments to anyone "+
				"who isn't. An admin can ask its signers to add them: /policy payee add name G…",
			treasuryName(treasury)), true
	case errors.As(err, &short):
		return fmt.Sprintf(
			"It has the signing weight the network asks for, but %s's approval policy asks for more: %s.\n\n"+
				"The signatures it has are kept. Once enough more are added, run /execute again. /policy shows the rules.",
			treasuryName(treasury), strings.TrimPrefix(short.Error(), api.ErrPolicyNotMet.Error()+": it needs ")), true
	}
	return "", false
}

// policyLine adds what a proposal's policy asks for beyond the network, when
// it asks for anything, to a reply about signing it.
func policyLine(view *api.ProposalView) string {
	c := view.Policy
	if c == nil || (c.Signers == 0 && c.Role == chat.RoleNone) {
		return ""
	}
	tier := store.PolicyTier{Signers: c.Signers, Role: c.Role}
	return fmt.Sprintf("\n\nThis treasury's approval policy also asks for %s to sign it, "+
		"before it is submitted. Signed so far by %d.",
		strings.TrimPrefix(tierNeeds(tier), "needs "), c.HaveSigners)
}

// policyCommands are registered alongside the rest.
func (s *Service) policyCommands() []*command {
	return []*command{
		{
			name:        "policy",
			description: "Show the treasury's approval rules, or ask its signers to change them",
			options: []chat.Option{
				{Name: "change", Description: "Like: tier 10000 signers 2, payee add acme G…, outside refuse, hold 2d", Type: chat.OptString},
				{Name: "treasury", Description: "Which treasury, if there are several", Type: chat.OptString},
			},
			// Anyone with a role can read the rules they are held to. Asking
			// for a change is an admin's, checked in the handler; making it is
			// the treasury's signers'.
			minRole: chat.RoleObserver,
			run:     func(ctx context.Context, s *Service, r *request) error { return s.policy(ctx, r) },
		},
	}
}

// screeningRefusal words what payee screening says, for a chat reply. ok is
// false for an error that is not screening's.
func screeningRefusal(err error) (reply string, ok bool) {
	var hit *api.PayeeScreenedError
	switch {
	case errors.As(err, &hit):
		reply = fmt.Sprintf("%s is on this deployment's sanctions list, so it can't be paid.", hit.Address)
		if hit.Label != "" {
			reply += " The list says: " + hit.Label + "."
		}
		return reply + " Tell whoever runs stelfin for you if you think that is a mistake.", true
	case errors.Is(err, api.ErrScreeningUnavailable):
		return "Payees are screened here and the sanctions list can't be used right now, so no " +
			"payment can go ahead. Whoever runs stelfin for you needs to update it.", true
	}
	return "", false
}

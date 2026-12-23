package core

import "testing"

func TestSlashAmountRefusals(t *testing.T) {
	h := newHarness(t, true)
	space := nextSpace()
	adminWithTreasury(t, h, space)

	for _, tc := range []struct {
		command, args, context, hint string
	}{
		{"pay", "1,000 to GABC", `"1,000" as an amount`, "comma"},
		{"swap", "5k XLM to USDC", `"5k" as an amount to swap`, "suffix"},
		{"swap", "5 XLM to USDC min:2M", `"2M" as the least you'd accept`, "suffix"},
		{"pay", "1.12345678 to GABC", `"1.12345678" as an amount`, "seven decimal places"},
		{"limits", "payment abc", `"abc" as an amount`, `"none"`},
		{"policy", "tier -5 signers 2", `"-5" as an amount`, "negative"},
	} {
		t.Run(tc.command+" "+tc.args, func(t *testing.T) {
			body := h.say(t, space, tc.command, tc.args)
			mentions(t, body, tc.context, tc.hint, "digits", "1000.50")
		})
	}
}

func TestContractAmountRefusals(t *testing.T) {
	h := newHarness(t, true)
	space := nextSpace()
	heldByContract(t, h, space)

	mentions(t, h.say(t, space, "rules", "limit:1,000"), "spending allowance", "comma")
	mentions(t, h.say(t, space, "pay", "5k to GABC"), "suffix", "1000.50")
	mentions(t, h.say(t, space, "spend", "1.12345678 to GABC"), "seven decimal places")
	mentions(t, h.say(t, space, "deposit", "abc XLM"), "digits", "1000.50")
}

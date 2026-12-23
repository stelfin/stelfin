package core

import (
	"fmt"
	"strings"
)

// Explain the format without guessing a different amount for the caller.
func amountRefusal(text, purpose string) string {
	reply := fmt.Sprintf("I couldn't read %q as %s. ", text, purpose)
	switch lower := strings.ToLower(text); {
	case strings.Contains(text, ","):
		reply += "Leave out commas. "
	case strings.HasSuffix(lower, "k"), strings.HasSuffix(lower, "m"):
		reply += "Write the full number without a k or m suffix. "
	case strings.HasPrefix(text, "-"):
		reply += "Amounts can't be negative. "
	}
	return reply + "Use digits with an optional decimal point and up to seven decimal places, like 1000 or 1000.50."
}

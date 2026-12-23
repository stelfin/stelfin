package discord

import (
	"fmt"
	"regexp"
	"unicode"
	"unicode/utf8"

	"github.com/stelfin/stelfin/chat"
)

// Go spells the two Unicode script categories out instead of using sc=.
var chatInputName = regexp.MustCompile(`^[-_ʼ\p{L}\p{N}\p{Devanagari}\p{Thai}]{1,32}$`)

func validChatInputName(name string) bool {
	if !chatInputName.MatchString(name) {
		return false
	}
	for _, r := range name {
		if unicode.ToLower(r) != r {
			return false
		}
	}
	return true
}

// ValidateCommands checks the global chat-input catalog before bulk registration.
// See https://docs.discord.com/developers/interactions/application-commands.
func ValidateCommands(cmds []chat.Command) error {
	if len(cmds) > 100 {
		return fmt.Errorf("discord: catalog has %d global chat-input commands (maximum 100)", len(cmds))
	}
	for _, c := range cmds {
		if !validChatInputName(c.Name) {
			return fmt.Errorf("discord: command %q must be 1–32 characters and follow lowercase chat-input naming rules", c.Name)
		}
		if n := utf8.RuneCountInString(c.Description); n < 1 || n > 100 {
			return fmt.Errorf("discord: command %q description has %d characters (want 1–100)", c.Name, n)
		}
		if len(c.Options) > 25 {
			return fmt.Errorf("discord: command %q has %d options (maximum 25)", c.Name, len(c.Options))
		}
		optional := false
		for _, o := range c.Options {
			if !validChatInputName(o.Name) {
				return fmt.Errorf("discord: command %q option %q must be 1–32 characters and follow lowercase chat-input naming rules", c.Name, o.Name)
			}
			if n := utf8.RuneCountInString(o.Description); n < 1 || n > 100 {
				return fmt.Errorf("discord: command %q option %q description has %d characters (want 1–100)", c.Name, o.Name, n)
			}
			if o.Required && optional {
				return fmt.Errorf("discord: command %q required option %q must precede optional options", c.Name, o.Name)
			}
			optional = optional || !o.Required
		}
	}
	return nil
}

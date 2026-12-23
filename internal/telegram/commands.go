package telegram

import (
	"fmt"
	"regexp"
	"unicode/utf8"

	"github.com/stelfin/stelfin/chat"
)

var botCommandName = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// ValidateCommands checks the workspace menus before they are sent to the Bot API.
// See https://core.telegram.org/bots/api#botcommand and #setmycommands.
func ValidateCommands(cmds []chat.Command) error {
	// The administrator scope receives the full catalog, even if the menu
	// for ordinary members is smaller. Private chats get a separate fixed menu.
	if len(cmds) > 100 {
		return fmt.Errorf("telegram: administrator menu has %d commands (maximum 100 per scope)", len(cmds))
	}
	for _, c := range cmds {
		name := wireName(c.Name)
		if !botCommandName.MatchString(name) {
			return fmt.Errorf("telegram: command %q (wire name %q) must have 1–32 lowercase ASCII letters, digits or underscores", c.Name, name)
		}
		if n := utf8.RuneCountInString(c.Description); n < 1 || n > 256 {
			return fmt.Errorf("telegram: command %q description has %d characters (want 1–256)", c.Name, n)
		}
	}
	return nil
}

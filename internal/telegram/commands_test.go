package telegram

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stelfin/stelfin/chat"
)

func TestValidateCommands(t *testing.T) {
	full := make([]chat.Command, 101)
	for i := range full {
		full[i] = chat.Command{Name: fmt.Sprintf("cmd_%d", i), Description: "A command", MinRole: chat.RoleAdmin}
	}
	for _, tt := range []struct {
		name string
		cmds []chat.Command
		want string
	}{
		{"normalizes wire name", []chat.Command{{Name: "Link-Code", Description: "Show a code"}}, ""},
		{"maximum lengths", []chat.Command{{Name: strings.Repeat("a", 32), Description: strings.Repeat("文", 256)}}, ""},
		{"maximum scope size", full[:100], ""},
		{"too many commands in admin scope", full, "maximum 100 per scope"},
		{"empty name", []chat.Command{{Description: "Show a code"}}, "wire name"},
		{"long name", []chat.Command{{Name: strings.Repeat("a", 33), Description: "Show a code"}}, "1–32"},
		{"non-ASCII name", []chat.Command{{Name: "café", Description: "Show a code"}}, "wire name"},
		{"bad punctuation", []chat.Command{{Name: "link.code", Description: "Show a code"}}, "wire name"},
		{"empty description", []chat.Command{{Name: "link-code"}}, `command "link-code" description`},
		{"long description", []chat.Command{{Name: "link-code", Description: strings.Repeat("文", 257)}}, "1–256"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateCommands(tt.cmds)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("ValidateCommands() = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestRegisterCommandsRejectsInvalidCatalogBeforeAPI(t *testing.T) {
	api := newStubAPI(t)
	tr := newTransport(t, api)
	cmds := []chat.Command{
		{Name: "help", Description: "Show help"},
		{Name: "broken", MinRole: chat.RoleAdmin},
	}
	want := ValidateCommands(cmds)
	if err := tr.RegisterCommands(t.Context(), cmds); want == nil || err == nil || err.Error() != want.Error() {
		t.Fatalf("RegisterCommands() = %v, want validation error %v", err, want)
	}
	if n := len(api.callsTo("setMyCommands")); n != 0 {
		t.Errorf("made %d API calls for an invalid catalog", n)
	}
}

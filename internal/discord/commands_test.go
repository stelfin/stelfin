package discord

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stelfin/stelfin/chat"
)

func TestValidateCommands(t *testing.T) {
	full := make([]chat.Command, 101)
	for i := range full {
		full[i] = chat.Command{Name: fmt.Sprintf("cmd-%d", i), Description: "A command"}
	}
	options := make([]chat.Option, 26)
	for i := range options {
		options[i] = chat.Option{Name: fmt.Sprintf("opt-%d", i), Description: "An option"}
	}
	required := chat.Option{Name: "required", Description: "Required", Required: true}
	optional := chat.Option{Name: "optional", Description: "Optional"}
	withOptions := func(o ...chat.Option) chat.Command {
		return chat.Command{Name: "help", Description: "Show help", Options: o}
	}
	for _, tt := range []struct {
		name string
		cmds []chat.Command
		want string
	}{
		{"Unicode name and option", []chat.Command{{Name: "हिन्दी-ไทยʼ９", Description: "Help", Options: []chat.Option{{Name: "café", Description: "Option"}}}}, ""},
		{"maximum characters", []chat.Command{{Name: strings.Repeat("文", 32), Description: strings.Repeat("文", 100), Options: []chat.Option{{Name: strings.Repeat("ç", 32), Description: strings.Repeat("文", 100)}}}}, ""},
		{"maximum command count", full[:100], ""},
		{"too many commands", full, "maximum 100"},
		{"empty name", []chat.Command{{Description: "Show help"}}, "naming rules"},
		{"uppercase name", []chat.Command{{Name: "Écho", Description: "Show help"}}, "naming rules"},
		{"punctuation in name", []chat.Command{{Name: "echo!", Description: "Show help"}}, "naming rules"},
		{"long name", []chat.Command{{Name: strings.Repeat("文", 33), Description: "Show help"}}, "1–32"},
		{"empty description", []chat.Command{{Name: "help"}}, `command "help" description`},
		{"long description", []chat.Command{{Name: "help", Description: strings.Repeat("文", 101)}}, "1–100"},
		{"maximum option count", []chat.Command{withOptions(options[:25]...)}, ""},
		{"too many options", []chat.Command{withOptions(options...)}, "maximum 25"},
		{"empty option name", []chat.Command{withOptions(chat.Option{Description: "An option"})}, `option "" must`},
		{"uppercase option name", []chat.Command{withOptions(chat.Option{Name: "Amount", Description: "An option"})}, `option "Amount" must`},
		{"long option name", []chat.Command{withOptions(chat.Option{Name: strings.Repeat("a", 33), Description: "An option"})}, "1–32"},
		{"empty option description", []chat.Command{withOptions(chat.Option{Name: "amount"})}, `option "amount" description`},
		{"long option description", []chat.Command{withOptions(chat.Option{Name: "amount", Description: strings.Repeat("文", 101)})}, "1–100"},
		{"required before optional", []chat.Command{withOptions(required, optional)}, ""},
		{"required after optional", []chat.Command{withOptions(optional, required)}, `required option "required" must precede`},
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
	tr := newTransport(t, newSigner(t), api)
	cmds := []chat.Command{
		{Name: "help", Description: "Show help"},
		{Name: "broken", Description: "A command", Options: []chat.Option{{Name: "Bad", Description: "An option"}}},
	}
	want := ValidateCommands(cmds)
	if err := tr.RegisterCommands(t.Context(), cmds); want == nil || err == nil || err.Error() != want.Error() {
		t.Fatalf("RegisterCommands() = %v, want validation error %v", err, want)
	}
	if n := len(api.recorded()); n != 0 {
		t.Errorf("made %d API calls for an invalid catalog", n)
	}
}

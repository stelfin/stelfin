package core

import (
	"testing"

	"github.com/stelfin/stelfin/internal/discord"
	"github.com/stelfin/stelfin/internal/telegram"
)

func TestCommandCatalogFitsPlatformLimits(t *testing.T) {
	for _, tt := range []struct {
		name string
		u    Unavailable
	}{
		{"default deployment", Unavailable{Model: true, Connectors: true, ContractCalls: true, ContractTreasuries: true}},
		{"all capabilities enabled", Unavailable{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmds := harnessWithout(t, tt.u).svc.Commands()
			if len(cmds) == 0 {
				t.Fatal("service published no commands")
			}
			if err := telegram.ValidateCommands(cmds); err != nil {
				t.Error(err)
			}
			if err := discord.ValidateCommands(cmds); err != nil {
				t.Error(err)
			}
		})
	}
}

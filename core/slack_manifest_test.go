package core

import (
	"os"
	"regexp"
	"testing"
)

// Slack takes its commands from the manifest, so nothing at run time would
// notice it falling behind the catalog.
func TestSlackManifestCoversTheCatalog(t *testing.T) {
	raw, err := os.ReadFile("../docs/slack-manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}
	declared := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^    - command: /(\S+)$`).FindAllStringSubmatch(string(raw), -1) {
		declared[m[1]] = true
	}
	// An app may declare 50; these are reached as /stelfin <command>.
	umbrellaOnly := map[string]bool{
		"agent-revoke": true, "agent-token": true, "agent-tokens": true,
		"discard": true, "history": true, "provisioning": true,
		"payout": true,
	}
	if len(declared) > 50 {
		t.Errorf("manifest declares %d commands; Slack accepts 50", len(declared))
	}
	if !declared["stelfin"] {
		t.Error("manifest lacks /stelfin")
	}
	delete(declared, "stelfin")
	for _, c := range newHarness(t, true).svc.Commands() {
		if !declared[c.Name] && !umbrellaOnly[c.Name] {
			t.Errorf("/%s is in neither the manifest nor the /stelfin-only list", c.Name)
		}
		delete(declared, c.Name)
	}
	for name := range declared {
		t.Errorf("manifest declares /%s, which is not a command", name)
	}
}

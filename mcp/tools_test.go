package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"github.com/stelfin/stelfin/ledger"
	"github.com/stelfin/stelfin/ledger/store"
)

var update = flag.Bool("update", false, "rewrite the golden files")

type goldenDrafter struct{}

func (goldenDrafter) DraftForAgent(context.Context, ledger.OrgID, int64, []PaymentLine, string) (DraftSummary, error) {
	return DraftSummary{}, nil
}

// toolListings returns what tools/list says to each tier of token.
func toolListings(t *testing.T) (f *fixture, propose string, listings map[string][]map[string]any) {
	t.Helper()
	f = newFixture(t)
	f.mcp.WithDrafter(goldenDrafter{})
	propose, _, err := f.store.IssueMCPToken(context.Background(), f.org.ID, "drafter", store.TierPropose, 0, nil)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}

	listings = map[string][]map[string]any{}
	for name, token := range map[string]string{"read": f.read, "propose": propose} {
		encoded, err := json.Marshal(f.rpc(t, token, "tools/list", nil).Result)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		var result struct {
			Tools []map[string]any `json:"tools"`
		}
		if err := json.Unmarshal(encoded, &result); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(result.Tools) == 0 {
			t.Fatalf("%s: no tools listed", name)
		}
		listings[name] = result.Tools
	}
	return f, propose, listings
}

// The names, descriptions and schemas are what an agent is told. A change to
// them should be seen as one: run go test ./mcp/ -run TestToolListingsMatchGolden -update.
func TestToolListingsMatchGolden(t *testing.T) {
	_, _, listings := toolListings(t)

	for name, tools := range listings {
		var got bytes.Buffer
		encoder := json.NewEncoder(&got)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(tools); err != nil {
			t.Fatalf("encode: %v", err)
		}

		path := filepath.Join("testdata", "tools_"+name+".golden.json")
		if *update {
			if err := os.MkdirAll("testdata", 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.WriteFile(path, got.Bytes(), 0o644); err != nil {
				t.Fatalf("write: %v", err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if !bytes.Equal(got.Bytes(), want) {
			t.Errorf("%s differs from tools/list. If the change is meant, rerun with -update.\ngot:\n%s", path, got.String())
		}
	}
}

func TestEveryToolSchemaIsConsistent(t *testing.T) {
	_, _, listings := toolListings(t)
	named := regexp.MustCompile(`^stelfin_[a-z_]+$`)

	for _, tool := range listings["propose"] {
		name, _ := tool["name"].(string)
		if !named.MatchString(name) {
			t.Errorf("tool name %q is not stelfin_*", name)
		}
		if description, _ := tool["description"].(string); description == "" {
			t.Errorf("%s has no description", name)
		}
		input, _ := tool["inputSchema"].(map[string]any)
		if input["type"] != "object" {
			t.Errorf("%s: inputSchema.type = %v", name, input["type"])
		}
		checkSchema(t, name, input)
	}
}

// checkSchema walks a schema and everything nested in it.
func checkSchema(t *testing.T, path string, node map[string]any) {
	t.Helper()
	switch node["type"] {
	case "object":
		if node["additionalProperties"] != false {
			t.Errorf("%s: additionalProperties is not false", path)
		}
		properties, _ := node["properties"].(map[string]any)
		required, _ := node["required"].([]any)
		for _, key := range required {
			if name, _ := key.(string); properties[name] == nil {
				t.Errorf("%s: required %v is not a property", path, key)
			}
		}
		for name, value := range properties {
			child, _ := value.(map[string]any)
			checkSchema(t, path+"."+name, child)
		}
	case "array":
		items, _ := node["items"].(map[string]any)
		checkSchema(t, path+"[]", items)
	case "integer":
		if node["minimum"] == nil || node["maximum"] == nil {
			t.Errorf("%s: an integer needs a minimum and a maximum", path)
		}
	case "string", "number", "boolean":
	default:
		t.Errorf("%s: type = %v", path, node["type"])
	}
}

func TestSchemaBoundsAreWhatTheCodeEnforces(t *testing.T) {
	f, propose, _ := toolListings(t)

	for tool, high := range map[string]int{"stelfin_history": 100, "stelfin_proposals": 50} {
		for limit, refused := range map[int]bool{0: true, 1: false, high: false, high + 1: true} {
			text, isError := f.callTool(t, f.read, tool, map[string]any{"limit": limit})
			if isError != refused {
				t.Errorf("%s limit %d: refused = %v, want %v (%s)", tool, limit, isError, refused, text)
			}
		}
	}

	line := map[string]any{"to": "G", "amount": "1"}
	payments := slices.Repeat([]map[string]any{line}, maxDraftLines+1)
	if _, isError := f.callTool(t, propose, "stelfin_draft_payments", map[string]any{"payments": payments}); !isError {
		t.Errorf("%d payments were accepted", len(payments))
	}
}

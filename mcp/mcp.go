// Package mcp exposes a workspace's own data to an agent, and nothing else.
//
// The Model Context Protocol lets somebody point Claude, or an internal agent,
// at their treasury and ask questions about it. That is a genuinely useful
// thing and it is also the single largest new attack surface in this product,
// so the design is mostly a list of things deliberately not built.
//
// # There is no tool that moves money
//
// No stellar_sign, no stellar_submit, no stelfin_execute. An agent can read,
// and at the propose tier it can draft a payment that a human then approves
// through the same screen as every other. The approval is not a formality to be
// automated later: it is the only thing standing between a prompt injection in
// a spreadsheet cell and a treasury.
//
// There is also no stelfin_add_recipient, which looks harmless and is not. An
// agent that can write the address book moves money one indirection later —
// add "payroll" pointing anywhere, wait for somebody to pay payroll.
//
// # HTTP only, never stdio
//
// stdio transport means one process per tenant with that tenant's credentials
// in its environment, spawned by whatever the agent runs on. Multi-tenancy and
// stdio are not compatible in any arrangement worth defending, so this is HTTP
// with a bearer token that names an org.
//
// # Sampling and elicitation are not implemented
//
// Both let a server ask the client's model something. Both are how a compromised
// or merely confused server turns an agent into its own instrument, and neither
// is needed to answer questions about a ledger.
//
// # Every number crosses as a string
//
// A JSON number is a float64 on the other side of the wire, whatever the sender
// meant. A balance rendered as 1000.5000001 and read back as 1000.5000001000001
// is a wrong answer that looks right, so amounts cross as the exact decimal
// text they already are everywhere else in this system.
package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
)

// supportedVersions are the protocol revisions this server speaks, oldest
// first. What it uses of each — initialize, tools/list and tools/call with
// text content over a plain JSON reply — is the same in all three, which is
// the same set stelfin's own client accepts (connector/mcpclient/wire.go). A
// later revision is added here only after reading its changelog for anything
// a server that claims it must then do.
var supportedVersions = []string{"2024-11-05", "2025-03-26", "2025-06-18"}

// versionHeader is the header an HTTP client sends on every request after
// initialize, from revision 2025-06-18.
const versionHeader = "MCP-Protocol-Version"

// supportsVersion reports whether this server speaks revision v.
func supportsVersion(v string) bool { return slices.Contains(supportedVersions, v) }

// negotiateVersion is the revision initialize answers with: the one the
// client asked for when this server speaks it, otherwise the newest it does,
// which the client may then accept or disconnect from.
func negotiateVersion(requested string) string {
	if supportsVersion(requested) {
		return requested
	}
	return supportedVersions[len(supportedVersions)-1]
}

// serverVersion is this build's own version, for serverInfo: the module
// version a release is built at, or "dev" for a local build, which reports
// none. It is never a protocol revision.
var serverVersion = func() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		if v := info.Main.Version; v != "" && v != "(devel)" {
			return v
		}
	}
	return "dev"
}()

// JSON-RPC error codes, as the specification numbers them.
const (
	codeParse          = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
)

// ErrNotAuthorised reports a request without a live token.
var ErrNotAuthorised = errors.New("mcp: not authorised")

// request is one JSON-RPC call.
type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// response is one JSON-RPC reply.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func fail(id json.RawMessage, code int, format string, args ...any) response {
	return response{
		JSONRPC: "2.0",
		ID:      id,
		Error:   &rpcError{Code: code, Message: fmt.Sprintf(format, args...)},
	}
}

func ok(id json.RawMessage, result any) response {
	return response{JSONRPC: "2.0", ID: id, Result: result}
}

// Tool is one thing an agent may call.
type Tool struct {
	Name        string         `json:"name"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations *Annotations   `json:"annotations,omitempty"`

	// Tier is the lowest token tier that may call this.
	Tier string `json:"-"`
	// Run answers the call. It receives already-validated arguments and the
	// org the token named — never an org from the request, which would be a
	// tenancy boundary an agent gets to choose.
	Run func(ctx callContext) (any, error) `json:"-"`
}

// Annotations are MCP's hints about what a tool does, for a client deciding how
// to present it and whether to ask first.
//
// They are hints a client may ignore, and they enforce nothing. What actually
// stops an agent is the tier check in Server.call and there being no tool that
// moves money.
//
// The fields are not omitted when false: a client reads a missing
// destructiveHint or openWorldHint as true.
type Annotations struct {
	ReadOnly    bool `json:"readOnlyHint"`
	Destructive bool `json:"destructiveHint"`
	Idempotent  bool `json:"idempotentHint"`
	OpenWorld   bool `json:"openWorldHint"`
}

// content is one item of a tool result, in MCP's shape.
type content struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// toolResult is what tools/call returns.
type toolResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

// textResult renders a value as the JSON text an agent reads.
//
// Marshalled here rather than returned as structured content, because the
// numbers inside have already been turned into strings and re-encoding them
// through a generic path is where one would become a float again.
func textResult(v any) (toolResult, error) {
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return toolResult{}, fmt.Errorf("mcp: encode result: %w", err)
	}
	return toolResult{Content: []content{{Type: "text", Text: string(encoded)}}}, nil
}

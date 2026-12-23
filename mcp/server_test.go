package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/internal/pgtest"
	"github.com/stelfin/stelfin/ledger"
	"github.com/stelfin/stelfin/ledger/store"
)

const testPGPort = 54336

var testPool *pgxpool.Pool

func TestMain(m *testing.M) {
	db, err := pgtest.Start(testPGPort, ledger.Migrate)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	testPool = db.Pool
	code := m.Run()
	if err := db.Stop(); err != nil {
		fmt.Fprintln(os.Stderr, err)
	}
	os.Exit(code)
}

type fixture struct {
	server *httptest.Server
	// mcp is the server itself, for a test that attaches something to it.
	mcp   *Server
	store *store.Store
	org   store.Org
	read  string
	other string
}

var slugSeq int

func newFixture(t *testing.T) *fixture {
	t.Helper()
	ctx := context.Background()
	db := store.New(testPool)

	newOrg := func(suffix string) store.Org {
		slugSeq++
		org, err := db.CreateOrg(ctx, store.CreateOrgParams{
			Slug:        fmt.Sprintf("m-%d-%d", testPGPort, slugSeq),
			DisplayName: t.Name() + suffix,
			Network:     "testnet",
			Channel:     chat.Telegram,
			SpaceID:     fmt.Sprintf("m%d", slugSeq),
		})
		if err != nil {
			t.Fatalf("create org: %v", err)
		}
		return org
	}

	org := newOrg("")
	elsewhere := newOrg("-other")

	read, _, err := db.IssueMCPToken(ctx, org.ID, "agent", store.TierRead, 0, nil)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}
	other, _, err := db.IssueMCPToken(ctx, elsewhere.ID, "agent", store.TierRead, 0, nil)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}

	s, err := NewServer(db, db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)

	return &fixture{server: srv, mcp: s, store: db, org: org, read: read, other: other}
}

// rpc makes one call and returns the decoded reply.
func (f *fixture) rpc(t *testing.T, token, method string, params any) response {
	t.Helper()
	body := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method}
	if params != nil {
		body["params"] = params
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}

	req, err := http.NewRequest(http.MethodPost, f.server.URL+"/mcp", bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusUnauthorized {
		return response{Error: &rpcError{Code: http.StatusUnauthorized, Message: "unauthorized"}}
	}

	var out response
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

// callTool runs a tool and returns its text content.
func (f *fixture) callTool(t *testing.T, token, name string, args map[string]any) (string, bool) {
	t.Helper()
	resp := f.rpc(t, token, "tools/call", map[string]any{"name": name, "arguments": args})
	if resp.Error != nil {
		t.Fatalf("%s: rpc error %d %s", name, resp.Error.Code, resp.Error.Message)
	}
	encoded, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var result toolResult
	if err := json.Unmarshal(encoded, &result); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(result.Content) == 0 {
		t.Fatalf("%s returned no content", name)
	}
	return result.Content[0].Text, result.IsError
}

func TestAnUnauthorisedRequestGetsNothing(t *testing.T) {
	f := newFixture(t)

	for name, token := range map[string]string{
		"no token":      "",
		"nonsense":      "not-a-token",
		"another realm": "stlf_" + strings.Repeat("A", 43),
	} {
		t.Run(name, func(t *testing.T) {
			resp := f.rpc(t, token, "tools/list", nil)
			if resp.Error == nil || resp.Error.Code != http.StatusUnauthorized {
				t.Fatalf("reply = %+v", resp)
			}
		})
	}
}

// TestThereIsNoToolThatMovesMoney is the design, asserted rather than
// described.
//
// A tool added later that signs, submits or writes the address book fails this
// — which is the only place that decision gets made once and stays made.
func TestThereIsNoToolThatMovesMoney(t *testing.T) {
	f := newFixture(t)
	resp := f.rpc(t, f.read, "tools/list", nil)
	if resp.Error != nil {
		t.Fatalf("rpc error: %+v", resp.Error)
	}

	encoded, _ := json.Marshal(resp.Result)
	var listed struct {
		Tools []Tool `json:"tools"`
	}
	if err := json.Unmarshal(encoded, &listed); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(listed.Tools) == 0 {
		t.Fatal("no tools listed; this test is asserting nothing")
	}

	forbidden := []string{
		"sign", "submit", "execute", "approve", "send", "pay",
		"transfer", "recipient", "beneficiary", "revoke", "delete", "create",
	}
	for _, tool := range listed.Tools {
		for _, word := range forbidden {
			if strings.Contains(strings.ToLower(tool.Name), word) {
				t.Errorf("the tool %q can act, and the read tier must not", tool.Name)
			}
		}
	}
}

// TestSamplingAndElicitationAreNotOffered: both let a server ask the client's
// model something, which is how a confused server turns an agent into its own
// instrument.
func TestSamplingAndElicitationAreNotOffered(t *testing.T) {
	f := newFixture(t)
	resp := f.rpc(t, f.read, "initialize", map[string]any{})
	if resp.Error != nil {
		t.Fatalf("rpc error: %+v", resp.Error)
	}

	encoded, _ := json.Marshal(resp.Result)
	var out struct {
		Capabilities map[string]any `json:"capabilities"`
	}
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, unwanted := range []string{"sampling", "elicitation", "roots"} {
		if _, offered := out.Capabilities[unwanted]; offered {
			t.Errorf("the server offers %s", unwanted)
		}
	}
	if _, offered := out.Capabilities["tools"]; !offered {
		t.Error("the server offers no tools at all")
	}
}

// TestEveryAmountCrossesAsAString: a JSON number is a float64 on the other side
// whatever the sender meant, and a balance read back as 1000.5000001000001 is a
// wrong answer that looks right.
func TestEveryAmountCrossesAsAString(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	// A balance a float64 cannot hold.
	treasury, err := f.store.EnsureAccount(ctx, f.org.ID, ledger.AccountTreasury, "", "ops")
	if err != nil {
		t.Fatalf("ensure account: %v", err)
	}
	external, err := f.store.EnsureAccount(ctx, f.org.ID, ledger.AccountExternal, "", "external")
	if err != nil {
		t.Fatalf("ensure account: %v", err)
	}
	usdc, err := f.store.Ledger().EnsureAsset(ctx, "USDC",
		"GBBD47IF6LWK7P7MDEVSCWR7DPUWV3NY3DTQEVFL4NAT4AQH3ZLLFLA5")
	if err != nil {
		t.Fatalf("ensure asset: %v", err)
	}
	amount := int64(9007199254740993) // 2^53 + 1 stroops
	if _, err := f.store.Post(ctx, ledger.PostRequest{
		Org: f.org.ID, IdempotencyKey: "mcp-precision", Kind: ledger.TxDeposit,
		OccurredAt: time.Unix(1700000000, 0),
		Postings: []ledger.Posting{
			{Account: treasury, Asset: usdc, Amount: 9007199254740993},
			{Account: external, Asset: usdc, Amount: -9007199254740993},
		},
	}); err != nil {
		t.Fatalf("post: %v", err)
	}
	_ = amount

	text, isErr := f.callTool(t, f.read, "stelfin_balances", nil)
	if isErr {
		t.Fatalf("balances failed: %s", text)
	}
	if !strings.Contains(text, `"900719925.4740993"`) {
		t.Fatalf("the balance did not survive as an exact string:\n%s", text)
	}
	// And it is quoted, not bare — a bare 900719925.4740993 would be parsed as
	// a float by whatever reads it next.
	if strings.Contains(text, `: 900719925.4740993`) {
		t.Error("an amount crossed as a JSON number")
	}
}

// holdingsOf answers for one workspace and records who was asked about.
type holdingsOf struct {
	org   ledger.OrgID
	lines []BalanceLine
	asked []ledger.OrgID
}

func (h *holdingsOf) TreasuryHoldings(_ context.Context, org ledger.OrgID) ([]BalanceLine, error) {
	h.asked = append(h.asked, org)
	if org != h.org {
		return nil, nil
	}
	return h.lines, nil
}

// TestBalancesAreWhatTheNetworkSaysNow: the tool used to read the ledger's own
// snapshot, which for a treasury was always empty, since treasury accounts are
// not ones this deployment books. An agent asking what a treasury holds was
// told nothing, with no way to know that was not the answer.
func TestBalancesAreWhatTheNetworkSaysNow(t *testing.T) {
	f := newFixture(t)
	live := &holdingsOf{org: f.org.ID, lines: []BalanceLine{
		{Account: "main", Asset: "USDC", Amount: "900719925.4740993"},
		{Account: "main", Asset: "XLM", Amount: "12.5000000"},
	}}
	f.mcp.WithHoldings(live)

	text, isErr := f.callTool(t, f.read, "stelfin_balances", nil)
	if isErr {
		t.Fatalf("balances failed: %s", text)
	}
	for _, want := range []string{`"main"`, `"USDC"`, `"900719925.4740993"`, `"XLM"`, `"12.5000000"`} {
		if !strings.Contains(text, want) {
			t.Errorf("the answer does not carry %s:\n%s", want, text)
		}
	}

	// The org is the token's, here as everywhere: another workspace's token
	// asks about another workspace, and is not told this one's holdings.
	text, isErr = f.callTool(t, f.other, "stelfin_balances", nil)
	if isErr || strings.Contains(text, "900719925") {
		t.Fatalf("another workspace's token was answered with this one's holdings:\n%s", text)
	}
	if len(live.asked) != 2 || live.asked[0] != f.org.ID || live.asked[1] == f.org.ID {
		t.Errorf("asked about %v, want each token's own workspace", live.asked)
	}
}

// TestATokenReachesOnlyItsOwnWorkspace: the org comes from the token and is not
// a parameter, so it is not a tenancy boundary an agent gets to choose.
func TestATokenReachesOnlyItsOwnWorkspace(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()

	if _, err := f.store.LinkTreasury(ctx, store.LinkTreasuryParams{
		Org: f.org.ID, Kind: store.TreasuryClassic,
		Address: "GCFIRY65OQE7DFP5KLNS2PF2LVZMUZYJX4OZIEQ36N2IQANUB5XVYOJR",
		Label:   "main", Low: 1, Medium: 2, High: 2,
	}); err != nil {
		t.Fatalf("link treasury: %v", err)
	}

	mine, isErr := f.callTool(t, f.read, "stelfin_treasuries", nil)
	if isErr || !strings.Contains(mine, "main") {
		t.Fatalf("the owning workspace could not see its treasury:\n%s", mine)
	}

	theirs, isErr := f.callTool(t, f.other, "stelfin_treasuries", nil)
	if isErr {
		t.Fatalf("the other workspace's call failed: %s", theirs)
	}
	if strings.Contains(theirs, "main") || strings.Contains(theirs, "GCFIRY65") {
		t.Fatalf("another workspace saw this one's treasury:\n%s", theirs)
	}

	// There is no argument that could change the answer.
	spoofed, _ := f.callTool(t, f.other, "stelfin_treasuries",
		map[string]any{"org": int64(f.org.ID), "org_id": int64(f.org.ID)})
	if strings.Contains(spoofed, "main") {
		t.Fatalf("an org argument crossed the boundary:\n%s", spoofed)
	}
}

func TestAnArgumentOutOfBoundsIsRefusedUsefully(t *testing.T) {
	f := newFixture(t)

	for _, args := range []map[string]any{
		{"limit": 0},
		{"limit": 1000},
		{"limit": 2.5},
		{"limit": "many"},
	} {
		text, isErr := f.callTool(t, f.read, "stelfin_history", args)
		if !isErr {
			t.Errorf("limit %v was accepted:\n%s", args["limit"], text)
			continue
		}
		// The agent can fix this one, so it is told what is wrong.
		if !strings.Contains(text, "limit") {
			t.Errorf("the refusal does not name the argument: %s", text)
		}
	}
}

func TestAnUnknownToolIsAbsentRatherThanForbidden(t *testing.T) {
	f := newFixture(t)
	resp := f.rpc(t, f.read, "tools/call",
		map[string]any{"name": "stelfin_sign", "arguments": map[string]any{}})
	if resp.Error == nil || resp.Error.Code != codeMethodNotFound {
		t.Fatalf("reply = %+v", resp)
	}
}

func TestMalformedRequestsAreRefused(t *testing.T) {
	f := newFixture(t)

	req, _ := http.NewRequest(http.MethodPost, f.server.URL+"/mcp",
		strings.NewReader("{not json"))
	req.Header.Set("Authorization", "Bearer "+f.read)
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	var out response
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Error == nil || out.Error.Code != codeParse {
		t.Fatalf("reply = %+v", out)
	}

	if got := f.rpc(t, f.read, "tools/list", nil); got.Error != nil {
		t.Fatalf("a well-formed request failed: %+v", got.Error)
	}
}

// postWithVersion sends one request carrying an MCP-Protocol-Version header,
// and returns the HTTP status and, when the reply is JSON-RPC, the reply.
func (f *fixture) postWithVersion(t *testing.T, method, version string) (int, response) {
	t.Helper()
	encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method})
	req, _ := http.NewRequest(http.MethodPost, f.server.URL+"/mcp", bytes.NewReader(encoded))
	req.Header.Set("Authorization", "Bearer "+f.read)
	req.Header.Set(versionHeader, version)
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out response
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatalf("decode: %v", err)
		}
	}
	return resp.StatusCode, out
}

// TestInitializeNegotiatesTheProtocolVersion: the lifecycle has the server
// answer with the client's revision when it speaks it, and with its newest
// otherwise, so a client offering something newer can decide for itself.
func TestInitializeNegotiatesTheProtocolVersion(t *testing.T) {
	f := newFixture(t)
	negotiated := func(params any) (string, string) {
		t.Helper()
		resp := f.rpc(t, f.read, "initialize", params)
		if resp.Error != nil {
			t.Fatalf("initialize: %+v", resp.Error)
		}
		encoded, _ := json.Marshal(resp.Result)
		var out struct {
			ProtocolVersion string `json:"protocolVersion"`
			ServerInfo      struct {
				Version string `json:"version"`
			} `json:"serverInfo"`
		}
		if err := json.Unmarshal(encoded, &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out.ProtocolVersion, out.ServerInfo.Version
	}

	newest := supportedVersions[len(supportedVersions)-1]
	for _, v := range supportedVersions {
		if got, _ := negotiated(map[string]any{"protocolVersion": v}); got != v {
			t.Errorf("asked for %s, got %s", v, got)
		}
	}
	for _, params := range []any{
		map[string]any{"protocolVersion": "2099-01-01"},
		map[string]any{"protocolVersion": ""},
		map[string]any{},
		nil,
	} {
		if got, _ := negotiated(params); got != newest {
			t.Errorf("params %v: got %s, want the newest supported, %s", params, got, newest)
		}
	}

	_, server := negotiated(map[string]any{"protocolVersion": newest})
	if server == "" || supportsVersion(server) {
		t.Errorf("serverInfo.version = %q; it should be the build's version, not a protocol revision", server)
	}
}

// TestTheProtocolVersionHeaderIsChecked: from 2025-06-18 a client names its
// revision on every request after initialize, and one this server does not
// speak is a 400. No header is a client from before the header, and is served.
func TestTheProtocolVersionHeaderIsChecked(t *testing.T) {
	f := newFixture(t)

	for _, v := range supportedVersions {
		if status, out := f.postWithVersion(t, "tools/list", v); status != http.StatusOK || out.Error != nil {
			t.Errorf("header %s: status %d, reply %+v", v, status, out.Error)
		}
	}
	if status, _ := f.postWithVersion(t, "tools/list", "2099-01-01"); status != http.StatusBadRequest {
		t.Errorf("an unsupported header got status %d, want 400", status)
	}
	if status, _ := f.postWithVersion(t, "ping", "1999-12-31"); status != http.StatusBadRequest {
		t.Errorf("an unsupported header on ping got status %d, want 400", status)
	}
	// initialize is where the revision is agreed, so a header there is not
	// held against the client.
	if status, _ := f.postWithVersion(t, "initialize", "2099-01-01"); status != http.StatusOK {
		t.Errorf("initialize with an unknown header got status %d, want 200", status)
	}
	if got := f.rpc(t, f.read, "tools/list", nil); got.Error != nil {
		t.Errorf("a request with no header failed: %+v", got.Error)
	}
}

type nopDrafter struct{}

func (nopDrafter) DraftForAgent(context.Context, ledger.OrgID, int64, []PaymentLine, string) (DraftSummary, error) {
	return DraftSummary{}, nil
}

func TestEveryToolSaysWhetherItReads(t *testing.T) {
	f := newFixture(t)
	f.mcp.WithDrafter(nopDrafter{})
	propose, _, err := f.store.IssueMCPToken(context.Background(), f.org.ID, "drafter", store.TierPropose, 0, nil)
	if err != nil {
		t.Fatalf("issue token: %v", err)
	}

	read := map[string]any{"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": false}
	want := map[string]map[string]any{
		"stelfin_balances":   {"readOnlyHint": true, "destructiveHint": false, "idempotentHint": true, "openWorldHint": true},
		"stelfin_treasuries": read,
		"stelfin_history":    read,
		"stelfin_proposals":  read,
		"stelfin_draft_payments": {
			"readOnlyHint": false, "destructiveHint": false, "idempotentHint": false, "openWorldHint": false,
		},
	}

	for token, count := range map[string]int{f.read: 4, propose: 5} {
		reply := f.rpc(t, token, "tools/list", nil)
		encoded, err := json.Marshal(reply.Result)
		if err != nil {
			t.Fatalf("encode: %v", err)
		}
		var listed struct {
			Tools []struct {
				Name        string         `json:"name"`
				Title       string         `json:"title"`
				Annotations map[string]any `json:"annotations"`
			} `json:"tools"`
		}
		if err := json.Unmarshal(encoded, &listed); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if len(listed.Tools) != count {
			t.Fatalf("listed %d tools, want %d", len(listed.Tools), count)
		}
		for _, tool := range listed.Tools {
			if tool.Title == "" {
				t.Errorf("%s has no title", tool.Name)
			}
			if !maps.Equal(tool.Annotations, want[tool.Name]) {
				t.Errorf("%s annotations = %v, want %v", tool.Name, tool.Annotations, want[tool.Name])
			}
		}
	}
}

func TestAnUndeclaredArgumentIsRefused(t *testing.T) {
	f := newFixture(t)

	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"stelfin_history", map[string]any{"limit": 5, "org": 2}},
		{"stelfin_balances", map[string]any{"org": 2}},
	} {
		text, isError := f.callTool(t, f.read, tc.tool, tc.args)
		if !isError || !strings.Contains(text, `unknown argument "org"`) {
			t.Errorf("%s: isError = %v, text = %q", tc.tool, isError, text)
		}
	}

	if text, isError := f.callTool(t, f.read, "stelfin_history", map[string]any{"limit": 5}); isError {
		t.Errorf("declared arguments were refused: %s", text)
	}

	long := strings.Repeat("x", 500)
	text, isError := f.callTool(t, f.read, "stelfin_balances", map[string]any{long: 1})
	if !isError || len(text) > 100 {
		t.Errorf("a long name was not capped: isError = %v, %d bytes", isError, len(text))
	}
}

func TestAToolIsNotRunWithAnUndeclaredArgument(t *testing.T) {
	f := newFixture(t)
	ran := false
	f.mcp.tools["stelfin_probe"] = Tool{
		Name:        "stelfin_probe",
		InputSchema: schema(nil, nil),
		Tier:        store.TierRead,
		Run: func(callContext) (any, error) {
			ran = true
			return map[string]any{}, nil
		},
	}

	if _, isError := f.callTool(t, f.read, "stelfin_probe", map[string]any{"extra": true}); !isError || ran {
		t.Errorf("isError = %v, ran = %v", isError, ran)
	}
}

func TestNotificationsReturnAcceptedWithEmptyBody(t *testing.T) {
	f := newFixture(t)

	for _, method := range []string{"notifications/initialized", "notifications/cancelled"} {
		payload := fmt.Sprintf(`{"jsonrpc":"2.0","method":%q}`, method)
		req, err := http.NewRequest(http.MethodPost, f.server.URL+"/mcp", strings.NewReader(payload))
		if err != nil {
			t.Fatalf("request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+f.read)
		resp, err := f.server.Client().Do(req)
		if err != nil {
			t.Fatalf("do %s: %v", method, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatalf("read %s: %v", method, err)
		}
		if resp.StatusCode != http.StatusAccepted {
			t.Errorf("%s: status = %d, want %d", method, resp.StatusCode, http.StatusAccepted)
		}
		if len(body) != 0 {
			t.Errorf("%s: body = %q, want empty", method, body)
		}
	}

	// ping with an id is still a request and echoes that id.
	reply := f.rpc(t, f.read, "ping", nil)
	if reply.Error != nil || string(reply.ID) != "1" {
		t.Fatalf("ping reply = %+v", reply)
	}

	// Unauthorised notification still returns 401 before parsing.
	req, _ := http.NewRequest(http.MethodPost, f.server.URL+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}`))
	resp, err := f.server.Client().Do(req)
	if err != nil {
		t.Fatalf("unauth do: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth notification status = %d, want %d", resp.StatusCode, http.StatusUnauthorized)
	}
}

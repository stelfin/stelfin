package settlement

import (
	"context"
	"errors"
	"testing"

	protocol "github.com/stellar/go-stellar-sdk/protocols/rpc"
	"github.com/stellar/go-stellar-sdk/txnbuild"
	"github.com/stellar/go-stellar-sdk/xdr"
)

// smartRPC answers a call with what the account must authorise, and one that
// carries the authorisation with whether the account's rules allow it.
type smartRPC struct {
	*fakeRPC
	asks   []string
	refuse string
	events []string
	calls  int
}

func (f *smartRPC) SimulateTransaction(
	_ context.Context, req protocol.SimulateTransactionRequest,
) (protocol.SimulateTransactionResponse, error) {
	f.calls++
	var envelope xdr.TransactionEnvelope
	if err := xdr.SafeUnmarshalBase64(req.Transaction, &envelope); err != nil {
		return protocol.SimulateTransactionResponse{}, err
	}
	signed := len(envelope.V1.Tx.Operations[0].Body.InvokeHostFunctionOp.Auth) > 0
	if signed && f.refuse != "" {
		return protocol.SimulateTransactionResponse{Error: f.refuse, EventsXDR: f.events}, nil
	}
	data, err := xdr.MarshalBase64(xdr.SorobanTransactionData{ResourceFee: 100})
	out := protocol.SimulateTransactionResponse{TransactionDataXDR: data, MinResourceFee: 100, LatestLedger: 900}
	if !signed {
		out.Results = []protocol.SimulateHostFunctionResult{{AuthXDR: &f.asks}}
	} else {
		out.EventsXDR = f.events
	}
	return out, err
}

func smartCall(t *testing.T, refuse string) (SmartCallRequest, *smartRPC, *Client) {
	t.Helper()
	req, ada, bea := twoMembers(t)
	rpc := &smartRPC{fakeRPC: &fakeRPC{}, asks: req.Simulation.Auth, refuse: refuse}
	return SmartCallRequest{
		CallRequest: CallRequest{Source: ada.Address(), Contract: fixedContract(t, 9), Function: "transfer"},
		Account:     req.Account, Rule: 1, RuleSigners: []string{ada.Address(), bea.Address()},
	}, rpc, testClient(&accountFake{}).WithSoroban(rpc)
}

// The member who sends the call signs the transaction and nothing else: their
// approval is an entry the transaction's own signature covers.
func TestASmartCallNeedsOnlyItsSendersSignature(t *testing.T) {
	req, rpc, c := smartCall(t, "")
	got, err := c.PrepareSmartCall(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if rpc.calls != 2 {
		t.Errorf("simulated %d times: the second is the one that runs the account's rules", rpc.calls)
	}
	auth := got.Transaction.Operations()[0].(*txnbuild.InvokeHostFunction).Auth
	if len(auth) != 2 {
		t.Fatalf("%d entries, want the account's and the member's", len(auth))
	}
	if !isFor(auth[0], req.Account) || auth[0].Credentials.Address.SignatureExpirationLedger != 900+smartAuthLedgers {
		t.Errorf("the account's entry is %+v", auth[0].Credentials)
	}
	mine := auth[1]
	fn := mine.RootInvocation.Function.ContractFn
	if mine.Credentials.Type != xdr.SorobanCredentialsTypeSorobanCredentialsSourceAccount ||
		fn.FunctionName != "__check_auth" || len(mine.RootInvocation.SubInvocations) != 0 {
		t.Errorf("the member's entry is %+v", mine)
	}
	if len(got.Transaction.Signatures()) != 0 {
		t.Error("it is signed already")
	}
}

// Simulation runs a call that publishes too much, and the network refuses it.
func TestASmartCallThatPublishesTooMuchIsNotBuilt(t *testing.T) {
	event := func(kind xdr.ContractEventType, size int) string {
		data := xdr.ScBytes(make([]byte, size))
		out, err := xdr.MarshalBase64(xdr.DiagnosticEvent{Event: xdr.ContractEvent{Type: kind, Body: xdr.ContractEventBody{
			V0: &xdr.ContractEventV0{Data: xdr.ScVal{Type: xdr.ScValTypeScvBytes, Bytes: &data}},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	req, rpc, c := smartCall(t, "")
	half := event(xdr.ContractEventTypeContract, MaxEventBytes/2-100)
	debug := event(xdr.ContractEventTypeDiagnostic, MaxEventBytes)
	rpc.events = []string{half, debug, half}
	got, err := c.PrepareSmartCall(context.Background(), req)
	if err != nil {
		t.Fatalf("within the cap: %v", err)
	}
	if n := got.Simulation.EventBytes; n <= MaxEventBytes-200 || n > MaxEventBytes {
		t.Errorf("counted %d", n)
	}
	rpc.events = append(rpc.events, event(xdr.ContractEventTypeContract, 200))
	if _, err := c.PrepareSmartCall(context.Background(), req); !errors.Is(err, ErrTooManyEvents) {
		t.Errorf("over it: %v", err)
	}
}

func TestASmartCallItsRulesRefuseIsNeverBuilt(t *testing.T) {
	// What the network says of an account's refusal: that authorisation failed,
	// with the policy's own code only in the events.
	req, rpc, c := smartCall(t, "HostError: Error(Auth, InvalidAction)")
	for _, code := range []xdr.Uint32{3221, 7} {
		event, err := xdr.MarshalBase64(xdr.DiagnosticEvent{Event: xdr.ContractEvent{
			Type: xdr.ContractEventTypeDiagnostic,
			Body: xdr.ContractEventBody{V0: &xdr.ContractEventV0{
				Topics: []xdr.ScVal{{Type: xdr.ScValTypeScvError, Error: &xdr.ScError{
					Type: xdr.ScErrorTypeSceContract, ContractCode: &code,
				}}},
				Data: xdr.ScVal{Type: xdr.ScValTypeScvVoid},
			}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		rpc.events = append(rpc.events, "not an event", event)
	}
	_, err := c.PrepareSmartCall(context.Background(), req)
	if code, ok := ContractErrorCode(err); !ok || code != 3221 {
		t.Errorf("refused with %v", err)
	}
	req.RuleSigners = req.RuleSigners[1:]
	if _, err := c.PrepareSmartCall(context.Background(), req); err == nil {
		t.Error("built for somebody the rule does not name")
	}
}

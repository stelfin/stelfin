package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/ledger/store"
)

// handleProposal returns what an approver is being asked to sign.
func (s *Server) handleProposal(w http.ResponseWriter, r *http.Request) {
	scope, id, ok := s.authoriseApprove(w, r)
	if !ok {
		return
	}

	view, err := s.svc.LoadProposal(r.Context(), scope, id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	body := proposalBody(view, s.cfg.NetworkPassphrase)
	payout, err := s.svc.PayoutForProposal(r.Context(), scope, id)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	if payout == nil {
		s.writeJSON(w, r, http.StatusOK, body)
		return
	}
	s.writeJSON(w, r, http.StatusOK, withPayout(body, *payout))
}

type approveRequest struct {
	SignedXDR string `json:"signed_xdr"`
}

// handleApprove records one approver's signature.
func (s *Server) handleApprove(w http.ResponseWriter, r *http.Request) {
	scope, id, ok := s.authoriseApprove(w, r)
	if !ok {
		return
	}

	var req approveRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil {
		http.Error(w, "malformed request", http.StatusBadRequest)
		return
	}
	if req.SignedXDR == "" {
		http.Error(w, "signed_xdr is required", http.StatusBadRequest)
		return
	}

	// The identity is not taken from the request. Who signed is decided by
	// which key the signature verifies against, and who pressed the button is
	// only an audit note — one the token already carries.
	view, err := s.svc.Approve(r.Context(), scope, id, req.SignedXDR, 0)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, proposalBody(view, s.cfg.NetworkPassphrase))
}

// handleExecute submits a proposal that has reached its threshold.
//
// Reachable by anyone holding an approve link for it, which is the same set of
// people who could have executed it from chat. Collecting the signatures is the
// authorisation; who presses the button afterwards is not.
func (s *Server) handleExecute(w http.ResponseWriter, r *http.Request) {
	scope, id, ok := s.authoriseApprove(w, r)
	if !ok {
		return
	}

	result, err := s.svc.ExecuteProposal(r.Context(), scope, id, 0)
	if err != nil {
		s.writeError(w, r, err)
		return
	}
	s.writeJSON(w, r, http.StatusOK, map[string]any{
		"hash":   result.Hash,
		"ledger": result.Ledger,
	})
}

// authoriseApprove verifies the approve token and reports what it grants.
func (s *Server) authoriseApprove(
	w http.ResponseWriter, r *http.Request,
) (scope Scope, id store.ProposalID, ok bool) {
	if s.cfg.Approvals == nil {
		http.Error(w, "approvals are not available", http.StatusServiceUnavailable)
		return Scope{}, 0, false
	}
	token := bearer(r.Header.Get("Authorization"))
	if token == "" {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return Scope{}, 0, false
	}
	scope, id, err := s.cfg.Approvals.Verify(token)
	if err != nil {
		s.logFor(r.Context()).Warn("approve token refused", "error", err)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return Scope{}, 0, false
	}
	return scope, id, true
}

// proposalBody is what the approval page is given.
//
// The canonical description goes across as text, and the envelope goes across
// too: the page re-derives the description from the envelope and refuses if the
// two disagree. Sending only the description would ask the page to trust the
// server about what the signature commits to, which is the one thing it must
// not do.
func proposalBody(view *ProposalView, networkPassphrase string) map[string]any {
	body := map[string]any{
		"id":                 int64(view.Proposal.ID),
		"xdr":                view.Proposal.XDR,
		"hash":               view.Proposal.Hash,
		"network_passphrase": networkPassphrase,
		"treasury":           view.Treasury.Address,
		"treasury_label":     view.Treasury.Label,
		"status":             view.Proposal.Status,
		"expires_at":         view.Proposal.ExpiresAt.UTC().Format(time.RFC3339),
		"canonical":          view.Description.Canonical(),
		"have":               view.Have,
		"need":               view.Need,
		"signed":             view.Signed,
		"missing":            view.Missing,
		"ready":              view.Ready(),
	}
	// Only when the treasury has a policy. A treasury with none is held to the
	// network's weight alone, and an empty object would read as a policy that
	// asks for nothing.
	if view.Policy != nil {
		body["policy"] = policyBody(view.Policy)
	}
	return body
}

// policyBody is what the treasury's approval policy asks of a proposal, and how
// much of it the proposal has, for the approve page to show.
func policyBody(c *PolicyCheck) map[string]any {
	role := ""
	if c.Role != chat.RoleNone {
		role = c.Role.String()
	}
	unlisted := c.Unlisted
	if unlisted == nil {
		unlisted = []string{}
	}
	return map[string]any{
		"version":      c.Version,
		"signers":      c.Signers,
		"have_signers": c.HaveSigners,
		"role":         role,
		"have_role":    c.HaveRole,
		"unlisted":     unlisted,
		"met":          c.Met(),
		"blocked":      blockedSentence(c.Blocked),
	}
}

// blockedSentence says why a policy refuses a payment outright, in words for
// the person looking at it. It is worded from the error's type and fields and
// never from its message, which is written for logs and may change.
func blockedSentence(err error) string {
	if err == nil {
		return ""
	}
	var hold *PayeeOnHoldError
	if errors.As(err, &hold) {
		if hold.Until.IsZero() {
			return fmt.Sprintf("%s (%s) is a new payee on hold, with no date it can be paid from yet.",
				hold.Payee.Name, hold.Payee.Address)
		}
		return fmt.Sprintf("%s (%s) is a new payee on hold, and can be paid from %s.",
			hold.Payee.Name, hold.Payee.Address, hold.Until.UTC().Format(time.RFC3339))
	}
	var unlisted *PayeeNotListedError
	if errors.As(err, &unlisted) {
		return fmt.Sprintf("%s is not on this treasury's payee list, and the policy refuses payments to anyone who is not.",
			unlisted.Address)
	}
	return "The treasury's approval policy refuses this payment."
}

// withPayout adds what the anchor said about a payout. Unlike everything else
// on the page it cannot be read from the envelope, and the page says so.
func withPayout(body map[string]any, p store.Payout) map[string]any {
	terms := map[string]any{
		"number": p.ID, "anchor": p.Anchor, "reference": p.AnchorTxn, "status": p.Status,
		"receives": p.Receives, "fee": p.Fee, "rate": p.Price, "stated": p.Stated,
	}
	if !p.QuoteExpires.IsZero() {
		terms["quote_expires_at"] = p.QuoteExpires.Format(time.RFC3339)
	}
	body["payout"] = terms
	return body
}

// IssueApproveLink mints the URL one approver signs a proposal through.
//
// Fragment-borne like the others: the token is not sent to the server on page
// load and does not appear in access logs, proxy logs or Referer headers.
func (s *Server) IssueApproveLink(
	scope Scope, id store.ProposalID, expiresAt time.Time,
) (string, error) {
	if s.cfg.Approvals == nil {
		return "", ErrLinkingUnavailable
	}
	token, err := s.cfg.Approvals.Issue(scope, id, expiresAt)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(s.cfg.BaseURL, "/") + "/approve#" + token, nil
}

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/stelfin/stelfin/chat"
)

var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{16}$`)

// isFailureNotice reports whether text is the failure notice, with a reference.
func isFailureNotice(text string) bool {
	ref, ok := strings.CutPrefix(text, inboundFailedText+" Reference: ")
	return ok && regexp.MustCompile(`^[0-9a-f]{8}$`).MatchString(ref)
}

// logLines is a JSON log a test can read back, line by line.
type logLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logLines) records(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func TestEveryResponseCarriesItsOwnRequestID(t *testing.T) {
	srv := &Server{cfg: ServerConfig{Transports: mustRegistry(t)}, log: slog.New(slog.DiscardHandler)}
	handler := srv.Routes()

	seen := map[string]bool{}
	for _, path := range []string{"/health", "/health", "/no-such-page", "/webhook/nowhere"} {
		method := http.MethodGet
		if strings.HasPrefix(path, "/webhook/") {
			method = http.MethodPost
		}
		req := httptest.NewRequest(method, path, nil)
		// A client's own ID is not adopted: it could collide with somebody
		// else's on purpose, or put what it likes in the log.
		req.Header.Set(requestIDHeader, "chosen-by-the-client")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)

		id := rec.Header().Get(requestIDHeader)
		if !requestIDPattern.MatchString(id) {
			t.Fatalf("%s %s (%d): %s = %q, want 16 hex characters", method, path, rec.Code, requestIDHeader, id)
		}
		if seen[id] {
			t.Fatalf("two requests were given the same ID %q", id)
		}
		seen[id] = true
	}
}

func TestOneRequestsLogLinesShareItsID(t *testing.T) {
	var lines logLines
	srv := &Server{log: slog.New(slog.NewJSONHandler(&lines, nil))}

	var id string
	handler := withRequestIDs(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id = RequestID(r.Context())
		srv.logFor(r.Context()).Info("first")
		srv.writeError(w, r, errors.New("store: connection refused"))
	}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/statement", nil))

	if got := rec.Header().Get(requestIDHeader); got != id || id == "" {
		t.Fatalf("header %q, context %q: want the same ID", got, id)
	}
	records := lines.records(t)
	if len(records) != 2 {
		t.Fatalf("logged %d lines, want 2", len(records))
	}
	for _, rec := range records {
		if rec["request_id"] != id {
			t.Errorf("line %q has request_id %v, want %q", rec["msg"], rec["request_id"], id)
		}
	}
}

func TestTheFailureReplyQuotesTheLoggedID(t *testing.T) {
	var lines logLines
	transports, fake := testTransports(t)
	srv := &Server{
		cfg: ServerConfig{
			Handler: handlerFunc(func(context.Context, chat.Inbound, Replier, Linker) error {
				return errors.New("store: connection refused to 10.0.0.7:5432")
			}),
			Transports: transports,
		},
		log: slog.New(slog.NewJSONHandler(&lines, nil)),
	}

	srv.handleInbound(t.Context(), chat.Telegram, command("whoami"))
	srv.handleInbound(t.Context(), chat.Telegram, command("whoami"))

	sent := fake.Sent()
	if len(sent) != 2 {
		t.Fatalf("sent %d replies, want 2", len(sent))
	}
	records := lines.records(t)
	if len(records) != 2 {
		t.Fatalf("logged %d lines, want one per failed message", len(records))
	}
	refs := map[string]bool{}
	for i, s := range sent {
		if !isFailureNotice(s.Reply.Text) {
			t.Fatalf("reply %q is not the failure notice with a reference", s.Reply.Text)
		}
		ref := s.Reply.Text[len(s.Reply.Text)-requestReferenceLength:]
		logged, _ := records[i]["request_id"].(string)
		if !requestIDPattern.MatchString(logged) || !strings.HasPrefix(logged, ref) {
			t.Errorf("reply quotes %q, but the failure was logged as %q", ref, logged)
		}
		refs[ref] = true
	}
	if len(refs) != 2 {
		t.Error("two messages were given the same reference")
	}
}

func TestOutsideARequestThereIsNoReference(t *testing.T) {
	if got := inboundFailedReply(context.Background()); got != inboundFailedText {
		t.Errorf("reply = %q, want the notice alone", got)
	}
}

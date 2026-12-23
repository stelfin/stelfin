package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"net/http"
)

// requestIDHeader is the response header that carries a request's ID.
const requestIDHeader = "X-Request-Id"

// requestReferenceLength is how much of an ID a person is shown: enough to find
// the log lines, short enough to read out.
const requestReferenceLength = 8

type requestIDKey struct{}

// newRequestID returns a fresh random ID: 16 hex characters.
func newRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read does not fail; it panics if it must.
	return hex.EncodeToString(b[:])
}

// WithRequestID returns ctx carrying id. The ID is always one the server made
// with newRequestID, never one a client sent.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID returns the ID of the HTTP request or chat message ctx belongs to,
// or "" outside one.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

// requestReference is the part of ctx's ID a person is shown, so they can
// quote something that finds the log lines.
func requestReference(ctx context.Context) string {
	id := RequestID(ctx)
	if len(id) > requestReferenceLength {
		id = id[:requestReferenceLength]
	}
	return id
}

// WithReference returns text followed by the reference a person can quote to
// find ctx's log lines, or text alone outside a request or message. It is for
// the replies that tell somebody their message failed, wherever they are sent
// from.
func WithReference(ctx context.Context, text string) string {
	if ref := requestReference(ctx); ref != "" {
		return text + " Reference: " + ref
	}
	return text
}

// logFor returns the server's logger with ctx's request ID attached, so every
// line written for one request or one message can be picked out together.
func (s *Server) logFor(ctx context.Context) *slog.Logger {
	if id := RequestID(ctx); id != "" {
		return s.log.With("request_id", id)
	}
	return s.log
}

// withRequestIDs gives every request an ID of its own, in its context and in
// the X-Request-Id response header.
//
// An ID sent by the client is ignored, not adopted: one the caller chooses can
// be made to collide with somebody else's, or to put whatever it likes into
// the log.
func withRequestIDs(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		w.Header().Set(requestIDHeader, id)
		next.ServeHTTP(w, r.WithContext(WithRequestID(r.Context(), id)))
	})
}

package telegram

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stelfin/stelfin/chat"
)

// tooMany is Telegram's 429 asking for a wait of the given seconds.
func tooMany(retryAfter string) string {
	return `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after ` + retryAfter +
		`","parameters":{"retry_after":` + retryAfter + `}}`
}

// waits records what a transport was asked to sleep, without sleeping.
type waits struct {
	mu   sync.Mutex
	seen []time.Duration
}

func (w *waits) sleep(_ context.Context, d time.Duration) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = append(w.seen, d)
	return nil
}

func (w *waits) all() []time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]time.Duration(nil), w.seen...)
}

// patient returns a transport whose rate-limit waits are recorded, not served.
func patient(t *testing.T, api *stubAPI) (*Transport, *waits) {
	t.Helper()
	tr := newTransport(t, api)
	w := &waits{}
	tr.sleep = w.sleep
	return tr, w
}

func sendDM(ctx context.Context, tr *Transport) error {
	return tr.Send(ctx,
		chat.Conversation{Channel: chat.Telegram, SpaceID: "42", IsDM: true},
		chat.Actor{}, chat.Reply{Text: "hello"})
}

// TestCallRetriesAfterTheWaitTelegramNamed: a 429 says the call did not happen
// and when to make it again. The reply is delivered on the second attempt, after
// exactly the wait asked for, and the member never learns there was a limit.
func TestCallRetriesAfterTheWaitTelegramNamed(t *testing.T) {
	api := newStubAPI(t)
	api.respondOnce("sendMessage", tooMany("3"), http.StatusTooManyRequests)
	tr, w := patient(t, api)

	if err := sendDM(context.Background(), tr); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := len(api.callsTo("sendMessage")); got != 2 {
		t.Errorf("made %d calls, want the refused one and the retry", got)
	}
	if got := w.all(); len(got) != 1 || got[0] != 3*time.Second {
		t.Errorf("waited %v, want exactly the 3s Telegram asked for", got)
	}

	// The retry carries the same message: the body is not consumed by the
	// first attempt.
	calls := api.callsTo("sendMessage")
	if string(calls[0].Body) != string(calls[1].Body) || len(calls[1].Body) == 0 {
		t.Errorf("the retry sent %q, the first attempt %q", calls[1].Body, calls[0].Body)
	}
}

// TestCallGivesUpAfterTwoRetries: a platform still refusing after two waits is
// not asked a fourth time. The error says how long it wanted.
func TestCallGivesUpAfterTwoRetries(t *testing.T) {
	api := newStubAPI(t)
	api.respond("sendMessage", tooMany("1"), http.StatusTooManyRequests)
	tr, w := patient(t, api)

	err := sendDM(context.Background(), tr)
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		t.Fatalf("got %v, want the rate-limit error", err)
	}
	if apiErr.Code != http.StatusTooManyRequests || apiErr.RetryAfter != time.Second {
		t.Errorf("got code %d retry after %v, want 429 and 1s", apiErr.Code, apiErr.RetryAfter)
	}
	if got := len(api.callsTo("sendMessage")); got != 1+maxRetries {
		t.Errorf("made %d calls, want %d", got, 1+maxRetries)
	}
	if got := len(w.all()); got != maxRetries {
		t.Errorf("waited %d times, want %d", got, maxRetries)
	}
}

// TestCallDoesNotWaitLongerThanItsBound: a long retry_after is a penalty, not a
// burst. Waiting it out would hold the caller's goroutine for a reply nobody is
// waiting for, so the error comes back at once — with the wait on it, for
// whoever reads the log.
func TestCallDoesNotWaitLongerThanItsBound(t *testing.T) {
	api := newStubAPI(t)
	api.respond("sendMessage", tooMany("600"), http.StatusTooManyRequests)
	tr, w := patient(t, api)

	err := sendDM(context.Background(), tr)
	var apiErr *apiError
	if !errors.As(err, &apiErr) || apiErr.RetryAfter != 10*time.Minute {
		t.Fatalf("got %v, want the rate-limit error carrying the 10m wait", err)
	}
	if got := len(api.callsTo("sendMessage")); got != 1 {
		t.Errorf("made %d calls, want 1", got)
	}
	if got := w.all(); len(got) != 0 {
		t.Errorf("waited %v, want no wait at all", got)
	}
}

// TestCallWaitsExactlyTheBound: the bound is inclusive. Five seconds is waited,
// one more is not.
func TestCallWaitsExactlyTheBound(t *testing.T) {
	for name, tc := range map[string]struct {
		retryAfter string
		wantCalls  int
	}{
		"at the bound":   {retryAfter: "5", wantCalls: 2},
		"past the bound": {retryAfter: "6", wantCalls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			api := newStubAPI(t)
			api.respondOnce("sendMessage", tooMany(tc.retryAfter), http.StatusTooManyRequests)
			tr, _ := patient(t, api)

			_ = sendDM(context.Background(), tr)
			if got := len(api.callsTo("sendMessage")); got != tc.wantCalls {
				t.Errorf("made %d calls, want %d", got, tc.wantCalls)
			}
		})
	}
}

// TestCallDoesNotWaitPastTheCallersDeadline: a wait that ends after the caller
// has stopped listening buys nothing. The call returns now rather than sleeping
// into a deadline it already knows it will miss.
func TestCallDoesNotWaitPastTheCallersDeadline(t *testing.T) {
	api := newStubAPI(t)
	api.respond("sendMessage", tooMany("4"), http.StatusTooManyRequests)
	tr, w := patient(t, api)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := sendDM(ctx, tr)
	var apiErr *apiError
	if !errors.As(err, &apiErr) || !apiErr.rateLimited() {
		t.Fatalf("got %v, want the rate-limit error", err)
	}
	if got := len(api.callsTo("sendMessage")); got != 1 {
		t.Errorf("made %d calls, want 1", got)
	}
	if got := w.all(); len(got) != 0 {
		t.Errorf("waited %v with 2s left, want no wait", got)
	}
}

// TestCallStopsWaitingWhenTheCallerGivesUp: cancelled mid-wait, the call
// returns the rate-limit error — why the reply did not go — and does not make
// another attempt on a context that is already dead.
func TestCallStopsWaitingWhenTheCallerGivesUp(t *testing.T) {
	api := newStubAPI(t)
	api.respond("sendMessage", tooMany("2"), http.StatusTooManyRequests)
	tr := newTransport(t, api)

	ctx, cancel := context.WithCancel(context.Background())
	tr.sleep = func(ctx context.Context, d time.Duration) error {
		cancel()
		return sleepContext(ctx, d)
	}

	done := make(chan error, 1)
	go func() { done <- sendDM(ctx, tr) }()

	select {
	case err := <-done:
		var apiErr *apiError
		if !errors.As(err, &apiErr) || !apiErr.rateLimited() {
			t.Fatalf("got %v, want the rate-limit error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the call sat out a wait its caller had abandoned")
	}
	if got := len(api.callsTo("sendMessage")); got != 1 {
		t.Errorf("made %d calls, want 1", got)
	}
}

// TestCallRetriesOnlyARateLimit: every other refusal is permanent, or of
// unknown outcome, and a message sent twice is worse than one not sent.
func TestCallRetriesOnlyARateLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"bad request": {`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`, http.StatusBadRequest},
		"not found":   {`{"ok":false,"error_code":404,"description":"Not Found"}`, http.StatusNotFound},
		"forbidden":   {`{"ok":false,"error_code":403,"description":"Forbidden: bot was blocked by the user"}`, http.StatusForbidden},
		"server error with a retry_after it should not have": {
			`{"ok":false,"error_code":500,"description":"Internal Server Error","parameters":{"retry_after":1}}`,
			http.StatusInternalServerError,
		},
		"not json": {`<html>502 Bad Gateway</html>`, http.StatusBadGateway},
	} {
		t.Run(name, func(t *testing.T) {
			api := newStubAPI(t)
			api.respond("sendMessage", tc.body, tc.status)
			tr, w := patient(t, api)

			if err := sendDM(context.Background(), tr); err == nil {
				t.Fatal("expected an error")
			}
			if got := len(api.callsTo("sendMessage")); got != 1 {
				t.Errorf("made %d calls, want 1", got)
			}
			if got := w.all(); len(got) != 0 {
				t.Errorf("waited %v, want no wait", got)
			}
		})
	}
}

// TestCallWaitsADefaultWhenTelegramDoesNotSay: a 429 without parameters still
// means "not now". Retrying at once would be the one thing it asked us not to do.
func TestCallWaitsADefaultWhenTelegramDoesNotSay(t *testing.T) {
	for name, body := range map[string]string{
		"no parameters":   `{"ok":false,"error_code":429,"description":"Too Many Requests"}`,
		"zero":            `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":0}}`,
		"negative":        `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":-5}}`,
		"null parameters": `{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":null}`,
	} {
		t.Run(name, func(t *testing.T) {
			api := newStubAPI(t)
			api.respondOnce("sendMessage", body, http.StatusTooManyRequests)
			tr, w := patient(t, api)

			if err := sendDM(context.Background(), tr); err != nil {
				t.Fatalf("Send: %v", err)
			}
			if got := w.all(); len(got) != 1 || got[0] != defaultRetryWait {
				t.Errorf("waited %v, want one wait of %v", got, defaultRetryWait)
			}
		})
	}
}

// TestAPIErrorCarriesWhereTheChatWent: a group upgraded to a supergroup has a
// new id, and Telegram says which. The error keeps it for the caller.
func TestAPIErrorCarriesWhereTheChatWent(t *testing.T) {
	api := newStubAPI(t)
	api.respond("sendMessage",
		`{"ok":false,"error_code":400,"description":"Bad Request: group chat was upgraded to a supergroup chat",`+
			`"parameters":{"migrate_to_chat_id":-1001234567890}}`,
		http.StatusBadRequest)
	tr, _ := patient(t, api)

	err := sendDM(context.Background(), tr)
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		t.Fatalf("got %v, want an API error", err)
	}
	if apiErr.MigrateToChatID != -1001234567890 {
		t.Errorf("MigrateToChatID = %d, want -1001234567890", apiErr.MigrateToChatID)
	}
	if apiErr.RetryAfter != 0 {
		t.Errorf("RetryAfter = %v on an error that named none", apiErr.RetryAfter)
	}
}

// TestALongReplyContinuesAfterARateLimit: the second piece of a split reply is
// the one most likely to be refused, coming straight after the first. Retried,
// the member gets the whole reply, each piece once.
func TestALongReplyContinuesAfterARateLimit(t *testing.T) {
	api := newStubAPI(t)
	tr, w := patient(t, api)

	long := make([]byte, maxMessageUnits+10)
	for i := range long {
		long[i] = 'a'
	}

	// First piece lands; the second is refused once, then accepted.
	api.respondOnce("sendMessage", `{"ok":true,"result":true}`, http.StatusOK)
	api.respondOnce("sendMessage", tooMany("1"), http.StatusTooManyRequests)

	err := tr.Send(context.Background(),
		chat.Conversation{Channel: chat.Telegram, SpaceID: "42", IsDM: true},
		chat.Actor{}, chat.Reply{Text: string(long)})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	calls := api.callsTo("sendMessage")
	if len(calls) != 3 {
		t.Fatalf("made %d calls, want piece one, piece two refused, piece two again", len(calls))
	}
	if string(calls[0].Body) == string(calls[1].Body) {
		t.Error("the first piece was sent twice")
	}
	if string(calls[1].Body) != string(calls[2].Body) {
		t.Error("the retry did not resend the refused piece")
	}
	if got := len(w.all()); got != 1 {
		t.Errorf("waited %d times, want 1", got)
	}
}

// TestSleepContext: the real wait, which every other test replaces.
func TestSleepContext(t *testing.T) {
	if err := sleepContext(context.Background(), time.Millisecond); err != nil {
		t.Errorf("an uninterrupted wait returned %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if err := sleepContext(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled wait returned %v, want context.Canceled", err)
	}
	if time.Since(start) > time.Second {
		t.Error("a cancelled wait was sat through")
	}
}

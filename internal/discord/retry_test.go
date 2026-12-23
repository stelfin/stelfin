package discord

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stelfin/stelfin/chat"
)

// tooMany is Discord's 429 with the wait in its JSON body.
func tooMany(retryAfter string) stubbedResponse {
	return stubbedResponse{
		status: http.StatusTooManyRequests,
		body:   `{"message":"You are being rate limited.","retry_after":` + retryAfter + `,"global":false}`,
	}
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
	tr := newTransport(t, newSigner(t), api)
	w := &waits{}
	tr.sleep = w.sleep
	return tr, w
}

// post sends a plain message to a channel: one authenticated REST call.
func post(ctx context.Context, tr *Transport) error {
	return tr.Send(ctx,
		chat.Conversation{Channel: chat.Discord, SpaceID: "2", IsDM: true},
		chat.Actor{}, chat.Reply{Text: "hello"})
}

// TestCallRetriesAfterTheWaitDiscordNamed: a 429 says the call did not happen
// and when to make it again. The reply is delivered on the second attempt, after
// the wait asked for, and the member never learns there was a limit.
func TestCallRetriesAfterTheWaitDiscordNamed(t *testing.T) {
	api := newStubAPI(t)
	api.answerOnce(tooMany("0.75"))
	tr, w := patient(t, api)

	if err := post(context.Background(), tr); err != nil {
		t.Fatalf("Send: %v", err)
	}
	calls := api.recorded()
	if len(calls) != 2 {
		t.Fatalf("made %d calls, want the refused one and the retry", len(calls))
	}
	if got := w.all(); len(got) != 1 || got[0] != 750*time.Millisecond {
		t.Errorf("waited %v, want exactly the 750ms Discord asked for", got)
	}

	// The retry is the same request: same body, same credential. The body is
	// not consumed by the first attempt.
	if string(calls[0].Body) != string(calls[1].Body) || len(calls[1].Body) == 0 {
		t.Errorf("the retry sent %q, the first attempt %q", calls[1].Body, calls[0].Body)
	}
	if calls[1].Auth != "Bot "+testBotToken {
		t.Errorf("the retry was sent with Authorization %q", calls[1].Auth)
	}
}

// TestAnInteractionFollowupIsRetriedWithoutTheBotToken: a followup's credential
// is the interaction token in its path. The retry must not grow a bot token the
// first attempt did not have — Discord rejects a bot-authenticated followup.
func TestAnInteractionFollowupIsRetriedWithoutTheBotToken(t *testing.T) {
	api := newStubAPI(t)
	api.answerOnce(tooMany("1"))
	tr, _ := patient(t, api)

	err := tr.Send(context.Background(),
		chat.Conversation{Channel: chat.Discord, SpaceID: "2", InteractionToken: "tok"},
		chat.Actor{}, chat.Reply{Text: "hello", Ephemeral: true})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	calls := api.recorded()
	if len(calls) != 2 {
		t.Fatalf("made %d calls, want 2", len(calls))
	}
	for i, c := range calls {
		if c.Method != http.MethodPatch || !strings.HasSuffix(c.Path, "/messages/@original") {
			t.Errorf("call %d was %s %s, want the edit of the deferred message", i, c.Method, c.Path)
		}
		if c.Auth != "" {
			t.Errorf("call %d carried Authorization %q", i, c.Auth)
		}
	}
}

// TestCallGivesUpAfterTwoRetries: a platform still refusing after two waits is
// not asked a fourth time. The error says how long it wanted.
func TestCallGivesUpAfterTwoRetries(t *testing.T) {
	api := newStubAPI(t)
	for range 1 + maxRetries + 1 {
		api.answerOnce(tooMany("1"))
	}
	tr, w := patient(t, api)

	err := post(context.Background(), tr)
	var apiErr *apiError
	if !errors.As(err, &apiErr) {
		t.Fatalf("got %v, want the rate-limit error", err)
	}
	if apiErr.Status != http.StatusTooManyRequests || apiErr.RetryAfter != time.Second {
		t.Errorf("got status %d retry after %v, want 429 and 1s", apiErr.Status, apiErr.RetryAfter)
	}
	if got := len(api.recorded()); got != 1+maxRetries {
		t.Errorf("made %d calls, want %d", got, 1+maxRetries)
	}
	if got := len(w.all()); got != maxRetries {
		t.Errorf("waited %d times, want %d", got, maxRetries)
	}
}

// TestCallDoesNotWaitLongerThanItsBound: a long retry_after is a global or an
// edge limit, not a burst. Waiting it out would hold the caller's goroutine for
// a reply nobody is waiting for, so the error comes back at once — with the wait
// on it, for whoever reads the log.
func TestCallDoesNotWaitLongerThanItsBound(t *testing.T) {
	for name, tc := range map[string]struct {
		retryAfter string
		wantCalls  int
	}{
		"at the bound":     {retryAfter: "5", wantCalls: 2},
		"just past it":     {retryAfter: "5.001", wantCalls: 1},
		"far past it":      {retryAfter: "3600", wantCalls: 1},
		"absurdly past it": {retryAfter: "1e300", wantCalls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			api := newStubAPI(t)
			api.answerOnce(tooMany(tc.retryAfter))
			tr, w := patient(t, api)

			err := post(context.Background(), tr)
			if got := len(api.recorded()); got != tc.wantCalls {
				t.Errorf("made %d calls, want %d", got, tc.wantCalls)
			}
			if tc.wantCalls > 1 {
				return
			}
			var apiErr *apiError
			if !errors.As(err, &apiErr) || apiErr.RetryAfter <= maxRetryWait {
				t.Errorf("got %v, want the rate-limit error carrying the wait", err)
			}
			if got := w.all(); len(got) != 0 {
				t.Errorf("waited %v, want no wait at all", got)
			}
		})
	}
}

// TestCallDoesNotWaitPastTheCallersDeadline: a wait that ends after the caller
// has stopped listening buys nothing. The call returns now rather than sleeping
// into a deadline it already knows it will miss.
func TestCallDoesNotWaitPastTheCallersDeadline(t *testing.T) {
	api := newStubAPI(t)
	api.answerOnce(tooMany("4"))
	tr, w := patient(t, api)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	err := post(ctx, tr)
	var apiErr *apiError
	if !errors.As(err, &apiErr) || !apiErr.rateLimited() {
		t.Fatalf("got %v, want the rate-limit error", err)
	}
	if got := len(api.recorded()); got != 1 {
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
	api.answerOnce(tooMany("2"))
	tr := newTransport(t, newSigner(t), api)

	ctx, cancel := context.WithCancel(context.Background())
	tr.sleep = func(ctx context.Context, d time.Duration) error {
		cancel()
		return sleepContext(ctx, d)
	}

	done := make(chan error, 1)
	go func() { done <- post(ctx, tr) }()

	select {
	case err := <-done:
		var apiErr *apiError
		if !errors.As(err, &apiErr) || !apiErr.rateLimited() {
			t.Fatalf("got %v, want the rate-limit error", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the call sat out a wait its caller had abandoned")
	}
	if got := len(api.recorded()); got != 1 {
		t.Errorf("made %d calls, want 1", got)
	}
}

// TestCallRetriesOnlyARateLimit: every other refusal is permanent, or of
// unknown outcome, and a message posted twice is worse than one not posted. A
// Retry-After on something that is not a 429 changes nothing.
func TestCallRetriesOnlyARateLimit(t *testing.T) {
	for name, status := range map[string]int{
		"bad request":         http.StatusBadRequest,
		"forbidden":           http.StatusForbidden,
		"not found":           http.StatusNotFound,
		"server error":        http.StatusInternalServerError,
		"service unavailable": http.StatusServiceUnavailable,
	} {
		t.Run(name, func(t *testing.T) {
			api := newStubAPI(t)
			api.answerOnce(stubbedResponse{
				status: status,
				body:   `{"message":"no","retry_after":1}`,
				header: map[string]string{"Retry-After": "1"},
			})
			tr, w := patient(t, api)

			err := post(context.Background(), tr)
			var apiErr *apiError
			if !errors.As(err, &apiErr) || apiErr.Status != status {
				t.Fatalf("got %v, want http %d", err, status)
			}
			if apiErr.RetryAfter != 0 {
				t.Errorf("RetryAfter = %v on a refusal that is not a rate limit", apiErr.RetryAfter)
			}
			if got := len(api.recorded()); got != 1 {
				t.Errorf("made %d calls, want 1", got)
			}
			if got := w.all(); len(got) != 0 {
				t.Errorf("waited %v, want no wait", got)
			}
		})
	}
}

// TestAnExpiredInteractionIsStillExpired: the retry loop sits under the
// fallback that decides what to do when an interaction token is gone. A 404
// must reach it untouched, once.
func TestAnExpiredInteractionIsStillExpired(t *testing.T) {
	api := newStubAPI(t)
	api.answerOnce(stubbedResponse{status: http.StatusNotFound, body: `{"message":"Unknown Webhook"}`})
	tr, w := patient(t, api)

	err := tr.Send(context.Background(),
		chat.Conversation{Channel: chat.Discord, SpaceID: "2", InteractionToken: "tok", IsDM: true},
		chat.Actor{}, chat.Reply{Text: "hello"})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	calls := api.recorded()
	if len(calls) != 2 || calls[1].Path != "/channels/2/messages" {
		t.Fatalf("calls = %+v, want the expired edit and then the channel post", calls)
	}
	if got := w.all(); len(got) != 0 {
		t.Errorf("waited %v, want no wait", got)
	}
}

// TestRetryAfter: where the wait is read from, and what is made of a value
// that cannot be trusted.
func TestRetryAfter(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		header string
		want   time.Duration
	}{
		"the body":                         {body: `{"retry_after":1.5}`, want: 1500 * time.Millisecond},
		"a whole number in the body":       {body: `{"retry_after":2}`, want: 2 * time.Second},
		"the body wins over the header":    {body: `{"retry_after":0.25}`, header: "9", want: 250 * time.Millisecond},
		"rounded up, never down":           {body: `{"retry_after":0.0004}`, want: time.Millisecond},
		"the header alone":                 {body: ``, header: "3", want: 3 * time.Second},
		"the header, fractional":           {body: ``, header: "0.5", want: 500 * time.Millisecond},
		"the header, padded":               {body: ``, header: " 2 ", want: 2 * time.Second},
		"an edge refusal that is not json": {body: `<html>error code: 1015</html>`, header: "4", want: 4 * time.Second},
		"a body without the field":         {body: `{"message":"slow down"}`, header: "2", want: 2 * time.Second},
		"a zero body falls to the header":  {body: `{"retry_after":0}`, header: "2", want: 2 * time.Second},
		"a negative body":                  {body: `{"retry_after":-1}`, header: "2", want: 2 * time.Second},
		"a string body":                    {body: `{"retry_after":"soon"}`, header: "2", want: 2 * time.Second},
		"a null body":                      {body: `{"retry_after":null}`, header: "2", want: 2 * time.Second},
		"neither":                          {body: `{}`, want: 0},
		"a header that is a date":          {body: `{}`, header: "Wed, 21 Oct 2026 07:28:00 GMT", want: 0},
		"a negative header":                {body: `{}`, header: "-3", want: 0},
		"a header that is not a number":    {body: `{}`, header: "NaN", want: 0},
		"an infinite header":               {body: `{}`, header: "Inf", want: 24 * time.Hour},
		"an absurd body is capped":         {body: `{"retry_after":1e300}`, want: 24 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			h := http.Header{}
			if tc.header != "" {
				h.Set("Retry-After", tc.header)
			}
			if got := retryAfter(h, []byte(tc.body)); got != tc.want {
				t.Errorf("retryAfter = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestCallReadsTheWaitFromTheHeader: the refusal that comes from the edge in
// front of Discord has no JSON body. The header is all there is, end to end.
func TestCallReadsTheWaitFromTheHeader(t *testing.T) {
	api := newStubAPI(t)
	api.answerOnce(stubbedResponse{
		status: http.StatusTooManyRequests,
		body:   `error code: 1015`,
		header: map[string]string{"Retry-After": "2"},
	})
	tr, w := patient(t, api)

	if err := post(context.Background(), tr); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := w.all(); len(got) != 1 || got[0] != 2*time.Second {
		t.Errorf("waited %v, want the 2s the header asked for", got)
	}
}

// TestCallWaitsADefaultWhenDiscordDoesNotSay: a 429 with no wait on it still
// means "not now". Retrying at once would be the one thing it asked us not to do.
func TestCallWaitsADefaultWhenDiscordDoesNotSay(t *testing.T) {
	api := newStubAPI(t)
	api.answerOnce(stubbedResponse{status: http.StatusTooManyRequests, body: `{}`})
	tr, w := patient(t, api)

	if err := post(context.Background(), tr); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if got := w.all(); len(got) != 1 || got[0] != defaultRetryWait {
		t.Errorf("waited %v, want one wait of %v", got, defaultRetryWait)
	}
}

// TestARateLimitErrorNeverCarriesTheBotToken: the error that survives the
// retries reaches a log like any other.
func TestARateLimitErrorNeverCarriesTheBotToken(t *testing.T) {
	api := newStubAPI(t)
	api.failAll(http.StatusTooManyRequests)
	tr, _ := patient(t, api)

	err := post(context.Background(), tr)
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), testBotToken) {
		t.Fatalf("error discloses the bot token: %v", err)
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

package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// DefaultAPIURL is Discord's REST root.
const DefaultAPIURL = "https://discord.com/api/v10"

// callTimeout bounds one REST call.
//
// These happen after the interaction has been acknowledged, on a goroutine with
// its own deadline. Short enough that a wedged call does not consume that
// budget, long enough that an ordinary followup over a slow link still lands.
const callTimeout = 15 * time.Second

// maxResponseBytes bounds a REST response read.
const maxResponseBytes = 1 << 20

// maxRetries is how many times a rate-limited call is tried again.
//
// Two, because a reply is worth a second and a third attempt and not a queue:
// the caller is a goroutine with a deadline, and a platform that is still
// refusing after two waits is telling us to stop, not to keep asking.
const maxRetries = 2

// maxRetryWait is the longest wait the platform may ask for and still get it.
//
// A per-route limit clears in a second or less. A longer wait is a global or
// a Cloudflare limit, and sitting on the caller's budget for it would hold a
// goroutine to deliver a reply nobody is waiting for any more. Past this the
// error is returned at once, with the wait on it.
const maxRetryWait = 5 * time.Second

// defaultRetryWait is used when a 429 does not say how long to wait.
const defaultRetryWait = time.Second

// apiError is a Discord-reported failure.
type apiError struct {
	Method string
	Path   string
	Status int
	Body   string

	// RetryAfter is how long Discord asked the bot to wait before calling
	// again. Set on a 429 that said, zero otherwise.
	RetryAfter time.Duration
}

func (e *apiError) Error() string {
	return fmt.Sprintf("discord: %s %s: http %d: %s", e.Method, e.Path, e.Status, e.Body)
}

// expired reports a followup rejected because the interaction token is no
// longer usable.
//
// Discord answers an unknown or expired interaction webhook with 404, and 401
// when the token is not accepted at all. Both mean the same thing to a caller:
// this route is gone, decide what to do instead. Fifteen minutes after the
// interaction, every followup lands here.
func (e *apiError) expired() bool {
	return e.Status == http.StatusNotFound || e.Status == http.StatusUnauthorized
}

// rateLimited reports whether Discord refused the call for coming too fast.
func (e *apiError) rateLimited() bool {
	return e.Status == http.StatusTooManyRequests
}

// retryAfter reads how long a 429 asks the caller to wait.
//
// Discord says it twice. The JSON body's retry_after is the precise one, in
// seconds with a fraction; the Retry-After header is the fallback, and the
// only one present when the refusal came from the edge in front of Discord
// rather than from Discord, whose body is then not JSON at all. A value that
// is missing, malformed or not positive is zero: the caller picks a default.
func retryAfter(header http.Header, body []byte) time.Duration {
	var parsed struct {
		RetryAfter *float64 `json:"retry_after"`
	}
	if json.Unmarshal(body, &parsed) == nil && parsed.RetryAfter != nil {
		if d := seconds(*parsed.RetryAfter); d > 0 {
			return d
		}
	}
	if v, err := strconv.ParseFloat(strings.TrimSpace(header.Get("Retry-After")), 64); err == nil {
		return seconds(v)
	}
	return 0
}

// seconds converts a platform's fractional seconds to a Duration, rounded up
// to the millisecond so the wait is never shorter than what was asked. Zero
// for anything not positive or not finite, and capped so that an absurd value
// cannot overflow into a short one.
func seconds(v float64) time.Duration {
	if math.IsNaN(v) || v <= 0 {
		return 0
	}
	const ceiling = 24 * time.Hour
	if v >= ceiling.Seconds() {
		return ceiling
	}
	return time.Duration(math.Ceil(v*1000)) * time.Millisecond
}

// worthWaiting reports whether a wait the platform asked for can be honoured:
// it is no longer than maxRetryWait, and the caller's deadline is still ahead
// once it is over. A retry that cannot be made is not waited for.
func worthWaiting(ctx context.Context, wait time.Duration) bool {
	if wait > maxRetryWait {
		return false
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= wait {
		return false
	}
	return ctx.Err() == nil
}

// sleepContext waits for d, or until ctx is done.
func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// call invokes one REST method.
//
// A call Discord refuses with 429 is made again after the wait Discord named,
// at most maxRetries times. Nothing else is retried: every other failure is
// either permanent or of unknown outcome, and posting a message twice is worse
// than posting it not at all. A 429 is the one refusal that says, in terms,
// that the call did not happen.
//
// authenticate selects whether the bot token is sent. Interaction followups
// must not carry it: the interaction token in the path is the credential, and
// Discord rejects a bot-authenticated followup. Everything else needs it.
func (d *Transport) call(ctx context.Context, method, path string, body any, authenticate bool) error {
	var encoded []byte
	if body != nil {
		var err error
		if encoded, err = json.Marshal(body); err != nil {
			return fmt.Errorf("discord: encode %s %s: %w", method, path, err)
		}
	}

	for attempt := 0; ; attempt++ {
		err := d.attempt(ctx, method, path, encoded, body != nil, authenticate)

		var apiErr *apiError
		if !errors.As(err, &apiErr) || !apiErr.rateLimited() || attempt >= maxRetries {
			return err
		}
		wait := apiErr.RetryAfter
		if wait <= 0 {
			wait = defaultRetryWait
		}
		if !worthWaiting(ctx, wait) {
			return err
		}
		if d.sleep(ctx, wait) != nil {
			// The caller gave up while we waited. What it needs to know is
			// why the reply did not go, which is the rate limit.
			return err
		}
	}
}

// attempt makes one REST request. Each attempt has callTimeout to itself: the
// time spent waiting out a rate limit is not taken from the retry.
func (d *Transport) attempt(ctx context.Context, method, path string, encoded []byte, hasBody, authenticate bool) error {
	var reader io.Reader
	if hasBody {
		reader = bytes.NewReader(encoded)
	}

	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, method, d.apiURL+path, reader)
	if err != nil {
		return fmt.Errorf("discord: build %s %s: %w", method, path, err)
	}
	if hasBody {
		req.Header.Set("Content-Type", "application/json")
	}
	if authenticate {
		req.Header.Set("Authorization", "Bot "+d.botToken)
	}

	resp, err := d.http.Do(req)
	if err != nil {
		return fmt.Errorf("discord: %s %s: request failed", method, path)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("discord: read %s %s response: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		apiErr := &apiError{Method: method, Path: path, Status: resp.StatusCode, Body: string(raw)}
		if apiErr.rateLimited() {
			apiErr.RetryAfter = retryAfter(resp.Header, raw)
		}
		return apiErr
	}
	return nil
}

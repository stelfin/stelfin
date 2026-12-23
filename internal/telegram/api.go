package telegram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

// DefaultAPIURL is Telegram's Bot API root.
const DefaultAPIURL = "https://api.telegram.org"

// callTimeout bounds one Bot API call.
//
// Derived from what it is for, not copied from elsewhere: these calls happen
// after the webhook has already been acknowledged, on a goroutine whose own
// deadline bounds the whole message. Short enough that a wedged call does not
// hold that budget, long enough that an ordinary sendMessage over a slow link
// still lands.
const callTimeout = 15 * time.Second

// maxResponseBytes bounds a Bot API response read. Telegram's replies are
// small; anything large is a proxy or a captive portal, not Telegram.
const maxResponseBytes = 1 << 20

// maxRetries is how many times a rate-limited call is tried again.
//
// Two, because a reply is worth a second and a third attempt and not a queue:
// the caller is a goroutine with a deadline, and a platform that is still
// refusing after two waits is telling us to stop, not to keep asking.
const maxRetries = 2

// maxRetryWait is the longest wait the platform may ask for and still get it.
//
// Telegram's retry_after is usually a second or a few. When it is longer the
// limit is not a burst, it is a penalty, and sitting on the caller's budget
// for it would hold a goroutine to deliver a reply nobody is waiting for any
// more. Past this the error is returned at once, with the wait on it.
const maxRetryWait = 5 * time.Second

// defaultRetryWait is used when a 429 does not say how long to wait.
const defaultRetryWait = time.Second

// apiError is a Telegram-reported failure.
type apiError struct {
	Method      string
	Code        int
	Description string

	// RetryAfter is how long Telegram asked the bot to wait before calling
	// again. Set on a 429 that carried parameters.retry_after, zero otherwise.
	RetryAfter time.Duration

	// MigrateToChatID is the supergroup a group was upgraded to. Set when
	// Telegram says the chat has moved, zero otherwise.
	MigrateToChatID int64
}

func (e *apiError) Error() string {
	return fmt.Sprintf("telegram: %s failed: %d %s", e.Method, e.Code, e.Description)
}

// envelope is the shape every Bot API response shares.
type envelope struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	ErrorCode   int             `json:"error_code"`
	Result      json.RawMessage `json:"result"`
	Parameters  *parameters     `json:"parameters"`
}

// parameters is what Telegram attaches to an error it thinks a client can act
// on without a human: how long to wait, or where the chat went.
type parameters struct {
	RetryAfter      int   `json:"retry_after"`
	MigrateToChatID int64 `json:"migrate_to_chat_id"`
}

// rateLimited reports whether Telegram refused the call for coming too fast.
func (e *apiError) rateLimited() bool {
	return e.Code == http.StatusTooManyRequests
}

// call invokes one Bot API method with a JSON body.
//
// A call Telegram refuses with 429 is made again after the wait Telegram named,
// at most maxRetries times. Nothing else is retried: every other failure is
// either permanent or of unknown outcome, and sending a message twice is worse
// than sending it not at all. A 429 is the one refusal that says, in terms,
// that the call did not happen.
//
// The bot token is in the URL path, which is how Telegram's API works and is
// also why no error from this function may carry the URL: the path *is* the
// credential. Errors name the method instead.
func (t *Transport) call(ctx context.Context, method string, req, out any) error {
	return t.callWith(ctx, t.http, callTimeout, method, req, out)
}

func (t *Transport) callWith(
	ctx context.Context, client *http.Client, timeout time.Duration, method string, req, out any,
) error {
	body, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("telegram: encode %s: %w", method, err)
	}

	for attempt := 0; ; attempt++ {
		err := t.attempt(ctx, client, timeout, method, body, out)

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
		if t.sleep(ctx, wait) != nil {
			// The caller gave up while we waited. What it needs to know is
			// why the reply did not go, which is the rate limit.
			return err
		}
	}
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

// attempt makes one Bot API request. Each attempt has the timeout to itself:
// the time spent waiting out a rate limit is not taken from the retry.
func (t *Transport) attempt(
	ctx context.Context, client *http.Client, timeout time.Duration, method string, body []byte, out any,
) error {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	url := t.apiURL + "/bot" + t.token + "/" + method
	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("telegram: build %s request: %w", method, err)
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(httpReq)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// net/http puts the request URL in its error string, and that URL
		// carries the bot token. Report the method instead.
		return fmt.Errorf("telegram: %s: request failed", method)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("telegram: read %s response: %w", method, err)
	}

	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("telegram: decode %s response (http %d): %w", method, resp.StatusCode, err)
	}
	if !env.OK {
		apiErr := &apiError{Method: method, Code: env.ErrorCode, Description: env.Description}
		if p := env.Parameters; p != nil {
			if p.RetryAfter > 0 {
				apiErr.RetryAfter = time.Duration(p.RetryAfter) * time.Second
			}
			apiErr.MigrateToChatID = p.MigrateToChatID
		}
		return apiErr
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(env.Result, out); err != nil {
		return fmt.Errorf("telegram: decode %s result: %w", method, err)
	}
	return nil
}

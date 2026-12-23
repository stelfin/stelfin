package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/stelfin/stelfin/chat"
)

// DefaultAPIURL is the Web API root.
const DefaultAPIURL = "https://slack.com/api"

// responseHost is where Slack's response_url points.
const responseHost = "hooks.slack.com"

const (
	callTimeout      = 15 * time.Second
	maxResponseBytes = 1 << 20
)

// message is the outbound body. mrkdwn is off and the text escaped, so nothing
// a user typed can become formatting or a channel-wide ping; unfurling is off,
// so no crawler opens a single-use link.
type message struct {
	Channel      string `json:"channel,omitempty"`
	User         string `json:"user,omitempty"`
	ThreadTS     string `json:"thread_ts,omitempty"`
	ResponseType string `json:"response_type,omitempty"`
	Text         string `json:"text"`
	Markdown     bool   `json:"mrkdwn"`
	UnfurlLinks  bool   `json:"unfurl_links"`
	UnfurlMedia  bool   `json:"unfurl_media"`
}

// Send delivers a reply: to the command's response_url while it works,
// otherwise through the Web API, privately when the reply asks for it.
func (t *Transport) Send(ctx context.Context, to chat.Conversation, actor chat.Actor, r chat.Reply) error {
	if strings.TrimSpace(r.Text) == "" {
		return errors.New("slack: refusing to send an empty message")
	}
	private := r.Ephemeral && !to.IsDM

	channel := to.ThreadID
	if channel == "" {
		channel = to.SpaceID
	}
	// A direct message addressed to a person rather than a channel.
	if channel == "" && to.IsDM {
		channel = actor.UserID
	}

	respond := ""
	if t.ownResponseURL(to.InteractionToken) {
		respond = to.InteractionToken
	}

	for _, piece := range chat.Split(r.Text, maxMessageLength) {
		body := message{Text: escape.Replace(piece)}
		if respond != "" {
			body.ResponseType = "in_channel"
			if r.Ephemeral {
				body.ResponseType = "ephemeral"
			}
			err := t.post(ctx, respond, body, false)
			if err == nil {
				continue
			}
			t.log.Warn("slack response_url refused a reply; using the Web API", "error", err)
			respond, body.ResponseType = "", ""
		}
		if channel == "" {
			return errors.New("slack: no channel to post to")
		}
		body.Channel, body.ThreadTS = channel, to.MessageID
		method := "/chat.postMessage"
		if private {
			method, body.User = "/chat.postEphemeral", actor.UserID
		}
		if err := t.post(ctx, t.apiURL+method, body, true); err != nil {
			return err
		}
	}
	return nil
}

// ownResponseURL keeps replies, which can carry signing links, from going
// anywhere but Slack.
func (t *Transport) ownResponseURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || raw == "" {
		return false
	}
	return (u.Scheme == "https" && u.Host == responseHost) || strings.HasPrefix(raw, t.apiURL+"/")
}

// post sends a JSON body. A Web API failure arrives as 200 with ok false; a
// response_url answers 200 and plain "ok".
func (t *Transport) post(ctx context.Context, target string, body message, webAPI bool) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return fmt.Errorf("slack: encode message: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(encoded))
	if err != nil {
		return errors.New("slack: build request")
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	if !webAPI {
		_, err := t.do(req)
		return err
	}
	req.Header.Set("Authorization", "Bearer "+t.botToken)
	return t.decode(req, nil)
}

// do never puts the URL in an error: a response_url is itself a credential.
func (t *Transport) do(req *http.Request) ([]byte, error) {
	resp, err := t.http.Do(req)
	if err != nil {
		return nil, errors.New("slack: request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, errors.New("slack: read response")
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("slack: http %d", resp.StatusCode)
	}
	return raw, nil
}

func (t *Transport) decode(req *http.Request, out any) error {
	raw, err := t.do(req)
	if err != nil {
		return err
	}
	var status struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &status); err != nil {
		return fmt.Errorf("slack: decode response: %w", err)
	}
	if !status.OK {
		return fmt.Errorf("slack: %s: %s", req.URL.Path, status.Error)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// IsSpaceAdmin reports whether a user is an admin or owner of the workspace.
// Needs the users:read scope.
func (t *Transport) IsSpaceAdmin(ctx context.Context, spaceID, userID string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		t.apiURL+"/users.info?user="+url.QueryEscape(userID), nil)
	if err != nil {
		return false, errors.New("slack: build request")
	}
	req.Header.Set("Authorization", "Bearer "+t.botToken)
	var out struct {
		User struct {
			TeamID       string `json:"team_id"`
			Admin        bool   `json:"is_admin"`
			Owner        bool   `json:"is_owner"`
			PrimaryOwner bool   `json:"is_primary_owner"`
		} `json:"user"`
	}
	if err := t.decode(req, &out); err != nil {
		return false, err
	}
	u := out.User
	// Somebody from another organisation in a shared channel administers
	// theirs, not this one.
	return u.TeamID == spaceID && (u.Admin || u.Owner || u.PrimaryOwner), nil
}

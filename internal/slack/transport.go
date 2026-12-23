// Package slack is the Slack transport: slash commands and the Events API,
// delivered to one webhook.
//
// Slack signs every delivery with HMAC-SHA256 over its timestamp and body, so
// the body can be believed. What it does not carry is whether the sender
// administers the workspace, so that is asked of the Web API.
//
// Commands live in the app manifest (docs/slack-manifest.yaml), not in an API
// this process can call. An app may declare 50 and stelfin has more, so
// /stelfin <command> reaches any of them.
package slack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stelfin/stelfin/chat"
)

const (
	signatureHeader = "X-Slack-Signature"
	timestampHeader = "X-Slack-Request-Timestamp"
)

// signatureFreshness is Slack's own advice: an older delivery is a replay.
const signatureFreshness = 5 * time.Minute

// maxMessageLength keeps one message under the size Slack asks for, with room
// for the characters escaping adds.
const maxMessageLength = 3000

// umbrellaCommand takes any command as its first word.
const umbrellaCommand = "stelfin"

// Config describes the transport.
type Config struct {
	// SigningSecret authenticates deliveries.
	SigningSecret string
	// BotToken authenticates Web API calls.
	BotToken string
	// APIURL overrides the Web API root, for tests.
	APIURL string
	// HTTPClient overrides the client used for outbound calls.
	HTTPClient *http.Client
	// Now overrides the clock, for tests.
	Now func() time.Time
	// Log receives the one notice this transport has to give.
	Log *slog.Logger
}

// Transport implements chat.Transport and chat.AdminChecker for Slack.
type Transport struct {
	secret   []byte
	botToken string
	apiURL   string
	http     *http.Client
	now      func() time.Time
	log      *slog.Logger
}

// New returns a Transport.
func New(cfg Config) (*Transport, error) {
	if strings.TrimSpace(cfg.SigningSecret) == "" {
		return nil, errors.New("slack: signing secret is required")
	}
	if strings.TrimSpace(cfg.BotToken) == "" {
		return nil, errors.New("slack: bot token is required")
	}
	t := &Transport{
		secret:   []byte(cfg.SigningSecret),
		botToken: cfg.BotToken,
		apiURL:   strings.TrimSuffix(cfg.APIURL, "/"),
		http:     cfg.HTTPClient,
		now:      cfg.Now,
		log:      cfg.Log,
	}
	if t.apiURL == "" {
		t.apiURL = DefaultAPIURL
	}
	if t.http == nil {
		t.http = &http.Client{Timeout: callTimeout}
	}
	if t.now == nil {
		t.now = time.Now
	}
	if t.log == nil {
		t.log = slog.Default()
	}
	return t, nil
}

// Channel reports chat.Slack.
func (t *Transport) Channel() chat.Channel { return chat.Slack }

// Verify checks v0=HMAC-SHA256(secret, "v0:timestamp:body") and that the
// timestamp is recent.
func (t *Transport) Verify(r *http.Request) ([]byte, error) {
	got := r.Header.Get(signatureHeader)
	ts := r.Header.Get(timestampHeader)
	secs, err := strconv.ParseInt(ts, 10, 64)
	if got == "" || err != nil {
		return nil, chat.ErrUnauthenticated
	}
	if age := t.now().Sub(time.Unix(secs, 0)); age > signatureFreshness || age < -signatureFreshness {
		return nil, chat.ErrUnauthenticated
	}
	body, err := chat.ReadLimited(r)
	if err != nil {
		return nil, err
	}
	mac := hmac.New(sha256.New, t.secret)
	mac.Write([]byte("v0:" + ts + ":"))
	mac.Write(body)
	if !hmac.Equal([]byte(got), []byte("v0="+hex.EncodeToString(mac.Sum(nil)))) {
		return nil, chat.ErrUnauthenticated
	}
	return body, nil
}

// Parse turns a verified delivery into a chat.Delivery. The Events API sends
// JSON; slash commands send a form.
func (t *Transport) Parse(body []byte) (chat.Delivery, error) {
	if len(body) > 0 && body[0] == '{' {
		return t.parseEvent(body)
	}
	return t.parseCommand(body)
}

func done() chat.Delivery { return chat.Delivery{Ack: chat.Ack{Status: http.StatusOK}} }

func (t *Transport) parseCommand(body []byte) (chat.Delivery, error) {
	form, err := url.ParseQuery(string(body))
	if err != nil {
		return chat.Delivery{}, fmt.Errorf("slack: decode command: %w", err)
	}
	name := strings.ToLower(strings.TrimPrefix(form.Get("command"), "/"))
	team, channel := form.Get("team_id"), form.Get("channel_id")
	user, trigger := form.Get("user_id"), form.Get("trigger_id")
	if name == "" || team == "" || channel == "" || user == "" || trigger == "" {
		return done(), nil
	}

	args := strings.TrimSpace(form.Get("text"))
	if name == umbrellaCommand {
		first, rest, _ := strings.Cut(args, " ")
		name = strings.ToLower(strings.TrimPrefix(first, "/"))
		if name == "" {
			name = "help"
		}
		args = strings.TrimSpace(rest)
	}

	// Who a role command is about, by immutable id, as Slack hands over an
	// escaped mention.
	var options map[string]string
	if name == "grant" || name == "revoke" {
		if m := userMention.FindStringSubmatch(args); m != nil {
			options = map[string]string{"user": m[1]}
			args = strings.Join(strings.Fields(strings.Replace(args, m[0], " ", 1)), " ")
		}
	}

	isDM := strings.HasPrefix(channel, "D") || form.Get("channel_name") == "directmessage"
	d := done()
	d.Messages = []chat.Inbound{{
		DedupeID: "slack:" + trigger,
		Actor: chat.Actor{
			Channel: chat.Slack,
			UserID:  user,
			Handle:  form.Get("user_name"),
		},
		Conversation: chat.Conversation{
			Channel:  chat.Slack,
			SpaceID:  space(team, channel, isDM),
			ThreadID: channel,
			// The private way back into a channel the bot may not be in.
			InteractionToken: form.Get("response_url"),
			IsDM:             isDM,
		},
		Command:    name,
		Args:       plain(args),
		Options:    options,
		ReceivedAt: t.now(),
	}}
	return d, nil
}

// space is the tenant key: the Slack workspace, except in a direct message,
// which belongs to no workspace of stelfin's, as on the other platforms.
func space(team, channel string, isDM bool) string {
	if isDM {
		return channel
	}
	return team
}

type envelope struct {
	Type           string `json:"type"`
	Challenge      string `json:"challenge"`
	TeamID         string `json:"team_id"`
	EventID        string `json:"event_id"`
	Authorizations []struct {
		UserID string `json:"user_id"`
	} `json:"authorizations"`
	Event struct {
		Type        string `json:"type"`
		Subtype     string `json:"subtype"`
		BotID       string `json:"bot_id"`
		User        string `json:"user"`
		Text        string `json:"text"`
		Channel     string `json:"channel"`
		ChannelType string `json:"channel_type"`
		TS          string `json:"ts"`
		ThreadTS    string `json:"thread_ts"`
	} `json:"event"`
}

func (t *Transport) parseEvent(body []byte) (chat.Delivery, error) {
	var in envelope
	if err := json.Unmarshal(body, &in); err != nil {
		return chat.Delivery{}, fmt.Errorf("slack: decode event: %w", err)
	}
	if in.Type == "url_verification" {
		return chat.Delivery{Ack: chat.Ack{
			Status: http.StatusOK, ContentType: "text/plain", Body: []byte(in.Challenge),
		}}, nil
	}

	e := in.Event
	isDM := e.Type == "message" && e.ChannelType == "im"
	switch {
	case in.Type != "event_callback", in.EventID == "", in.TeamID == "":
		return done(), nil
	case e.Type != "app_mention" && !isDM:
		return done(), nil
	// Bots, including this one, must not instruct a payment; edits and other
	// subtypes are not new instructions.
	case e.BotID != "", e.Subtype != "", e.User == "", e.Channel == "":
		return done(), nil
	}

	text := strings.TrimSpace(e.Text)
	// Only a mention that opens the message addresses the bot, so "ask
	// @stelfin about /pay 5000" is not an instruction.
	lead := userMention.FindStringSubmatch(text)
	addressed := lead != nil && strings.HasPrefix(text, lead[0]) &&
		len(in.Authorizations) > 0 && lead[1] == in.Authorizations[0].UserID
	if addressed {
		text = strings.TrimLeft(text[len(lead[0]):], " \t\n,:;—-")
	} else if !isDM {
		return done(), nil
	}
	if strings.TrimSpace(text) == "" {
		return done(), nil
	}

	d := done()
	d.Messages = []chat.Inbound{{
		DedupeID: "slack:" + in.EventID,
		Actor:    chat.Actor{Channel: chat.Slack, UserID: e.User},
		Conversation: chat.Conversation{
			Channel:   chat.Slack,
			SpaceID:   space(in.TeamID, e.Channel, isDM),
			ThreadID:  e.Channel,
			MessageID: e.ThreadTS,
			IsDM:      isDM,
		},
		Args:       plain(text),
		ReceivedAt: t.now(),
	}}
	return d, nil
}

var (
	userMention = regexp.MustCompile(`<@([UW][A-Z0-9]+)(?:\|[^>]*)?>`)
	bracketed   = regexp.MustCompile(`<([^<>]*)>`)
	unescape    = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
	escape      = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
)

// plain turns Slack's wire text back into what the person typed: references
// become their label, or their target when they have none.
func plain(s string) string {
	s = bracketed.ReplaceAllStringFunc(s, func(m string) string {
		target, label, ok := strings.Cut(m[1:len(m)-1], "|")
		if !ok {
			return target
		}
		if strings.HasPrefix(target, "@") || strings.HasPrefix(target, "#") {
			return target[:1] + label
		}
		return label
	})
	return unescape.Replace(s)
}

// RegisterCommands does nothing: Slack declares commands in the app manifest,
// and offers a bot no call that changes them.
func (t *Transport) RegisterCommands(context.Context, []chat.Command) error {
	t.log.Info("slack commands come from the app manifest, docs/slack-manifest.yaml; nothing to register")
	return nil
}

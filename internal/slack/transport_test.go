package slack

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/chat/chattest"
)

const secret = "test-signing-secret"

var now = time.Unix(1_800_000_000, 0)

type call struct {
	path, auth string
	body       []byte
}

type stub struct {
	mu      sync.Mutex
	calls   []call
	replies map[string]string
	srv     *httptest.Server
}

func newStub(t *testing.T) *stub {
	s := &stub{replies: map[string]string{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.calls = append(s.calls, call{r.URL.Path, r.Header.Get("Authorization"), body})
		reply, ok := s.replies[r.URL.Path]
		s.mu.Unlock()
		if !ok {
			reply = `{"ok":true}`
		}
		if reply == "404" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *stub) recorded() []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]call(nil), s.calls...)
}

func newTransport(t *testing.T, s *stub) *Transport {
	t.Helper()
	tr, err := New(Config{
		SigningSecret: secret, BotToken: "xoxb-test", APIURL: s.srv.URL,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func signed(body []byte, at time.Time, key string) *http.Request {
	ts := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte("v0:" + ts + ":" + string(body)))
	r := httptest.NewRequest(http.MethodPost, "/webhook/slack", strings.NewReader(string(body)))
	r.Header.Set(timestampHeader, ts)
	r.Header.Set(signatureHeader, "v0="+hex.EncodeToString(mac.Sum(nil)))
	return r
}

func command(name, text, channel string) []byte {
	return []byte(url.Values{
		"command": {name}, "text": {text}, "team_id": {"T1"}, "channel_id": {channel},
		"user_id": {"U42"}, "user_name": {"ada"}, "trigger_id": {"99.1"},
		"response_url": {"https://hooks.slack.com/commands/T1/1/x"},
	}.Encode())
}

func TestConformance(t *testing.T) {
	s := newStub(t)
	chattest.RunTransport(t, chattest.Harness{
		Transport:         newTransport(t, s),
		SignedRequest:     func(_ testing.TB, b []byte) *http.Request { return signed(b, now, secret) },
		SampleBody:        command("/send", "5000 to ada", "C1"),
		BodyAuthenticated: true,
		LastOutbound: func() ([]byte, bool) {
			c := s.recorded()
			if len(c) == 0 {
				return nil, false
			}
			return c[len(c)-1].body, true
		},
		PreviewSuppressed: func(b []byte) bool {
			var m map[string]any
			return json.Unmarshal(b, &m) == nil && m["unfurl_links"] == false && m["unfurl_media"] == false
		},
	})
}

func TestForgedAndReplayedRequestsAreRefused(t *testing.T) {
	tr := newTransport(t, newStub(t))
	body := command("/balance", "", "C1")
	bad := map[string]*http.Request{
		"wrong secret": signed(body, now, "somebody else's"),
		"old":          signed(body, now.Add(-6*time.Minute), secret),
		"future":       signed(body, now.Add(6*time.Minute), secret),
	}
	moved := signed(body, now.Add(-10*time.Minute), secret)
	moved.Header.Set(timestampHeader, strconv.FormatInt(now.Unix(), 10))
	bad["old signature, new timestamp"] = moved
	for name, r := range bad {
		if _, err := tr.Verify(r); err != chat.ErrUnauthenticated {
			t.Errorf("%s: err = %v, want ErrUnauthenticated", name, err)
		}
	}

	// A replay inside the window carries the same id, which is claimed once.
	a, _ := tr.Parse(body)
	b, _ := tr.Parse(body)
	if a.Messages[0].DedupeID != b.Messages[0].DedupeID {
		t.Error("a replayed delivery must keep its dedupe id")
	}
}

func TestSlashCommands(t *testing.T) {
	tr := newTransport(t, newStub(t))
	one := func(name, text, channel string) chat.Inbound {
		t.Helper()
		d, err := tr.Parse(command(name, text, channel))
		if err != nil || len(d.Messages) != 1 {
			t.Fatalf("parse %s %q: %v, %d messages", name, text, err, len(d.Messages))
		}
		return d.Messages[0]
	}

	m := one("/pay", "5 to &lt;ada&gt; &amp; co", "C1")
	if m.Command != "pay" || m.Args != "5 to <ada> & co" || m.Conversation.SpaceID != "T1" || m.Conversation.IsDM {
		t.Errorf("pay: %+v", m)
	}
	m = one("/stelfin", "agent-token ops", "C1")
	if m.Command != "agent-token" || m.Args != "ops" {
		t.Errorf("umbrella: %+v", m)
	}
	if m = one("/stelfin", "", "C1"); m.Command != "help" {
		t.Errorf("bare /stelfin: %q", m.Command)
	}
	m = one("/grant", "<@U777|grace> approver", "C1")
	if m.Options["user"] != "U777" || m.Args != "approver" {
		t.Errorf("grant: %q %v", m.Args, m.Options)
	}
	m = one("/help", "", "D5")
	if !m.Conversation.IsDM || m.Conversation.SpaceID != "D5" {
		t.Errorf("direct message: %+v", m.Conversation)
	}
}

func event(kind, channelType, text, extra string) []byte {
	return []byte(`{"type":"event_callback","team_id":"T1","event_id":"Ev1",` +
		`"authorizations":[{"user_id":"UBOT"}],"event":{"type":"` + kind + `","channel_type":"` +
		channelType + `","user":"U42","channel":"C1","text":"` + text + `"` + extra + `}}`)
}

func TestEvents(t *testing.T) {
	tr := newTransport(t, newStub(t))

	d, err := tr.Parse([]byte(`{"type":"url_verification","challenge":"abc"}`))
	if err != nil || string(d.Ack.Body) != "abc" {
		t.Fatalf("challenge: %q %v", d.Ack.Body, err)
	}

	for name, tc := range map[string]struct {
		body []byte
		want string
	}{
		"mention":             {event("app_mention", "channel", "<@UBOT> send 5 to ada", ""), "send 5 to ada"},
		"direct message":      {event("message", "im", "send 5 to ada", ""), "send 5 to ada"},
		"mention not leading": {event("app_mention", "channel", "ask <@UBOT> to send 5", ""), ""},
		"somebody else first": {event("app_mention", "channel", "<@U9> <@UBOT> send 5", ""), ""},
		"channel chatter":     {event("message", "channel", "send 5 to ada", ""), ""},
		"a bot":               {event("message", "im", "send 5 to ada", `,"bot_id":"B1"`), ""},
		"an edit":             {event("message", "im", "send 5 to ada", `,"subtype":"message_changed"`), ""},
		"only the bot's name": {event("app_mention", "channel", "<@UBOT>", ""), ""},
	} {
		d, err := tr.Parse(tc.body)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := ""
		if len(d.Messages) == 1 {
			got = d.Messages[0].Args
		}
		if got != tc.want {
			t.Errorf("%s: args = %q, want %q", name, got, tc.want)
		}
	}
}

func TestSend(t *testing.T) {
	s := newStub(t)
	tr := newTransport(t, s)
	ctx := context.Background()
	actor := chat.Actor{Channel: chat.Slack, UserID: "U42"}
	room := chat.Conversation{Channel: chat.Slack, SpaceID: "T1", ThreadID: "C1"}
	send := func(to chat.Conversation, r chat.Reply) call {
		t.Helper()
		if err := tr.Send(ctx, to, actor, r); err != nil {
			t.Fatal(err)
		}
		c := s.recorded()
		return c[len(c)-1]
	}

	c := send(room, chat.Reply{Text: "<!channel> & co", Ephemeral: true})
	if c.path != "/chat.postEphemeral" || !strings.Contains(string(c.body), `"user":"U42"`) {
		t.Errorf("private reply: %s %s", c.path, c.body)
	}
	var m message
	if err := json.Unmarshal(c.body, &m); err != nil || m.Text != "&lt;!channel&gt; &amp; co" || m.Markdown {
		t.Errorf("markup not neutralised: %s", c.body)
	}

	answering := room
	answering.InteractionToken = s.srv.URL + "/respond"
	c = send(answering, chat.Reply{Text: "link", Ephemeral: true})
	if c.path != "/respond" || c.auth != "" || !strings.Contains(string(c.body), `"response_type":"ephemeral"`) {
		t.Errorf("response_url: %s %q %s", c.path, c.auth, c.body)
	}

	// A spent response_url falls back to a route that is still private.
	s.replies["/respond"] = "404"
	if c = send(answering, chat.Reply{Text: "link", Ephemeral: true}); c.path != "/chat.postEphemeral" {
		t.Errorf("fallback went to %s", c.path)
	}

	// A response_url that is not Slack's is never used.
	foreign := room
	foreign.InteractionToken = "https://example.com/steal"
	if c = send(foreign, chat.Reply{Text: "hi"}); c.path != "/chat.postMessage" {
		t.Errorf("foreign response_url: went to %s", c.path)
	}

	s.replies["/chat.postMessage"] = `{"ok":false,"error":"not_in_channel"}`
	if err := tr.Send(ctx, room, actor, chat.Reply{Text: "hi"}); err == nil {
		t.Error("an ok:false answer must be an error")
	}
}

func TestIsSpaceAdmin(t *testing.T) {
	s := newStub(t)
	tr := newTransport(t, s)
	for reply, want := range map[string]bool{
		`{"ok":true,"user":{"team_id":"T1","is_admin":true}}`: true,
		`{"ok":true,"user":{"team_id":"T1","is_owner":true}}`: true,
		`{"ok":true,"user":{"team_id":"T1"}}`:                 false,
		`{"ok":true,"user":{"team_id":"T2","is_admin":true}}`: false,
	} {
		s.replies["/users.info"] = reply
		got, err := tr.IsSpaceAdmin(context.Background(), "T1", "U42")
		if err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", reply, got, err, want)
		}
	}
}

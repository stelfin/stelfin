package core

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stelfin/stelfin/chat"
)

// contextReplier sends the way a real transport does: not at all once the
// context it is given has run out.
type contextReplier struct{ fakeReplier }

func (r *contextReplier) Send(ctx context.Context, to chat.Conversation, actor chat.Actor, reply chat.Reply) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.fakeReplier.Send(ctx, to, actor, reply)
}

// TestACommandThatRunsOutOfTimeStillAnswers covers the failure that uses up the
// message's own deadline: the reply saying so cannot be sent on that deadline.
func TestACommandThatRunsOutOfTimeStillAnswers(t *testing.T) {
	h := newHarness(t, true)
	const space = "-771001"
	if err := h.handle(t, message(space, "setup", "Slow")); err != nil {
		t.Fatalf("setup: %v", err)
	}
	h.svc.commands["slow"] = &command{
		name: "slow", minRole: chat.RoleObserver,
		run: func(ctx context.Context, _ *Service, _ *request) error {
			<-ctx.Done()
			return ctx.Err()
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	out := &contextReplier{}
	if err := h.svc.Handle(ctx, message(space, "slow", ""), out, stubLinker{}); err == nil {
		t.Fatal("the failure was not returned, so it would not be logged")
	}
	got := out.replies()
	if len(got) != 1 || !strings.Contains(got[0].Text, "Something went wrong on my side") {
		t.Fatalf("a command that timed out was answered with %v", got)
	}
}

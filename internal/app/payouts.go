package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/stelfin/stelfin/chat"
	"github.com/stelfin/stelfin/core"
	"github.com/stelfin/stelfin/ledger/store"
)

// payoutPollInterval is how often the anchor is asked about unfinished
// payouts. Bank transfers take hours; a minute is soon enough.
const payoutPollInterval = time.Minute

// reportPayouts tells whoever asked for a payout when the anchor's status for
// it changes, until ctx is done.
func reportPayouts(
	ctx context.Context, poll func(context.Context) ([]store.Payout, error),
	send func(context.Context, chat.Conversation, chat.Actor, chat.Reply) error,
	every time.Duration, log *slog.Logger,
) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		changed, err := poll(ctx)
		if err != nil && ctx.Err() == nil {
			log.Warn("could not check every payout with the anchor", "error", err)
		}
		for _, p := range changed {
			to := chat.Conversation{Channel: p.Channel, SpaceID: p.SpaceID, ThreadID: p.ThreadID}
			actor := chat.Actor{Channel: p.Channel, UserID: p.UserID}
			reply := chat.Reply{Text: core.PayoutProgress(p), Ephemeral: true}
			err := send(ctx, to, actor, reply)
			// Discord can only be private while somebody's command is open.
			// The line carries no link, so then it is posted where the payout
			// was asked for.
			if errors.Is(err, chat.ErrLinkInPublic) {
				reply.Ephemeral = false
				err = send(ctx, to, actor, reply)
			}
			if err != nil {
				log.Warn("could not report a payout's progress", "payout", p.ID, "error", err)
			}
		}
	}
}

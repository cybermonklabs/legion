//go:build natslive

package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MoveToolEntry is the operator entry of BROKER_NATS_SERVICES the move tool stand-in connects
// as, which the rig's auth callout admits under this name.
const MoveToolEntry = "operator/move-tool"

// moveToolPause is how long the move tool waits before it sends retire again after an answer of
// not_done or none.
const moveToolPause = 200 * time.Millisecond

// moveToolWait is how long the move tool waits for fan-out's answer to one retire.
const moveToolWait = 5 * time.Second

// MoveTool stands in for the cohort move tool (INFRA-7053): it sends the move back's retire on
// nativeaccounts.MoveBackSubject from a connection of the operator entry of BROKER_NATS_SERVICES,
// MoveToolEntry in nativeaccounts.ClientsAccount, through the rig's auth callout.
type MoveTool struct {
	conn *natsgo.Conn
}

// MoveTool is the move tool stand-in on member, connected until the test ends.
func (r *Rig) MoveTool(t testing.TB, member int) *MoveTool {
	t.Helper()
	return &MoveTool{conn: r.ConnectClients(t, member, MoveToolEntry)}
}

// Retire sends retire of session sid in run runID, and sends it again until fan-out answers done,
// since fan-out answers not_done while the session's mark write is pending, after every head
// already reads retired. A send no subscriber or no answer met is sent again too. It returns each
// answer fan-out gave, in order, and an error where fan-out answered one with an error, or ctx ended
// first.
func (m *MoveTool) Retire(ctx context.Context, sid, runID string) ([]native.MoveBackReply, error) {
	body, err := native.EncodeMoveBackRequest(native.MoveBackRequest{Session: sid, RunID: runID})
	if err != nil {
		return nil, fmt.Errorf("encode retire of %s: %w", sid, err)
	}
	var replies []native.MoveBackReply
	for {
		wait, cancel := context.WithTimeout(ctx, moveToolWait)
		answer, err := m.conn.RequestWithContext(wait, nativeaccounts.MoveBackSubject, body)
		cancel()
		switch {
		case err == nil:
			reply, err := native.DecodeMoveBackReply(answer.Data)
			if err != nil {
				return replies, fmt.Errorf("fan-out's answer %q to retire of %s: %w", answer.Data, sid, err)
			}
			replies = append(replies, reply)
			if reply.Error != "" {
				return replies, fmt.Errorf("fan-out refused retire of %s: %s", sid, reply.Error)
			}
			if reply.Retire == native.MoveBackRetireDone {
				return replies, nil
			}
		case ctx.Err() != nil:
			return replies, fmt.Errorf("retire of %s answered %d times, none done, before the wait ended: %w", sid, len(replies), ctx.Err())
		case !errors.Is(err, natsgo.ErrNoResponders) && !errors.Is(err, context.DeadlineExceeded):
			return replies, fmt.Errorf("send retire of %s: %w", sid, err)
		}
		select {
		case <-ctx.Done():
			return replies, fmt.Errorf("retire of %s answered %d times, none done, before the wait ended: %w", sid, len(replies), ctx.Err())
		case <-time.After(moveToolPause):
		}
	}
}

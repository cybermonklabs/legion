//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// NewestMatched is the stream sequence of the newest message stream holds on a subject durable
// filters for, or 0 when it holds none. A wait for a consumer to have nothing pending can end
// before the consumer counts a stored message, since nats-server answers the publish before it
// signals the stream's consumers (server/stream.go, processJetStreamMsg); a wait for the ack floor
// to reach this sequence cannot.
func NewestMatched(js natsgo.JetStreamContext, stream, durable string) (uint64, error) {
	info, err := js.ConsumerInfo(stream, durable)
	if err != nil {
		return 0, fmt.Errorf("read %s on %s: %w", durable, stream, err)
	}
	filters := info.Config.FilterSubjects
	if info.Config.FilterSubject != "" {
		filters = append(filters, info.Config.FilterSubject)
	}
	if len(filters) == 0 {
		state, err := js.StreamInfo(stream)
		if err != nil {
			return 0, fmt.Errorf("read %s: %w", stream, err)
		}
		return state.State.LastSeq, nil
	}
	var newest uint64
	for _, filter := range filters {
		message, err := js.GetLastMsg(stream, filter)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("read the newest message of %s on %s: %w", stream, filter, err)
		}
		newest = max(newest, message.Sequence)
	}
	return newest, nil
}

// AwaitConsumed waits until durable has acknowledged every message stream holds on its subjects
// when the wait begins, and holds no message unacknowledged.
func AwaitConsumed(t testing.TB, js natsgo.JetStreamContext, stream, durable, what string) {
	t.Helper()
	newest, err := NewestMatched(js, stream, durable)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	testwait.Until(t, what, func() (string, bool) {
		info, err := js.ConsumerInfo(stream, durable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s acknowledged through stream sequence %d of %d, with %d delivered and unacknowledged", durable, info.AckFloor.Stream, newest, info.NumAckPending),
			info.AckFloor.Stream >= newest && info.NumAckPending == 0
	})
}

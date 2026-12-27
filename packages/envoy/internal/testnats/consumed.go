//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

// NewestMatched is the stream sequence of the newest message stream holds on a subject durable
// filters for, or 0 when it holds none. A wait for a consumer to have nothing pending can end
// before the consumer counts a stored message, since nats-server answers the publish before it
// signals the stream's consumers (server/stream.go, processJetStreamMsg); a wait for the ack floor
// to reach this sequence cannot.
func NewestMatched(js natsgo.JetStreamContext, stream, durable string, opts ...natsgo.JSOpt) (uint64, error) {
	info, err := js.ConsumerInfo(stream, durable, opts...)
	if err != nil {
		return 0, fmt.Errorf("read %s on %s: %w", durable, stream, err)
	}
	filters := info.Config.FilterSubjects
	if info.Config.FilterSubject != "" {
		filters = append(filters, info.Config.FilterSubject)
	}
	if len(filters) == 0 || slices.Contains(filters, ">") {
		return 0, fmt.Errorf("%s on %s filters for every subject: nats-server reads the newest message on every subject at the stream's last sequence (server/memstore.go, lastSeqLocked), which outlives a removed message", durable, stream)
	}
	var newest uint64
	for _, filter := range filters {
		message, err := js.GetLastMsg(stream, filter, opts...)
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
// when the wait first reads them, and holds no message unacknowledged.
func AwaitConsumed(t testing.TB, js natsgo.JetStreamContext, stream, durable, what string) {
	t.Helper()
	ctx := natsgo.Context(testwait.Context(t))
	var newest uint64
	read := false
	testwait.Until(t, what, func() (string, bool) {
		if !read {
			var err error
			if newest, err = NewestMatched(js, stream, durable, ctx); err != nil {
				return err.Error(), false
			}
			read = true
		}
		info, err := js.ConsumerInfo(stream, durable, ctx)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%s acknowledged through stream sequence %d of %d, with %d delivered and unacknowledged", durable, info.AckFloor.Stream, newest, info.NumAckPending),
			info.AckFloor.Stream >= newest && info.NumAckPending == 0
	})
}

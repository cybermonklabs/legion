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

// errEverySubject is NewestMatched's refusal of a durable that filters for every subject, with no
// filter or with ">": nats-server answers a read of the newest message on "" or ">" with the
// message at the stream's last sequence (server/memstore.go, lastSeqLocked; server/filestore.go,
// LoadLastMsg), and that sequence stays after its message is removed, so the read can miss the
// newest message the stream still holds.
var errEverySubject = errors.New("it filters for every subject, whose newest message nats-server reads at the stream's last sequence, which outlives a removed message")

// NewestMatched is the stream sequence of the newest message stream holds on a subject durable
// filters for, or 0 when it holds none. A wait for a consumer to have nothing pending can end
// before the consumer counts a stored message, since nats-server answers the publish before it
// signals the stream's consumers (server/stream.go, processJetStreamMsg); a wait for the ack floor
// to reach this sequence cannot. It refuses a durable that filters for every subject
// (errEverySubject).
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
		return 0, fmt.Errorf("%s on %s: %w", durable, stream, errEverySubject)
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
// when the wait first reads them, and holds no message unacknowledged. A failed read is read again
// until the test's give-up; a durable that filters for every subject fails the test at once.
func AwaitConsumed(t testing.TB, js natsgo.JetStreamContext, stream, durable, what string) {
	t.Helper()
	ctx := natsgo.Context(testwait.Context(t))
	var newest uint64
	var refused error
	read := false
	testwait.Until(t, what, func() (string, bool) {
		if !read {
			var err error
			newest, err = NewestMatched(js, stream, durable, ctx)
			if errors.Is(err, errEverySubject) {
				refused = err
				return err.Error(), true
			}
			if err != nil {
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
	if refused != nil {
		t.Fatalf("%s: %v", what, refused)
	}
}

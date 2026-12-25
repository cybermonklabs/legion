//go:build unix

package fanouttest

import (
	"strconv"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/topology"
)

// fanoutStateStream is envoy_fanout's stream.
const fanoutStateStream = "KV_" + topology.FanoutStateBucket

// fanoutFiller is the room FillFanoutTo gives envoy_fanout's stream above the bytes it holds and the
// room it leaves, which its filler then takes.
const fanoutFiller = 4 << 10

// FillFanoutTo fills envoy_fanout's stream as the operators ops, as other writers' keys fill the
// bucket up to a byte limit, which the rig makes it with none of: it gives the stream a byte limit
// above the bytes it holds, then stores filler under keys of envoy_fanout that no reader reads and
// no form of topology.FanoutPersistedKinds matches, until the stream has exactly room bytes left
// below its limit. room is at least 1. It returns the raise of the byte limit to twice that limit,
// which frees room, and which the test calls once.
func FillFanoutTo(t testing.TB, ops Operators, room int64) (raise func()) {
	t.Helper()
	if room < 1 {
		t.Fatalf("FillFanoutTo leaves at least one byte of room, not %d", room)
	}
	js := ops.JetStream(fanoutStateStream)
	stream := func() *jetstream.StreamInfo {
		t.Helper()
		s, err := js.Stream(testnats.Context(t), fanoutStateStream)
		if err != nil {
			t.Fatalf("read %s: %v", fanoutStateStream, err)
		}
		return s.CachedInfo()
	}
	limit := func(cfg jetstream.StreamConfig, maxBytes int64) {
		t.Helper()
		cfg.MaxBytes = maxBytes
		if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
			t.Fatalf("give %s the byte limit %d: %v", fanoutStateStream, maxBytes, err)
		}
	}
	info := stream()
	limit(info.Config, int64(info.State.Bytes)+room+fanoutFiller)
	for n := 0; ; n++ {
		info := stream()
		excess := info.Config.MaxBytes - int64(info.State.Bytes) - room
		if excess == 0 {
			break
		}
		subject := "$KV." + topology.FanoutStateBucket + ".filler." + strconv.Itoa(n)
		overhead := SmallestFiller(subject)
		if excess < overhead {
			t.Fatalf("%s has %d bytes above the room %d, which no filler message on %s takes exactly", fanoutStateStream, excess, room, subject)
		}
		body := excess - overhead
		if body > 1<<10 {
			body = min(1<<10, excess-2*SmallestFiller(subject+"0"))
		}
		ack, err := js.Publish(testnats.Context(t), subject, make([]byte, body))
		if err != nil {
			t.Fatalf("store filler on %s with %d bytes above the room %d: %v", subject, excess, room, err)
		}
		if ack.Stream != fanoutStateStream {
			t.Fatalf("filler on %s was stored in %s, not %s", subject, ack.Stream, fanoutStateStream)
		}
	}
	return func() {
		t.Helper()
		info := stream()
		limit(info.Config, 2*info.Config.MaxBytes)
	}
}

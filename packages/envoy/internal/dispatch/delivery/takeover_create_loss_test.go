package delivery

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A take-over of a durable that does not exist whose create (finishTakeOver, addDurable) the drop
// of its connection lost waits for that connection under its consumer lease, and sends the same
// create again the moment the connection is back, so the durable is bound once with this build's
// config. From the lookup that finds no durable on, the take-over keeps its lease (takeOver): while
// the connection is down the lease is held and the attempt waits, with no backoff
// (tuning.retrying). The hold withholds the create's answer, then cuts the connection and refuses
// every reconnect until the row has read the lease held; the intake's hold clock, a fake the row
// never moves, ends no wait meanwhile. The create the server made before the cut has the same
// config as the one sent again, which answers it.
//
// The control is retryHeld without its wait for the reconnect: the lost create backs off, on a
// hold clock the row never moves, and the row fails at its read of the lost try's line.
func TestATakeOverCreateLostWithItsConnectionIsSentAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	r := newLeaseLossRig(t)
	ctx := testwait.Context(t)
	wanted := r.d.config(r.d.tuning)
	var backedOff atomic.Int32
	retrying := func(*heldDurable, time.Duration) { backedOff.Add(1) }
	r.d.tuning.retrying.Store(&retrying)
	var (
		mu      sync.Mutex
		creates []bool
	)
	r.d.tuning.createDurable = func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
		mu.Lock()
		creates = append(creates, r.conn.IsConnected())
		mu.Unlock()
		return addDurable(js, config, opts...)
	}

	attempted := r.cutAt(t, ctx, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+r.d.name)
	lost := testwait.Until(t, "the take-over to log its lost create", func() (map[string]any, bool) {
		for _, record := range r.logs() {
			if record["msg"] == takeOverStepRetried && record["step"] == "create NATS consumer" {
				return record, true
			}
		}
		return nil, false
	})
	if lost["retry_at"] != "reconnect" || backedOff.Load() != 0 {
		t.Fatalf("the take-over logged its lost create as %v and backed off %d times, want it waiting for the reconnect with no backoff", lost, backedOff.Load())
	}
	select {
	case <-attempted:
		t.Fatalf("the attempt returned while the connection was down, want it waiting for the connection; its lines: %v", loggedMessages(r.logs()))
	default:
	}
	if held, err := duty.LeaseHeld(ctx, r.pool, consumerLease(r.d.name)); err != nil || !held {
		t.Fatalf("the consumer lease read held=%t (%v) while the lost create waited for the connection, want it held", held, err)
	}
	if r.conn.IsConnected() {
		t.Fatal("control: the connection came back before the row restored it")
	}

	r.hold.Restore()
	testwait.Receive(t, "the take-over to send its create again once the connection was back", attempted)
	mu.Lock()
	made := append([]bool(nil), creates...)
	mu.Unlock()
	if len(made) != 2 || !made[1] {
		t.Fatalf("the take-over made its create %d times, connected at each as %v, want 2: the lost one, and one once the connection was back", len(made), made)
	}
	r.requireBoundOnce(t, wanted)
	if n := backedOff.Load(); n != 0 {
		t.Fatalf("the take-over backed off %d times, want none", n)
	}
}

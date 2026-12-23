package delivery

import (
	"context"
	"errors"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A take-over's step starts no try once the bound it runs under, finish (takeOverFinishWithin on
// the hold's clock), has ended, as it starts none once the hold's loss deadline has passed
// (retryHeld). The rows run one step under the rig's hold, whose clock is a fake the row moves past
// finish, and count the step's tries:
//   - finish ended before the first try: the step is tried no time, and retryHeld answers finish's
//     end;
//   - a try lost with its connection as finish ends, with the connection back after it: the first
//     try's reply is withheld and the connection cut, and once the try has answered the loss the
//     row moves the clock past finish and lets the connection back; the step is tried no second
//     time, and retryHeld answers the loss.
//
// The control is the code of e9e8a717, where retryHeld read finish only through the tries' and its
// waits' contexts: it tries the step once though finish had ended before it, and the first row
// fails at its count. The second row passes there too, since the wait for the reconnect reads its
// own context, which finish ended, before it reports the connection back (bus.Reconnected).
func TestATakeOverStepStartsNoTryOnceItsFinishHasEnded(t *testing.T) {
	t.Parallel()
	const streamRead = "$JS.API.STREAM.INFO." + bus.Stream
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *leaseLossRig, finish context.Context, end func())
	}{
		{"finish ended before the first try", func(t *testing.T, r *leaseLossRig, finish context.Context, end func()) {
			end()
			tries := 0
			err := r.d.retryHeld(finish, "a step past its finish", func(context.Context) error {
				tries++
				return nil
			})
			if tries != 0 || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the step was tried %d time(s) once its finish had ended, and retryHeld answered %v; want no try and finish's end", tries, err)
			}
		}},
		{"a try lost as finish ends, the connection back after it", func(t *testing.T, r *leaseLossRig, finish context.Context, end func()) {
			tries := 0
			err := r.d.retryHeld(finish, "a step lost as its finish ends", func(call context.Context) error {
				tries++
				if tries > 1 {
					return nil
				}
				held := r.hold.Hold(streamRead)
				answered := make(chan error, 1)
				go func() {
					shown, _ := clock.WithShownDeadline(call)
					_, err := bus.RequestOnConnection(shown, r.d.nats, func(request context.Context) (*natsgo.StreamInfo, error) {
						return r.d.nats.JS().StreamInfo(bus.Stream, natsgo.Context(request))
					})
					answered <- err
				}()
				testwait.Receive(t, "the hold to withhold the reply of the step's first try", held.Withheld())
				r.hold.Cut()
				lost := testwait.Receive(t, "the first try's answer once the drop lost its reply", answered)
				end()
				r.hold.Restore()
				testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
					return r.conn.Status().String(), r.conn.IsConnected()
				})
				return lost
			})
			if tries != 1 || !errors.Is(err, bus.ErrRequestLostWithConnection) {
				t.Fatalf("the step was tried %d time(s), and retryHeld answered %v; want the one try whose reply the drop lost, and its loss", tries, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLeaseLossRig(t)
			holdClock := r.d.holdClock.(*clocktest.Fake)
			began := holdClock.Now()
			finish, cancel := clock.WithShownTimeout(holdClock, context.Background(), takeOverFinishWithin)
			defer cancel()
			row.run(t, r, finish, func() { holdClock.Set(began.Add(takeOverFinishWithin)) })
		})
	}
}

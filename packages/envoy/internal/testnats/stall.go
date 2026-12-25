//go:build unix

package testnats

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/stallrelay"
)

type StallRelay struct {
	relay *stallrelay.Relay
}

func StartStallRelay(t testing.TB, target string) *StallRelay {
	t.Helper()
	relay, err := stallrelay.Start(target)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	return &StallRelay{relay: relay}
}

func (r *StallRelay) URL() string { return r.relay.URL() }

func (r *StallRelay) Accepted() int { return r.relay.Accepted() }

func (r *StallRelay) Stall() { r.relay.Stall() }

func (r *StallRelay) Freeze() { r.relay.Freeze() }

func (r *StallRelay) AwaitParked(t testing.TB) {
	t.Helper()
	end := boundOf(t)
	stalled := r.relay.Stalled()
	for i, c := range stalled {
		receive(t, end, fmt.Sprintf("the relay's reader of stalled connection %d of %d, from client %s, to stop at its stall, "+
			"which a reader inside a read as the stall began does only once its client sends again", i+1, len(stalled), c.Client), c.Parked)
	}
}

func (r *StallRelay) ReadByRelay(t testing.TB) []byte {
	t.Helper()
	read, err := r.relay.ReadByRelay()
	if err != nil {
		t.Fatal(err)
	}
	return read
}

func (r *StallRelay) Move() { r.relay.Move() }

func (r *StallRelay) AwaitEnded(t testing.TB) {
	t.Helper()
	stalled := r.relay.Stalled()
	if len(stalled) == 0 {
		t.Fatal("control: the stall relay stalled no connection")
	}
	end := boundOf(t)
	for i, c := range stalled {
		receive(t, end, fmt.Sprintf("stalled connection %d of %d, from client %s, to end at both ends once the relay moved: "+
			"its client's side ended and the server's side closed after it", i+1, len(stalled), c.Client), c.Ended)
	}
}

package docstest

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// SignalRecorder is a room bus transport that keeps the signals its process publishes, in the order
// the bus sends them, and reaches no other process.
type SignalRecorder struct {
	roombus.Transport
	mu      sync.Mutex
	signals []roombus.Signal
}

func NewSignalRecorder() *SignalRecorder {
	return &SignalRecorder{Transport: roombus.None()}
}

func (r *SignalRecorder) Publish(subject string, body []byte) error {
	tokens := strings.Split(subject, ".")
	if tokens[len(tokens)-1] != string(roombus.KindSignal) {
		return nil
	}
	var signal roombus.Signal
	if err := json.Unmarshal(body, &signal); err != nil {
		return fmt.Errorf("decode the signal published on %s: %w", subject, err)
	}
	if signal.Change != roombus.ChangeIssue {
		signal.Room = tokens[len(tokens)-2]
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.signals = append(r.signals, signal)
	return nil
}

// Signals returns what the recorder holds. A shut-down document service has flushed its bus, so
// after its shutdown that is each signal it published.
func (r *SignalRecorder) Signals() []roombus.Signal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.signals)
}

// TakeBefore waits for fence, a signal the test published through the same bus, and takes the
// signals sent before it. The bus sends in the order of publication, so a change missing from the
// answer had published nothing when the test published fence.
func (r *SignalRecorder) TakeBefore(t testing.TB, fence roombus.Signal) []roombus.Signal {
	t.Helper()
	var before []roombus.Signal
	testwait.Eventually(t, "the bus to send the test's fence for room "+fence.Room, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		at := slices.IndexFunc(r.signals, func(signal roombus.Signal) bool { return signal.Room == fence.Room })
		if at < 0 {
			return false
		}
		before = slices.Clone(r.signals[:at])
		r.signals = slices.Delete(r.signals, 0, at+1)
		return true
	})
	return before
}

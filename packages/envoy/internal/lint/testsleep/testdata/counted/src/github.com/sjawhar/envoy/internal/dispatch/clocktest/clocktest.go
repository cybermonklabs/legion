// Package clocktest is a test helper whose files hold each form of a sleep and each form the rule
// allows, for the generator and the analyzer to count alike: 3 sleeps here.
package clocktest

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Metronome has a method of its own named Sleep.
type Metronome struct{}

// Sleep is no time.Sleep.
func (Metronome) Sleep(time.Duration) {}

// Settle holds the test that calls it.
func Settle(t testing.TB, d time.Duration) {
	time.Sleep(d)
	testwait.Pause(d)
	_ = <-time.After(d)
	select {
	case <-time.After(d):
	case <-time.Tick(d):
	}
	testwait.Span(t, d, "the proof of an absence")
	Metronome{}.Sleep(d)
	testwait.Meter{}.Pause(d)
	at := <-time.After(d)
	t.Log(at)
}

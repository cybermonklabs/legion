//go:build testhooks

package service

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/followers"
	"github.com/sjawhar/envoy/internal/fanout/owner"
	"github.com/sjawhar/envoy/natsversion"
)

// Hooks replace what a test cannot have as it is: the listed builds, the drawn part of a life, the pace
// of the ownership keys and the clocks by which a list of private projects ages.
type Hooks struct {
	Rule natsversion.HubRule
	Draw func() float64
	Pace owner.Config
	Now  func() followers.Instant
}

// CopyingWithWakesBy is Copying with the clock by which its slices look for absent sessions.
func CopyingWithWakesBy(settings Values, wakes clock.Clock) Take {
	return newCopying(settings, wakes).take
}

// Hook puts h in place before Run. A nil Draw draws the longest life.
func (s *Service) Hook(h Hooks) {
	s.rule, s.pace = h.Rule, h.Pace
	s.newGate = func(connections ...func() *nats.Conn) *bus.HubGate {
		return bus.NewHubGateForTest(natsversion.ServiceFanOut, h.Rule, connections...)
	}
	s.draw = func() float64 { return 1 }
	if h.Draw != nil {
		s.draw = h.Draw
	}
	if h.Now != nil {
		s.now = h.Now
	}
}

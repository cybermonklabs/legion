//go:build testhooks

package docs

import "time"

// SetAwarenessOutageRenewalForTest sets the time between two outage marks of a process whose room bus is down.
// The time for which the process answers another one's mark changes in the same proportion.
// Call it before room synchronization starts.
func (s *Service) SetAwarenessOutageRenewalForTest(period time.Duration) error {
	if s.hooks == nil {
		return ErrTestHooksOff
	}
	answered := period * (awarenessOutageAnswered / time.Second) / (awarenessOutageRenewal / time.Second)
	s.awarenessRelay.outageTimes = awarenessOutageTimes{renewal: period, answered: answered}
	return nil
}

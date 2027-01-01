package nativeclient

import "time"

func (s *Session) FixesTheMailsPauses() {
	aBitLonger := func(d time.Duration) time.Duration { return d + d/8 }
	s.mail.post(func() { s.mail.core.list.limits.spread, s.mail.core.box.limits.spread = aBitLonger, aBitLonger })
}

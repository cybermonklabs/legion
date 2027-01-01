package delivery

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

type oldEnd struct {
	bus.OldEnd
	said time.Time
}

func (o *oldEnd) due(now time.Time) bool {
	if !o.said.IsZero() && now.Sub(o.said) < standbyLogEvery {
		return false
	}
	o.said = now
	return true
}

package duty

import (
	"math"
	"time"
)

// Pacing bounds a fill's share of elapsed time and its observed WAL rate. The observed rate is the
// whole cluster's, so beside busy writers it alone could stop a fill: LeastDuty, where it is set, is
// the share of elapsed time that the WAL rate leaves the fill at least.
type Pacing struct {
	Duty              float64
	LeastDuty         float64
	WALBytesPerSecond int64
}

// DefaultPacing spends a quarter of elapsed time in batches and caps observed WAL at 2 MiB/s.
var DefaultPacing = Pacing{Duty: 0.25, WALBytesPerSecond: 2 << 20}

// MinDuty is the smallest accepted share of elapsed time spent in batches.
const MinDuty = 0.001

// Pause answers the wait after a batch that keeps the pacing bounds.
func (p Pacing) Pause(elapsed time.Duration, walBytes int64) time.Duration {
	dutyWait := float64(elapsed) * (1/p.Duty - 1)
	walWait := float64(walBytes)/float64(p.WALBytesPerSecond)*float64(time.Second) - float64(elapsed)
	if p.LeastDuty > 0 {
		walWait = min(walWait, float64(elapsed)*(1/p.LeastDuty-1))
	}
	wait := max(dutyWait, walWait, 0)
	if wait >= math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(wait)
}

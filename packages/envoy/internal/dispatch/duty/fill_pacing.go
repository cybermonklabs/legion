package duty

import (
	"math"
	"time"
)

// FillPacing is the share of its own time that a background fill spends in batches, and the cluster
// write-ahead log rate that it paces to. Every writer of the cluster adds to that rate, so beside busy
// writers it alone could stop a fill: LeastDuty, where it is set, is the share that it leaves the fill.
type FillPacing struct {
	Duty              float64
	LeastDuty         float64
	WALBytesPerSecond int64
}

func (p FillPacing) Pause(elapsed time.Duration, walBytes int64) time.Duration {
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

package kvwatchtest

import (
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
)

type ReadWait struct {
	idles atomic.Int32
}

func (r *ReadWait) Option() kvwatch.Option {
	return kvwatch.WithScanIdleAfterFunc(func(d time.Duration, f func()) kvwatch.Timer {
		r.idles.Add(1)
		return time.AfterFunc(d, f)
	})
}

func (r *ReadWait) Waiting() bool { return r.idles.Load() >= 2 }

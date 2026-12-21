package kvwatchtest

import (
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

// ReadWait tells a test that a watcher's first read waits past its scan's end for its consumer to
// deliver the newest record of its keys (kvwatch's completeRead). It counts the scan idle waits
// the watcher arms (kvwatch.WithScanIdleAfterFunc), each handed to time.AfterFunc as in production:
// a read arms one as it installs and a second for that wait. It assumes the scan ends within one
// idle timeout (kvwatch.ScanIdleTimeout): a scan that runs longer than that re-arms its wait when it
// expires, and the count would take that arm for the read's wait. The rule lives here once, beside
// the watcher's other stand-ins, rather than in
// each package whose test asks. The zero ReadWait has counted none and is ready for use.
type ReadWait struct {
	idles atomic.Int32
}

// Option is the watcher option that counts its scan idle waits on r.
func (r *ReadWait) Option() kvwatch.Option {
	return kvwatch.WithScanIdleAfterFunc(func(d time.Duration, f func()) kvwatch.Timer {
		r.idles.Add(1)
		return time.AfterFunc(d, f)
	})
}

// Waiting reports whether the watcher's first read has armed its wait past its scan's end.
func (r *ReadWait) Waiting() bool { return r.idles.Load() >= 2 }

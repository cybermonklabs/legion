package kvwatchtest

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
)

type Waits struct {
	mu   sync.Mutex
	kept []*Wait
}

type Wait struct {
	delay   time.Duration
	fire    func()
	stopped atomic.Bool
}

func (w *Wait) Delay() time.Duration { return w.delay }

func (w *Wait) Fire() { w.fire() }

func (w *Wait) Stop() bool { return !w.stopped.Swap(true) }

func (w *Waits) After(d time.Duration, f func()) kvwatch.Timer {
	if d <= kvwatch.ScanIdleTimeout {
		return time.AfterFunc(d, f)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	wait := &Wait{delay: d, fire: f}
	w.kept = append(w.kept, wait)
	return wait
}

func (w *Waits) Armed() *Wait {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := len(w.kept) - 1; i >= 0; i-- {
		if !w.kept[i].stopped.Load() {
			return w.kept[i]
		}
	}
	return nil
}

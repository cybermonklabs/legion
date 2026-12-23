package testwait

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const spanGrace = time.Second

// Bound is one bound an internal testwait package handed to a wait. End is the moment it ends, and
// its caller supplies it. With Span true, a caller's own span (Bounded), the watch's cleanup
// diagnoses a failed test under the bound only where the test had not failed before the span was
// taken and the cleanup runs within spanGrace of End. With Span false (a deadline bound), neither
// check applies.
type Bound struct {
	Function       string
	EndDescription string
	End            time.Time
	Span           bool
	Began          time.Time
	Caller         string
}

type observedBound struct {
	Bound
	site          string
	startedFailed bool
	timer         *time.Timer
	ended         bool
}

func (b observedBound) String() string {
	if !b.Began.Before(b.End) {
		return fmt.Sprintf("testwait.%s gave an already-spent bound at %s, whose end is %s", b.Function, b.site, clockOf(b.End))
	}
	return fmt.Sprintf("the bound of %s testwait.%s gave at %s at %s, which ends at %s",
		b.End.Sub(b.Began).Round(time.Millisecond), b.Function, b.site, clockOf(b.Began), clockOf(b.End))
}

func (b observedBound) ownWait() string { return "a wait of its own until the end of " + b.String() }

type watcher struct {
	mu           sync.Mutex
	name         string
	afterBody    bool
	bounds       []observedBound
	deadlineEnds map[time.Time]bool
	explicit     bool
	ended        bool
}

var watchers sync.Map

// Watch records a bound handed to a wait, and skips a deadline bound with the end of one it holds
// (deadlineEnds). A passing test has no stack read: only its cleanup, when failed, selects the
// latest bound that ended. A span taken after t.Error is skipped, so an earlier assertion cannot
// label a later held negative check as the cause. Watch asks Failed only for a span whose lifetime
// is not explicit. A watcher marked afterBody keeps no span and arms no deadline timer.
// A deadline bound counts as completed for another test once its timer, armed here on the bound's
// own clock, has run. The test's own cleanup compares its dates and records it whether it failed
// or not. A deadline bound that began on a synctest bubble's clock is neither counted nor recorded
// (inBubble). A bound handed to a watcher whose cleanup has run is dropped (finish).
//
// The watch's cleanup is one of the test's cleanups, which run last in, first out: one registered
// before the test's first bound runs after it. A failure such a cleanup makes is outside the
// watch, which prints no dump of the bounds taken before it, since Go's testing has no hook that
// runs after every cleanup. A deadline bound such a cleanup takes, where the lifetime has printed
// nothing, makes a watcher of its own, which watches it.
//
// A testing.TB whose Cleanup runs its function inside the call is not supported: Watch holds the
// watcher's lock while registering its cleanup. A testing.TB whose cleanups run after its test has
// ended, such as roomLoadFixtureTB or sharedTB, has its finish run when its own cleanups run.
//
// A timer armed in a bubble is stopped only by a finish that runs in that bubble, as the cleanups
// of Envoy's Bubble and every synctest.Test inner test do. A lifetime's bounds must not be taken
// inside a bubble it does not run in: stopping a bubble's timer from outside it is fatal.
func Watch(t testing.TB, bound Bound) {
	w := watcherOf(t)
	defer w.mu.Unlock()
	if w.ended || (w.afterBody && bound.Span) {
		return
	}
	if !bound.Span {
		if w.deadlineEnds[bound.End] {
			return
		}
		w.deadlineEnds[bound.End] = true
	}
	if bound.Began.IsZero() {
		bound.Began = time.Now()
	}
	startedFailed := bound.Span && !w.explicit && t.Failed()
	w.bounds = append(w.bounds, observedBound{Bound: bound, site: callerSite(bound.Caller), startedFailed: startedFailed})
	if !bound.Span && !w.afterBody {
		index := len(w.bounds) - 1
		w.bounds[index].timer = time.AfterFunc(time.Until(bound.End), func() {
			w.mu.Lock()
			w.bounds[index].ended = true
			w.mu.Unlock()
		})
	}
}

func watcherOf(t testing.TB) *watcher {
	key := watcherKey(t)
	value, loaded := watchers.Load(key)
	if !loaded {
		fresh := &watcher{name: t.Name(), deadlineEnds: map[time.Time]bool{}}
		fresh.mu.Lock()
		value, loaded = watchers.LoadOrStore(key, fresh)
		if loaded {
			fresh.mu.Unlock()
		}
	}
	w := value.(*watcher)
	if loaded {
		w.mu.Lock()
	} else {
		t.Cleanup(func() { w.finish(t, key) })
		ctx := t.Context()
		w.afterBody = ctx != nil && ctx.Err() != nil
	}
	return w
}

func endedBounds() *waited {
	var longest *waited
	watchers.Range(func(_, value any) bool {
		w := value.(*watcher)
		w.mu.Lock()
		if !w.ended {
			longest = longer(longest, w.endedBound(func(b *observedBound) bool { return b.ended }))
		}
		w.mu.Unlock()
		return true
	})
	return longest
}

func (w *watcher) endedBound(ended func(*observedBound) bool) *waited {
	if w.afterBody {
		return nil
	}
	var longest *observedBound
	for i := range w.bounds {
		b := &w.bounds[i]
		if b.Span || !b.Began.Before(b.End) || inBubble(b.Began) || !ended(b) {
			continue
		}
		if longest == nil || b.End.Sub(b.Began) > longest.End.Sub(longest.Began) {
			longest = b
		}
	}
	if longest == nil {
		return nil
	}
	return &waited{test: w.name, what: longest.ownWait(), duration: longest.End.Sub(longest.Began)}
}

func markExplicit(t testing.TB) {
	w := watcherOf(t)
	w.explicit = true
	w.mu.Unlock()
}

func (w *watcher) finish(t testing.TB, key any) {
	now := time.Now()
	w.mu.Lock()
	w.ended = true
	for i := range w.bounds {
		b := &w.bounds[i]
		if b.timer != nil {
			b.timer.Stop()
			b.timer = nil
		}
	}
	explicit := w.explicit
	ended := w.endedBound(func(b *observedBound) bool { return !now.Before(b.End) })
	w.mu.Unlock()
	record(ended)
	if explicit || (t.Failed() && w.diagnose(t, now)) {
		return
	}
	watchers.CompareAndDelete(key, w)
}

func (w *watcher) diagnose(t testing.TB, now time.Time) bool {
	w.mu.Lock()
	candidate, ok := w.latest(now)
	w.mu.Unlock()
	if !ok {
		return false
	}
	spent := !candidate.Began.Before(candidate.End)
	var of, what string
	if spent {
		of = "after " + candidate.String()
	} else {
		of = now.Sub(candidate.End).Round(time.Millisecond).String() + " after the end of " + candidate.String()
		what = candidate.ownWait()
	}
	wait := Wait{
		What:           what,
		Began:          candidate.Began,
		End:            candidate.End,
		EndDescription: candidate.EndDescription,
	}
	if !spent {
		wait.GaveUp = candidate.End
	}
	when := "read at " + clockOf(now) + ", during the watch's cleanup, " + of
	text, read := diagnostics(t, wait, when)
	reported := time.Now()
	if !read {
		printStacks(t, text+fmt.Sprintf("testwait: %s: the watch's cleanup reported the failed test at %s; its stacks were not read, as an earlier give-up of the test binary printed them\n",
			t.Name(), clockOf(reported)))
		return false
	}
	printStacks(t, text+fmt.Sprintf("testwait: %s: the watch's cleanup reported the failed test at %s, %s after those stacks were read\n",
		t.Name(), clockOf(reported), reported.Sub(now).Round(time.Millisecond)))
	return true
}

func (w *watcher) latest(now time.Time) (observedBound, bool) {
	var latest observedBound
	found := false
	for _, bound := range w.bounds {
		if now.Before(bound.End) {
			continue
		}
		if bound.Span && (bound.startedFailed || now.Sub(bound.End) > spanGrace) {
			continue
		}
		if !found || bound.End.After(latest.End) {
			latest, found = bound, true
		}
	}
	return latest, found
}

func watcherKey(t testing.TB) any {
	if ctx := t.Context(); ctx != nil && ctx != context.Background() {
		return ctx
	}
	value := reflect.ValueOf(t)
	if value.IsValid() && value.Type().Comparable() {
		return t
	}
	return t.Name()
}

func clockOf(t time.Time) string { return t.UTC().Format("15:04:05.000Z") }

func callerSite(prefix string) string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if !strings.HasPrefix(frame.Function, packagePrefix) && !strings.HasPrefix(frame.Function, prefix) {
			return filepath.Base(frame.File) + ":" + fmt.Sprint(frame.Line)
		}
		if !more {
			return "an unknown line"
		}
	}
}

var packagePrefix = reflect.TypeFor[watcher]().PkgPath() + "."

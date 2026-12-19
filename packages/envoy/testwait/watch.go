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

// spanGrace is how long after a span ends the test's cleanup can reach the watch and still read
// the stacks under that span. A test that already failed before it took the span is not diagnosed
// under the span.
const spanGrace = time.Second

// Bound is one bound an internal testwait package handed to a wait. A deadline bound ends at the
// test binary's deadline less a caller's spare; a span ends by itself.
type Bound struct {
	Function       string
	EndDescription string
	End            time.Time
	Span           bool
	// Began is the caller's clock reading when it took the bound and computed End.
	// Using the same reading preserves the requested span. Zero makes Watch read the clock itself.
	Began time.Time
	// Caller is the requesting package's function-name prefix, which every caller sets.
	Caller string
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

// ownWait is what the wait that took b waited for, as a give-up names it.
func (b observedBound) ownWait() string { return "a wait of its own until the end of " + b.String() }

// watcher is one test's bounds. Its cleanup runs in the test goroutine, so a span's failure stack
// is read during FailNow's cleanup before its wait's frames have unwound. name is its test's, for
// a give-up of another test to name a bound of this one (endedBounds). afterBody says testing had
// canceled the test's Context when Watch read it just after registering this watch's cleanup.
// Watch asks no Failed for such a watcher and keeps no span: a cleanup and a goroutine left behind
// see the same canceled Context, but only the cleanup may safely ask Failed. It still watches
// deadline bounds; its cleanup runs only if testing reaches it. deadlineEnds holds the end of each
// deadline bound in bounds. A later deadline bound with the same end is never chosen: latest keeps
// the first of equal ends, and endedBound the first of equal waits, and a bound taken later to the
// same end waits no longer. ended says its cleanup has run (finish).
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

// watcherOf is the watcher of t's lifetime, with its mu held. A lifetime with none gets a new one,
// made with its mu held and published by LoadOrStore: another caller of the lifetime then waits for
// that mu until the new watcher's cleanup is registered and afterBody is read, and a caller whose
// own watcher lost the publication locks the one that won.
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

// endedBounds is the longest completed wait among deadline bounds whose timers have run in tests
// still running, or nil. Only the bound's own clock establishes its end; another test's clock may
// belong to a synctest bubble, or the bound's may.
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

// endedBound is the longest completed wait among w's deadline bounds that ended reports ended,
// or nil. It counts no span, which ends by itself, not at the binary's deadline, no spent bound,
// which waited nothing, and no bound that began on a synctest bubble's clock (inBubble).
// A watcher made after its test's body ended counts none: its bounds are no waits of the test's
// own, and one made after the test's end would stand for a test still running for ever.
// Its caller holds w.mu.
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

// markExplicit tells t's watch that a give-up prints its own diagnostics (Fail), so the watch's
// cleanup must not add a second dump. A lifetime with no watcher gets one, published as Watch
// publishes it (watcherOf), so a deadline bound a later cleanup of that lifetime takes is dropped.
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
	// Watch asks Failed only for an eligible span, under w.mu and before this cleanup sets ended.
	// A new watcher reads afterBody just after registering its cleanup and skips that sample if set.
	// Neither path can race testing's unlocked write of done after the cleanups.
	// The entry stays, ended, where the lifetime was explicit or this cleanup printed a dump:
	// a bound that a cleanup registered before the watch's own hands it later is dropped, so the
	// lifetime prints no second dump. Any other lifetime's entry goes, so such a cleanup's first
	// deadline bound makes a watcher of its own, which watches it.
	if explicit || (t.Failed() && w.diagnose(t, now)) {
		return
	}
	watchers.CompareAndDelete(key, w)
}

// diagnose prints, for the failed test t whose cleanup reached the watch at now, the diagnostics
// under the latest bound that ended and can explain its failure, and reports whether it printed
// a dump. Only a failed cleanup that is not explicit prints a bound, so only it selects one.
func (w *watcher) diagnose(t testing.TB, now time.Time) bool {
	// A timer that was running as finish stopped it can still set its bound's ended flag, so the
	// bounds are read under w.mu.
	w.mu.Lock()
	candidate, ok := w.latest(now)
	w.mu.Unlock()
	if !ok {
		return false
	}
	spent := !candidate.Began.Before(candidate.End)
	var of, what string
	if spent {
		// A spent wait's diagnostics neither record nor print What.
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
	// now is the moment the header says the stacks were read; reported is when the watch's cleanup reports it.
	reported := time.Now()
	if !read {
		// A collateral give-up prints no stacks where an earlier give-up of the binary did.
		printStacks(t, text+fmt.Sprintf("testwait: %s: the watch's cleanup reported the failed test at %s; its stacks were not read, as an earlier give-up of the test binary printed them\n",
			t.Name(), clockOf(reported)))
		return false
	}
	printStacks(t, text+fmt.Sprintf("testwait: %s: the watch's cleanup reported the failed test at %s, %s after those stacks were read\n",
		t.Name(), clockOf(reported), reported.Sub(now).Round(time.Millisecond)))
	return true
}

// latest is the latest bound that ended and can explain this failure. A span is excluded where the
// test had already failed before it began, or where the cleanup reached the watch (now) later than
// spanGrace after the span ended.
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

// watcherKey identifies the lifetime a wrapper shares with its test. Doubles without a test-specific
// Context use their comparable value, or their name where the value cannot be a map key.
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

// callerSite is the source line, as file:line, that asked a package for a bound: the first frame
// outside this package, outside prefix and outside stallwait. A member that takes its bound from
// another member of its package so names its own caller's line, at whatever depth the bound was
// taken, and so does a stallwait member, which takes its bounds from internal/testwait's. It reads
// the first 32 frames, and is "an unknown line" where none of them is such a frame.
func callerSite(prefix string) string {
	// stallwait's members take their bounds from internal/testwait's, so a bound they take names
	// their caller's line, not stall.go's.
	const stallwait = "github.com/sjawhar/envoy/internal/testwait/stallwait."
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if !strings.HasPrefix(frame.Function, packagePrefix) && !strings.HasPrefix(frame.Function, prefix) && !strings.HasPrefix(frame.Function, stallwait) {
			return filepath.Base(frame.File) + ":" + fmt.Sprint(frame.Line)
		}
		if !more {
			return "an unknown line"
		}
	}
}

// packagePrefix begins the name of each function of this package, for Watch's callerSite.
var packagePrefix = reflect.TypeFor[watcher]().PkgPath() + "."

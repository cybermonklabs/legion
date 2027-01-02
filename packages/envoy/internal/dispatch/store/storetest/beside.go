package storetest

import (
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testwait/slotwait"
)

// BesideTemplateLimit is how long each template that RunBesideFrom makes beside the tests may take
// from the moment it starts to be made: twice the time cap of one test case. A template still not
// made then counts as one that could not be made.
const BesideTemplateLimit = 2 * time.Minute

// RunBesideFrom is RunEagerFrom for from and before, and makes the templates of beside beside the
// package's parallel tests: none of them starts until a test first asks for one of them, so no
// serial test runs beside them, and then all of them start, at most half of GOMAXPROCS, or two, at
// a time. Each test that asks for one of them must call t.Parallel first. A test that asks for one
// before it is made waits for it, and only that wait is framed for the case cap
// (slotwait.ForSlot), which charges it to no case; the clone and all else the test does stay its
// own. Each of them must be made within BesideTemplateLimit of its start, and by the moment the
// binary's waits give up (testwait.MainGiveUpAt), so the binary names one that hangs before its
// deadline. One that could not be made, or was still not made then, gets RunEager's line on stderr
// with its key and its time, fails each test that asks for it with the same words, and makes the
// binary exit 1, though every test passed; one whose From is such a one fails at once with From's
// error. Run waits for them to end before it drops them, and leaves one still being made as the
// binary ends to a later binary's sweep.
func RunBesideFrom(run func() int, from []From, before, beside []Filled) int {
	return runPackage(0, 0, func(int) int { return run() }, func(raw string, atOnce int) {
		makeEagerly(raw, atOnce, from, before, madeBeforeTests)
		templatesBeside.prepare(raw, atOnce, nil, beside)
	})
}

// RunFromBeside is Run, and makes the templates that beside names for OpenFrom beside the
// package's parallel tests, as RunBesideFrom makes its Filled ones.
func RunFromBeside(run func() int, beside ...From) int {
	return runPackage(0, 0, func(int) int { return run() }, func(raw string, atOnce int) {
		makeEagerly(raw, atOnce, nil, nil, madeBeforeTests)
		templatesBeside.prepare(raw, atOnce, beside, nil)
	})
}

type besideTemplates struct {
	limit   time.Duration
	wait    func(t *testing.T, wait func())
	giveUp  time.Time
	bounded bool
	ended   map[string]chan struct{}
	from    map[string]string
	begin   func()
	begun   sync.Once
	making  sync.WaitGroup

	mu     sync.Mutex
	failed map[string]error
	order  []string
}

var templatesBeside = &besideTemplates{limit: BesideTemplateLimit, wait: func(t *testing.T, wait func()) { slotwait.ForSlot(t, wait) }}

func (b *besideTemplates) prepare(raw string, atOnce int, from []From, filled []Filled) {
	if len(from) == 0 && len(filled) == 0 {
		return
	}
	b.giveUp, b.bounded = testwait.MainGiveUpAt()
	b.ended = make(map[string]chan struct{}, len(from)+len(filled))
	b.from = make(map[string]string, len(filled))
	for _, each := range from {
		b.ended[each.Key] = make(chan struct{})
	}
	for _, each := range filled {
		b.ended[each.Key] = make(chan struct{})
		if each.From != nil {
			b.from[each.Key] = each.From.Key
		}
	}
	b.begin = func() { b.making.Go(func() { makeEagerly(raw, atOnce, from, filled, b.made) }) }
}

func (b *besideTemplates) made(key string, build func() error) {
	err := madeIn(key, func() error {
		if err := b.failure(b.from[key]); err != nil {
			return fmt.Errorf("prepare the template it copies: %w", err)
		}
		return b.withinLimit(build)
	})
	if err != nil {
		b.mu.Lock()
		if b.failed == nil {
			b.failed = map[string]error{}
		}
		b.failed[key] = err
		b.order = append(b.order, key)
		b.mu.Unlock()
	}
	if ended := b.ended[key]; ended != nil {
		close(ended)
	}
}

func (b *besideTemplates) withinLimit(build func() error) error {
	limit, why := b.limit, "the limit of a template made beside the tests"
	if left := time.Until(b.giveUp); b.bounded && left < limit {
		limit, why = max(left, 0).Round(time.Millisecond), "when the binary's waits give up"
	}
	built := make(chan error, 1)
	go func() { built <- build() }()
	select {
	case err := <-built:
		return err
	case <-time.After(limit):
		return fmt.Errorf("still not made %s after it started, %s", limit, why)
	}
}

func (b *besideTemplates) failure(key string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.failed[key]
}

func (b *besideTemplates) await(t testing.TB, key string) {
	t.Helper()
	ended := b.ended[key]
	if ended == nil {
		return
	}
	if b.begin != nil {
		b.begun.Do(b.begin)
	}
	select {
	case <-ended:
	default:
		b.frame(t, func() { <-ended })
	}
	if err := b.failure(key); err != nil {
		t.Fatal(err)
	}
}

// makeBuiltFramed is OpenBuiltBeside's make of built's template: makeBuilt inside a framed wait,
// failed where it, or the wait for another test's make, ended more than the limit after it began.
func (b *besideTemplates) makeBuiltFramed(t testing.TB, built Built, end time.Time, bounded bool) (name string, err error) {
	began := time.Now()
	b.frame(t, func() { name, err = makeBuilt(built, end, bounded) })
	if took := time.Since(began); err == nil && took > b.limit {
		err = fmt.Errorf("made or waited for in %s, past %s, the limit of a template made outside the case cap", took.Round(time.Millisecond), b.limit)
	}
	return name, err
}

func (b *besideTemplates) frame(t testing.TB, wait func()) {
	if test, ok := t.(*testing.T); ok {
		b.wait(test, wait)
		return
	}
	wait()
}

func (b *besideTemplates) end(code int) int {
	b.making.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, key := range b.order {
		fmt.Fprintf(os.Stderr, "storetest: the binary fails: %v\n", b.failed[key])
		if code == 0 {
			code = 1
		}
	}
	return code
}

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
// made then counts as one that could not be made (besideTemplates.made).
const BesideTemplateLimit = 2 * time.Minute

// RunBesideFrom is RunEagerFrom, except that run starts as soon as Open's template is resolved, and
// the templates of filled and from are made beside the tests, under RunEager's bounds and at most
// half of GOMAXPROCS, or two, at a time, so a part's tests do not wait for all of them before the
// first starts. A test that asks for one of them before it is made waits for it, and only that wait
// is framed for the case cap (slotwait.ForSlot), which charges it to no case; the clone and all
// else the test does stay its own. Each of them must be made within BesideTemplateLimit of its
// start. One that could not be made, or was still not made then, gets RunEager's line on stderr
// with its key and its time once that is known, fails each test that asks for it with the same
// words, and makes the binary exit 1, though every test passed. Run waits for the templates to end
// before it drops them, and leaves one still being made past the limit to a later binary's sweep.
func RunBesideFrom(run func() int, from []From, filled ...Filled) int {
	return runPackage(0, 0, func(int) int { return run() }, makeBesideTests, from, filled, nil)
}

type templateMaking int

const (
	makeWhenAsked templateMaking = iota
	makeBeforeTests
	makeBesideTests
)

type besideTemplates struct {
	limit  time.Duration
	wait   func(t testing.TB, wait func())
	ended  map[string]chan struct{}
	making sync.WaitGroup

	mu     sync.Mutex
	failed map[string]error
	order  []string
	late   map[string]bool
}

var beside = &besideTemplates{limit: BesideTemplateLimit, wait: slotwait.ForSlot}

func (b *besideTemplates) start(raw string, atOnce int, from []From, filled []Filled) {
	end, bounded := testwait.MainGiveUpAt()
	_, _ = makeOpen(end, bounded)
	b.ended = make(map[string]chan struct{}, len(filled)+len(from))
	for _, each := range filled {
		b.ended[each.Key] = make(chan struct{})
	}
	for _, each := range from {
		b.ended[each.Key] = make(chan struct{})
	}
	b.making.Go(func() { makeEagerly(raw, atOnce, from, filled, nil, b.made) })
}

func (b *besideTemplates) made(key string, build func() error) {
	began := time.Now()
	built := make(chan error, 1)
	go func() { built <- build() }()
	var err error
	select {
	case err = <-built:
	case <-time.After(b.limit):
		err = fmt.Errorf("still not made %s after it started, the limit of a template made beside the tests", b.limit)
		b.mu.Lock()
		if b.late == nil {
			b.late = map[string]bool{}
		}
		b.late[key] = true
		b.mu.Unlock()
	}
	took := time.Since(began).Round(time.Millisecond)
	if err == nil {
		fmt.Fprintf(os.Stderr, "storetest: template %q made in %s\n", key, took)
	} else {
		err = fmt.Errorf("template %q could not be made after %s: %w", key, took, err)
		fmt.Fprintf(os.Stderr, "storetest: %v\n", err)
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

func (b *besideTemplates) await(t testing.TB, key string) {
	t.Helper()
	ended := b.ended[key]
	if ended == nil {
		return
	}
	select {
	case <-ended:
	default:
		if _, test := t.(*testing.T); test {
			b.wait(t, func() { <-ended })
		} else {
			<-ended
		}
	}
	b.mu.Lock()
	err := b.failed[key]
	b.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
}

func (b *besideTemplates) end(code int) (int, map[string]bool) {
	b.making.Wait()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, key := range b.order {
		fmt.Fprintf(os.Stderr, "storetest: the binary fails: %v\n", b.failed[key])
		if code == 0 {
			code = 1
		}
	}
	for key := range b.late {
		fmt.Fprintf(os.Stderr, "storetest: template %q was still being made as the binary ended; a later binary's sweep drops it\n", key)
	}
	return code, b.late
}

package marks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// AskEvery is how often a Watch asks the store.
const AskEvery = 5 * time.Second

// News is what a Watch reads of the store of marks. A markstore.Store is one.
type News interface {
	Since(ctx context.Context, from markstore.Position) (markstore.News, error)
	Read(ctx context.Context, owner, session string) (markstore.Reading, error)
}

// Watch follows the store of marks for each slice of one process of fan-out. It keeps the number up to
// which it has read, so no other process can take a mark from it.
type Watch struct {
	// AskEvery replaces AskEvery, for a test. It is set before Run.
	AskEvery time.Duration

	news   News
	owners []string
	now    func() time.Time

	mu         sync.Mutex
	slices     map[*Marks]func(session string) bool
	known      map[Name]struct{}
	next       markstore.Position
	wantsWhole int
	incomplete map[string]bool
	wake       chan struct{}
}

// NewWatch returns the watch over news. owners are those of ENVOY_MARK_OWNERS.
func NewWatch(news News, owners marks.Owners, now func() time.Time) *Watch {
	return &Watch{AskEvery: AskEvery, news: news, owners: slices.Sorted(maps.Keys(owners)), now: now, slices: map[*Marks]func(string) bool{},
		known: map[Name]struct{}{}, incomplete: map[string]bool{}, wantsWhole: 1, wake: make(chan struct{}, 1)}
}

// Attach gives m each mark of the sessions that its slice owns, those that the watch knows at once, and
// has the store read whole again for the rest.
func (w *Watch) Attach(m *Marks, owns func(session string) bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.slices[m] = owns
	for of := range w.known {
		if owns(of.Session) {
			m.MarkChanged(of.Owner, of.Session)
		}
	}
	w.wantsWhole++
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Detach ends what Attach began.
func (w *Watch) Detach(m *Marks) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.slices, m)
}

// Run asks the store every AskEvery until ctx ends. failed is told of each failure.
func (w *Watch) Run(ctx context.Context, failed func(error)) {
	ask := time.NewTicker(w.AskEvery)
	defer ask.Stop()
	for {
		if err := w.Ask(ctx); err != nil && ctx.Err() == nil {
			failed(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ask.C:
		case <-w.wake:
		}
	}
}

// Ask reads the marks that are new to the watch and gives each to its slice.
func (w *Watch) Ask(ctx context.Context) error {
	from, wanted := w.from()
	news, err := w.news.Since(ctx, from)
	if err != nil {
		return fmt.Errorf("read the new marks: %w", err)
	}
	w.take(news, wanted)
	var failures []error
	for _, owner := range w.owners {
		reading, err := w.news.Read(ctx, owner, "")
		if err != nil {
			failures = append(failures, fmt.Errorf("read the complete key of %s: %w", owner, err))
			continue
		}
		w.completed(owner, reading.IsComplete())
	}
	return errors.Join(failures...)
}

func (w *Watch) from() (markstore.Position, int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.wantsWhole > 0 {
		return markstore.Position{}, w.wantsWhole
	}
	return w.next, 0
}

func (w *Watch) take(news markstore.News, wanted int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	changed := map[Name]struct{}{}
	for _, entry := range news.Entries {
		changed[Name{entry.Owner, entry.Session}] = struct{}{}
	}
	read := maps.Clone(changed)
	if news.IsWhole {
		maps.Copy(changed, w.known)
		w.known = read
	} else {
		maps.Copy(w.known, read)
	}
	w.next = news.Next
	w.wantsWhole -= wanted
	for m, owns := range w.slices {
		m.StoreAnswers()
		for _, of := range slices.SortedFunc(maps.Keys(changed), func(a, b Name) int { return strings.Compare(a.Session, b.Session) }) {
			if owns(of.Session) {
				m.MarkChanged(of.Owner, of.Session)
			}
		}
	}
}

func (w *Watch) completed(owner string, isComplete bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.incomplete[owner] = !isComplete
}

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

const (
	askEvery   = 5 * time.Second
	wholeEvery = 10 * time.Minute
)

// News is what a Watch reads of the store of marks. A markstore.Store is one.
type News interface {
	Since(ctx context.Context, from markstore.Position) (markstore.News, error)
	Read(ctx context.Context, owner, session string) (markstore.Reading, error)
}

// Watch follows the store of marks for each slice of one process of fan-out. It keeps the number up to
// which it has read, so no other process can take a mark from it.
type Watch struct {
	news   News
	owners []string
	now    func() time.Time

	mu         sync.Mutex
	slices     map[*Marks]func(session string) bool
	known      map[name]struct{}
	next       markstore.Position
	wantsWhole int
	incomplete map[string]bool
	wake       chan struct{}
}

// NewWatch returns the watch over news. owners are those of ENVOY_MARK_OWNERS.
func NewWatch(news News, owners marks.Owners, now func() time.Time) *Watch {
	return &Watch{news: news, owners: slices.Sorted(maps.Keys(owners)), now: now, slices: map[*Marks]func(string) bool{},
		known: map[name]struct{}{}, incomplete: map[string]bool{}, wantsWhole: 1, wake: make(chan struct{}, 1)}
}

// Attach gives m each mark of the sessions that its slice owns, those that the watch knows at once, and
// has the store read whole again for the rest.
func (w *Watch) Attach(m *Marks, owns func(session string) bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.slices[m] = owns
	for of := range w.known {
		if owns(of.session) {
			m.MarkChanged(of.owner, of.session)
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

// Run asks the store every 5 seconds until ctx ends. failed is told of each failure.
func (w *Watch) Run(ctx context.Context, failed func(error)) {
	ask, whole := time.NewTicker(askEvery), time.NewTicker(wholeEvery)
	defer ask.Stop()
	defer whole.Stop()
	for {
		if err := w.Ask(ctx); err != nil && ctx.Err() == nil {
			failed(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-whole.C:
			w.AskWhole()
		case <-ask.C:
		case <-w.wake:
		}
	}
}

// AskWhole has the next question read every mark. It finds what no number shows: a mark that the servers
// lost without a word, and one that they cannot read.
func (w *Watch) AskWhole() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.wantsWhole++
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
	changed := map[name]struct{}{}
	for _, entry := range slices.Concat(news.Entries, news.Unreadable) {
		changed[name{entry.Owner, entry.Session}] = struct{}{}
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
		m.SetRoom(news.HasRoom)
		for _, of := range slices.SortedFunc(maps.Keys(changed), func(a, b name) int { return strings.Compare(a.session, b.session) }) {
			if owns(of.session) {
				m.MarkChanged(of.owner, of.session)
			}
		}
	}
}

func (w *Watch) completed(owner string, isComplete bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.incomplete[owner] = !isComplete
}

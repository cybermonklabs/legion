package marks

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// AskEvery is how often a Watch asks the store of marks.
const AskEvery = 5 * time.Second

// News is what a Watch reads of the store of marks. A markstore.Store is one.
type News interface {
	Since(ctx context.Context, from markstore.Position) (markstore.News, error)
	Read(ctx context.Context, owner, session string) (markstore.Reading, error)
}

// Answers is what a Watch reads of fan-out's bucket.
type Answers interface {
	// Answered returns each key of the bucket that holds an answer, of every slice, at the bucket's leader: the kind
	// native.MarkKindMail. One that fails is an error and never an empty list, and it ends at the deadline of ctx.
	Answered(ctx context.Context) ([]native.MarkKeyName, error)
}

// Watch follows the store of marks for each slice of one process of fan-out. It keeps the number up to
// which it has read, so no other process can take a mark from it.
type Watch struct {
	// AskEvery and ListEvery replace the constants AskEvery and CompareEvery, for a test. They are set before Run.
	AskEvery, ListEvery time.Duration

	news    News
	answers Answers
	owners  []string
	now     func() time.Time

	mu          sync.Mutex
	slices      map[*Marks]*attachment
	known       map[Name]struct{}
	next        markstore.Position
	isSilent    bool
	incomplete  map[string]bool
	asks, lists chan struct{}
}

type attachment struct {
	owns   func(session string) bool
	asking sync.WaitGroup
}

// NewWatch returns the watch over news and answers. owners are those of ENVOY_MARK_OWNERS.
func NewWatch(news News, answers Answers, owners marks.Owners, now func() time.Time) *Watch {
	return &Watch{AskEvery: AskEvery, ListEvery: CompareEvery, news: news, answers: answers, owners: slices.Sorted(maps.Keys(owners)), now: now,
		slices: map[*Marks]*attachment{}, known: map[Name]struct{}{}, incomplete: map[string]bool{},
		asks: make(chan struct{}, 1), lists: make(chan struct{}, 1)}
}

// Attach gives m each mark of the sessions that its slice owns: those that the watch knows at once, and then what both
// stores hold now. The slice has taken over before: what its former owner has answered until then is among it. owns
// answers from memory, and is called until Detach returns.
func (w *Watch) Attach(m *Marks, owns func(session string) bool) {
	of, known := w.adds(m, owns)
	m.takes(owns, known, background)
	of.asking.Done()
	for _, loop := range []chan struct{}{w.asks, w.lists} {
		select {
		case loop <- struct{}{}:
		default:
		}
	}
}

func (w *Watch) adds(m *Marks, owns func(session string) bool) (of *attachment, known map[Name]struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	of = &attachment{owns: owns}
	of.asking.Add(1)
	w.slices[m] = of
	if w.isSilent {
		m.StoreIsSilent()
	}
	return of, maps.Clone(w.known)
}

func (m *Marks) takes(owns func(session string) bool, names map[Name]struct{}, as class) {
	for of := range names {
		if owns(of.Session) {
			m.hears(of, as)
		}
	}
}

// Detach ends what Attach began. It returns once no call of owns is under way, so a slice calls it under no lock that
// owns needs.
func (w *Watch) Detach(m *Marks) {
	w.mu.Lock()
	of := w.slices[m]
	delete(w.slices, m)
	w.mu.Unlock()
	if of != nil {
		of.asking.Wait()
	}
}

func (w *Watch) gives(to func(m *Marks, owns func(session string) bool)) {
	w.mu.Lock()
	attached := slices.Collect(maps.Keys(w.slices))
	w.mu.Unlock()
	for _, m := range attached {
		if of := w.admits(m); of != nil {
			to(m, of.owns)
			of.asking.Done()
		}
	}
}

func (w *Watch) admits(m *Marks) *attachment {
	w.mu.Lock()
	defer w.mu.Unlock()
	of := w.slices[m]
	if of != nil {
		of.asking.Add(1)
	}
	return of
}

func (w *Watch) isIdle() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.slices) == 0
}

// Run asks the store of marks every AskEvery, and lists the answers every ListEvery, until ctx ends. The two run beside
// each other, so that neither store holds back the reading of the other. What has failed is tried again after AskEvery.
// failed is told of each failure, from both.
func (w *Watch) Run(ctx context.Context, failed func(error)) {
	var loops sync.WaitGroup
	loops.Go(func() { w.repeats(ctx, w.AskEvery, w.asks, w.Ask, failed) })
	loops.Go(func() { w.repeats(ctx, w.ListEvery, w.lists, w.List, failed) })
	loops.Wait()
}

func (w *Watch) repeats(ctx context.Context, every time.Duration, atOnce <-chan struct{}, act func(context.Context) error, failed func(error)) {
	for ctx.Err() == nil {
		next := every
		if err := act(ctx); err != nil && ctx.Err() == nil {
			failed(err)
			next = min(every, w.AskEvery)
		}
		select {
		case <-ctx.Done():
		case <-time.After(next):
		case <-atOnce:
		}
	}
}

// List reads which answers fan-out's bucket holds and gives each to its slice. One reading serves all of
// them. One that fails says nothing: each slice keeps the marks that it knows.
func (w *Watch) List(ctx context.Context) error {
	if w.isIdle() {
		return nil
	}
	keys, err := within(ctx, w.answers.Answered)
	if err != nil {
		return fmt.Errorf("read which marks have an answer: %w", err)
	}
	w.gives(func(m *Marks, owns func(string) bool) {
		m.Answered(slices.DeleteFunc(slices.Clone(keys), func(key native.MarkKeyName) bool { return !owns(key.Session) }))
	})
	return nil
}

// Ask reads the marks that are new to the watch and gives each to its slice.
func (w *Watch) Ask(ctx context.Context) error {
	w.mu.Lock()
	from := w.next
	w.mu.Unlock()
	news, err := w.news.Since(ctx, from)
	if err != nil {
		w.hearsNothing()
		return fmt.Errorf("read the new marks: %w", err)
	}
	w.takes(news)
	var failures []error
	for _, owner := range w.owners {
		reading, err := w.news.Read(ctx, owner, "")
		if err != nil {
			failures = append(failures, fmt.Errorf("read the complete key of %s: %w", owner, err))
		}
		w.completes(owner, err == nil, reading.IsComplete())
		if err == nil && reading.IsComplete() {
			w.gives(func(m *Marks, _ func(string) bool) { m.ownerCompleted(owner, reading.IsOwnerGone()) })
		}
	}
	return errors.Join(failures...)
}

func (w *Watch) hearsNothing() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.isSilent = true
	clear(w.incomplete)
	for m := range w.slices {
		m.StoreIsSilent()
	}
}

func (w *Watch) takes(news markstore.News) {
	changed := w.learns(news)
	as := change
	if news.IsWhole {
		as = background
	}
	w.gives(func(m *Marks, owns func(string) bool) {
		if news.IsWhole {
			m.storeIsAnother()
		}
		m.takes(owns, changed, as)
	})
}

func (w *Watch) learns(news markstore.News) (changed map[Name]struct{}) {
	changed = map[Name]struct{}{}
	for _, entry := range news.Entries {
		changed[Name{entry.Owner, entry.Session}] = struct{}{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if news.IsWhole {
		read := maps.Clone(changed)
		maps.Copy(changed, w.known)
		w.known = read
	} else {
		maps.Copy(w.known, changed)
	}
	w.next, w.isSilent = news.Next, false
	for m := range w.slices {
		m.StoreAnswers()
	}
	return changed
}

func (w *Watch) completes(owner string, isRead, isComplete bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if isRead {
		w.incomplete[owner] = !isComplete
	} else {
		delete(w.incomplete, owner)
	}
}

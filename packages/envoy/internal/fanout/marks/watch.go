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

// AskEvery is how often a Watch asks the store of marks, and CompareEvery how often it has each slice compare its marks.
const (
	AskEvery     = 5 * time.Second
	CompareEvery = time.Minute
)

// News is what a Watch reads of the store of marks. A markstore.Store is one.
type News interface {
	Since(ctx context.Context, from markstore.Position) (markstore.News, error)
	Read(ctx context.Context, owner, session string) (markstore.Reading, error)
}

// Answers is what a Watch reads of fan-out's bucket.
type Answers interface {
	// Answered returns each key of the bucket that holds an answer or projects, of every slice, at the bucket's leader:
	// the kinds native.MarkKindMail and native.MarkKindProjects.
	Answered(ctx context.Context) ([]native.MarkKeyName, error)
}

// Watch follows the store of marks for each slice of one process of fan-out. It keeps the number up to
// which it has read, so no other process can take a mark from it.
type Watch struct {
	// AskEvery and CompareEvery replace the constants of their name, for a test. They are set before Run.
	AskEvery, CompareEvery time.Duration

	news    News
	answers Answers
	owners  []string
	now     func() time.Time

	mu            sync.Mutex
	slices        map[*Marks]func(session string) bool
	known         map[Name]struct{}
	next          markstore.Position
	incomplete    map[string]bool
	asks, compare chan struct{}
}

// NewWatch returns the watch over news and answers. owners are those of ENVOY_MARK_OWNERS.
func NewWatch(news News, answers Answers, owners marks.Owners, now func() time.Time) *Watch {
	return &Watch{AskEvery: AskEvery, CompareEvery: CompareEvery, news: news, answers: answers, owners: slices.Sorted(maps.Keys(owners)), now: now,
		slices: map[*Marks]func(string) bool{}, known: map[Name]struct{}{}, incomplete: map[string]bool{},
		asks: make(chan struct{}, 1), compare: make(chan struct{}, 1)}
}

// Attach gives m each mark of the sessions that its slice owns: those that the watch knows at once, and then what both
// stores hold now. The slice has taken over before: what its former owner has answered until then is among it.
func (w *Watch) Attach(m *Marks, owns func(session string) bool) {
	w.mu.Lock()
	w.slices[m] = owns
	known := maps.Clone(w.known)
	w.mu.Unlock()
	gives(m, owns, known)
	for _, loop := range []chan struct{}{w.asks, w.compare} {
		select {
		case loop <- struct{}{}:
		default:
		}
	}
}

func gives(m *Marks, owns func(session string) bool, names map[Name]struct{}) {
	for of := range names {
		if owns(of.Session) {
			m.MarkChanged(of.Owner, of.Session)
		}
	}
}

// Detach ends what Attach began.
func (w *Watch) Detach(m *Marks) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.slices, m)
}

func (w *Watch) attached() map[*Marks]func(session string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return maps.Clone(w.slices)
}

// Run asks the store of marks every AskEvery, and compares every CompareEvery, until ctx ends. The two run beside each
// other, so that neither store holds back the reading of the other. What has failed is tried again after AskEvery.
// failed is told of each failure, from both.
func (w *Watch) Run(ctx context.Context, failed func(error)) {
	var loops sync.WaitGroup
	loops.Go(func() { w.repeats(ctx, w.AskEvery, w.asks, w.Ask, failed) })
	loops.Go(func() { w.repeats(ctx, w.CompareEvery, w.compare, w.Compare, failed) })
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

// Compare reads which answers and projects fan-out's bucket holds, gives each to its slice, and has the slices compare
// their marks. One reading serves all of them. One that fails says nothing: each slice keeps the marks that it knows,
// and compares them.
func (w *Watch) Compare(ctx context.Context) error {
	attached := w.attached()
	if len(attached) == 0 {
		return nil
	}
	keys, err := w.answers.Answered(ctx)
	if err != nil {
		keys, err = nil, fmt.Errorf("read which marks have an answer: %w", err)
	}
	for m, owns := range attached {
		m.Answered(slices.DeleteFunc(slices.Clone(keys), func(key native.MarkKeyName) bool { return !owns(key.Session) }))
		m.Minute()
	}
	return err
}

// Ask reads the marks that are new to the watch and gives each to its slice.
func (w *Watch) Ask(ctx context.Context) error {
	w.mu.Lock()
	from := w.next
	w.mu.Unlock()
	news, err := w.news.Since(ctx, from)
	if err != nil {
		w.isSilent()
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
	}
	return errors.Join(failures...)
}

func (w *Watch) isSilent() {
	w.mu.Lock()
	clear(w.incomplete)
	w.mu.Unlock()
	for m := range w.attached() {
		m.StoreIsSilent()
	}
}

func (w *Watch) takes(news markstore.News) {
	changed := map[Name]struct{}{}
	for _, entry := range news.Entries {
		changed[Name{entry.Owner, entry.Session}] = struct{}{}
	}
	w.mu.Lock()
	if news.IsWhole {
		read := maps.Clone(changed)
		maps.Copy(changed, w.known)
		w.known = read
	} else {
		maps.Copy(w.known, changed)
	}
	w.next = news.Next
	w.mu.Unlock()
	for m, owns := range w.attached() {
		m.StoreAnswers()
		gives(m, owns, changed)
	}
}

// completes notes whether owner's complete key names the present store. One that cannot be read says nothing: another
// process of fan-out may be able to.
func (w *Watch) completes(owner string, isRead, isComplete bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if isRead {
		w.incomplete[owner] = !isComplete
	} else {
		delete(w.incomplete, owner)
	}
}

package marks_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
	rules "github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

const (
	owner   = "theorem-session"
	session = "ses_a"
	first   = "11111111111111111111111111111111"
	second  = "22222222222222222222222222222222"
)

var (
	unreadable = &bus.UnreadableSubjectError{Stream: "KV_envoy_sessions", Subject: session}
	now        = time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	refused    = &native.Answer{ID: first, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner}
)

type (
	name = marks.Name
	key  = native.MarkKeyName
)

func mailOf(session string) key {
	return key{Kind: native.MarkKindMail, Owner: owner, Session: session}
}

// calls is how each stand-in answers a call: it counts it, can hang or fail, and tells the test once it is over.
type calls struct {
	mu    sync.Mutex
	made  map[string]int
	fails map[string]error
	hangs map[string]bool
	after func(call string)
}

func newCalls() *calls {
	return &calls{made: map[string]int{}, fails: map[string]error{}, hangs: map[string]bool{}}
}

func (c *calls) call(ctx context.Context, name, session string) error {
	c.mu.Lock()
	c.made[name]++
	err, hangs := errors.Join(c.fails[name], c.fails[name+" "+session]), c.hangs[name] || c.hangs[name+" "+session]
	c.mu.Unlock()
	if hangs {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

func (c *calls) fail(call string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fails[call] = err
}

func (c *calls) hang(call string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hangs[call] = true
}

func (c *calls) heals() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.fails)
	clear(c.hangs)
}

func (c *calls) done(name string) {
	c.mu.Lock()
	after := c.after
	c.mu.Unlock()
	if after != nil {
		after(name)
	}
}

// then has after told of each call that ends from now on.
func (c *calls) then(after func(call string)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.after = after
}

func (c *calls) count(name string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.made[name]
}

func (c *calls) total() (n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, count := range c.made {
		n += count
	}
	return n
}

type fakeSlice struct {
	*calls
	stores    marks.Stores
	end       marks.Position
	passed    uint64
	newest    map[string]uint64
	unknown   bool
	list      marks.List
	last      marks.List
	lists     map[string]marks.List
	record    marks.Record
	served    bool
	firstHeld rules.Copy

	values         map[key]markstore.Value
	revision       uint64
	written        map[key]int
	open, mostOpen int
	takes          time.Duration
	looked         []string
	refuses        int
	landsUnheard   bool
	// memory counts the calls that the slice answers from memory.
	memory atomic.Int64
}

func (s *fakeSlice) Stores() marks.Stores {
	s.memory.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stores
}

func (s *fakeSlice) Passed(_ string, end marks.Position) bool {
	defer s.done("passed")
	s.mu.Lock()
	defer s.mu.Unlock()
	return end.Log == s.stores.Log && s.passed >= end.Number
}

func (s *fakeSlice) Newest(session string) (uint64, bool) {
	s.memory.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newest[session], !s.unknown
}

func (s *fakeSlice) List(session string) marks.List {
	s.memory.Add(1)
	s.mu.Lock()
	defer s.mu.Unlock()
	if own, isOwn := s.lists[session]; isOwn {
		return own
	}
	return s.list
}

// lists has session alone state list.
func (r *rig) lists(session string, list marks.List) {
	r.slice.mu.Lock()
	r.slice.lists = map[string]marks.List{session: list}
	r.slice.mu.Unlock()
	r.marks.ListChanged(session)
}

func (s *fakeSlice) states(list marks.List) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = list
}

func (s *fakeSlice) LogEnd(ctx context.Context) (marks.Position, error) {
	defer s.done("log end")
	err := s.call(ctx, "log end", "ses_b")
	return s.end, err
}

func (s *fakeSlice) FirstHeld(ctx context.Context) (rules.Copy, error) {
	defer s.done("first held")
	err := s.call(ctx, "first held", "ses_b")
	return s.firstHeld, err
}

func (s *fakeSlice) LastOfList(ctx context.Context, session string) (marks.List, error) {
	defer s.done("last of list")
	err := s.call(ctx, "last of list", session)
	s.mu.Lock()
	defer s.mu.Unlock()
	if own, isOwn := s.lists[session]; isOwn {
		return own, err
	}
	return s.last, err
}

func (s *fakeSlice) Record(ctx context.Context, session string) (marks.Record, error) {
	defer s.done("record")
	err := s.call(ctx, "record", session)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.record, err
}

func (s *fakeSlice) IsServedByListener(ctx context.Context, session string) (bool, error) {
	defer s.done("moves")
	err := s.call(ctx, "moves", session)
	return s.served, err
}

func (s *fakeSlice) Answered(ctx context.Context) ([]native.MarkKeyName, error) {
	defer s.done("answered")
	s.mu.Lock()
	var names []native.MarkKeyName
	for at, value := range s.values {
		if value.Data != nil {
			names = append(names, at)
		}
	}
	s.mu.Unlock()
	return names, s.call(ctx, "answered", "")
}

func (s *fakeSlice) Stored(ctx context.Context, text string) (markstore.Value, error) {
	at, ok := native.ParseMarkKey(text)
	if !ok {
		return markstore.Value{}, fmt.Errorf("%q is no key", text)
	}
	defer s.done("read " + at.Kind)
	if err := s.call(ctx, "read "+at.Kind, at.Session); err != nil {
		return markstore.Value{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if at.Kind == native.MarkKindMail {
		s.looked = append(s.looked, at.Session)
	}
	return s.values[at], nil
}

func (s *fakeSlice) opens(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open += n
	s.mostOpen = max(s.mostOpen, s.open)
}

func (s *fakeSlice) Write(ctx context.Context, text string, data []byte, revision uint64) error {
	at, ok := native.ParseMarkKey(text)
	if !ok || data == nil && revision == 0 {
		return fmt.Errorf("a write of %q at %d", text, revision)
	}
	defer s.done("write " + at.Kind)
	s.opens(1)
	defer s.opens(-1)
	time.Sleep(s.takes)
	if err := s.call(ctx, "write "+at.Kind, at.Session); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.refuses > 0 {
		s.refuses--
		return markstore.ErrChanged
	}
	if s.values[at].Revision != revision {
		return markstore.ErrChanged
	}
	s.written[at]++
	s.revision++
	s.values[at] = markstore.Value{Data: data, Revision: s.revision}
	if s.landsUnheard {
		return context.DeadlineExceeded
	}
	return nil
}

type fakeStore struct {
	*calls
	values     map[name]markstore.Value
	revision   uint64
	losses     int
	unreadable bool
	// isRecovering says that the store was lost, and that its owner has not put its marks right yet.
	isRecovering bool
	isOwnerGone  bool
}

func (s *fakeStore) complete() markstore.Value {
	names := s.identity()
	if s.isRecovering {
		names = "marks-0"
	}
	value, err := native.EncodeComplete(native.Complete{Store: names, IsOwnerGone: s.isOwnerGone})
	if err != nil {
		panic(err)
	}
	return markstore.Value{Data: value, Revision: 1}
}

// loses has the servers lose the store, which starts empty.
func (s *fakeStore) loses() {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.values)
	s.losses, s.revision, s.isRecovering = s.losses+1, 0, true
}

func (s *fakeStore) Read(ctx context.Context, owner, session string) (markstore.Reading, error) {
	defer s.done("read")
	if err := s.call(ctx, "read", session); err != nil {
		return markstore.Reading{}, &markstore.Outage{Op: "read", Err: err}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reading := markstore.Reading{Owner: owner, Session: session, Store: s.identity(), Complete: s.complete(), Mark: s.values[name{Owner: owner, Session: session}]}
	if s.unreadable {
		reading.Mark = markstore.Value{IsUnreadable: true}
	}
	return reading, nil
}

func (s *fakeStore) End(ctx context.Context, at markstore.Reading, reason string, when time.Time) (uint64, error) {
	if err := s.call(ctx, "end", at.Session); err != nil {
		return 0, err
	}
	_, mark := at.Judge(nil)
	mark.State, mark.Reason, mark.At = native.MarkStateEnded, reason, when
	return s.put(at.Session, mark), nil
}

func (s *fakeStore) identity() string { return fmt.Sprintf("marks-%d", s.losses+1) }

func (s *fakeStore) put(session string, mark native.Mark) uint64 {
	value, err := native.EncodeMark(mark)
	if err != nil {
		panic(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	s.values[name{Owner: owner, Session: session}] = markstore.Value{Data: value, Revision: s.revision}
	return s.revision
}

// rig runs the marks of one slice in fake time.
type rig struct {
	*testing.T
	slice    *fakeSlice
	store    *fakeStore
	marks    *marks.Marks
	now      time.Time
	mu       sync.Mutex
	failures []error
	stops    func()
}

func newRig(t *testing.T) *rig {
	stores := marks.Stores{Mailbox: "mailbox-1", Log: "log-1", Records: "records-1"}
	stated := marks.List{IsStated: true, Owner: owner, Log: stores.Log}
	r := &rig{T: t, now: now, stops: func() {}, store: &fakeStore{calls: newCalls(), values: map[name]markstore.Value{}}, slice: &fakeSlice{
		calls: newCalls(), stores: stores, end: marks.Position{Log: stores.Log, Number: 10}, passed: 10,
		newest: map[string]uint64{session: 7}, list: stated, last: stated,
		record:    marks.Record{Place: rules.Copy{Number: 7, Mailbox: stores.Mailbox}, Store: stores.Records},
		firstHeld: rules.Copy{Number: 1, Mailbox: stores.Mailbox},
		values:    map[key]markstore.Value{}, written: map[key]int{},
	}}
	r.takesOver()
	r.marks.Started()
	t.Cleanup(func() { r.stops() })
	return r
}

func bubble(t *testing.T, body func(r *rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) { body(newRig(t)) })
}

// takesOver puts the marks of the slice's next owner in the place of the present ones. They have not started yet.
func (r *rig) takesOver() {
	r.stops()
	r.marks = marks.New(r.slice, r.slice, r.store, rules.Owners{owner: {}}, r.clock)
	ctx, stop := context.WithCancel(context.Background())
	var running sync.WaitGroup
	running.Go(func() {
		r.marks.Run(ctx, func(err error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.failures = append(r.failures, err)
		})
	})
	r.stops = func() {
		stop()
		running.Wait()
	}
}

func (r *rig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

// goesOn moves the clock of the answers.
func (r *rig) goesOn(by time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(by)
}

// works waits until nothing is left to do now.
func (r *rig) works() {
	r.Helper()
	synctest.Wait()
	require.Empty(r, r.takesFailures())
}

func (r *rig) takesFailures() []error {
	r.mu.Lock()
	defer r.mu.Unlock()
	failures := r.failures
	r.failures = nil
	return failures
}

// passes lets time go by. The lock that total takes orders what the test has changed before the calls that a timer
// makes meanwhile.
func (r *rig) passes(by time.Duration) {
	_, _ = r.slice.total(), r.store.total()
	time.Sleep(by)
	synctest.Wait()
}

func (r *rig) worksAgain() {
	r.Helper()
	r.passes(time.Second)
	r.works()
}

// compares lets a comparison of every mark pass.
func (r *rig) compares() {
	r.Helper()
	r.passes(marks.CompareEvery)
	r.works()
}

func (r *rig) failsWith(err error) {
	r.Helper()
	synctest.Wait()
	require.ErrorIs(r, errors.Join(r.takesFailures()...), err)
}

func (r *rig) ended(id string) native.Mark {
	return native.Mark{State: native.MarkStateEnded, ID: id, At: now, Host: "h", Title: "T", Reason: native.MarkEndResumed}
}

func (r *rig) mark(id string) native.Mark {
	return native.Mark{State: native.MarkStateStands, ID: id, At: now, Host: "h", Title: "T"}
}

func (r *rig) sets(session, id string) {
	r.store.put(session, r.mark(id))
	r.marks.MarkChanged(owner, session)
}

func (r *rig) set(id string) { r.sets(session, id) }

func (r *rig) answerOf(session string) *native.Answer {
	r.Helper()
	r.slice.mu.Lock()
	defer r.slice.mu.Unlock()
	stored := r.slice.values[mailOf(session)]
	if stored.Data == nil {
		return nil
	}
	answer, err := native.DecodeAnswer(stored.Data)
	require.NoError(r, err)
	return &answer
}

func (r *rig) answer() *native.Answer { r.Helper(); return r.answerOf(session) }

func (r *rig) standing() native.Mark {
	r.Helper()
	mark, err := native.DecodeMark(r.store.values[name{Owner: owner, Session: session}].Data)
	require.NoError(r, err)
	return mark
}

func (r *rig) none(id string, upTo uint64) *native.Answer {
	return &native.Answer{ID: id, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: upTo, Stores: r.slice.stores.Digest()}}
}

func (r *rig) waits(id string) *native.Answer {
	return &native.Answer{ID: id, State: native.AnswerStateWaits, Since: r.now}
}

// next has the owner end the mark of its last suspend, and set the one of the next suspend once the answer is gone.
func (r *rig) next(id string) {
	r.Helper()
	r.ends()
	r.works()
	require.Nil(r, r.answer())
	r.set(id)
	r.works()
}

func (r *rig) arrives() {
	r.has(session, r.copies()+1)
	r.marks.NewestRose(session)
}

// has gives session its newest copy, and copies is that of the rig's session.
func (r *rig) has(session string, newest uint64) {
	r.slice.mu.Lock()
	defer r.slice.mu.Unlock()
	r.slice.newest[session] = newest
}

func (r *rig) copies() uint64 { newest, _ := r.slice.Newest(session); return newest }

// frozen has the owner mark the session, and its agent frozen on the answer. The calls until then do not count.
func (r *rig) frozen() {
	r.Helper()
	r.set(first)
	r.works()
	require.Equal(r, r.none(first, r.copies()), r.answer())
	r.forgets()
}

func (r *rig) forgets() {
	r.slice.mu.Lock()
	defer r.slice.mu.Unlock()
	clear(r.slice.made)
	r.store.mu.Lock()
	clear(r.store.made)
	r.store.mu.Unlock()
	clear(r.slice.written)
	r.slice.looked = nil
}

// keepsWaking has copies for n other marked sessions come faster than they are worked on, until it is told to stop.
func (r *rig) keepsWaking(n int, takes time.Duration) (stop func()) {
	busy := make([]string, n)
	for i := range busy {
		busy[i] = fmt.Sprintf("ses_busy_%d", i)
		r.has(busy[i], 7)
		r.sets(busy[i], first)
	}
	r.works()
	var isOver atomic.Bool
	r.slice.then(func(call string) {
		if call != "read mail" || isOver.Load() {
			return
		}
		for _, session := range busy {
			r.marks.NewestRose(session)
		}
		time.Sleep(takes)
	})
	r.marks.NewestRose(busy[0])
	return func() { isOver.Store(true) }
}

func (r *rig) ends() {
	r.Helper()
	mark := r.standing()
	mark.State, mark.Reason = native.MarkStateEnded, native.MarkEndResumed
	r.store.put(session, mark)
	r.marks.MarkChanged(owner, session)
}

// silent has the store of marks give no answer, and the watch has noticed it.
func (r *rig) silent() {
	r.store.hang("read")
	r.marks.StoreIsSilent()
}

func (r *rig) speaks() {
	r.store.heals()
	r.marks.StoreAnswers()
}

func (r *rig) stores(at key, data []byte) {
	r.slice.mu.Lock()
	defer r.slice.mu.Unlock()
	r.slice.revision++
	r.slice.values[at] = markstore.Value{Data: data, Revision: r.slice.revision}
}

// loses has the servers lose what they hold at at, and bring back data, which was there before.
func (r *rig) loses(at key, data []byte) {
	r.slice.mu.Lock()
	defer r.slice.mu.Unlock()
	before := markstore.Value{Data: data}
	if data != nil {
		before.Revision = r.slice.values[at].Revision - 1
	}
	r.slice.values[at] = before
}

func (r *rig) encoded(answer *native.Answer) []byte {
	r.Helper()
	data, err := native.EncodeAnswer(*answer)
	require.NoError(r, err)
	return data
}

func (r *rig) hearsWhatIsAnswered() {
	r.Helper()
	names, err := r.slice.Answered(r.Context())
	require.NoError(r, err)
	r.marks.Answered(names)
}

var errNoLeader = errors.New("no leader")

// fakeNews gives each of news once, and then nothing new.
type fakeNews struct {
	*calls
	mu       sync.Mutex
	asked    []markstore.Position
	news     []markstore.News
	complete string
}

func newNews(news ...markstore.News) *fakeNews {
	return &fakeNews{calls: newCalls(), complete: "marks-1", news: news}
}

func (n *fakeNews) Since(ctx context.Context, from markstore.Position) (markstore.News, error) {
	if err := n.call(ctx, "since", ""); err != nil {
		return markstore.News{}, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	n.asked = append(n.asked, from)
	if len(n.news) == 0 {
		return markstore.News{Next: from}, nil
	}
	next := n.news[0]
	n.news = n.news[1:]
	return next, nil
}

func (n *fakeNews) Read(ctx context.Context, owner, _ string) (markstore.Reading, error) {
	if err := n.call(ctx, "complete", owner); err != nil {
		return markstore.Reading{}, err
	}
	value, err := native.EncodeComplete(native.Complete{Store: n.complete})
	return markstore.Reading{Owner: owner, Store: "marks-1", Complete: markstore.Value{Data: value, Revision: 1}}, err
}

// storeNews gives what is new in a fakeStore.
type storeNews struct{ *fakeStore }

func (n storeNews) Since(ctx context.Context, from markstore.Position) (markstore.News, error) {
	if err := n.call(ctx, "since", ""); err != nil {
		return markstore.News{}, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	news := markstore.News{IsWhole: from == markstore.Position{}, Next: at(n.revision)}
	for of, value := range n.values {
		if value.Revision > from.Number {
			news.Entries = append(news.Entries, markstore.Entry{Owner: of.Owner, Session: of.Session, Value: value})
		}
	}
	return news, nil
}

func entriesOf(sessions ...string) []markstore.Entry {
	entries := make([]markstore.Entry, len(sessions))
	for i, session := range sessions {
		entries[i] = markstore.Entry{Owner: owner, Session: session}
	}
	return entries
}

func at(number uint64) markstore.Position {
	return markstore.Position{Store: "marks-1", Number: number}
}

func ownsAll(string) bool                { return true }
func owns(only string) func(string) bool { return func(session string) bool { return session == only } }

// looksAt are the sessions whose marks were worked on since the last call.
func (r *rig) looksAt() []string {
	r.Helper()
	r.works()
	r.slice.mu.Lock()
	looked := r.slice.looked
	r.slice.looked = nil
	r.slice.mu.Unlock()
	slices.Sort(looked)
	return slices.Compact(looked)
}

// watched runs a watch over news and answers until the test ends.
func watched(t *testing.T, news marks.News, answers marks.Answers) *marks.Watch {
	watch := marks.NewWatch(news, answers, rules.Owners{owner: {}}, time.Now)
	go watch.Run(t.Context(), func(error) {})
	synctest.Wait()
	return watch
}

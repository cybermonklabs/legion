package marks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/testwait"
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
func projectsOf(session string) key {
	return key{Kind: native.MarkKindProjects, Owner: owner, Session: session}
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
	if c.after != nil {
		c.after(name)
	}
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
}

func (s *fakeSlice) Stores() marks.Stores { return s.stores }

func (s *fakeSlice) Passed(_ string, end marks.Position) bool {
	defer s.done("passed")
	return end.Log == s.stores.Log && s.passed >= end.Number
}

func (s *fakeSlice) Newest(session string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newest[session], !s.unknown
}

func (s *fakeSlice) List(string) marks.List { return s.list }

func (s *fakeSlice) LogEnd(ctx context.Context) (marks.Position, error) {
	defer s.done("log end")
	return s.end, s.call(ctx, "log end", "")
}

func (s *fakeSlice) FirstHeld(ctx context.Context) (rules.Copy, error) {
	defer s.done("first held")
	return s.firstHeld, s.call(ctx, "first held", "")
}

func (s *fakeSlice) LastOfList(ctx context.Context, session string) (marks.List, error) {
	defer s.done("last of list")
	return s.last, s.call(ctx, "last of list", session)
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
	return s.served, s.call(ctx, "moves", session)
}

func (s *fakeSlice) Answered(ctx context.Context) ([]native.MarkKeyName, error) {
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
		return marks.ErrChanged
	}
	if s.values[at].Revision != revision {
		return marks.ErrChanged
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
	unreadable bool
}

func (s *fakeStore) Read(ctx context.Context, owner, session string) (markstore.Reading, error) {
	defer s.done("read")
	if err := s.call(ctx, "read", session); err != nil {
		return markstore.Reading{}, &markstore.Outage{Op: "read", Err: err}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reading := markstore.Reading{Owner: owner, Session: session, Mark: s.values[name{Owner: owner, Session: session}]}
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
	stated := marks.List{IsStated: true, Owner: owner, Projects: []string{"INFRA"}, Log: stores.Log}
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
	r.marks = marks.New(r.slice, r.slice, r.store, r.clock)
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

func (r *rig) worksAgain() {
	r.Helper()
	time.Sleep(time.Second)
	r.works()
}

func (r *rig) failsWith(err error) {
	r.Helper()
	synctest.Wait()
	require.ErrorIs(r, errors.Join(r.takesFailures()...), err)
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

func (r *rig) projects() *native.Projects {
	r.Helper()
	stored := r.slice.values[projectsOf(session)]
	if stored.Data == nil {
		return nil
	}
	projects, err := native.DecodeProjects(stored.Data)
	require.NoError(r, err)
	return &projects
}

func (r *rig) shows(id string, projects ...string) {
	r.Helper()
	require.Equal(r, &native.Projects{ID: id, Projects: projects}, r.projects())
}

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
	r.slice.revision++
	r.slice.values[at] = markstore.Value{Data: data, Revision: r.slice.revision}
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

func TestAMarkIsAnsweredWithTheNewestCopyTheStoresAndTheProjects(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.set(first)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
		r.shows(first, "INFRA")
	})
}

func TestAMarkThatFailsIsTriedAgainAndHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.fail("record "+session, errors.New("no leader"))
		r.set(first)
		r.failsWith(r.slice.fails["record "+session])
		require.Nil(r, r.answer())
		r.slice.heals()
		r.has("ses_b", 7)
		r.sets("ses_b", second)
		r.works()
		require.Equal(r, r.none(second, 7), r.answerOf("ses_b"))
		r.worksAgain()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestMarksAreReadAndAnsweredSideBySide(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		sessions := []string{"ses_a", "ses_b", "ses_c"}
		r.slice.takes = time.Millisecond
		for i, session := range sessions {
			r.has(session, 7)
			r.sets(session, fmt.Sprintf("%032d", i))
		}
		time.Sleep(2 * time.Millisecond)
		r.works()
		for i, session := range sessions {
			require.Equal(r, r.none(fmt.Sprintf("%032d", i), 7), r.answerOf(session))
		}
		require.Equal(r, len(sessions), r.slice.mostOpen)
	})
}

func TestAWakeGoesBeforeEveryOtherMarkThatIsDue(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.after = func(call string) {
			if call == "read mail" {
				time.Sleep(time.Second)
			}
		}
		for n := range 100 {
			r.marks.MarkChanged(owner, fmt.Sprintf("ses_%d", n))
		}
		time.Sleep(500 * time.Millisecond)
		r.arrives()
		time.Sleep(1600 * time.Millisecond)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
		require.Less(r, len(r.slice.looked), 30)
	})
}

func TestACallThatHangsHoldsBackItsOwnMarkAlone(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"read mail", "record", "moves", "write mail", "write projects"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.has("ses_b", 7)
				r.slice.hang(call + " ses_b")
				r.sets("ses_b", second)
				r.works()
				r.arrives()
				r.works()
				require.Equal(r, r.waits(first), r.answer(), "no time has passed")

				time.Sleep(5 * time.Second)
				r.failsWith(context.DeadlineExceeded)
				r.slice.heals()
				time.Sleep(7 * time.Second)
				synctest.Wait()
				require.Equal(r, r.none(second, 7), r.answerOf("ses_b"), "a call without an answer is tried again")
			})
		})
	}
}

func TestAMarkOfWhichTheStoreSaysNothingHoldsBackNoOther(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.store.fail("read ses_b", context.DeadlineExceeded)
		r.sets("ses_b", second)
		r.failsWith(context.DeadlineExceeded)
		r.set(first)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer(), "one reading that failed is no silent store")
	})
}

func TestAMarkThatWaitsReadsNothingBeforeItsTurn(t *testing.T) {
	t.Parallel()
	for name, waits := range map[string]func(*rig){
		"for the end of the log": func(r *rig) { r.slice.passed = 9 },
		"for the newest copy":    func(r *rig) { r.slice.unknown = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				waits(r)
				r.set(first)
				r.works()
				r.forgets()
				r.marks.Progressed()
				r.works()
				require.Zero(r, r.slice.total())
			})
		})
	}
}

func TestAnEndThatIsPassedWhileItsMarkIsWorkedOnIsNotMissed(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.slice.after = func(call string) {
			if call == "passed" && r.slice.passed == 9 {
				r.slice.passed = 10
				r.marks.Progressed()
			}
		}
		r.set(first)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestAMarkIsAnsweredOnceTheSliceHasPassedTheEndOfTheLog(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.set(first)
		r.works()
		require.Nil(r, r.answer(), "message 10 was sent before the mark and is not copied yet")

		r.slice.end.Number = 20
		r.arrives()
		r.works()
		require.Nil(r, r.answer())
		r.slice.passed = 10
		r.marks.Progressed()
		r.works()
		require.Equal(r, r.waits(first), r.answer(), "what was sent after the mark holds up no answer")
		require.Equal(r, 1, r.slice.count("log end"))
	})
}

func TestAMarkThatWaitsWhileTheLogIsLostWaitsForTheEndOfTheNewOne(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.set(first)
		r.works()
		r.slice.stores.Log, r.slice.list.Log = "log-2", "log-2"
		r.slice.end, r.slice.passed = marks.Position{Log: "log-2", Number: 3}, 3
		r.marks.Started()
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestAMarkThatFailsAfterItsWaitIsNotTriedWithEachMessageOfTheLog(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.passed = 9
		r.set(first)
		r.works()
		r.slice.fail("record", errNoLeader)
		r.slice.passed = 10
		for range 20 {
			r.marks.Progressed()
			time.Sleep(10 * time.Millisecond)
		}
		r.failsWith(errNoLeader)
		require.LessOrEqual(r, r.slice.count("record"), 2)
	})
}

func TestAListIsJudgedOnceTheSliceHasPassedTheEndOfTheLog(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		stated := r.slice.list
		r.slice.list, r.slice.passed = marks.List{}, 9
		r.slice.after = func(call string) {
			if call == "log end" {
				r.slice.list, r.slice.passed = stated, 10
			}
		}
		r.set(first)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer(), "the list was in the log, and not read yet")
	})
}

func TestAMarkIsAnsweredOnceTheNewestCopyIsKnown(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.unknown = true
		r.set(first)
		r.works()
		require.Nil(r, r.answer())
		r.slice.unknown = false
		r.marks.Progressed()
		r.works()
		require.Equal(r, r.none(first, 7), r.answer())
	})
}

func TestMailThatComesWhileAMarkGetsItsFirstAnswerWakes(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"read mail", "log end", "record", "moves", "read projects", "write projects", "write mail"} {
		t.Run("after "+call, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.slice.after = func(made string) {
					if made == call && r.copies() == 7 {
						r.arrives()
					}
				}
				r.set(first)
				r.works()
				require.EqualValues(r, 8, r.copies())
				require.Equal(r, r.waits(first), r.answer())
			})
		})
	}
}

func TestWhatANewMarkIsAnswered(t *testing.T) {
	t.Parallel()
	waits := func(r *rig) *native.Answer { return r.waits(first) }
	for name, row := range map[string]struct {
		change func(*rig)
		want   func(*rig) *native.Answer
	}{
		"a copy above the place":                  {func(r *rig) { r.slice.newest[session] = 8 }, waits},
		"a copy above the place that has gone":    {func(r *rig) { r.slice.newest[session], r.slice.firstHeld.Number = 8, 9 }, func(r *rig) *native.Answer { return r.none(first, 8) }},
		"no copy and no place":                    {func(r *rig) { r.slice.record.Place, r.slice.newest[session] = rules.Copy{}, 0 }, func(r *rig) *native.Answer { return r.none(first, 0) }},
		"a missing record":                        {func(r *rig) { r.slice.record.IsMissing = true }, waits},
		"a record that cannot be read":            {func(r *rig) { r.slice.fail("record", unreadable) }, waits},
		"a session that the listener serves":      {func(r *rig) { r.slice.served = true }, waits},
		"a record of moves that cannot be read":   {func(r *rig) { r.slice.fail("moves", unreadable) }, waits},
		"a place in a lost mailbox":               {func(r *rig) { r.slice.record.Place.Mailbox = "mailbox-0" }, waits},
		"a replaced session that is not finished": {func(r *rig) { r.slice.record.IsUnfinished = true }, waits},
		"a record from before a restore":          {func(r *rig) { r.slice.record.Store = "records-0" }, waits},
		"no list":                                 {func(r *rig) { r.slice.list = marks.List{} }, waits},
		"a list from before a loss of the log":    {func(r *rig) { r.slice.list.Log = "log-0" }, waits},
		"an end from before a loss of the log": {func(r *rig) {
			r.slice.list = marks.List{IsEnded: true, Log: "log-0"}
			r.slice.last = r.slice.list
		}, waits},
		"another owner than that of the session": {func(r *rig) { r.slice.list.Owner = "legion" }, func(*rig) *native.Answer { return refused }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				row.change(r)
				r.set(first)
				r.works()
				require.Equal(r, row.want(r), r.answer())
				require.Equal(r, native.MarkStateStands, r.standing().State)
			})
		})
	}
}

func TestAnAnswerToAnEarlierMarkIsReplaced(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.goesOn(time.Hour)
		r.arrives()
		r.works()
		require.Equal(r, r.now, r.marks.Measure().WaitsSince)
		r.slice.record.Place.Number, r.slice.passed, r.slice.end.Number = 8, 10, 11
		r.set(second)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
		require.Zero(r, r.marks.Measure().WaitsSince, "nothing is said of the new mark yet")
		r.slice.passed = 11
		r.marks.Progressed()
		r.works()
		require.Equal(r, r.none(second, 8), r.answer())
		r.shows(second, "INFRA")
	})
}

func TestTheProjectsFollowTheListForAsLongAsTheMarkStands(t *testing.T) {
	t.Parallel()
	for state, reaches := range map[string]func(*rig){
		"nothing waits": func(*rig) {},
		"mail waits":    func(r *rig) { r.arrives(); r.works() },
	} {
		for name, row := range map[string]struct {
			change   func(*fakeSlice)
			projects []string
			answer   func(*rig) *native.Answer
		}{
			"the session loses a project": {func(s *fakeSlice) { s.list.Projects = []string{"LAB"} }, []string{"LAB"}, (*rig).answer},
			"the session has none":        {func(s *fakeSlice) { s.list.Projects = []string{} }, []string{}, (*rig).answer},
			"another owner":               {func(s *fakeSlice) { s.list.Owner = "legion" }, nil, func(*rig) *native.Answer { return refused }},
			"a list from another log":     {func(s *fakeSlice) { s.list.Log = "log-0" }, nil, func(r *rig) *native.Answer { return r.waits(first) }},
			"a list that has left the log": {func(s *fakeSlice) { s.list = marks.List{} }, nil,
				func(r *rig) *native.Answer { return r.waits(first) }},
		} {
			t.Run(state+", "+name, func(t *testing.T) {
				t.Parallel()
				bubble(t, func(r *rig) {
					r.frozen()
					reaches(r)
					want := row.answer(r)
					row.change(r.slice)
					r.marks.Minute()
					r.works()
					require.Equal(r, want, r.answer())
					if row.projects == nil {
						require.Nil(r, r.projects())
					} else {
						r.shows(first, row.projects...)
					}
				})
			})
		}
	}
}

func TestAMarkUnderAWrongOwnerHasNoProjects(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.list.Owner = "legion"
		r.set(first)
		r.works()
		require.Equal(r, refused, r.answer())
		require.Nil(r, r.projects())

		late, err := native.EncodeProjects(native.Projects{ID: first, Projects: []string{"INFRA"}})
		require.NoError(r, err)
		r.stores(projectsOf(session), late)
		r.hearsWhatIsAnswered()
		r.works()
		require.Nil(r, r.projects(), "a former owner of the slice wrote them late")
		require.Equal(r, refused, r.answer())
	})
}

func TestARefusalWaitsForASilentStoreAndIsWrittenOnce(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.silent()
		r.slice.list.Owner = "legion"
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer(), "whether the mark still stands is not known")
		r.speaks()
		r.works()
		require.Equal(r, refused, r.answer())
		r.marks.Minute()
		r.works()
		require.Equal(r, map[key]int{mailOf(session): 1, projectsOf(session): 1}, r.slice.written)
	})
}

func TestARecordThatGetsNoAnswerIsReadAgain(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"record", "moves"} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.slice.fail(call, context.DeadlineExceeded)
				r.set(first)
				r.failsWith(context.DeadlineExceeded)
				require.Nil(r, r.answer())
				r.slice.heals()
				r.worksAgain()
				require.Equal(r, r.none(first, 7), r.answer())
			})
		})
	}
}

func TestNoMarkIsJudgedBeforeTheSliceKnowsItsStores(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		present := r.slice.stores
		r.slice.stores = marks.Stores{}
		r.takesOver()
		r.marks.MarkChanged(owner, session)
		r.works()
		require.Zero(r, r.slice.total())
		r.slice.stores = present
		require.Equal(r, r.none(first, 7), r.answer())
		r.marks.Started()
		r.works()
		require.NotZero(r, r.slice.total())
	})
}

func TestWhileTheStoreOfMarksIsSilentTheSlicesOwnAnswersWake(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(*rig){
		"a copy": (*rig).arrives,
		"a copy whose number is known later": func(r *rig) {
			r.slice.unknown = true
			r.slice.newest[session]++
			r.marks.Started()
			r.works()
			r.slice.unknown = false
			r.marks.Progressed()
		},
		"another mailbox": func(r *rig) {
			r.slice.stores.Mailbox = "mailbox-2"
			r.marks.Started()
		},
		"a handover": func(r *rig) {
			r.slice.record.IsUnfinished = true
			r.marks.ListChanged(session)
		},
		"a list from another log": func(r *rig) {
			r.slice.list.Log = "log-0"
			r.marks.ListChanged(session)
		},
		"a list that has left the log": func(r *rig) {
			r.slice.list = marks.List{}
			r.marks.Minute()
		},
	} {
		for since, begins := range map[string]func(*rig){
			"in the slice of before": func(r *rig) { r.silent() },
			"after a takeover": func(r *rig) {
				r.takesOver()
				r.silent()
				r.hearsWhatIsAnswered()
				r.marks.Started()
				r.works()
			},
		} {
			t.Run(name+" "+since, func(t *testing.T) {
				t.Parallel()
				bubble(t, func(r *rig) {
					r.frozen()
					begins(r)
					require.Equal(r, r.none(first, 7), r.answer())
					comes(r)
					r.works()
					require.Equal(r, r.waits(first), r.answer(), "no time has passed")
					require.Zero(r, r.store.count("read"), "nobody asks a silent store")
					require.Equal(r, r.now, r.marks.Measure().WaitsSince)
				})
			})
		}
	}
}

func TestTheEndOfAListWaitsForASilentStoreOfMarks(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.silent()
		r.slice.list = marks.List{IsEnded: true, Owner: owner, Log: "log-1"}
		r.slice.last = r.slice.list
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, r.none(first, 7), r.answer(), "the session has ended, and no mail waits for it")
		r.speaks()
		r.works()
		require.Equal(r, native.MarkEndSession, r.standing().Reason)
		require.Nil(r, r.answer())
	})
}

func TestTheFirstMarkOfASilentStoreWakesOnceItsReadingFails(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.store.hang("read")
		r.arrives()
		time.Sleep(5 * time.Second)
		r.failsWith(context.DeadlineExceeded)
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestAMarkThatIsReadyWhileTheStoreIsSilentWaitsForIt(t *testing.T) {
	t.Parallel()
	for name, goes := range map[string]func(*rig){
		"known to be silent": (*rig).silent,
		"not known yet":      func(r *rig) { r.store.fail("read", errors.New("no such stream")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.slice.passed = 9
				r.set(first)
				r.works()
				r.forgets()
				goes(r)
				r.slice.passed = 10
				r.marks.Progressed()
				time.Sleep(time.Minute)
				synctest.Wait()
				require.LessOrEqual(r, r.slice.count("read mail"), 1, "it is not tried again and again")
				require.Nil(r, r.answer(), "no new mark is answered in silence")

				r.takesFailures()
				r.speaks()
				r.works()
				require.Equal(r, r.none(first, 7), r.answer())
				require.Zero(r, r.slice.count("log end"), "it waits for the end that was the last when it was found")
			})
		})
	}
}

func TestACopyWritesThatMailWaitsOnce(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.refuses = 1
		r.arrives()
		r.failsWith(marks.ErrChanged)
		r.worksAgain()
		require.Equal(r, r.waits(first), r.answer())

		since := r.now
		r.goesOn(time.Minute)
		r.arrives()
		r.marks.Minute()
		r.works()
		require.Equal(r, since, r.answer().Since)
		require.Equal(r, 1, r.slice.written[mailOf(session)])
	})
}

func TestAWriteThatLandsWithoutAnAnswerCountsAsWritten(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.landsUnheard = true
		r.set(first)
		r.failsWith(context.DeadlineExceeded)
		time.Sleep(time.Second)
		r.failsWith(context.DeadlineExceeded)
		r.worksAgain()
		require.Equal(r, r.none(first, 7), r.answer())
		r.shows(first, "INFRA")
		r.goesOn(time.Minute)
		r.arrives()
		r.failsWith(context.DeadlineExceeded)
		since := r.now
		r.goesOn(time.Minute)
		r.worksAgain()
		require.Equal(r, since, r.answer().Since)
		require.Equal(r, map[key]int{mailOf(session): 2, projectsOf(session): 1}, r.slice.written, "one message for each change")
	})
}

func TestAWakeThatTheServersLostIsWrittenAgainWithinAMinute(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(*rig){
		"for a copy": (*rig).arrives,
		"for a replaced session": func(r *rig) {
			r.slice.record.IsUnfinished = true
			r.marks.ListChanged(session)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				before := r.slice.values[mailOf(session)]
				comes(r)
				r.works()
				require.Equal(r, r.waits(first), r.answer())
				r.slice.values[mailOf(session)] = before
				r.marks.Minute()
				r.works()
				require.Equal(r, r.waits(first), r.answer())
			})
		})
	}
}

func TestAMinuteReadsNothingWhereNothingHasChanged(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		for range 3 {
			r.marks.Minute()
			r.hearsWhatIsAnswered()
			r.works()
		}
		require.Equal(r, 3, r.slice.count("answered"))
		require.Equal(r, 3, r.slice.total())
	})
}

func TestACopyThatIsComparedAlreadyReadsNothingButTheAnswer(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.marks.NewestRose(session)
		r.works()
		require.Equal(r, 1, r.slice.count("read mail"))
		require.Zero(r, r.slice.count("record"))
		require.Zero(r, r.slice.count("read projects"))
	})
}

func TestTheNextOwnerOfTheSliceComparesAnAnswerOnceAndLeavesIt(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		stands := r.slice.values[mailOf(session)]
		r.slice.newest[session], r.slice.record.Place.Number = 8, 8
		r.takesOver()
		r.hearsWhatIsAnswered()
		r.marks.Started()
		r.works()
		require.Equal(r, 1, r.slice.count("record"))
		r.forgets()
		r.marks.Minute()
		r.works()
		require.Zero(r, r.slice.total(), "copy 8 is compared")
		require.Equal(r, stands, r.slice.values[mailOf(session)], "the agent is frozen on this answer")
		r.arrives()
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestAnAnswerThatAFormerOwnerOfTheSliceWritesLateIsFound(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.silent()
		r.stores(mailOf(session), r.encoded(r.none(first, 7)))
		r.arrives()
		r.works()
		require.Equal(r, r.none(first, 7), r.answer(), "nobody has told the slice of it")
		r.hearsWhatIsAnswered()
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestWhatIsLeftOfAMarkThatHasGoneIsCleared(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		left := maps.Clone(r.slice.values)
		r.ends()
		r.works()
		require.Nil(r, r.answer())
		require.Nil(r, r.projects())
		for at, value := range left {
			r.stores(at, value.Data)
		}
		r.hearsWhatIsAnswered()
		r.works()
		require.Nil(r, r.answer(), "a former owner of the slice wrote it late")
		require.Nil(r, r.projects())
	})
}

func TestAnAnswerUnderOtherStoresBecomesThatMailWaits(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*fakeSlice){
		"the mailbox": func(s *fakeSlice) { s.stores.Mailbox = "mailbox-2" },
		"the log":     func(s *fakeSlice) { s.stores.Log, s.list.Log = "log-2", "log-2" },
		"the records": func(s *fakeSlice) { s.stores.Records = "records-2" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				lose(r.slice)
				r.marks.Started()
				r.works()
				require.Equal(r, r.waits(first), r.answer())
			})
		})
	}
}

func TestANewListOfAMarkedSessionReadsItsRecordAgain(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.record.IsUnfinished = true
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestAnEndedOrMissingMarkTakesItsAnswerAndProjectsAlong(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*rig){
		"ended": (*rig).ends,
		"missing": func(r *rig) {
			delete(r.store.values, marks.Name{Owner: owner, Session: session})
			r.marks.MarkChanged(owner, session)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				end(r)
				r.works()
				require.Nil(r, r.answer())
				require.Nil(r, r.projects())
				require.Zero(r, r.marks.Measure())
			})
		})
	}
}

func TestProjectsAreWrittenBeforeTheAnswerAndRemovedBeforeIt(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.fail("write projects", context.DeadlineExceeded)
		r.set(first)
		r.failsWith(context.DeadlineExceeded)
		require.Nil(r, r.answer(), "no agent is frozen before its projects are shown")
		r.slice.heals()
		r.worksAgain()
		require.Equal(r, r.none(first, 7), r.answer())

		r.slice.fail("write projects", context.DeadlineExceeded)
		r.ends()
		r.failsWith(context.DeadlineExceeded)
		require.NotNil(r, r.answer())
		r.slice.heals()
		r.worksAgain()
		require.Nil(r, r.answer())
		require.Nil(r, r.projects())
	})
}

func TestTheNextOwnerOfTheSliceRemovesProjectsThatNeverGotTheirAnswer(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.slice.fail("write mail", context.DeadlineExceeded)
		r.set(first)
		r.failsWith(context.DeadlineExceeded)
		require.NotNil(r, r.projects())

		r.slice.heals()
		delete(r.store.values, name{Owner: owner, Session: session})
		r.takesOver()
		r.hearsWhatIsAnswered()
		r.marks.Started()
		r.works()
		require.Nil(r, r.projects())
	})
}

func TestAFormerOwnerOfTheSliceLeavesTheProjectsOfANewerMark(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ before, judges func(*rig) }{
		"judging a mark that ended": {(*rig).frozen, (*rig).ends},
		"judging a mark that stood": {func(*rig) {}, func(r *rig) { r.set(first) }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				row.before(r)
				newer, err := native.EncodeProjects(native.Projects{ID: second, Projects: []string{"INFRA", "LAB"}})
				require.NoError(r, err)
				isWritten := false
				r.slice.after = func(call string) {
					if call == "read projects" && !isWritten {
						isWritten = true
						r.store.put(session, r.mark(second))
						r.stores(projectsOf(session), newer)
					}
				}
				row.judges(r)
				r.failsWith(marks.ErrChanged)
				r.shows(second, "INFRA", "LAB")
			})
		})
	}
}

func TestTheEndOfTheListEndsTheMark(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		isMove bool
		reason string
	}{
		"the session's own": {false, native.MarkEndSession},
		"a move back":       {true, native.MarkEndMoved},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				r.slice.list = marks.List{IsEnded: true, Owner: owner, Log: "log-1", IsMove: row.isMove}
				r.slice.last = r.slice.list
				r.store.fail("end", errors.New("the store is full"))
				r.marks.ListChanged(session)
				r.failsWith(r.store.fails["end"])
				r.store.heals()
				r.worksAgain()
				require.Equal(r, native.MarkStateEnded, r.standing().State)
				require.Equal(r, row.reason, r.standing().Reason)
				require.Nil(r, r.answer())
			})
		})
	}
}

func TestAnEndThatIsNoLongerTheLastEntryEndsNothing(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.list = marks.List{IsEnded: true, Owner: owner, Log: "log-1"}
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, native.MarkStateStands, r.standing().State)
	})
}

func TestTheEndOfAnEarlierAgentThatARestoredLogBringsBackEndsNothing(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.list = marks.List{IsEnded: true, Owner: owner, Log: "log-1"}
		r.slice.last, r.slice.end.Log = r.slice.list, "log-2"
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, native.MarkStateStands, r.standing().State, "the slice still knows the log from before the restore")
	})
}

func TestAMarkThatCannotBeReadWakesUnderTheIDOfItsAnswer(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(*rig){
		"by the server": func(r *rig) { r.store.unreadable = true },
		"by this release": func(r *rig) {
			r.store.values[marks.Name{Owner: owner, Session: session}] = markstore.Value{Data: json.RawMessage(`{"state":"later"}`), Revision: 99}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bubble(t, func(r *rig) {
				r.frozen()
				spoil(r)
				r.marks.MarkChanged(owner, session)
				r.works()
				require.Equal(r, r.waits(first), r.answer())
				require.Equal(r, marks.Measure{WaitsSince: r.now}, r.marks.Measure(), "its agent may be frozen")

				r.store.unreadable = false
				r.set(second)
				r.works()
				require.Equal(r, r.none(second, 7), r.answer())
				require.Equal(r, marks.Measure{Standing: 1, Oldest: now}, r.marks.Measure())
			})
		})
	}
}

func TestAListThatChangesWhileItsRecordIsReadIsReadAgain(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		r.slice.after = func(call string) {
			if call == "record" && !r.slice.record.IsUnfinished {
				r.slice.record.IsUnfinished = true
				r.marks.ListChanged(session)
			}
		}
		r.marks.ListChanged(session)
		r.works()
		require.Equal(r, r.waits(first), r.answer())
	})
}

func TestAMarkThatIsSetWhileTheLastOneIsClearedAwayIsAnswered(t *testing.T) {
	t.Parallel()
	bubble(t, func(r *rig) {
		r.frozen()
		isSet := false
		r.slice.after = func(call string) {
			if call == "write mail" && !isSet {
				isSet = true
				r.set(second)
			}
		}
		delete(r.store.values, name{Owner: owner, Session: session})
		r.marks.MarkChanged(owner, session)
		r.works()
		require.Equal(r, r.none(second, 7), r.answer())
	})
}

// lockedSlice asks the marks for something in each method that answers from memory, as a slice does that holds its own
// lock while it calls them.
type lockedSlice struct {
	*fakeSlice
	asks func()
}

func (s *lockedSlice) Stores() marks.Stores { s.asks(); return s.fakeSlice.Stores() }
func (s *lockedSlice) Newest(session string) (uint64, bool) {
	s.asks()
	return s.fakeSlice.Newest(session)
}
func (s *lockedSlice) List(session string) marks.List { s.asks(); return s.fakeSlice.List(session) }
func (s *lockedSlice) Passed(session string, end marks.Position) bool {
	s.asks()
	return s.fakeSlice.Passed(session, end)
}

func TestTheSliceIsAskedUnderNoLock(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.stops()
	var under *marks.Marks
	var asked atomic.Int64
	slice := &lockedSlice{fakeSlice: r.slice, asks: func() {
		isFree := make(chan struct{})
		go func() { under.Measure(); close(isFree) }()
		select {
		case <-isFree:
		case <-time.After(5 * time.Second):
			t.Error("the marks ask the slice under their own lock")
		}
		asked.Add(1)
	}}
	under = marks.New(slice, slice, r.store, time.Now)
	go under.Run(t.Context(), func(err error) { t.Error(err) })
	r.slice.passed = 9
	under.Started()
	r.store.put(session, r.mark(first))
	under.MarkChanged(owner, session)
	testwait.Eventually(t, "the mark waits for the slice", func() bool { return under.Measure().Standing == 1 })
	under.Minute()
	testwait.Eventually(t, "a slice that has read further is asked again", func() bool {
		before := asked.Load()
		under.Progressed()
		time.Sleep(10 * time.Millisecond)
		return asked.Load() > before
	})
}

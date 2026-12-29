package marks_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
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

var unreadable = &bus.UnreadableSubjectError{Stream: "KV_envoy_sessions", Subject: session}

var now = time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)

type key = marks.Name

type fakeSlice struct {
	mu        sync.Mutex
	stores    marks.Stores
	end       marks.Position
	passed    uint64
	newest    map[string]uint64
	unknown   bool
	list      marks.List
	last      marks.List
	record    marks.Record
	served    bool
	fails     map[string]error
	firstHeld rules.Copy

	answers  map[key]markstore.Value
	projects map[key]markstore.Value
	revision uint64
	written  int
	open     int
	mostOpen int
	takes    time.Duration
	reads    map[string]int
	looked   []string
	refuse   int
	after    func(call string)
}

func (s *fakeSlice) Stores() marks.Stores { return s.stores }
func (s *fakeSlice) Passed(_ string, end marks.Position) bool {
	hasPassed := end.Log == s.stores.Log && s.passed >= end.Number
	s.done("passed")
	return hasPassed
}

func (s *fakeSlice) Newest(session string) (uint64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.newest[session], !s.unknown
}

func (s *fakeSlice) List(string) marks.List { return s.list }

func (s *fakeSlice) counts(call string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads[call]++
}

func (s *fakeSlice) opens(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open += n
	s.mostOpen = max(s.mostOpen, s.open)
}

func (s *fakeSlice) done(call string) {
	if s.after != nil {
		s.after(call)
	}
}

func (s *fakeSlice) LogEnd(context.Context) (marks.Position, error) {
	defer s.done("log end")
	s.counts("log end")
	return s.end, nil
}

func (s *fakeSlice) FirstHeld(context.Context) (rules.Copy, error) {
	defer s.done("first held")
	s.counts("first held")
	return s.firstHeld, nil
}

func (s *fakeSlice) LastOfList(context.Context, string) (marks.List, error) {
	defer s.done("last of list")
	s.counts("last of list")
	return s.last, nil
}

func (s *fakeSlice) Record(context.Context, string) (marks.Record, error) {
	defer s.done("record")
	s.counts("record")
	return s.record, s.fails["record"]
}

func (s *fakeSlice) IsServedByListener(context.Context, string) (bool, error) {
	s.counts("moves")
	return s.served, s.fails["moves"]
}

func (s *fakeSlice) Answered(context.Context) ([]marks.Name, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	names := slices.Collect(maps.Keys(s.answers))
	return slices.AppendSeq(names, maps.Keys(s.projects)), s.fails["answered"]
}

func (s *fakeSlice) Answer(_ context.Context, owner, session string) (markstore.Value, error) {
	defer s.done("answer")
	s.counts("answer")
	s.mu.Lock()
	defer s.mu.Unlock()
	s.looked = append(s.looked, session)
	return s.answers[key{Owner: owner, Session: session}], nil
}

func (s *fakeSlice) Projects(_ context.Context, owner, session string) (markstore.Value, error) {
	defer s.done("projects")
	s.counts("projects")
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projects[key{Owner: owner, Session: session}], nil
}

func (s *fakeSlice) WriteAnswer(_ context.Context, owner, session string, answer *native.Answer, revision uint64) error {
	defer s.done("write")
	if answer == nil {
		return s.puts("answer", s.answers, key{Owner: owner, Session: session}, nil, revision)
	}
	data, err := native.EncodeAnswer(*answer)
	if err != nil {
		return err
	}
	return s.puts("answer", s.answers, key{Owner: owner, Session: session}, data, revision)
}

func (s *fakeSlice) WriteProjects(_ context.Context, owner, session string, projects *native.Projects, revision uint64) error {
	defer s.done("write projects")
	if projects == nil {
		return s.puts("projects", s.projects, key{Owner: owner, Session: session}, nil, revision)
	}
	data, err := native.EncodeProjects(*projects)
	if err != nil {
		return err
	}
	return s.puts("projects", s.projects, key{Owner: owner, Session: session}, data, revision)
}

func (s *fakeSlice) puts(kind string, values map[key]markstore.Value, at key, data []byte, revision uint64) error {
	s.opens(1)
	defer s.opens(-1)
	time.Sleep(s.takes)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.fails["write "+kind]; err != nil {
		return err
	}
	if kind == "answer" && s.refuse > 0 {
		s.refuse--
		return marks.ErrChanged
	}
	if values[at].Revision != revision {
		return marks.ErrChanged
	}
	if kind == "answer" {
		s.written++
	}
	s.revision++
	values[at] = markstore.Value{Data: data, Revision: s.revision}
	return nil
}

type fakeStore struct {
	mu         sync.Mutex
	values     map[key]markstore.Value
	revision   uint64
	unreadable bool
	isDown     bool
	refuseEnds int
	after      func()
}

func (s *fakeStore) Read(_ context.Context, owner, session string) (markstore.Reading, error) {
	if s.isDown {
		return markstore.Reading{}, &markstore.Outage{Op: "read", Err: context.DeadlineExceeded}
	}
	if after := s.after; after != nil {
		defer after()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	reading := markstore.Reading{Owner: owner, Session: session, Mark: s.values[key{Owner: owner, Session: session}]}
	if s.unreadable {
		reading.Mark = markstore.Value{IsUnreadable: true}
	}
	return reading, nil
}

func (s *fakeStore) End(_ context.Context, at markstore.Reading, reason string, when time.Time) (uint64, error) {
	if s.refuseEnds > 0 {
		s.refuseEnds--
		return 0, errors.New("the store is full")
	}
	_, mark := at.Judge(nil)
	mark.State, mark.Reason, mark.At = native.MarkStateEnded, reason, when
	return s.put(at.Owner, at.Session, mark), nil
}

func (s *fakeStore) put(owner, session string, mark native.Mark) uint64 {
	value, err := native.EncodeMark(mark)
	if err != nil {
		panic(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.revision++
	s.values[key{Owner: owner, Session: session}] = markstore.Value{Data: value, Revision: s.revision}
	return s.revision
}

type rig struct {
	t     *testing.T
	slice *fakeSlice
	store *fakeStore
	marks *marks.Marks
	now   time.Time
}

func newRig(t *testing.T) *rig {
	stores := marks.Stores{Mailbox: "mailbox-1", Log: "log-1", Records: "records-1"}
	stated := marks.List{IsStated: true, Owner: owner, Projects: []string{"INFRA"}, Log: stores.Log}
	r := &rig{t: t, now: now, store: &fakeStore{values: map[key]markstore.Value{}}, slice: &fakeSlice{
		stores: stores, end: marks.Position{Log: stores.Log, Number: 10}, passed: 10,
		newest: map[string]uint64{session: 7}, list: stated, last: stated,
		record:    marks.Record{Place: rules.Copy{Number: 7, Mailbox: stores.Mailbox}, Store: stores.Records},
		firstHeld: rules.Copy{Number: 1, Mailbox: stores.Mailbox},
		answers:   map[key]markstore.Value{}, projects: map[key]markstore.Value{}, reads: map[string]int{}, fails: map[string]error{},
	}}
	r.takesOver()
	r.marks.Started()
	return r
}

func (r *rig) takesOver() {
	r.marks = marks.New(r.slice, r.slice, r.store, func() time.Time { return r.now })
}

func (r *rig) set(id string) {
	r.t.Helper()
	r.store.put(owner, session, native.Mark{State: native.MarkStateStands, ID: id, At: now, Host: "h", Title: "T"})
	r.marks.MarkChanged(owner, session)
}

func (r *rig) work() {
	r.t.Helper()
	require.NoError(r.t, r.marks.Work(context.Background()))
}

func (r *rig) answer() *native.Answer {
	r.t.Helper()
	stored := r.slice.answers[key{Owner: owner, Session: session}]
	if stored.Data == nil {
		return nil
	}
	answer, err := native.DecodeAnswer(stored.Data)
	require.NoError(r.t, err)
	return &answer
}

func (r *rig) projects() *native.Projects {
	r.t.Helper()
	stored := r.slice.projects[key{Owner: owner, Session: session}]
	if stored.Data == nil {
		return nil
	}
	projects, err := native.DecodeProjects(stored.Data)
	require.NoError(r.t, err)
	return &projects
}

func (r *rig) standing() native.Mark {
	r.t.Helper()
	mark, err := native.DecodeMark(r.store.values[key{Owner: owner, Session: session}].Data)
	require.NoError(r.t, err)
	return mark
}

func (r *rig) none(id string, upTo uint64) *native.Answer {
	return &native.Answer{ID: id, State: native.AnswerStateNone, UpTo: &native.MailCopy{Copy: upTo, Stores: r.slice.stores.Digest()}}
}

func (r *rig) waits(id string) *native.Answer {
	return &native.Answer{ID: id, State: native.AnswerStateWaits, Since: r.now}
}

func (r *rig) arrives() {
	r.slice.mu.Lock()
	r.slice.newest[session]++
	r.slice.mu.Unlock()
	r.marks.NewestRose(session)
}

func (r *rig) frozen() {
	r.t.Helper()
	r.set(first)
	r.work()
	require.Equal(r.t, r.none(first, r.slice.newest[session]), r.answer())
	clear(r.slice.reads)
	r.slice.written = 0
}

func TestAMarkIsAnsweredWithTheNewestCopyTheStoresAndTheProjects(t *testing.T) {
	r := newRig(t)
	r.set(first)
	r.work()
	require.Equal(t, r.none(first, 7), r.answer())
	require.Equal(t, &native.Projects{ID: first, Projects: []string{"INFRA"}}, r.projects())
}

func TestAMarkThatFailsIsTriedAgainAndHoldsUpNoOther(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		var failures []error
		go r.marks.Run(t.Context(), func(err error) { failures = append(failures, err) })
		synctest.Wait()
		r.slice.fails["record"] = context.DeadlineExceeded
		r.set(first)
		synctest.Wait()
		require.Len(t, failures, 1)
		require.Nil(t, r.answer())

		clear(r.slice.fails)
		r.slice.newest["ses_b"] = 7
		r.store.put(owner, "ses_b", native.Mark{State: native.MarkStateStands, ID: second, At: now, Host: "h", Title: "T"})
		r.marks.MarkChanged(owner, "ses_b")
		synctest.Wait()
		require.Contains(t, r.slice.answers, key{Owner: owner, Session: "ses_b"})

		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, r.none(first, 7), r.answer())
	})
}

func TestMarksAreReadAndAnsweredSideBySide(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		sessions := []string{"ses_a", "ses_b", "ses_c"}
		for _, session := range sessions {
			r.slice.newest[session] = 7
			r.store.put(owner, session, native.Mark{State: native.MarkStateStands, ID: first, At: now, Host: "h", Title: "T"})
			r.marks.MarkChanged(owner, session)
		}
		r.slice.takes = time.Millisecond
		var reading sync.WaitGroup
		reading.Add(len(sessions))
		r.slice.after = func(call string) {
			if call == "answer" {
				reading.Done()
				reading.Wait()
			}
		}
		r.work()
		require.Len(t, r.slice.answers, len(sessions))
		require.Equal(t, len(sessions), r.slice.mostOpen)
	})
}

func TestAWakeGoesBeforeEveryOtherMarkThatIsDue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.frozen()
		for n := range 100 {
			r.marks.MarkChanged(owner, fmt.Sprintf("ses_%d", n))
		}
		r.slice.takes = time.Second
		r.slice.after = func(call string) {
			if call == "answer" {
				time.Sleep(time.Second)
			}
		}
		worked := make(chan error, 1)
		go func() { worked <- r.marks.Work(t.Context()) }()
		time.Sleep(2500 * time.Millisecond)
		r.arrives()
		time.Sleep(time.Second)
		r.arrives()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Equal(t, r.waits(first), r.answer())
		require.NoError(t, <-worked, "no two of them write the same answer")
	})
}

func TestAMarkThatWaitsReadsNothingBeforeItsTurn(t *testing.T) {
	for name, waits := range map[string]func(*rig){
		"for the end of the log": func(r *rig) { r.slice.passed = 9 },
		"for the newest copy":    func(r *rig) { r.slice.unknown = true },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			waits(r)
			r.set(first)
			r.work()
			clear(r.slice.reads)
			r.marks.Progressed()
			r.work()
			require.Empty(t, r.slice.reads)
		})
	}
}

func TestAnEndThatIsPassedWhileItsMarkIsWorkedOnIsNotMissed(t *testing.T) {
	r := newRig(t)
	r.slice.passed = 9
	r.slice.after = func(call string) {
		if call == "passed" && r.slice.passed == 9 {
			r.slice.passed = 10
			r.marks.Progressed()
		}
	}
	r.set(first)
	r.work()
	r.work()
	require.Equal(t, r.none(first, 7), r.answer())
}

func TestAMarkIsAnsweredOnceTheSliceHasPassedTheEndOfTheLog(t *testing.T) {
	r := newRig(t)
	r.slice.passed = 9
	r.set(first)
	r.work()
	require.Nil(t, r.answer(), "message 10 was sent before the mark and is not copied yet")

	r.slice.end.Number = 20
	r.arrives()
	r.slice.passed = 10
	r.marks.Progressed()
	r.work()
	require.Equal(t, r.waits(first), r.answer(), "what was sent after the mark holds up no answer")
	require.Equal(t, 1, r.slice.reads["log end"])
}

func TestAListIsJudgedOnceTheSliceHasPassedTheEndOfTheLog(t *testing.T) {
	r := newRig(t)
	stated := r.slice.list
	r.slice.list, r.slice.passed = marks.List{}, 9
	r.slice.after = func(call string) {
		if call == "log end" {
			r.slice.list, r.slice.passed = stated, 10
		}
	}
	r.set(first)
	r.work()
	require.Equal(t, r.none(first, 7), r.answer(), "the list was in the log, and not read yet")
}

func TestAMarkIsAnsweredOnceTheNewestCopyIsKnown(t *testing.T) {
	r := newRig(t)
	r.slice.unknown = true
	r.set(first)
	r.work()
	require.Nil(t, r.answer())
	r.slice.unknown = false
	r.marks.Progressed()
	r.work()
	require.Equal(t, r.none(first, 7), r.answer())
}

func TestWhatANewMarkIsAnswered(t *testing.T) {
	for name, row := range map[string]struct {
		change func(*rig)
		want   func(*rig) *native.Answer
	}{
		"a copy above the place":                  {func(r *rig) { r.slice.newest[session] = 8 }, func(r *rig) *native.Answer { return r.waits(first) }},
		"a copy above the place that has gone":    {func(r *rig) { r.slice.newest[session], r.slice.firstHeld.Number = 8, 9 }, func(r *rig) *native.Answer { return r.none(first, 8) }},
		"no copy and no place":                    {func(r *rig) { r.slice.record.Place, r.slice.newest[session] = rules.Copy{}, 0 }, func(r *rig) *native.Answer { return r.none(first, 0) }},
		"a missing record":                        {func(r *rig) { r.slice.record.IsMissing = true }, func(r *rig) *native.Answer { return r.waits(first) }},
		"a record that cannot be read":            {func(r *rig) { r.slice.fails["record"] = unreadable }, func(r *rig) *native.Answer { return r.waits(first) }},
		"a session that the listener serves":      {func(r *rig) { r.slice.served = true }, func(r *rig) *native.Answer { return r.waits(first) }},
		"a record of moves that cannot be read":   {func(r *rig) { r.slice.fails["moves"] = unreadable }, func(r *rig) *native.Answer { return r.waits(first) }},
		"a place in a lost mailbox":               {func(r *rig) { r.slice.record.Place.Mailbox = "mailbox-0" }, func(r *rig) *native.Answer { return r.waits(first) }},
		"a replaced session that is not finished": {func(r *rig) { r.slice.record.IsUnfinished = true }, func(r *rig) *native.Answer { return r.waits(first) }},
		"a record from before a restore":          {func(r *rig) { r.slice.record.Store = "records-0" }, func(r *rig) *native.Answer { return r.waits(first) }},
		"no list":                                 {func(r *rig) { r.slice.list = marks.List{} }, func(r *rig) *native.Answer { return r.waits(first) }},
		"a list from before a loss of the log":    {func(r *rig) { r.slice.list.Log = "log-0" }, func(r *rig) *native.Answer { return r.waits(first) }},
		"an end from before a loss of the log": {func(r *rig) {
			r.slice.list = marks.List{IsEnded: true, Log: "log-0"}
			r.slice.last = r.slice.list
		}, func(r *rig) *native.Answer { return r.waits(first) }},
		"another owner than that of the session": {func(r *rig) { r.slice.list.Owner = "legion" }, func(*rig) *native.Answer {
			return &native.Answer{ID: first, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner}
		}},
		"an answer to an earlier mark, still there": {func(r *rig) { r.frozen(); r.arrives(); r.slice.record.Place.Number = 8; r.set(second) }, func(r *rig) *native.Answer { return r.none(second, 8) }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.set(first)
			row.change(r)
			r.work()
			require.Equal(t, row.want(r), r.answer())
		})
	}
}

func TestAMarkUnderAWrongOwnerHasNoProjects(t *testing.T) {
	for name, marked := range map[string]func(*rig){
		"from the start":                         func(r *rig) { r.set(first) },
		"once the session goes to another owner": func(r *rig) { r.frozen() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			marked(r)
			r.slice.list.Owner = "legion"
			r.marks.ListChanged(session)
			r.work()
			require.Equal(t, &native.Answer{ID: first, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner}, r.answer())
			require.Nil(t, r.projects(), "a refused mark has no projects")
		})
	}
}

func TestARecordThatGetsNoAnswerIsReadAgain(t *testing.T) {
	for _, which := range []string{"record", "moves"} {
		t.Run(which, func(t *testing.T) {
			r := newRig(t)
			r.set(first)
			r.slice.fails[which] = context.DeadlineExceeded
			require.ErrorIs(t, r.marks.Work(context.Background()), context.DeadlineExceeded)
			require.Nil(t, r.answer())
			clear(r.slice.fails)
			r.work()
			require.Equal(t, r.none(first, 7), r.answer())
		})
	}
}

func TestNoMarkIsJudgedBeforeTheSliceKnowsItsStores(t *testing.T) {
	r := newRig(t)
	r.frozen()
	present := r.slice.stores
	r.slice.stores = marks.Stores{}
	r.takesOver()
	r.marks.MarkChanged(owner, session)
	r.work()
	r.slice.stores = present
	require.Equal(t, r.none(first, 7), r.answer())
	require.Empty(t, r.slice.reads)
	r.marks.Started()
	r.work()
	require.NotEmpty(t, r.slice.reads)
}

func TestASliceThatStartsWithoutTheStoreOfMarksWakesByItsOwnAnswers(t *testing.T) {
	for name, comes := range map[string]func(*rig){
		"a copy before the start": func(r *rig) {
			r.slice.newest[session]++
			r.marks.Started()
		},
		"a copy after the start": func(r *rig) {
			r.marks.Started()
			require.ErrorIs(r.t, r.marks.Work(context.Background()), context.DeadlineExceeded)
			require.Equal(r.t, r.none(first, 7), r.answer())
			r.arrives()
		},
		"a copy whose number is known later": func(r *rig) {
			r.slice.unknown = true
			r.slice.newest[session]++
			r.marks.Started()
			require.ErrorIs(r.t, r.marks.Work(context.Background()), context.DeadlineExceeded)
			r.slice.unknown = false
			r.marks.Progressed()
		},
		"another mailbox": func(r *rig) {
			r.slice.stores.Mailbox = "mailbox-2"
			r.marks.Started()
		},
		"a list of answers that comes at the second try": func(r *rig) {
			r.slice.newest[session]++
			r.slice.fails["answered"] = errors.New("no leader")
			r.marks.Started()
			require.ErrorIs(r.t, r.marks.Work(context.Background()), r.slice.fails["answered"])
			clear(r.slice.fails)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.frozen()
			r.store.isDown = true
			r.takesOver()
			comes(r)
			require.ErrorIs(t, r.marks.Work(context.Background()), context.DeadlineExceeded)
			require.Equal(t, r.waits(first), r.answer())
		})
	}
}

func TestAMarkThatTheStoreSaidNothingAboutIsReadOnceItAnswers(t *testing.T) {
	r := newRig(t)
	r.store.isDown = true
	r.set(first)
	require.ErrorIs(t, r.marks.Work(context.Background()), context.DeadlineExceeded)
	r.work()
	require.Nil(t, r.answer())
	r.store.isDown = false
	r.marks.StoreAnswers()
	r.work()
	require.Equal(t, r.none(first, 7), r.answer())
}

func TestACopyWritesThatMailWaitsOnce(t *testing.T) {
	r := newRig(t)
	r.frozen()
	r.slice.refuse = 1
	r.arrives()
	require.ErrorIs(t, r.marks.Work(context.Background()), marks.ErrChanged)
	r.work()
	require.Equal(t, r.waits(first), r.answer())

	since := r.now
	r.now = r.now.Add(time.Minute)
	r.arrives()
	r.marks.Minute()
	r.work()
	require.Equal(t, since, r.answer().Since)
	require.Equal(t, 1, r.slice.written)
}

func TestALostWakeIsWrittenAgainWithinAMinute(t *testing.T) {
	r := newRig(t)
	r.frozen()
	before := r.slice.answers[key{Owner: owner, Session: session}]
	r.arrives()
	r.work()
	r.slice.answers[key{Owner: owner, Session: session}] = before
	r.marks.Minute()
	r.work()
	require.Equal(t, r.waits(first), r.answer())
}

func TestALostWakeIsJudgedByTheRecordAgain(t *testing.T) {
	r := newRig(t)
	r.frozen()
	before := r.slice.answers[key{Owner: owner, Session: session}]
	r.slice.record.IsUnfinished = true
	r.marks.ListChanged(session)
	r.work()
	require.Equal(t, r.waits(first), r.answer())
	r.slice.answers[key{Owner: owner, Session: session}] = before
	r.marks.Minute()
	r.work()
	require.Equal(t, r.waits(first), r.answer())
}

func TestAMinuteReadsNothingWhereNothingHasChanged(t *testing.T) {
	r := newRig(t)
	r.frozen()
	for range 3 {
		r.marks.Minute()
		r.work()
	}
	require.Empty(t, r.slice.reads)
}

func TestAnAnswerUnderOtherStoresBecomesThatMailWaits(t *testing.T) {
	for name, lose := range map[string]func(*fakeSlice){
		"the mailbox": func(s *fakeSlice) { s.stores.Mailbox = "mailbox-2" },
		"the log":     func(s *fakeSlice) { s.stores.Log, s.list.Log = "log-2", "log-2" },
		"the records": func(s *fakeSlice) { s.stores.Records = "records-2" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.frozen()
			lose(r.slice)
			r.marks.Started()
			r.work()
			require.Equal(t, r.waits(first), r.answer())
		})
	}
}

func TestANewListOfAMarkedSessionReadsItsRecordAgain(t *testing.T) {
	r := newRig(t)
	r.frozen()
	r.slice.record.IsUnfinished = true
	r.marks.ListChanged(session)
	r.work()
	require.Equal(t, r.waits(first), r.answer())
}

func TestAnEndedOrMissingMarkTakesItsAnswerAndProjectsAlong(t *testing.T) {
	for name, end := range map[string]func(*rig){
		"ended": func(r *rig) {
			r.ends()
		},
		"missing": func(r *rig) { delete(r.store.values, key{Owner: owner, Session: session}) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.frozen()
			end(r)
			r.marks.MarkChanged(owner, session)
			r.work()
			require.Nil(t, r.answer())
			require.Nil(t, r.projects())
		})
	}
}

func (r *rig) ends() {
	r.t.Helper()
	mark := r.standing()
	mark.State, mark.Reason = native.MarkStateEnded, native.MarkEndResumed
	r.store.put(owner, session, mark)
	r.marks.MarkChanged(owner, session)
}

func TestProjectsAreWrittenBeforeTheAnswerAndRemovedBeforeIt(t *testing.T) {
	r := newRig(t)
	r.slice.fails["write projects"] = context.DeadlineExceeded
	r.set(first)
	require.ErrorIs(t, r.marks.Work(context.Background()), context.DeadlineExceeded)
	require.Nil(t, r.answer(), "no agent is frozen before its projects are shown")
	clear(r.slice.fails)
	r.frozen()

	r.slice.fails["write projects"] = context.DeadlineExceeded
	r.ends()
	require.ErrorIs(t, r.marks.Work(context.Background()), context.DeadlineExceeded)
	require.NotNil(t, r.answer(), "the projects are found again by the answer")
	clear(r.slice.fails)
	r.work()
	require.Nil(t, r.answer())
	require.Nil(t, r.projects())
}

func TestTheNextOwnerOfTheSliceRemovesProjectsThatNeverGotTheirAnswer(t *testing.T) {
	r := newRig(t)
	r.slice.fails["write answer"] = context.DeadlineExceeded
	r.set(first)
	require.ErrorIs(t, r.marks.Work(context.Background()), context.DeadlineExceeded)
	require.NotNil(t, r.projects())

	clear(r.slice.fails)
	delete(r.store.values, key{Owner: owner, Session: session})
	r.takesOver()
	r.marks.Started()
	r.work()
	require.Nil(t, r.projects())
}

func TestAFormerOwnerOfTheSliceLeavesTheProjectsOfANewerMark(t *testing.T) {
	for name, judges := range map[string]func(*rig){
		"judging a mark that ended": func(r *rig) {
			r.frozen()
			r.ends()
		},
		"judging a mark that stood": func(r *rig) { r.set(first) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			judges(r)
			newer := native.Projects{ID: second, Projects: []string{"INFRA", "LAB"}}
			r.store.after = func() {
				r.store.after = nil
				r.store.put(owner, session, native.Mark{State: native.MarkStateStands, ID: second, At: now, Host: "h", Title: "T"})
				before := r.slice.projects[key{Owner: owner, Session: session}]
				require.NoError(t, r.slice.WriteProjects(context.Background(), owner, session, &newer, before.Revision))
			}
			require.ErrorIs(t, r.marks.Work(context.Background()), marks.ErrChanged)
			require.Equal(t, &newer, r.projects())
		})
	}
}

func TestTheEndOfTheListEndsTheMark(t *testing.T) {
	for name, row := range map[string]struct {
		isMove bool
		reason string
	}{
		"the session's own": {false, native.MarkEndSession},
		"a move back":       {true, native.MarkEndMoved},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.frozen()
			r.slice.list = marks.List{IsEnded: true, Owner: owner, Log: "log-1", IsMove: row.isMove}
			r.slice.last = r.slice.list
			r.store.refuseEnds = 1
			r.marks.ListChanged(session)
			require.Error(t, r.marks.Work(context.Background()), "a full store refuses the end once")
			r.work()
			require.Equal(t, native.MarkStateEnded, r.standing().State)
			require.Equal(t, row.reason, r.standing().Reason)
			require.Nil(t, r.answer())
		})
	}
}

func TestAnEndThatIsNoLongerTheLastEntryEndsNothing(t *testing.T) {
	r := newRig(t)
	r.frozen()
	r.slice.list = marks.List{IsEnded: true, Owner: owner, Log: "log-1"}
	r.marks.ListChanged(session)
	r.work()
	require.Equal(t, native.MarkStateStands, r.standing().State)
}

func TestAMarkThatCannotBeReadWakesUnderTheIDOfItsAnswer(t *testing.T) {
	for name, spoil := range map[string]func(*rig){
		"by the server": func(r *rig) { r.store.unreadable = true },
		"by this release": func(r *rig) {
			r.store.values[key{Owner: owner, Session: session}] = markstore.Value{Data: json.RawMessage(`{"state":"later"}`), Revision: 99}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.frozen()
			spoil(r)
			r.marks.MarkChanged(owner, session)
			r.work()
			require.Equal(t, r.waits(first), r.answer())
			require.Zero(t, r.marks.Measure().Standing)

			r.store.unreadable = false
			r.set(second)
			r.work()
			require.Equal(t, r.none(second, 7), r.answer())
			require.Equal(t, 1, r.marks.Measure().Standing)
		})
	}
}

func TestAListThatChangesWhileItsRecordIsReadIsReadAgain(t *testing.T) {
	r := newRig(t)
	r.frozen()
	r.slice.after = func(call string) {
		if call == "record" {
			r.slice.after = nil
			r.slice.record.IsUnfinished = true
			r.marks.ListChanged(session)
		}
	}
	r.marks.ListChanged(session)
	r.work()
	r.work()
	require.Equal(t, r.waits(first), r.answer())
}

func TestAMarkThatIsSetWhileTheLastOneIsClearedAwayIsAnswered(t *testing.T) {
	r := newRig(t)
	r.frozen()
	delete(r.store.values, key{Owner: owner, Session: session})
	r.marks.MarkChanged(owner, session)
	r.slice.after = func(call string) {
		if call == "write" {
			r.slice.after = nil
			r.set(second)
		}
	}
	r.work()
	r.work()
	require.Equal(t, r.none(second, 7), r.answer())
}

package markowner_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markowner"
	"github.com/sjawhar/envoy/marks/markstore"
)

const (
	owner   = "sessions"
	session = "a1"
	older   = "22222222222222222222222222222222"
)

var errDown = errors.New("nobody answers")

// hub is the owner's keys in memory. next holds what the next looks at a key find in place of its value, as from
// a server that is behind.
type hub struct {
	mu       sync.Mutex
	store    string
	revision uint64
	values   map[native.MarkKeyName]marks.Found
	next     map[native.MarkKeyName][]marks.Found
	news     map[string]chan markstore.Look
	isDeaf   bool
	isDown   bool
	silent   func(native.MarkKeyName) bool
	delay    time.Duration
	restarts time.Duration
	writes   []string
}

func keyOf(kind, session string) native.MarkKeyName {
	return native.MarkKeyName{Kind: kind, Owner: owner, Session: session}
}

func (h *hub) Store(context.Context) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.isDown {
		return "", errDown
	}
	return h.store, nil
}

func (h *hub) Look(_ context.Context, kind, session string) (markstore.Look, error) {
	key := keyOf(kind, session)
	h.mu.Lock()
	delay, isSilent := h.delay, h.silent != nil && h.silent(key)
	h.mu.Unlock()
	if isSilent {
		time.Sleep(bus.RequestTimeout)
		return markstore.Look{}, &markstore.Outage{Op: "look", Err: errDown}
	}
	time.Sleep(delay)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.isDown {
		return markstore.Look{}, errDown
	}
	found := h.values[key]
	if next := h.next[key]; len(next) > 0 {
		found, h.next[key] = next[0], next[1:]
	}
	return markstore.Look{Key: key, Found: found}, nil
}

func (h *hub) Changes(ctx context.Context, kind string, wait time.Duration) ([]markstore.Look, error) {
	select {
	case look := <-h.news[kind]:
		return []markstore.Look{look}, nil
	case <-time.After(wait):
		return nil, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (h *hub) Restart(context.Context) error {
	h.mu.Lock()
	restarts := h.restarts
	h.mu.Unlock()
	time.Sleep(restarts)
	h.mu.Lock()
	defer h.mu.Unlock()
	for key, found := range h.values {
		if key.Kind == native.MarkKindMark && !h.isDeaf {
			h.news[key.Kind] <- markstore.Look{Key: key, Found: found}
		}
	}
	return nil
}

func (h *hub) put(at markstore.Look, data []byte, words string) (uint64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.values[at.Key].Revision != at.Revision {
		return 0, &markstore.Refused{Op: words, Err: markstore.ErrChanged}
	}
	h.writes = append(h.writes, words)
	h.revision++
	found := marks.Found{Data: data, Revision: h.revision}
	h.values[at.Key] = found
	if !h.isDeaf && at.Key.Kind != native.MarkKindComplete {
		h.news[at.Key.Kind] <- markstore.Look{Key: at.Key, Found: found}
	}
	return h.revision, nil
}

func (h *hub) Set(_ context.Context, store string, at markstore.Look, mark native.Mark) (uint64, error) {
	data, err := native.EncodeMark(mark)
	if err != nil {
		return 0, &markstore.Refused{Op: "set", Err: err}
	}
	return h.put(at, data, "mark of "+at.Key.Session+" in "+store)
}

func (h *hub) End(_ context.Context, at markstore.Look, reason string, when time.Time) (uint64, error) {
	mark, err := native.DecodeMark(at.Data)
	if err != nil {
		mark.ID = older
	}
	mark.State, mark.Reason, mark.At = native.MarkStateEnded, reason, when
	data, err := native.EncodeMark(mark)
	if err != nil {
		return 0, err
	}
	return h.put(at, data, "end of "+at.Key.Session+": "+reason)
}

func (h *hub) SetComplete(_ context.Context, store string, at markstore.Look) (uint64, error) {
	data, err := native.EncodeComplete(native.Complete{Store: store})
	if err != nil {
		return 0, err
	}
	return h.put(at, data, "complete in "+store)
}

// record is the program's record in memory, and its Records. busy is how many saves the program's own next writes
// of a row precede.
type record struct {
	h       *hub
	mu      sync.Mutex
	right   string
	title   string
	agents  map[string]marks.Agent
	version map[string]int
	whys    []string
	loadErr error
	busy    int
}

func (r *record) Sessions(context.Context) (sessions []string, _ error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, agent := range r.agents {
		if !agent.IsAtRest() {
			sessions = append(sessions, name)
		}
	}
	slices.Sort(sessions)
	return sessions, nil
}

func (r *record) Load(_ context.Context, session string) (markowner.Row, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loadErr != nil {
		return nil, false, r.loadErr
	}
	agent, isKnown := r.agents[session]
	return &row{r: r, session: session, agent: agent, version: r.version[session]}, isKnown, nil
}

func (r *record) RightIn(context.Context) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.right, nil
}

func (r *record) SetRightIn(_ context.Context, before, store string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.right != before {
		return markowner.ErrChanged
	}
	r.right = store
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	r.h.writes = append(r.h.writes, "record names "+store)
	return nil
}

func (r *record) get() marks.Agent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.agents[session]
}

func (r *record) changes(change func(marks.Agent) marks.Agent) marks.Agent {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.agents[session] = change(r.agents[session])
	r.version[session]++
	return r.agents[session]
}

type row struct {
	r       *record
	session string
	agent   marks.Agent
	version int
}

func (w *row) Agent() marks.Agent      { return w.agent }
func (w *row) Label() (string, string) { return "a machine", w.r.title }
func (w *row) Save(_ context.Context, agent marks.Agent, why string) error {
	w.r.mu.Lock()
	defer w.r.mu.Unlock()
	if w.r.busy > 0 {
		w.r.busy--
		w.r.version[w.session]++
	}
	if w.r.version[w.session] != w.version {
		return fmt.Errorf("save: %w", markowner.ErrChanged)
	}
	w.r.agents[w.session] = agent
	w.r.version[w.session]++
	if why != "" {
		w.r.whys = append(w.r.whys, why)
	}
	return nil
}

type rig struct {
	*testing.T
	*hub
	record     *record
	loop       *markowner.Loop
	passes     int
	failures   []error
	unreadable int
}

// begins runs test beside a loop that has made its first pass, in time that only passes while all of it waits.
func begins(t *testing.T, arrange func(*rig), test func(*rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := &hub{store: "one", values: map[native.MarkKeyName]marks.Found{}, next: map[native.MarkKeyName][]marks.Found{},
			news: map[string]chan markstore.Look{}}
		for _, kind := range []string{native.MarkKindMark, native.MarkKindMail, native.MarkKindRoles} {
			h.news[kind] = make(chan markstore.Look, 1000)
		}
		r := &rig{T: t, hub: h, record: &record{h: h, title: "a title", agents: map[string]marks.Agent{session: {}}, version: map[string]int{}}}
		r.loop = markowner.New(h, r.record, markowner.Options{
			Passed: func(err error) {
				r.passes++
				if err != nil {
					r.failures = append(r.failures, err)
				}
			},
			Failed:     func(err error) { r.failures = append(r.failures, err) },
			Unreadable: func(string) { r.unreadable++ },
		})
		if arrange != nil {
			arrange(r)
		}
		ctx, stop := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.loop.Run(ctx)
		}()
		synctest.Wait()
		test(r)
		stop()
		<-done
	})
}

func (r *rig) after(wait time.Duration) {
	time.Sleep(wait)
	synctest.Wait()
}

func (r *rig) mark() native.Mark {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	mark, err := native.DecodeMark(r.values[keyOf(native.MarkKindMark, session)].Data)
	require.NoError(r, err)
	return mark
}

func (r *rig) answers(kind string, answer native.Answer) {
	r.Helper()
	data, err := native.EncodeAnswer(answer)
	require.NoError(r, err)
	at, err := r.Look(r.Context(), kind, session)
	require.NoError(r, err)
	at.Found = r.values[at.Key]
	_, err = r.put(at, data, kind)
	require.NoError(r, err)
	synctest.Wait()
}

func (r *rig) loses(kind string) {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	delete(r.values, keyOf(kind, session))
}

func (r *rig) suspends() {
	r.Helper()
	require.Equal(r, marks.AgentSuspending, r.record.changes(marks.Agent.Suspend).State)
	require.NoError(r, r.loop.Look(r.Context(), session))
	synctest.Wait()
}

func (r *rig) freezes() {
	r.Helper()
	r.suspends()
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		r.answers(kind, native.Answer{ID: r.record.get().MarkID, State: native.AnswerStateNone})
	}
	require.Equal(r, marks.AgentSuspended, r.record.get().State)
}

func TestAnAgentSleepsUntilMailWaitsAndItsMarkEndsOnceItRuns(t *testing.T) {
	begins(t, func(r *rig) { r.record.title = "a\ntitle " + strings.Repeat("é", 200) }, func(r *rig) {
		began := time.Now()
		r.freezes()
		mark, agent := r.mark(), r.record.get()
		require.Equal(r, native.MarkStateStands, mark.State)
		require.Equal(r, agent.MarkID, mark.ID)
		require.True(r, mark.At.Equal(began.Truncate(time.Millisecond)))
		require.Equal(r, "a machine", mark.Host)
		require.Equal(r, "a title "+strings.Repeat("é", 124), mark.Title)

		r.after(10 * time.Minute)
		require.Equal(r, agent, r.record.get(), "the agent sleeps on")
		require.Equal(r, mark, r.mark())

		r.answers(native.MarkKindMail, native.Answer{ID: mark.ID, State: native.AnswerStateWaits, Since: time.Now()})
		require.Equal(r, marks.AgentStarting, r.record.get().State)
		require.Equal(r, []string{"mail: waits since " + time.Now().UTC().Format(time.RFC3339)}, r.record.whys)
		r.after(10 * time.Minute)
		require.Equal(r, native.MarkStateStands, r.mark().State, "the mark stands until the agent has reported back")

		r.record.changes(marks.Agent.ReportBack)
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, native.MarkEndResumed, r.mark().Reason)
		require.True(r, r.record.get().IsAtRest())
		require.Empty(r, r.failures)
	})
}

func TestAnAgentIsFrozenAtItsSecondAnswerThoughItsRowIsBusy(t *testing.T) {
	begins(t, nil, func(r *rig) {
		r.suspends()
		id := r.record.get().MarkID
		for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
			r.record.mu.Lock()
			r.record.busy = 2
			r.record.mu.Unlock()
			r.answers(kind, native.Answer{ID: id, State: native.AnswerStateNone})
		}
		require.Equal(r, marks.AgentSuspended, r.record.get().State, "without the next pass")
		require.Empty(r, r.failures)
	})
}

func TestTheProgramAndAPassAtOnceWriteOneMark(t *testing.T) {
	begins(t, nil, func(r *rig) {
		r.hub.mu.Lock()
		r.delay, r.isDeaf, r.writes = 10*time.Millisecond, true, nil
		r.hub.mu.Unlock()
		r.record.changes(marks.Agent.Suspend)
		time.Sleep(markowner.PassEvery)
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.after(time.Second)
		require.Equal(r, []string{"mark of a1 in one"}, r.writes)
		late, stop := context.WithTimeout(r.Context(), time.Millisecond)
		defer stop()
		go func() { _ = r.loop.Look(r.Context(), session) }()
		synctest.Wait()
		require.ErrorIs(r, r.loop.Look(late, session), context.DeadlineExceeded)
		r.after(time.Second)
	})
}

func TestAPassLeavesAMarkAloneThatIsJustWritten(t *testing.T) {
	begins(t, nil, func(r *rig) {
		r.after(markowner.PassEvery - time.Second)
		r.suspends()
		id := r.mark().ID
		r.hub.mu.Lock()
		r.next[keyOf(native.MarkKindMark, session)] = []marks.Found{{}}
		r.hub.mu.Unlock()
		r.after(2 * time.Second)
		require.Equal(r, 2, r.passes)
		require.Equal(r, id, r.mark().ID)
		require.Equal(r, id, r.record.get().MarkID)
		r.loses(native.MarkKindMark)
		r.after(markowner.PassEvery)
		require.NotEqual(r, id, r.mark().ID, "a mark that is lost later")
	})
}

func TestAnAnswerThatRefusesTheMarkLeavesTheAgentAtWork(t *testing.T) {
	begins(t, nil, func(r *rig) {
		r.suspends()
		r.answers(native.MarkKindMail, native.Answer{ID: r.mark().ID, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner})
		require.True(r, r.record.get().IsAtRest())
		require.Equal(r, native.MarkEndGaveUp, r.mark().Reason)
		require.Equal(r, []string{"mail: refused: not_owner"}, r.record.whys)
	})
}

func TestAnOwedEndIsMadeByTheNextPassWhateverTheReaderBrings(t *testing.T) {
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.suspends()
		require.Equal(r, native.MarkStateStands, r.mark().State)
		r.record.changes(marks.Agent.Start)
		r.after(markowner.PassEvery)
		require.Equal(r, native.MarkEndGaveUp, r.mark().Reason)
		require.True(r, r.record.get().IsAtRest())
	})
}

func TestAnOwedEndIsNotOverBecauseOneServerIsBehind(t *testing.T) {
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.suspends()
		key := keyOf(native.MarkKindMark, session)
		r.record.changes(marks.Agent.Start)
		r.next[key] = []marks.Found{{}}
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.False(r, r.record.get().IsAtRest())
		r.after(marks.SecondLookAfter + time.Second)
		require.Equal(r, native.MarkStateEnded, r.mark().State)
		require.True(r, r.record.get().IsAtRest())
	})
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.suspends()
		r.loses(native.MarkKindMark)
		r.record.changes(marks.Agent.Start)
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.after(marks.SecondLookAfter - time.Second)
		require.False(r, r.record.get().IsAtRest())
		r.after(2 * time.Second)
		require.True(r, r.record.get().IsAtRest(), "a mark that is gone is owed nothing")
	})
}

func TestAMissingAnswerStartsTheAgentOnlyAfterTheSecondLook(t *testing.T) {
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			r.next[keyOf(kind, session)] = []marks.Found{{}}
			r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
			require.Equal(r, marks.AgentSuspended, r.record.get().State, "one server was behind")
			require.Empty(r, r.next[keyOf(kind, session)])

			r.loses(kind)
			r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, []string{kind + ": missing"}, r.record.whys)
		})
	}
}

func TestInAnotherStoreEachMarkIsWrittenAnewBeforeComplete(t *testing.T) {
	for _, isEmpty := range []bool{true, false} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			before := r.mark()
			r.after(time.Minute)
			r.hub.mu.Lock()
			r.store, r.writes, r.restarts = "two", nil, 10*time.Second
			if isEmpty {
				delete(r.values, keyOf(native.MarkKindMark, session))
				delete(r.values, keyOf(native.MarkKindComplete, ""))
			}
			r.hub.mu.Unlock()
			r.after(markowner.PassEvery)
			require.Equal(r, []string{"mark of a1 in two", "complete in two", "record names two"}, r.writes)
			require.NotEqual(r, before.ID, r.mark().ID)
			require.Equal(r, before.At, r.mark().At, "the time of the suspend")
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, []string{"mark: lost, and written again"}, r.record.whys)
		})
	}
}

func TestInAnotherStoreCompleteWaitsForAMarkWhoseRowIsBusy(t *testing.T) {
	inOrder := []string{"mark of a1 in two", "complete in two", "record names two"}
	for busy, passes := range map[int]time.Duration{1: 1, 5: 2} {
		begins(t, nil, func(r *rig) {
			r.suspends()
			r.hub.mu.Lock()
			r.store, r.isDeaf, r.writes = "two", true, nil
			delete(r.values, keyOf(native.MarkKindMark, session))
			delete(r.values, keyOf(native.MarkKindComplete, ""))
			r.hub.mu.Unlock()
			r.record.mu.Lock()
			r.record.busy = busy
			r.record.mu.Unlock()
			r.after(passes * markowner.PassEvery)
			require.Equal(r, inOrder, r.writes)
			require.Equal(r, marks.AgentSuspending, r.record.get().State)
			require.Empty(r, r.failures)
		})
	}
}

func TestALostMarkOfAnAgentThatStillWorksIsWrittenAgainWithItsTime(t *testing.T) {
	begins(t, nil, func(r *rig) {
		r.suspends()
		r.answers(native.MarkKindMail, native.Answer{ID: r.mark().ID, State: native.AnswerStateNone})
		before := r.mark()
		r.loses(native.MarkKindMark)
		r.after(markowner.PassEvery)
		require.Equal(r, before.At, r.mark().At)
		require.NotEqual(r, before.ID, r.mark().ID)
		agent := r.record.get()
		require.Equal(r, marks.AgentSuspending, agent.State)
		require.Equal(r, r.mark().ID, agent.MarkID)
		require.Nil(r, agent.Mail.Data, "an answer to the lost mark")
	})
}

func TestNoMarkIsWrittenWhileTheRecordNamesAnotherStore(t *testing.T) {
	begins(t, nil, func(r *rig) {
		r.record.right = "former"
		r.suspends()
		require.Empty(r, r.record.get().MarkID)
		require.NotContains(r, r.writes, "mark of a1 in one")
		r.after(markowner.PassEvery)
		require.Equal(r, []string{"mark of a1 in one", "record names one"}, r.writes[len(r.writes)-2:])
	})
}

func TestAnAgentDoesNotSleepUnderAMarkThatNobodyCanRead(t *testing.T) {
	for _, isLost := range []bool{false, true} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			key := keyOf(native.MarkKindMark, session)
			r.hub.mu.Lock()
			r.isDeaf, r.next[key] = true, slices.Repeat([]marks.Found{{}}, 100)
			if isLost {
				r.store = "two"
			}
			r.hub.mu.Unlock()
			r.after(3 * markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, []string{"mark: missing, and the store refuses it"}, r.record.whys)
			require.Positive(r, r.unreadable)
			require.Equal(r, r.store, r.record.right, "the other agents of the owner go on")
		})
	}
}

func TestAMarkOfNoAgentIsEndedUnlessTheRecordCannotBeRead(t *testing.T) {
	stranger := func(r *rig) {
		data, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "h", Title: "t"})
		require.NoError(r, err)
		r.values[keyOf(native.MarkKindMark, session)] = marks.Found{Data: data, Revision: 1}
		r.record.agents = map[string]marks.Agent{}
	}
	begins(t, stranger, func(r *rig) { require.Equal(r, native.MarkEndDeleted, r.mark().Reason) })
	begins(t, func(r *rig) {
		stranger(r)
		r.record.loadErr = errDown
	}, func(r *rig) {
		require.Equal(r, native.MarkStateStands, r.mark().State)
		require.NotEmpty(r, r.failures)
	})
}

func TestTwoProcessesOfAnOwnerDoNotFailBecauseOfEachOther(t *testing.T) {
	begins(t, nil, func(r *rig) {
		other := markowner.New(r.hub, r.record, markowner.Options{
			Passed: func(err error) { require.NoError(r, err) }, Failed: func(err error) { require.NoError(r, err) }})
		ctx, stop := context.WithCancel(r.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			other.Run(ctx)
		}()
		synctest.Wait()
		for range 20 {
			r.freezes()
			agent := r.record.get()
			r.after(2 * markowner.PassEvery)
			require.Equal(r, agent, r.record.get())
			r.record.changes(marks.Agent.Start)
			r.record.changes(marks.Agent.ReportBack)
			r.after(markowner.PassEvery)
			require.True(r, r.record.get().IsAtRest())
		}
		stop()
		<-done
		require.Empty(r, r.failures)
	})
}

func TestAPassSaysWhatFailedInIt(t *testing.T) {
	begins(t, nil, func(r *rig) {
		r.freezes()
		require.Equal(r, 1, r.passes)
		r.hub.mu.Lock()
		r.isDown = true
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, 2, r.passes)
		require.ErrorIs(r, errors.Join(r.failures...), errDown)
		require.Equal(r, marks.AgentSuspended, r.record.get().State, "a look that nobody answers says nothing")
	})
}

// asleep gives the record count agents that sleep, named b0, b1 and so on, with their marks and answers.
func (r *rig) asleep(count int) {
	r.Helper()
	r.freezes()
	one := r.record.get()
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	r.record.mu.Lock()
	defer r.record.mu.Unlock()
	for i := range count {
		name := fmt.Sprintf("b%d", i)
		r.record.agents[name] = one
		for _, kind := range []string{native.MarkKindMark, native.MarkKindMail, native.MarkKindRoles} {
			r.values[keyOf(kind, name)] = r.values[keyOf(kind, session)]
		}
	}
}

func TestAStoreThatIsSilentHoldsNoWakeBack(t *testing.T) {
	begins(t, nil, func(r *rig) {
		r.asleep(100)
		r.hub.mu.Lock()
		r.silent = func(key native.MarkKeyName) bool { return key.Kind == native.MarkKindRoles }
		r.hub.mu.Unlock()
		passes := r.passes
		r.after(markowner.PassEvery)
		waits, err := native.EncodeAnswer(native.Answer{ID: r.mark().ID, State: native.AnswerStateWaits, Since: time.Now()})
		require.NoError(r, err)
		for i := range 10 {
			key := keyOf(native.MarkKindMail, fmt.Sprintf("b%d", i))
			_, err := r.put(markstore.Look{Key: key, Found: r.values[key]}, waits, "mail")
			require.NoError(r, err)
		}
		r.after(2*bus.RequestTimeout + time.Second)
		r.record.mu.Lock()
		for i := range 10 {
			require.Equal(r, marks.AgentStarting, r.record.agents[fmt.Sprintf("b%d", i)].State)
		}
		r.record.mu.Unlock()
		r.after(2 * markowner.PassEvery)
		require.GreaterOrEqual(r, r.passes, passes+3)
	})
}

func TestAKeyThatIsSilentHoldsNoOtherLookBack(t *testing.T) {
	begins(t, nil, func(r *rig) {
		r.asleep(3)
		r.hub.mu.Lock()
		r.silent = func(key native.MarkKeyName) bool { return key == keyOf(native.MarkKindRoles, session) }
		delete(r.values, keyOf(native.MarkKindRoles, "b2"))
		r.hub.mu.Unlock()
		r.after(2 * markowner.PassEvery)
		r.record.mu.Lock()
		defer r.record.mu.Unlock()
		require.Equal(r, marks.AgentStarting, r.record.agents["b2"].State)
	})
}

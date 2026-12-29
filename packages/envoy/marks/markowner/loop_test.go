package markowner_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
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

var (
	errDown   = errors.New("nobody answers")
	errFull   = errors.New("the store has no room")
	errRights = errors.New("the owner may not write this key")
)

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
	isMute   bool
	isFull   bool
	// forbidden is the session whose mark the owner may not write.
	forbidden string
	delay     time.Duration
	// slow is how much longer than delay a look takes.
	slow     time.Duration
	restarts time.Duration
	writes   []string
	looked   map[native.MarkKeyName]int

	began    time.Time
	acts     map[string]int
	overlaps int
	// overtakes is what another process does right before this one writes a mark.
	overtakes func(store string, at markstore.Look, mark native.Mark)
}

// act is one call of a loop on a session in its turn: a load or a save of its row, or a write of its mark.
func (h *hub) act(session string) (end func()) {
	h.mu.Lock()
	h.acts[session]++
	if h.acts[session] > 1 {
		h.overlaps++
	}
	delay := h.delay
	h.mu.Unlock()
	time.Sleep(delay)
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.acts[session]--
	}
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
	h.began = time.Now()
	return h.store, nil
}

func (h *hub) waitsInVain(ctx context.Context) error {
	select {
	case <-time.After(bus.RequestTimeout):
	case <-ctx.Done():
	}
	return &markstore.Outage{Op: "ask", Err: errDown}
}

func (h *hub) Look(ctx context.Context, kind, session string) (markstore.Look, error) {
	key := keyOf(kind, session)
	h.mu.Lock()
	h.looked[key]++
	delay, isSilent := h.delay+h.slow, h.silent != nil && h.silent(key)
	h.mu.Unlock()
	if isSilent {
		return markstore.Look{}, h.waitsInVain(ctx)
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

// finds has the next looks at key find these in place of its value.
func (h *hub) finds(key native.MarkKeyName, next ...marks.Found) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.next[key] = next
}

func (h *hub) wrote() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.writes)
}

func (h *hub) Changes(ctx context.Context, kind string, wait time.Duration) ([]markstore.Look, error) {
	select {
	case look := <-h.news[kind]:
		looks := []markstore.Look{look}
		for len(looks) < 257 && len(h.news[kind]) > 0 {
			looks = append(looks, <-h.news[kind])
		}
		return looks, nil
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

func (h *hub) Set(ctx context.Context, store string, at markstore.Look, mark native.Mark) (uint64, error) {
	defer h.act(at.Key.Session)()
	h.mu.Lock()
	isMute, overtakes, forbidden := h.isMute, h.overtakes, h.forbidden
	h.mu.Unlock()
	if isMute {
		return 0, h.waitsInVain(ctx)
	}
	if at.Key.Session == forbidden {
		return 0, &markstore.Refused{Op: "set", Err: errRights}
	}
	if overtakes != nil {
		overtakes(store, at, mark)
	}
	data, err := native.EncodeMark(mark)
	if err != nil {
		return 0, &markstore.Refused{Op: "set", Err: err}
	}
	return h.put(at, data, "mark of "+at.Key.Session+" in "+store)
}

func (h *hub) End(ctx context.Context, at markstore.Look, reason string, when time.Time) (uint64, error) {
	defer h.act(at.Key.Session)()
	h.mu.Lock()
	isMute, isFull := h.isMute, h.isFull
	h.mu.Unlock()
	if isMute {
		return 0, h.waitsInVain(ctx)
	}
	if isFull {
		return 0, &markstore.Outage{Op: "end", Err: errFull}
	}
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
// of a row precede. hangs says which calls get no answer, as from a database whose server is gone.
type record struct {
	h       *hub
	mu      sync.Mutex
	title   string
	agents  map[string]marks.Agent
	version map[string]int
	whys    []string
	loadErr error
	badRow  string
	busy    int
	hangs   func(call, session string) bool
	// unanswered is how many of the next saves land without an answer.
	unanswered int
	// slow is how long a load takes.
	slow time.Duration
	// lateConflict has a call that hangs answer with a conflict once its context has ended.
	lateConflict bool
}

func (r *record) waits(ctx context.Context, call, session string) error {
	r.mu.Lock()
	isHanging, isConflict := r.hangs != nil && r.hangs(call, session), r.lateConflict
	r.mu.Unlock()
	if isHanging {
		<-ctx.Done()
	}
	if isHanging && isConflict {
		return markowner.ErrChanged
	}
	return ctx.Err()
}

func (r *record) hang(which func(call, session string) bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hangs = which
}

func (r *record) Sessions(ctx context.Context) (sessions []string, _ error) {
	if err := r.waits(ctx, "sessions", ""); err != nil {
		return nil, err
	}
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

func (r *record) Load(ctx context.Context, session string) (markowner.Row, bool, error) {
	if err := r.waits(ctx, "load", session); err != nil {
		return nil, false, err
	}
	r.mu.Lock()
	slow := r.slow
	r.mu.Unlock()
	time.Sleep(slow)
	defer r.h.act(session)()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loadErr != nil && (r.badRow == "" || r.badRow == session) {
		return nil, false, r.loadErr
	}
	agent, isKnown := r.agents[session]
	return &row{r: r, session: session, agent: agent, version: r.version[session]}, isKnown, nil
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
func (w *row) Save(ctx context.Context, agent marks.Agent, why string) error {
	if err := w.r.waits(ctx, "save", w.session); err != nil {
		return err
	}
	defer w.r.h.act(w.session)()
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
	if w.r.unanswered == 0 {
		return nil
	}
	w.r.unanswered--
	w.r.mu.Unlock()
	defer w.r.mu.Lock()
	<-ctx.Done()
	return ctx.Err()
}

type rig struct {
	*testing.T
	*hub
	record     *record
	loop       *markowner.Loop
	passes     int
	took       time.Duration
	failures   []error
	unreadable int
}

// begins runs test beside a loop that has made its first pass, in time that only passes while all of it waits.
func begins(t *testing.T, arrange func(*rig), test func(*rig)) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := &hub{store: "one", values: map[native.MarkKeyName]marks.Found{}, next: map[native.MarkKeyName][]marks.Found{},
			news: map[string]chan markstore.Look{}, looked: map[native.MarkKeyName]int{}, acts: map[string]int{}}
		for _, kind := range []string{native.MarkKindMark, native.MarkKindMail, native.MarkKindRoles} {
			h.news[kind] = make(chan markstore.Look, 10_000)
		}
		r := &rig{T: t, hub: h, record: &record{h: h, title: "a title", agents: map[string]marks.Agent{session: {}}, version: map[string]int{}}}
		r.loop = markowner.New(h, r.record, markowner.Options{
			Passed: func(err error) {
				r.passes++
				h.mu.Lock()
				r.took = time.Since(h.began)
				h.mu.Unlock()
				if err != nil {
					r.fails(err)
				}
			},
			Failed:     func(err error) { r.fails(err) },
			Unreadable: func(string) { r.mu.Lock(); defer r.mu.Unlock(); r.unreadable++ },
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

func (r *rig) fails(err error) {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	r.failures = append(r.failures, err)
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
	r.puts(keyOf(kind, session), data)
	synctest.Wait()
}

func (r *rig) puts(key native.MarkKeyName, data []byte) {
	r.Helper()
	r.hub.mu.Lock()
	at := markstore.Look{Key: key, Found: r.values[key]}
	r.hub.mu.Unlock()
	_, err := r.put(at, data, key.Kind)
	require.NoError(r, err)
}

func (r *rig) wakes(sessions ...string) {
	r.Helper()
	waits, err := native.EncodeAnswer(native.Answer{ID: r.record.get().MarkID, State: native.AnswerStateWaits, Since: time.Now()})
	require.NoError(r, err)
	for _, name := range sessions {
		r.puts(keyOf(native.MarkKindMail, name), waits)
	}
}

func (r *rig) stateOf(name string) marks.AgentState {
	r.record.mu.Lock()
	defer r.record.mu.Unlock()
	return r.record.agents[name].State
}

func (r *rig) isComplete() bool {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	return marks.IsCompleteIn(r.store, r.values[keyOf(native.MarkKindComplete, "")].Data)
}

// losesTheStore puts an empty store of marks with another identity in the place of the present one.
func (r *rig) losesTheStore() {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	r.store, r.writes = "two", nil
	for key := range r.values {
		if key.Kind == native.MarkKindMark || key.Kind == native.MarkKindComplete {
			delete(r.values, key)
		}
	}
}

// beside runs another process of the owner beside test.
func (r *rig) beside(keys markowner.Keys, records markowner.Records, options markowner.Options, test func()) {
	r.Helper()
	ctx, stop := context.WithCancel(r.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		markowner.New(keys, records, options).Run(ctx)
	}()
	synctest.Wait()
	test()
	stop()
	<-done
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.hub.mu.Lock()
		r.delay, r.isDeaf, r.writes = 10*time.Millisecond, true, nil
		r.hub.mu.Unlock()
		r.record.changes(marks.Agent.Suspend)
		time.Sleep(markowner.PassEvery)
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.after(time.Second)
		require.Equal(r, []string{"mark of a1 in one"}, r.wrote())
		r.hub.mu.Lock()
		r.delay = time.Second
		r.hub.mu.Unlock()
		go func() { _ = r.loop.Look(r.Context(), session) }()
		time.Sleep(r.delay / 2)
		ends, stop := context.WithTimeout(r.Context(), r.delay/2)
		defer stop()
		began := time.Now()
		err := r.loop.Look(ends, session)
		require.Equal(r, r.delay, time.Since(began), "it ends with its look, while another part has the turn")
		r.after(3 * time.Second)
		require.ErrorIs(r, err, context.DeadlineExceeded)
	})
}

func TestAPassLeavesAMarkAloneThatIsJustWritten(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.suspends()
		r.answers(native.MarkKindMail, native.Answer{ID: r.mark().ID, State: native.AnswerStateRefused, Reason: native.AnswerRefusalNotOwner})
		require.True(r, r.record.get().IsAtRest())
		require.Equal(r, native.MarkEndGaveUp, r.mark().Reason)
		require.Equal(r, []string{"mail: refused: not_owner"}, r.record.whys)
	})
}

func TestAnOwedEndIsMadeByTheNextPassWhateverTheReaderBrings(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.suspends()
		key := keyOf(native.MarkKindMark, session)
		r.record.changes(marks.Agent.Start)
		r.finds(key, marks.Found{})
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
	t.Parallel()
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		begins(t, nil, func(r *rig) {
			r.freezes()
			r.finds(keyOf(kind, session), marks.Found{})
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
	t.Parallel()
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
			require.Equal(r, []string{"mark of a1 in two", "complete in two"}, r.wrote())
			require.NotEqual(r, before.ID, r.mark().ID)
			require.Equal(r, before.At, r.mark().At, "the time of the suspend")
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, []string{"mark: lost, and written again"}, r.record.whys)
		})
	}
}

func TestInAnotherStoreCompleteWaitsForAMarkWhoseRowIsBusy(t *testing.T) {
	t.Parallel()
	inOrder := []string{"mark of a1 in two", "complete in two"}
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
			require.Equal(r, inOrder, r.wrote())
			require.Equal(r, marks.AgentSuspending, r.record.get().State)
			if passes == 1 {
				require.Empty(r, r.failures)
			} else {
				require.ErrorContains(r, errors.Join(r.failures...), "the mark of a1 was set in another store", "why complete is missing")
			}
		})
	}
}

func TestALostMarkOfAnAgentThatStillWorksIsWrittenAgainWithItsTime(t *testing.T) {
	t.Parallel()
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

func TestAgentsSleepOnBesideARowThatCannotBeRead(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(2)
		r.losesTheStore()
		r.record.mu.Lock()
		r.record.badRow, r.record.loadErr = "b0", errors.New("the row cannot be decoded")
		r.record.mu.Unlock()
		r.after(markowner.PassEvery)
		require.ElementsMatch(r, []string{"mark of a1 in two", "mark of b1 in two"}, r.wrote())
		r.record.changes(marks.Agent.ReportBack)
		r.after(markowner.PassEvery)
		r.freezes()
		slept, count := r.record.get(), len(r.wrote())
		r.after(10 * markowner.PassEvery)
		require.Equal(r, slept, r.record.get())
		require.Len(r, r.wrote(), count)
		require.False(r, r.isComplete())
	})
}

func TestCompleteNamesNoStoreThatIsYoungerThanTheRecordsThatWereRead(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.losesTheStore()
		inside := &interrupted{hub: r.hub, record: r.record, interrupt: func() {
			r.record.mu.Lock()
			r.record.agents[session] = marks.Agent{State: marks.AgentSuspended, MarkID: older, MarkStore: "two"}
			r.record.mu.Unlock()
			r.hub.mu.Lock()
			r.store = "three"
			r.hub.mu.Unlock()
		}}
		r.beside(r.hub, inside, markowner.Options{}, func() {
			require.Equal(r, "three", r.store)
			require.False(r, r.isComplete(), "a1 sleeps without a mark in this store")
		})
	})
}

func TestTheNumberOfALostStoreHidesNoMissingMark(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.after(markowner.PassEvery - time.Second)
		r.suspends()
		r.losesTheStore()
		r.hub.mu.Lock()
		r.revision = 0
		r.hub.mu.Unlock()
		r.after(2 * time.Second)
		require.Equal(r, []string{"mark of a1 in two", "complete in two"}, r.wrote())
	})
}

func TestAnOlderEndThatTheServersBringBackIsReplacedInTheNextPass(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.record.changes(func(a marks.Agent) marks.Agent { return a.Start().ReportBack() })
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, native.MarkStateEnded, r.mark().State)
		ended := r.values[keyOf(native.MarkKindMark, session)]
		r.freezes()
		r.hub.mu.Lock()
		require.Less(r, ended.Revision, r.values[keyOf(native.MarkKindMark, session)].Revision)
		r.values[keyOf(native.MarkKindMark, session)] = ended
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, native.MarkStateStands, r.mark().State)
		require.Equal(r, r.mark().ID, r.record.get().MarkID)
	})
}

func TestAMarkThatIsLostAfterARefusalStandsAgainBeforeItsAgentStarts(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.hub.mu.Lock()
		r.isDeaf, r.next[keyOf(native.MarkKindMark, session)] = true, []marks.Found{{}}
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentSuspended, r.record.get().State, "the store refused a mark over one that stands")
		r.loses(native.MarkKindMark)
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.record.get().State)
		require.Equal(r, []string{"mark: lost, and written again"}, r.record.whys)
		require.Zero(r, r.unreadable, "it was lost, and the store took the next one")
		require.Equal(r, native.MarkStateStands, r.mark().State)
		require.Equal(r, r.record.get().MarkID, r.mark().ID)
	})
}

func TestAnAgentDoesNotSleepUnderAMarkThatNobodyCanRead(t *testing.T) {
	t.Parallel()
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
			r.after(2 * markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.Equal(r, []string{"mark: missing, and the store refuses it"}, r.record.whys)
			require.Positive(r, r.unreadable)
			require.True(r, r.isComplete(), "the other agents of the owner go on")
		})
	}
}

func TestAMarkThatNobodyCanReadHoldsNothingBackForGoodHoweverOftenItIsLookedAt(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.finds(keyOf(native.MarkKindMark, session), slices.Repeat([]marks.Found{{}}, 100)...)
		for range 3 {
			require.NoError(r, r.loop.Look(r.Context(), session))
			require.Equal(r, marks.AgentSuspended, r.record.get().State)
			r.after(marks.SecondLookAfter/2 - time.Second/2)
		}
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.Equal(r, marks.AgentStarting, r.record.get().State)
	})
}

func TestAStartingAgentWhoseMarkNobodyCanReadHoldsNoCompleteBack(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.record.changes(marks.Agent.Start)
		r.finds(keyOf(native.MarkKindMark, session), slices.Repeat([]marks.Found{{}}, 100)...)
		r.hub.mu.Lock()
		r.store = "two"
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.False(r, r.isComplete(), "one refusal can come from a look at a server that is behind")
		require.ErrorContains(r, errors.Join(r.failures...), "complete cannot name the store two yet: the mark of a1 was set in another store")
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.record.get().State)
		require.True(r, r.isComplete())
		require.Len(r, r.failures, 1)
	})
}

func TestCompleteWaitsForAMarkThatTheOwnerMayNotWrite(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(2)
		r.losesTheStore()
		r.hub.mu.Lock()
		r.forbidden = "b0"
		r.hub.mu.Unlock()
		r.after(3 * markowner.PassEvery)
		require.Equal(r, marks.AgentSuspended, r.stateOf("b0"))
		require.False(r, r.isComplete(), "a missing mark would count as absent, and b0 would lose its roles")
		require.ErrorIs(r, errors.Join(r.failures...), errRights)
		require.Equal(r, marks.AgentStarting, r.stateOf("b1"))
		r.wakes("b0")
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.stateOf("b0"), "fan-out's answer to a missing mark wakes it")
		require.False(r, r.isComplete(), "it has not reported back")
		r.hub.mu.Lock()
		r.forbidden = ""
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, []string{"mail", "mark of b0 in two", "complete in two"}, r.wrote()[2:])
		require.Equal(r, marks.AgentStarting, r.stateOf("b0"))
	})
}

func TestOneServerThatIsBehindStartsNoAgentHoweverOftenItIsAsked(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.record.get()
		r.hub.mu.Lock()
		delete(r.values, keyOf(native.MarkKindComplete, ""))
		r.hub.mu.Unlock()
		r.finds(keyOf(native.MarkKindMark, session), slices.Repeat([]marks.Found{{}}, 3)...)
		r.after(markowner.PassEvery)
		require.Equal(r, slept, r.record.get(), "its mark stands, and nothing waits")
		require.Empty(r, r.next[keyOf(native.MarkKindMark, session)])
		require.True(r, r.isComplete())
		for range 3 {
			r.after(markowner.PassEvery)
			r.finds(keyOf(native.MarkKindMark, session), marks.Found{})
			r.after(markowner.PassEvery)
			require.Equal(r, slept, r.record.get(), "a pass that found the mark lies between")
		}
	})
}

func TestTwoLooksThatBeginTogetherAreOneHoweverFarApartTheirActsAre(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		slept := r.record.get()
		r.finds(keyOf(native.MarkKindMark, session), marks.Found{}, marks.Found{})
		r.record.mu.Lock()
		r.record.slow = 3 * time.Second
		r.record.mu.Unlock()
		looks := func(takes time.Duration) {
			r.hub.mu.Lock()
			r.slow = takes
			r.hub.mu.Unlock()
			go func() { _ = r.loop.Look(r.Context(), session) }()
			synctest.Wait()
		}
		looks(0)
		looks(bus.RequestTimeout - time.Second)
		r.after(bus.RequestTimeout + r.record.slow)
		require.Empty(r, r.next[keyOf(native.MarkKindMark, session)])
		require.Equal(r, slept, r.record.get(), "its mark stands: the store refused the first write 3 seconds after both looks began")
	})
}

func TestAMarkThatIsLostRightAfterItWasWrittenStandsAgainAfterTheNextPass(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.after(markowner.PassEvery - time.Second)
		r.hub.mu.Lock()
		r.isDeaf = false
		r.hub.mu.Unlock()
		r.freezes()
		lost := r.mark()
		r.loses(native.MarkKindMark)
		r.after(2 * time.Second)
		require.Equal(r, 2, r.passes)
		require.NotEqual(r, lost.ID, r.mark().ID)
		require.Equal(r, []string{"mark: lost, and written again"}, r.record.whys)
	})
}

func TestARowThatNeverAnswersHoldsNoOtherWakeBack(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"load", "save"} {
		begins(t, nil, func(r *rig) {
			r.asleep(60)
			r.record.hang(func(which, name string) bool { return which == call && name == "b0" })
			passes := r.passes
			r.wakes("b0", "b1")
			r.after(time.Second)
			require.Equal(r, marks.AgentStarting, r.stateOf("b1"), call)
			r.wakes("b2")
			r.after(5 * time.Second)
			require.Equal(r, marks.AgentStarting, r.stateOf("b2"), "a wake that comes in a later batch, beside a "+call)
			r.after(5 * markowner.PassEvery / 2)
			require.Equal(r, passes+2, r.passes, call)
			require.LessOrEqual(r, r.took, markowner.PassEvery/2, call)
			require.ErrorIs(r, errors.Join(r.failures...), context.DeadlineExceeded, call)
			r.record.hang(nil)
			r.after(markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.stateOf("b0"), call)
		})
	}
}

func TestAfterARecordThatWasSilentTheNextPassIsWhole(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"sessions", "load"} {
		for _, isLost := range []bool{false, true} {
			begins(t, nil, func(r *rig) {
				r.asleep(900)
				if isLost {
					r.losesTheStore()
				}
				r.hub.mu.Lock()
				r.isDeaf = true
				r.hub.mu.Unlock()
				r.record.hang(func(which, _ string) bool { return which == call })
				passes := r.passes
				for i := range 900 {
					r.wakes(fmt.Sprintf("b%d", i))
				}
				r.after(markowner.PassEvery + time.Minute)
				require.Greater(r, r.passes, passes, "a pass that nobody answers ends")
				require.ErrorIs(r, errors.Join(r.failures...), context.DeadlineExceeded)
				require.Equal(r, isLost, !r.isComplete())
				r.record.hang(nil)
				r.after(markowner.PassEvery)
				for i := range 900 {
					require.Equal(r, marks.AgentStarting, r.stateOf(fmt.Sprintf("b%d", i)))
				}
				require.True(r, r.isComplete())
			})
		}
	}
}

func TestAConflictThatComesAfterTheDeadlineIsNoAnswer(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.wakes(session)
		loads := 0
		r.record.hang(func(which, _ string) bool {
			if which == "load" {
				loads++
			}
			return which == "save"
		})
		r.record.mu.Lock()
		r.record.lateConflict = true
		r.record.mu.Unlock()
		r.after(markowner.PassEvery + 20*time.Second)
		r.record.mu.Lock()
		defer r.record.mu.Unlock()
		require.Equal(r, 3, loads, "one for each key, and none for a save that may have landed")
		require.ErrorIs(r, errors.Join(r.failures...), context.DeadlineExceeded)
	})
}

func TestASaveThatLandsWithoutAnAnswerIsFoundInTheRow(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		loses := func() {
			r.record.mu.Lock()
			defer r.record.mu.Unlock()
			r.record.unanswered = 1
		}
		r.hub.mu.Lock()
		r.writes = nil
		r.hub.mu.Unlock()
		loses()
		r.record.changes(marks.Agent.Suspend)
		within, stop := context.WithTimeout(r.Context(), markowner.PassEvery/2)
		defer stop()
		require.ErrorIs(r, r.loop.Look(within, session), context.DeadlineExceeded)
		require.NoError(r, within.Err(), "the loop has a deadline of its own")
		require.NotEmpty(r, r.record.get().MarkID)
		require.Empty(r, r.wrote(), "no mark is written on a save that may not stand")
		r.after(markowner.PassEvery)
		require.Equal(r, r.record.get().MarkID, r.mark().ID)

		r.answers(native.MarkKindMail, native.Answer{ID: r.mark().ID, State: native.AnswerStateNone})
		r.answers(native.MarkKindRoles, native.Answer{ID: r.mark().ID, State: native.AnswerStateNone})
		r.after(markowner.PassEvery)
		slept := r.record.get()
		require.Equal(r, marks.AgentSuspended, slept.State)

		loses()
		r.wakes(session)
		r.after(3 * markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.record.get().State)
		require.Equal(r, slept.MarkID, r.mark().ID)
		require.Len(r, r.record.whys, 1, "it is started once")
	})
}

func TestASecondLookNeverTakesAFirstOneThatIsYoung(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(2*32 - 1)
		sessions, err := r.record.Sessions(r.Context())
		require.NoError(r, err)
		for _, name := range sessions {
			r.finds(keyOf(native.MarkKindMail, name), marks.Found{})
		}
		r.hub.mu.Lock()
		clear(r.looked)
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		r.hub.mu.Lock()
		r.slow = 4 * time.Second
		r.hub.mu.Unlock()
		r.after(marks.SecondLookAfter + time.Second)
		var waiting []string
		r.hub.mu.Lock()
		for _, name := range sessions {
			if key := keyOf(native.MarkKindMail, name); r.looked[key] == 1 {
				waiting = append(waiting, name)
				r.next[key] = []marks.Found{{}}
				r.news[native.MarkKindMail] <- markstore.Look{Key: key, Found: r.values[key]}
			}
		}
		r.hub.mu.Unlock()
		require.Len(r, waiting, 32, "the others are looked at again already")
		r.after(0)
		for _, name := range waiting {
			r.news[native.MarkKindMail] <- markstore.Look{Key: keyOf(native.MarkKindMail, name)}
		}
		r.after(2 * r.slow)
		for _, name := range waiting {
			require.Equal(r, marks.AgentSuspended, r.stateOf(name), "the second look began 3 seconds after the first")
			r.finds(keyOf(native.MarkKindMail, name))
		}
		r.after(markowner.PassEvery)
		for _, name := range sessions {
			require.Equal(r, marks.AgentSuspended, r.stateOf(name))
		}
	})
}

func TestAMarkOfNoAgentIsEndedUnlessTheRecordCannotBeRead(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	begins(t, nil, func(r *rig) {
		others := markowner.Options{Passed: func(err error) { require.NoError(r, err) }, Failed: func(err error) { require.NoError(r, err) }}
		r.beside(r.hub, r.record, others, func() {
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
			r.freezes()
			r.losesTheStore()
			r.after(markowner.PassEvery)
			require.Equal(r, marks.AgentStarting, r.record.get().State)
			require.True(r, r.isComplete())
		})
		require.Empty(r, r.failures)
	})
}

func TestAPassThatAnotherProcessOvertakesHasNotFailed(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.losesTheStore()
		times := 0
		r.hub.mu.Lock()
		r.overtakes = func(store string, at markstore.Look, mark native.Mark) {
			times++
			mark.ID = fmt.Sprintf("%032d", times)
			data, err := native.EncodeMark(mark)
			require.NoError(r, err)
			_, err = r.put(at, data, "another mark")
			require.NoError(r, err)
			if times == 3 {
				r.record.changes(func(agent marks.Agent) marks.Agent {
					agent.MarkID, agent.MarkStore = mark.ID, store
					return agent.Start()
				})
			}
		}
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, []string{"another mark", "another mark", "another mark", "complete in two"}, r.wrote())
		require.Empty(r, r.failures)
	})
}

func TestAnEndThatTheStoreHasNoRoomForIsReportedAndStaysOwed(t *testing.T) {
	t.Parallel()
	for _, isLost := range []bool{false, true} {
		begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
			r.freezesByLooks()
			r.hub.mu.Lock()
			stands := r.values[keyOf(native.MarkKindMark, session)]
			r.isFull = true
			r.hub.mu.Unlock()
			if isLost {
				r.losesTheStore()
				r.hub.mu.Lock()
				r.values[keyOf(native.MarkKindMark, session)] = stands
				r.hub.mu.Unlock()
			}
			r.record.changes(marks.Agent.Start)
			r.record.changes(marks.Agent.ReportBack)
			r.after(markowner.PassEvery)
			require.ErrorIs(r, errors.Join(r.failures...), errFull)
			require.False(r, r.record.get().IsAtRest())
			r.hub.mu.Lock()
			r.isFull = false
			r.hub.mu.Unlock()
			r.after(markowner.PassEvery)
			require.True(r, r.record.get().IsAtRest())
		})
	}
}

func TestAPassSaysWhatFailedInIt(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(100)
		r.hub.mu.Lock()
		r.silent = func(key native.MarkKeyName) bool { return key.Kind == native.MarkKindRoles }
		r.hub.mu.Unlock()
		passes := r.passes
		r.after(markowner.PassEvery)
		for i := range 100 {
			r.wakes(fmt.Sprintf("b%d", i))
		}
		r.after(2 * time.Second)
		for i := range 100 {
			require.Equal(r, marks.AgentStarting, r.stateOf(fmt.Sprintf("b%d", i)))
		}
		r.after(2*bus.RequestTimeout - time.Second)
		require.Equal(r, passes+1, r.passes, "the looks that nobody answers take 20 seconds of a pass at most")
	})
}

func TestAStoreThatAnswersLooksAloneHoldsNoWakeBack(t *testing.T) {
	t.Parallel()
	for _, isAnotherStore := range []bool{false, true} {
		begins(t, nil, func(r *rig) {
			r.asleep(300)
			if isAnotherStore {
				r.losesTheStore()
			}
			r.hub.mu.Lock()
			r.isDeaf, r.isMute = true, true
			maps.DeleteFunc(r.values, func(key native.MarkKeyName, _ marks.Found) bool { return key.Kind == native.MarkKindMark })
			r.hub.mu.Unlock()
			r.wakes("b200")
			r.after(markowner.PassEvery + 2*bus.RequestTimeout + time.Second)
			require.Equal(r, marks.AgentStarting, r.stateOf("b200"), "the writes that nobody answers take 20 seconds of a pass at most")
		})
	}
}

func TestTheEndOfASuspendThatWasGivenUpHoldsNoWakeBack(t *testing.T) {
	t.Parallel()
	for _, isMute := range []bool{false, true} {
		begins(t, nil, func(r *rig) {
			r.asleep(1)
			r.record.mu.Lock()
			r.record.agents["c0"] = marks.Agent{State: marks.AgentSuspending, MarkID: older, MarkStore: "one", SuspendedAt: time.Now()}
			r.record.mu.Unlock()
			mark, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now()})
			require.NoError(r, err)
			r.hub.mu.Lock()
			r.isMute = isMute
			r.silent = func(key native.MarkKeyName) bool { return !isMute && key.Kind == native.MarkKindMark }
			r.values[keyOf(native.MarkKindMark, "c0")] = marks.Found{Data: mark, Revision: 1}
			r.hub.mu.Unlock()
			refused, err := native.EncodeAnswer(native.Answer{ID: older, State: native.AnswerStateRefused, Reason: "not_owner"})
			require.NoError(r, err)
			r.puts(keyOf(native.MarkKindMail, "c0"), refused)
			r.after(0)
			require.Equal(r, marks.AgentRunning, r.stateOf("c0"))
			r.wakes("b0")
			r.after(2 * time.Second)
			require.Equal(r, marks.AgentStarting, r.stateOf("b0"))
		})
	}
}

func TestKeysThatAreSilentHereAndThereLeaveNoOtherOut(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(200)
		sessions, err := r.record.Sessions(r.Context())
		require.NoError(r, err)
		one, other := keyOf(native.MarkKindRoles, sessions[0]), keyOf(native.MarkKindRoles, sessions[40])
		r.hub.mu.Lock()
		r.delay = 4 * time.Second
		r.silent = func(key native.MarkKeyName) bool { return key == one || key == other }
		clear(r.looked)
		r.hub.mu.Unlock()
		passes := r.passes
		r.after(7 * markowner.PassEvery)
		require.Equal(r, passes+1, r.passes)
		r.hub.mu.Lock()
		defer r.hub.mu.Unlock()
		for _, name := range sessions {
			require.Positive(r, r.looked[keyOf(native.MarkKindRoles, name)], name)
		}
	})
}

func TestAPassOverManySessionsWorksOnThemSideBySide(t *testing.T) {
	t.Parallel()
	const count = 900
	begins(t, nil, func(r *rig) {
		r.asleep(count - 1)
		r.hub.mu.Lock()
		stands := r.values[keyOf(native.MarkKindMark, session)]
		r.values[keyOf(native.MarkKindMark, "gone")] = stands
		r.delay = 3 * time.Millisecond
		r.hub.mu.Unlock()
		oneAfterTheOther := 3 * count * 2 * r.delay
		r.after(markowner.PassEvery + oneAfterTheOther/20)
		require.Equal(r, 2, r.passes)
		require.Less(r, r.took, oneAfterTheOther/20)
		require.Empty(r, r.news[native.MarkKindMark], "all marks that the reader brings again")
		gone, err := native.DecodeMark(r.values[keyOf(native.MarkKindMark, "gone")].Data)
		require.NoError(r, err)
		require.Equal(r, native.MarkEndDeleted, gone.Reason)

		r.losesTheStore()
		r.after(markowner.PassEvery)
		require.Less(r, r.took, oneAfterTheOther/10)
		require.Len(r, r.wrote(), count+1)
		require.Equal(r, []string{"complete in two"}, r.wrote()[count:])
		require.Empty(r, r.failures)
	})
}

func TestTwoPartsOfAProcessNeverActOnOneSessionAtOnce(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(100)
		r.hub.mu.Lock()
		r.delay = 3 * time.Millisecond
		var names []string
		for key := range r.values {
			if key.Kind == native.MarkKindMail {
				names = append(names, key.Session)
				r.news[native.MarkKindMail] <- markstore.Look{Key: key, Found: r.values[key]}
				r.news[native.MarkKindRoles] <- markstore.Look{Key: keyOf(native.MarkKindRoles, key.Session), Found: r.values[keyOf(native.MarkKindRoles, key.Session)]}
			}
		}
		r.hub.mu.Unlock()
		for _, name := range names {
			go func() { _ = r.loop.Look(r.Context(), name) }()
		}
		r.after(time.Second)
		require.Len(r, names, 101)
		require.Zero(r, r.overlaps)
	})
}

func TestTheNextPassBeginsWhereTheLastOneStopped(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(100)
		r.hub.mu.Lock()
		r.isDeaf = true
		r.silent = func(key native.MarkKeyName) bool { return key.Kind == native.MarkKindRoles && key.Session != "b99" }
		r.hub.mu.Unlock()
		waits, err := native.EncodeAnswer(native.Answer{ID: r.record.get().MarkID, State: native.AnswerStateWaits, Since: time.Now()})
		require.NoError(r, err)
		r.puts(keyOf(native.MarkKindRoles, "b99"), waits)
		r.after(4*markowner.PassEvery + time.Second)
		require.Equal(r, marks.AgentStarting, r.stateOf("b99"))
	})
}

func TestARowThatCannotBeReadHoldsOnlyCompleteBack(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.asleep(100)
		r.losesTheStore()
		r.hub.mu.Lock()
		r.delay = 3 * time.Millisecond
		r.hub.mu.Unlock()
		r.record.mu.Lock()
		r.record.badRow, r.record.loadErr = "b0", errors.New("the row cannot be decoded")
		r.record.mu.Unlock()
		r.after(markowner.PassEvery + time.Second)
		require.Len(r, r.wrote(), 100, "a mark for each session but one")
		require.False(r, r.isComplete())
		require.ErrorContains(r, r.failures[0], "complete cannot name the store two yet: markowner: load the record of b0")
		require.Equal(r, marks.AgentSuspended, r.stateOf("b0"))
		for i := range 99 {
			require.Equal(r, marks.AgentStarting, r.stateOf(fmt.Sprintf("b%d", i+1)))
		}
		r.record.mu.Lock()
		r.record.loadErr = nil
		r.record.mu.Unlock()
		r.after(markowner.PassEvery)
		require.Equal(r, marks.AgentStarting, r.stateOf("b0"))
		require.Equal(r, []string{"mark of b0 in two", "complete in two"}, r.wrote()[100:])
	})
}

func TestASuspendThatBeginsDuringARepairGetsItsMarkAtOnce(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.losesTheStore()
		r.hub.mu.Lock()
		r.delay = time.Second
		r.hub.mu.Unlock()
		r.after(markowner.PassEvery + 500*time.Millisecond)
		r.record.mu.Lock()
		r.record.agents["b0"] = marks.Agent{}.Suspend()
		r.record.mu.Unlock()
		require.NoError(r, r.loop.Look(r.Context(), "b0"))
		require.Contains(r, r.wrote(), "mark of b0 in two")
	})
}

// interrupted is the record as a process reads it that stands still once it has the list for complete.
type interrupted struct {
	*hub
	*record
	lists     int
	interrupt func()
}

func (i *interrupted) Sessions(ctx context.Context) ([]string, error) {
	sessions, err := i.record.Sessions(ctx)
	if i.lists++; i.lists == 2 {
		i.interrupt()
	}
	return sessions, err
}

// late is a process that stood still after its first question to the store or the record.
type late struct {
	*hub
	*record
	store    string
	isAsked  bool
	listed   chan struct{}
	isListed bool
}

func (p *late) Store(ctx context.Context) (string, error) {
	if p.store != "" && !p.isAsked {
		p.isAsked = true
		return p.store, nil
	}
	return p.hub.Store(ctx)
}

func (p *late) Changes(ctx context.Context, _ string, _ time.Duration) ([]markstore.Look, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (p *late) Sessions(ctx context.Context) ([]string, error) {
	sessions, err := p.record.Sessions(ctx)
	if p.listed != nil && !p.isListed {
		p.isListed = true
		select {
		case <-p.listed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return sessions, err
}

func TestALateProcessUndoesNoRepair(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.losesTheStore()
		r.after(markowner.PassEvery)
		require.Len(r, r.wrote(), 2)
		for _, isAtRest := range []bool{false, true} {
			if isAtRest {
				r.record.changes(marks.Agent.ReportBack)
				r.after(markowner.PassEvery)
				require.True(r, r.record.get().IsAtRest())
			}
			wrote := r.wrote()
			fromBefore := &late{hub: r.hub, record: r.record, store: "one"}
			r.beside(fromBefore, fromBefore, markowner.Options{}, func() {})
			require.Equal(r, wrote, r.wrote())
			require.True(r, r.isComplete())
		}
	})
}

func TestASuspendRightAfterALossGetsItsMarkBeforeTheNextPass(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.losesTheStore()
		r.suspends()
		require.Equal(r, []string{"mark of a1 in two"}, r.wrote())
		require.Equal(r, "two", r.record.get().MarkStore)
	})
}

func TestALateRepairStartsNoAgentThatSleepsInTheRightStore(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.losesTheStore()
		inside := &late{hub: r.hub, record: r.record, listed: make(chan struct{})}
		r.beside(inside, inside, markowner.Options{}, func() {
			r.after(markowner.PassEvery)
			r.record.changes(marks.Agent.ReportBack)
			r.after(markowner.PassEvery)
			r.freezes()
			agent := r.record.get()
			close(inside.listed)
			r.after(time.Second)
			require.Equal(r, agent, r.record.get())
		})
	})
}

func TestARefusalInTheLostStoreLeavesNoMarkOut(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.record.changes(marks.Agent.Start)
		r.hub.mu.Lock()
		r.next[keyOf(native.MarkKindMark, session)] = []marks.Found{{}}
		r.hub.mu.Unlock()
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.losesTheStore()
		r.after(markowner.PassEvery)
		require.Equal(r, []string{"mark of a1 in two", "complete in two"}, r.wrote())
		require.Equal(r, marks.AgentStarting, r.record.get().State)
	})
}

func (r *rig) freezesByLooks() {
	r.Helper()
	r.suspends()
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		r.answers(kind, native.Answer{ID: r.record.get().MarkID, State: native.AnswerStateNone})
	}
	r.after(markowner.PassEvery)
	require.Equal(r, marks.AgentSuspended, r.record.get().State)
}

func TestARefusalInTheLostStoreGivesNoSuspendUp(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.record.changes(func(a marks.Agent) marks.Agent { return a.Start().ReportBack() })
		require.NoError(r, r.loop.Look(r.Context(), session))
		r.after(markowner.PassEvery)
		require.True(r, r.record.get().IsAtRest())
		r.finds(keyOf(native.MarkKindMark, session), marks.Found{})
		r.suspends()
		require.Equal(r, native.MarkStateEnded, r.mark().State, "the store has refused the mark")
		r.losesTheStore()
		r.after(markowner.PassEvery)
		require.Equal(r, []string{"mark of a1 in two", "complete in two"}, r.wrote())
		require.Equal(r, marks.AgentSuspending, r.record.get().State)
	})
}

func TestLooksForTheEndOfOneMarkSettleNoOther(t *testing.T) {
	t.Parallel()
	begins(t, func(r *rig) { r.isDeaf = true }, func(r *rig) {
		r.freezesByLooks()
		r.record.changes(func(a marks.Agent) marks.Agent { return a.Start().ReportBack() })
		r.loses(native.MarkKindMark)
		require.NoError(r, r.loop.Look(r.Context(), session))
		require.False(r, r.record.get().IsAtRest())
		r.hub.mu.Lock()
		r.delay = 200 * time.Millisecond
		r.hub.mu.Unlock()
		r.after(marks.SecondLookAfter + 100*time.Millisecond)
		r.record.changes(func(a marks.Agent) marks.Agent { a.MarkID = older; return a })
		mark, err := native.EncodeMark(native.Mark{State: native.MarkStateStands, ID: older, At: time.Now(), Host: "a machine", Title: "a title"})
		require.NoError(r, err)
		r.hub.mu.Lock()
		r.next[keyOf(native.MarkKindMark, session)] = []marks.Found{{}}
		r.hub.mu.Unlock()
		r.puts(keyOf(native.MarkKindMark, session), mark)
		r.after(2 * time.Second)
		require.False(r, r.record.get().IsAtRest(), "its mark stands")
		r.after(markowner.PassEvery + 2*marks.SecondLookAfter)
		require.True(r, r.record.get().IsAtRest())
		require.Equal(r, native.MarkStateEnded, r.mark().State)
	})
}

func TestAWakeIsNotLostToARowThatHasJustChanged(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		key := keyOf(native.MarkKindMail, session)
		r.hub.mu.Lock()
		r.next[key] = []marks.Found{r.values[key]}
		r.hub.mu.Unlock()
		r.record.mu.Lock()
		r.record.busy = 1
		r.record.mu.Unlock()
		r.wakes(session)
		synctest.Wait()
		require.Equal(r, marks.AgentStarting, r.record.get().State)
	})
}

func TestAnOldMarkThatTheReaderBringsLateStopsNoSuspend(t *testing.T) {
	t.Parallel()
	begins(t, nil, func(r *rig) {
		r.freezes()
		r.record.changes(func(a marks.Agent) marks.Agent { return a.Start().ReportBack() })
		require.NoError(r, r.loop.Look(r.Context(), session))
		old := markstore.Look{Key: keyOf(native.MarkKindMark, session), Found: r.values[keyOf(native.MarkKindMark, session)]}
		r.after(markowner.PassEvery)
		r.suspends()
		r.news[native.MarkKindMark] <- old
		synctest.Wait()
		require.Equal(r, r.mark().ID, r.record.get().MarkID)
		require.Equal(r, native.MarkStateStands, r.mark().State)
	})
}

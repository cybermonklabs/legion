package markowner_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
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
	slow time.Duration
	// slows is slow for one key alone.
	slows     map[native.MarkKeyName]time.Duration
	restarts  time.Duration
	restarted int
	// refuses is how many of the next calls to set the reader back fail.
	refuses int
	// behind is what each next wait for the marks that brings nothing says of their reader.
	behind []*markstore.Behind
	// late is how much longer than asked each wait takes.
	late   time.Duration
	writes []string
	// keepsAnswers says that no service runs, so that each answer stays after the end of its mark.
	keepsAnswers bool
	looked       map[native.MarkKeyName]int

	began    time.Time
	acts     map[string]int
	overlaps int
	// unheard is how many of the next writes of a mark land without an answer.
	unheard int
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
	delay, isSilent := h.delay+h.slow+h.slows[key], h.silent != nil && h.silent(key)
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

func (h *hub) Changes(ctx context.Context, kind string, wait time.Duration) (markstore.Brought, error) {
	select {
	case look := <-h.news[kind]:
		h.mu.Lock()
		defer h.mu.Unlock()
		looks := []markstore.Look{look}
		for len(looks) < 257 && len(h.news[kind]) > 0 {
			looks = append(looks, <-h.news[kind])
		}
		return markstore.Brought{Looks: looks, IsThrough: len(h.news[kind]) == 0 && len(h.behind) == 0}, nil
	case <-time.After(wait + h.late):
		h.mu.Lock()
		defer h.mu.Unlock()
		if kind != native.MarkKindMark || len(h.behind) == 0 {
			return markstore.Brought{IsThrough: true}, nil
		}
		behind := h.behind[0]
		h.behind = h.behind[1:]
		if behind == nil {
			return markstore.Brought{IsThrough: true}, nil
		}
		return markstore.Brought{}, behind
	case <-ctx.Done():
		return markstore.Brought{}, ctx.Err()
	}
}

func (h *hub) Restart(context.Context) error {
	h.mu.Lock()
	restarts := h.restarts
	h.mu.Unlock()
	time.Sleep(restarts)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.restarted++; h.refuses > 0 {
		h.refuses--
		return errDown
	}
	for key, found := range h.values {
		if key.Kind == native.MarkKindMark && !h.isDeaf {
			h.news[key.Kind] <- markstore.Look{Key: key, Found: found}
		}
	}
	return nil
}

// put writes data as anybody but the owner does.
func (h *hub) put(at markstore.Look, data []byte, words string) (uint64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.puts(at, marks.Found{Data: data}, words)
}

func (h *hub) puts(at markstore.Look, found marks.Found, words string) (uint64, error) {
	if h.values[at.Key].Revision != at.Revision {
		return 0, &markstore.Refused{Op: words, Err: markstore.ErrChanged}
	}
	h.writes = append(h.writes, words)
	h.revision++
	found.Revision = h.revision
	h.values[at.Key] = found
	h.brings(at.Key, found)
	if mark, err := native.DecodeMark(found.Data); err == nil && mark.State == native.MarkStateEnded && !h.keepsAnswers {
		h.clears(at.Key, mark.ID)
	}
	return found.Revision, nil
}

func (h *hub) brings(key native.MarkKeyName, found marks.Found) {
	if !h.isDeaf && key.Kind != native.MarkKindComplete {
		h.news[key.Kind] <- markstore.Look{Key: key, Found: found}
	}
}

// clears has both services remove their answer to the mark with id, whose end they have found.
func (h *hub) clears(of native.MarkKeyName, id string) {
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		of.Kind = kind
		if marks.AnswerID(h.values[of].Data) == id {
			h.revision++
			h.values[of] = marks.Found{Revision: h.revision}
			h.brings(of, h.values[of])
		}
	}
}

func (h *hub) Set(ctx context.Context, store string, at markstore.Look, mark native.Mark) (uint64, error) {
	defer h.act(at.Key.Session)()
	h.mu.Lock()
	isMute, isFull, overtakes, forbidden := h.isMute, h.isFull, h.overtakes, h.forbidden
	h.mu.Unlock()
	if isMute {
		return 0, h.waitsInVain(ctx)
	}
	if isFull && mark.State == native.MarkStateEnded {
		return 0, &markstore.Outage{Op: "end", Err: errFull}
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
	h.mu.Lock()
	revision, err := h.puts(at, marks.Found{Data: data, Expires: mark.State == native.MarkStateEnded}, "mark of "+at.Key.Session+" in "+store)
	defer h.mu.Unlock()
	if err == nil && h.unheard > 0 {
		h.unheard--
		return 0, &markstore.Outage{Op: "set", Err: context.DeadlineExceeded}
	}
	return revision, err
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
	// unknown is the error that comes with the sessions.
	unknown error
	badRow  string
	// namesAll has a pass go through the agents at rest too, as through one whose row cannot be read.
	namesAll bool
	busy     int
	hangs    func(call, session string) bool
	// before runs at the begin of each call, with no lock held, and saveErr is the answer to each save.
	before  func(call, session string)
	saveErr error
	// unanswered is how many of the next saves land without an answer.
	unanswered int
	// slow is how long a load takes.
	slow time.Duration
	// lateConflict has a call that hangs answer with a conflict once its context has ended.
	lateConflict bool
}

func (r *record) waits(ctx context.Context, call, session string) error {
	r.mu.Lock()
	isHanging, isConflict, before := r.hangs != nil && r.hangs(call, session), r.lateConflict, r.before
	r.mu.Unlock()
	if before != nil {
		before(call, session)
	}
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

func (r *record) names(all bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.namesAll = all
}

func (r *record) Sessions(ctx context.Context) (sessions []string, _ error) {
	if err := r.waits(ctx, "sessions", ""); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for name, agent := range r.agents {
		if r.namesAll || !agent.IsAtRest() {
			sessions = append(sessions, name)
		}
	}
	slices.Sort(sessions)
	return sessions, r.unknown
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

// reportsBack is the record once its agent has given the report for which the record waits.
func reportsBack(a marks.Agent) marks.Agent { return a.ReportBack(a.ReportID) }

func startsAndReports(a marks.Agent) marks.Agent { return reportsBack(a.Start()) }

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
	if w.r.saveErr != nil {
		return w.r.saveErr
	}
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
	stalled    []uint64
}

// caughtUp is what the rig keeps of a report that ends.
const caughtUp = 0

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
			Stalled: func(kind string, at *markstore.Behind) {
				require.Equal(t, native.MarkKindMark, kind)
				if at == nil {
					at = &markstore.Behind{Delivered: caughtUp}
				}
				r.mu.Lock()
				defer r.mu.Unlock()
				r.stalled = append(r.stalled, at.Delivered)
			},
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
	r.puts(keyOf(kind, session), r.answer(kind, answer))
	synctest.Wait()
}

func (r *rig) answer(kind string, answer native.Answer) []byte {
	r.Helper()
	if kind == native.MarkKindMail && answer.State == native.AnswerStateNone {
		answer.UpTo = &native.MailCopy{Copy: 7, Stores: older}
	}
	return r.encoded(answer)
}

func (r *rig) puts(key native.MarkKeyName, data []byte) {
	r.Helper()
	r.hub.mu.Lock()
	at := markstore.Look{Key: key, Found: r.values[key]}
	r.hub.mu.Unlock()
	_, err := r.put(at, data, key.Kind)
	require.NoError(r, err)
}

func (r *rig) encoded(answer native.Answer) []byte {
	r.Helper()
	data, err := native.EncodeAnswer(answer)
	require.NoError(r, err)
	return data
}

// passesOnce waits for the next pass.
func (r *rig) passesOnce() {
	r.Helper()
	for before := r.passes; r.passes == before; {
		r.after(time.Second)
	}
}

// restsAfterALoss is rests once the mark was written again. Both answers are to the one before, whose end the key does not
// show, and a second look comes before the owner writes that.
func (r *rig) restsAfterALoss() {
	r.Helper()
	r.after(2 * marks.SecondLookAfter)
	r.rests()
}

// rests asks that nothing is left of the last suspend by the end of the next pass.
func (r *rig) rests() {
	r.Helper()
	r.after(markowner.PassEvery)
	require.True(r, r.record.get().IsAtRest())
	require.Empty(r, r.record.get().EndID())
}

// wakes has mail wait for each of sessions. The reader brings all of them in one batch.
func (r *rig) wakes(sessions ...string) {
	r.Helper()
	mark := r.record.get().MarkID
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	for _, name := range sessions {
		key := keyOf(native.MarkKindMail, name)
		_, err := r.hub.puts(markstore.Look{Key: key, Found: r.values[key]}, marks.Found{Data: r.encoded(native.Answer{ID: mark, State: native.AnswerStateWaits, Since: time.Now()})}, key.Kind)
		require.NoError(r, err)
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

// removes takes an answer away as its service does, which leaves the number of the removal.
func (r *rig) removes(kind string) {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	r.revision++
	r.values[keyOf(kind, session)] = marks.Found{Revision: r.revision}
}

func (r *rig) loses(kind string) {
	r.hub.mu.Lock()
	defer r.hub.mu.Unlock()
	delete(r.values, keyOf(kind, session))
}

// suspends has the agent suspend, whose mark comes once two looks have found neither answer.
func (r *rig) suspends() {
	r.Helper()
	require.Equal(r, marks.AgentSuspending, r.record.changes(marks.Agent.Suspend).State)
	require.NoError(r, r.loop.Look(r.Context(), session))
	r.after(marks.SecondLookAfter + marks.SecondLookAfter/5)
}

func (r *rig) freezes() {
	r.Helper()
	r.suspends()
	for _, kind := range []string{native.MarkKindMail, native.MarkKindRoles} {
		r.answers(kind, native.Answer{ID: r.record.get().MarkID, State: native.AnswerStateNone})
	}
	require.Equal(r, marks.AgentSuspended, r.record.get().State)
}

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

func (p *late) Changes(ctx context.Context, _ string, _ time.Duration) (markstore.Brought, error) {
	<-ctx.Done()
	return markstore.Brought{}, ctx.Err()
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

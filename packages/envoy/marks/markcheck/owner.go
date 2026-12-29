package markcheck

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markowner"
	"github.com/sjawhar/envoy/marks/markstore"
)

type entry struct {
	marks.Agent
	agent   *agent
	version int
	since   time.Time
	wants   bool
	// isLeftover says that the row holds what is owed for a session that has no agent.
	isLeftover bool
	// isHeld says that the program has suspended the agent for maintenance.
	isHeld     bool
	resumes    bool
	hasStarted bool
	ids, whys  []string
	// marked, started and over are the numbers of the owner's passes before its last mark, start and end of a mark.
	marked, started, over int64
	frozen                int
}

// becomes takes the agent's next record. The freeze is one with the change that allows it.
func (e *entry) becomes(next marks.Agent, pass int64) {
	if next.MarkID != "" && next.MarkID != e.MarkID {
		e.ids, e.marked = append(slices.Clip(e.ids), next.MarkID), pass
	}
	if next.State != e.State {
		switch next.State {
		case marks.AgentSuspending:
			e.since, e.wants = time.Now(), false
		case marks.AgentSuspended:
			e.frozen++
			e.agent.freezes()
		case marks.AgentStarting:
			e.hasStarted, e.resumes, e.started = false, false, pass
		}
	}
	if next.IsMarkOver && !e.IsMarkOver {
		e.over = pass
	}
	e.Agent = next
}

// book is an owner's durable record, which each of its processes reads and writes.
type book struct {
	mu sync.Mutex
	of map[string]*entry
	// unrecorded holds the agents that the runtime lists and the record does not.
	unrecorded map[string]*agent
	versions   int
}

func newBook(agents ...*agent) *book {
	b := &book{of: map[string]*entry{}, unrecorded: map[string]*agent{}}
	for _, a := range agents {
		b.of[a.session] = &entry{agent: a, version: b.nextVersion()}
	}
	return b
}

func (b *book) sessions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(maps.Keys(b.of))
}

// loses has the owner's agent of session gone, from the record and from the runtime.
func (b *book) loses(session string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.of, session)
}

// becomes has the program change the record of session.
func (b *book) becomes(session string, change func(*entry)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	change(b.of[session])
	b.of[session].version = b.nextVersion()
}

// nextVersion is one that no row has had, also none that was removed since. A row that is not there reads as version 0.
func (b *book) nextVersion() int {
	b.versions++
	return b.versions
}

// comesBack has the record come back from a backup, in which session had the row as, or none where as is nil.
func (b *book) comesBack(session string, as *marks.Agent) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.of[session]
	delete(b.of, session)
	if as == nil {
		b.unrecorded[session] = now.agent
	} else {
		b.of[session] = &entry{Agent: *as, agent: now.agent, version: b.nextVersion(), since: time.Now()}
	}
}

// lists makes a row for each agent that the runtime lists and the record does not have.
func (b *book) lists() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for session, agent := range b.unrecorded {
		b.of[session] = &entry{agent: agent, version: b.nextVersion()}
	}
	clear(b.unrecorded)
}

func (b *book) see(session string) entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.of[session] == nil {
		return entry{}
	}
	return *b.of[session]
}

func (b *book) forgets(session string, read entry) {
	b.holds(session, read, func() { delete(b.of, session) })
}

// holds calls do while the row is the one that was read, so no other process can change it in between.
func (b *book) holds(session string, read entry, do func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if now := b.of[session]; now != nil && now.version == read.version {
		do()
	}
}

func (b *book) changes(session string, read entry, change func(*entry)) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.of[session]
	if now == nil && read.agent == nil {
		now = &entry{agent: &agent{session: session}, isLeftover: true}
		b.of[session] = now
	}
	if now == nil || now.version != read.version {
		return false
	}
	change(now)
	now.version = b.nextVersion()
	return true
}

// owner is one process of an owner: the loop of markowner, and a program that suspends and starts agents.
type owner struct {
	*process
	w       *world
	name    string
	owner   string
	server  string
	side    *markstore.Owner
	book    *book
	loop    *markowner.Loop
	looping *process

	still   sync.RWMutex
	reading sync.Mutex

	mu      sync.Mutex
	brought map[string]bool
	// missed counts the looks at each key that found nothing.
	missed map[native.MarkKeyName]int64

	stalled atomic.Pointer[markstore.Behind]
	// stalls counts the reports of a reader that stands still.
	stalls atomic.Int64
	// conn is the connection that the owner opened last.
	conn atomic.Pointer[nats.Conn]

	passes, gaps, heard, unread atomic.Int64
	isOff, hasNoRoom            atomic.Bool
	// isBlind says that the runtime gives the owner no answer about its agents.
	isBlind atomic.Bool

	// isBehind says that each look at complete is answered by a server that is behind: it brings what complete was.
	isBehind atomic.Bool
	complete atomic.Pointer[markstore.Look]
}

func (w *world) startOwner(name, ownerName string, b *book, options ...func(*owner)) *owner {
	w.t.Helper()
	o := &owner{w: w, name: name, owner: ownerName, server: w.cluster.URL(), book: b, brought: map[string]bool{}, missed: map[native.MarkKeyName]int64{}}
	for _, option := range options {
		option(o)
	}
	connect := w.connectsOnce(o.server, ownerName)
	var err error
	o.side, err = markstore.NewOwner(func(ctx context.Context) (*nats.Conn, error) {
		conn, err := connect(ctx)
		if err == nil {
			o.conn.Store(conn)
		}
		return conn, err
	}, ownerName)
	require.NoError(w.t, err)
	w.t.Cleanup(o.side.Close)
	o.loop = markowner.New(ownerKeys{o}, ownerRecords{o}, markowner.Options{
		PassEvery: w.ages.pass, SecondLookAfter: w.ages.again,
		Passed: o.hasPassed,
		Failed: func(err error) { o.looping.fails(err) },
		Stalled: func(_ string, at *markstore.Behind) {
			o.stalled.Store(at)
			if at != nil {
				o.stalls.Add(1)
			}
		},
		Unreadable: func(string) { o.unread.Add(1) },
	})
	o.process = w.start(w.ages.tick, o.step)
	o.looping = w.start(w.ages.tick, func(ctx context.Context) error {
		o.loop.Run(ctx)
		return nil
	})
	return o
}

func (o *owner) ends() {
	o.looping.stop()
	o.process.ends()
	o.looping.ends()
}

func (o *owner) failures() string { return o.process.String() + "\n" + o.looping.String() }

func (o *owner) hasPassed(err error) {
	if outage := (*markstore.Outage)(nil); !errors.As(err, &outage) {
		o.passes.Add(1)
	}
	if err != nil {
		o.looping.fails(err)
	}
}

// reaches holds the whole process at point for as long as a test wants it there.
func (o *owner) reaches(ctx context.Context, point string) error {
	o.goesOn()
	if !o.w.holds.has(o.name + " " + point) {
		return nil
	}
	o.still.Lock()
	defer o.still.Unlock()
	return o.w.holds.pass(ctx, o.name+" "+point)
}

func (o *owner) goesOn() {
	o.still.RLock()
	defer o.still.RUnlock()
}

func (o *owner) suspends(session string) {
	o.book.mu.Lock()
	defer o.book.mu.Unlock()
	o.book.of[session].wants = true
}

func (o *owner) resumes(session string) {
	o.book.mu.Lock()
	defer o.book.mu.Unlock()
	o.book.of[session].resumes = true
}

func (o *owner) step(ctx context.Context) error {
	var failures []error
	for _, session := range o.book.sessions() {
		o.goesOn()
		if o.decides(session) {
			failures = append(failures, o.loop.Look(ctx, session))
		}
	}
	return errors.Join(failures...)
}

// decides is what the program asks of its record, and whether the loop has a mark to look at for it at once.
func (o *owner) decides(session string) bool {
	e, isOff := o.book.see(session), o.isOff.Load()
	if e.agent == nil {
		return false
	}
	if e.isLeftover && e.IsAtRest() {
		o.book.forgets(session, e)
		return false
	}
	change := func(next marks.Agent) bool {
		return (next.State != e.State || next.ReportID != e.ReportID) && o.book.changes(session, e, func(now *entry) { now.becomes(next, o.passes.Load()) })
	}
	if e.ReportID != "" && (e.State == marks.AgentRunning || e.State == marks.AgentStarting && e.hasStarted) {
		o.book.holds(session, e, func() { e.agent.isAsked(e.ReportID) })
	}
	if change(e.ReportBack(e.agent.lastReport())) {
		return true
	}
	switch e.State {
	case marks.AgentRunning:
		return e.wants && !isOff && change(e.Suspend())
	case marks.AgentSuspending:
		return (isOff || time.Since(e.since) > o.w.ages.giveUp) && change(e.Start())
	case marks.AgentSuspended:
		if isOff || e.resumes {
			change(e.Start())
		}
	case marks.AgentStarting:
		if !e.hasStarted && !e.isHeld && !o.hasNoRoom.Load() {
			o.book.changes(session, e, func(now *entry) {
				now.hasStarted = true
				now.agent.startsAgain(now.ReportID)
			})
		}
	}
	return false
}

// compares starts the agent of session where the runtime shows it suspended and the record does not explain that. A start that
// had no effect is sent again. It returns the row that it has compared. Where another process has changed the row meanwhile,
// that says nothing about the new one, so it compares that one too.
func (o *owner) compares(ctx context.Context, session string) (entry, error) {
	for ctx.Err() == nil {
		read := o.book.see(session)
		if err := o.reaches(ctx, fmt.Sprintf("has read the record of %s, %s", session, read.State)); err != nil {
			return entry{}, err
		}
		if read.agent == nil || read.isHeld || !read.agent.frozen() {
			return read, nil
		}
		next := read.FoundSuspended()
		if next.State != marks.AgentStarting || read.State == marks.AgentStarting && !read.hasStarted {
			return read, nil
		}
		o.book.changes(session, read, func(now *entry) {
			now.becomes(next, o.passes.Load())
			now.hasStarted = false
		})
	}
	return entry{}, ctx.Err()
}

// ownerRecords is the book as one process of the owner reads and writes it.
type ownerRecords struct{ *owner }

func (r ownerRecords) Sessions(ctx context.Context) (sessions []string, _ error) {
	r.goesOn()
	var unknown error
	if r.isBlind.Load() {
		unknown = fmt.Errorf("the runtime gives no answer: %w", markowner.ErrUnknownState)
	} else {
		r.book.lists()
		for _, session := range r.book.sessions() {
			if _, err := r.compares(ctx, session); err != nil {
				return nil, err
			}
		}
	}
	for _, session := range r.book.sessions() {
		if !r.book.see(session).IsAtRest() {
			sessions = append(sessions, session)
		}
	}
	return sessions, unknown
}

func (r ownerRecords) Load(ctx context.Context, session string) (markowner.Row, bool, error) {
	r.goesOn()
	e := r.book.see(session)
	if e.State == marks.AgentRunning || e.State == marks.AgentSuspending {
		if r.isBlind.Load() {
			return nil, false, fmt.Errorf("the runtime does not say what the agent of %s does", session)
		}
		r.book.lists()
		var err error
		if e, err = r.compares(ctx, session); err != nil {
			return nil, false, err
		}
	}
	return ownerRow{r.owner, session, e}, e.agent != nil, nil
}

type ownerRow struct {
	o       *owner
	session string
	read    entry
}

func (r ownerRow) Agent() marks.Agent { return r.read.Agent }

func (r ownerRow) Label() (host, title string) {
	if r.read.agent == nil || r.read.isLeftover {
		return "", ""
	}
	return "host", "title of " + r.session
}

func (r ownerRow) Save(ctx context.Context, agent marks.Agent, why string) error {
	r.o.goesOn()
	if agent.State == marks.AgentSuspended && r.read.State != marks.AgentSuspended {
		if err := r.o.reaches(ctx, "freezes "+r.session); err != nil {
			return err
		}
	}
	if !r.o.book.changes(r.session, r.read, func(now *entry) {
		now.becomes(agent, r.o.passes.Load())
		if why != "" {
			now.whys = append(slices.Clip(now.whys), why)
		}
	}) {
		return markowner.ErrChanged
	}
	return nil
}

// ownerKeys is the owner's side of the marks with the points at which a test can hold it. It notes each write
// that the store refuses, which the loop takes for no failure.
type ownerKeys struct{ *owner }

func (k ownerKeys) Store(ctx context.Context) (string, error) {
	k.goesOn()
	return k.side.Store(ctx)
}

// Restart holds the owner's own reader back too: what it does not bring from here on, another process has taken.
func (k ownerKeys) Restart(ctx context.Context) error {
	k.goesOn()
	k.reading.Lock()
	defer k.reading.Unlock()
	k.mu.Lock()
	clear(k.brought)
	k.mu.Unlock()
	return errors.Join(k.side.Restart(ctx), k.reaches(ctx, "has started its reader anew"))
}

func (k ownerKeys) Changes(ctx context.Context, kind string, wait time.Duration) (markstore.Brought, error) {
	k.goesOn()
	// A fetch gives up a moment before its wait is over. On a busy machine a short wait leaves no time for the values.
	if kind != native.MarkKindMark {
		return k.side.Changes(ctx, kind, max(wait, time.Second))
	}
	k.reading.Lock()
	brought, err := k.side.Changes(ctx, kind, wait)
	k.mu.Lock()
	for _, look := range brought.Looks {
		k.brought[look.Key.Session] = true
	}
	k.mu.Unlock()
	k.reading.Unlock()
	k.heard.Add(int64(len(brought.Looks)))
	for _, look := range brought.Looks {
		err = errors.Join(err, k.hasRead(ctx, look))
	}
	return brought, err
}

func (k ownerKeys) Look(ctx context.Context, kind, session string) (markstore.Look, error) {
	k.goesOn()
	if kind == native.MarkKindComplete && k.isBehind.Load() {
		return *k.complete.Load(), nil
	}
	look, err := k.side.Look(ctx, kind, session)
	if err == nil && kind == native.MarkKindComplete {
		k.complete.Store(&look)
	}
	if err == nil && look.Data == nil {
		k.mu.Lock()
		k.missed[look.Key]++
		k.mu.Unlock()
	}
	if err != nil || kind != native.MarkKindMark {
		return look, err
	}
	k.mu.Lock()
	if look.Data != nil && !k.brought[session] {
		k.gaps.Add(1)
	}
	k.mu.Unlock()
	return look, k.hasRead(ctx, look)
}

// hasRead is reached with a mark that the owner is about to end.
func (k ownerKeys) hasRead(ctx context.Context, look markstore.Look) error {
	if k.book.see(look.Key.Session).JudgeMark("", look.Found, nil) != marks.ActEnd {
		return nil
	}
	return k.reaches(ctx, "has read the key of "+look.Key.Session)
}

func (k ownerKeys) Set(ctx context.Context, store string, at markstore.Look, mark native.Mark) (uint64, error) {
	point := "sets the mark of "
	if mark.State == native.MarkStateEnded {
		point = "ends "
	}
	if err := k.reaches(ctx, point+at.Key.Session); err != nil {
		return 0, err
	}
	revision, err := k.side.Set(ctx, store, at, mark)
	return revision, k.notes(err)
}

func (k ownerKeys) SetComplete(ctx context.Context, store string, at markstore.Look) (uint64, error) {
	if err := k.reaches(ctx, "writes complete"); err != nil {
		return 0, err
	}
	revision, err := k.side.SetComplete(ctx, store, at)
	if err != nil {
		return 0, k.notes(err)
	}
	return revision, k.reaches(ctx, "has written complete")
}

func (k ownerKeys) notes(err error) error {
	if errors.Is(err, markstore.ErrChanged) {
		k.looping.fails(err)
	}
	return err
}

package markcheck

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

func newID() string {
	id := make([]byte, 16)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

type entry struct {
	marks.Agent
	agent      *agent
	version    int
	since      time.Time
	wants      bool
	resumes    bool
	hasStarted bool
	ids        []string
	frozen     int
}

func (e *entry) starts() {
	switch e.State {
	case marks.AgentSuspended:
		e.State, e.hasStarted, e.resumes = marks.AgentStarting, false, false
	case marks.AgentSuspending:
		e.State = marks.AgentRunning
	}
}

func (e *entry) takes(id string) {
	e.MarkID, e.ids = id, append(slices.Clip(e.ids), id)
}

type book struct {
	mu    sync.Mutex
	of    map[string]*entry
	store string
}

func newBook(agents ...*agent) *book {
	b := &book{of: map[string]*entry{}}
	for _, a := range agents {
		b.of[a.session] = &entry{agent: a}
	}
	return b
}

func (b *book) sessions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(maps.Keys(b.of))
}

func (b *book) see(session string) entry {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.of[session] == nil {
		return entry{}
	}
	return *b.of[session]
}

func (b *book) changes(session string, read entry, change func(*entry)) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.of[session]
	if now == nil || now.version != read.version {
		return false
	}
	change(now)
	now.version++
	return true
}

func (b *book) rightIn() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.store
}

func (b *book) isRightIn(store, before string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.store == before {
		b.store = store
	}
}

type older struct {
	found marks.Found
	at    time.Time
}

type owner struct {
	*process
	w                *world
	name             string
	owner            string
	server           string
	conn             *nats.Conn
	side             *markstore.Owner
	book             *book
	store            string
	passed           time.Time
	refused          map[string]*marks.Found
	older            map[native.MarkKeyName]older
	passes           atomic.Int64
	gaps, heard      atomic.Int64
	unread           atomic.Int64
	isOff, hasNoRoom atomic.Bool
}

func (w *world) startOwner(name, ownerName string, b *book, options ...func(*owner)) *owner {
	w.t.Helper()
	o := &owner{w: w, name: name, owner: ownerName, server: w.cluster.URL(), book: b,
		refused: map[string]*marks.Found{}, older: map[native.MarkKeyName]older{}}
	for _, option := range options {
		option(o)
	}
	o.conn = w.connectTo(o.server, ownerName)
	var err error
	o.side, err = markstore.NewOwner(o.conn, ownerName)
	require.NoError(w.t, err)
	o.process = w.start(w.ages.tick, o.step)
	return o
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
		failures = append(failures, o.decides(ctx, session))
	}
	if time.Since(o.passed) >= o.w.ages.pass {
		o.passed = time.Now()
		failures = append(failures, o.pass(ctx))
	}
	for _, kind := range []string{native.MarkKindMark, native.MarkKindMail, native.MarkKindRoles} {
		_, err := o.hears(ctx, kind)
		failures = append(failures, err)
	}
	for key, older := range o.older {
		if time.Since(older.at) >= o.w.ages.again {
			delete(o.older, key)
			_, err := o.looks(ctx, key.Kind, key.Session, &older.found)
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (o *owner) pass(ctx context.Context) error {
	store, err := o.side.Store(ctx)
	o.store = store
	failures := []error{err, o.side.Restart(ctx), o.w.holds.pass(ctx, o.name+" has started its reader anew")}
	brought := map[string]bool{}
	for isMore := true; isMore; {
		sessions, err := o.hears(ctx, native.MarkKindMark)
		failures = append(failures, err)
		for _, session := range sessions {
			brought[session] = true
		}
		isMore = err == nil && len(sessions) > 0
	}
	if o.store != "" {
		failures = append(failures, o.completes(ctx))
	}
	for _, session := range o.book.sessions() {
		if o.book.see(session).State == marks.AgentRunning {
			continue
		}
		for _, kind := range []string{native.MarkKindMark, native.MarkKindMail, native.MarkKindRoles} {
			if kind == native.MarkKindMark && o.store == "" {
				continue
			}
			look, err := o.looks(ctx, kind, session, nil)
			failures = append(failures, err)
			if kind == native.MarkKindMark && look.Data != nil && !brought[session] {
				o.gaps.Add(1)
			}
		}
	}
	err = errors.Join(failures...)
	if outage := (*markstore.Outage)(nil); !errors.As(err, &outage) {
		o.passes.Add(1)
	}
	return err
}

func (o *owner) hears(ctx context.Context, kind string) (sessions []string, err error) {
	looks, err := o.side.Changes(ctx, kind, o.w.ages.tick/2)
	o.heard.Add(int64(len(looks)))
	failures := []error{err}
	for _, look := range looks {
		if look.Key.Kind == kind {
			sessions = append(sessions, look.Key.Session)
			failures = append(failures, o.judges(ctx, look, nil))
		}
	}
	return sessions, errors.Join(failures...)
}

func (o *owner) looks(ctx context.Context, kind, session string, before *marks.Found) (markstore.Look, error) {
	look, err := o.side.Look(ctx, kind, session)
	if err != nil {
		return look, err
	}
	return look, o.judges(ctx, look, before)
}

func (o *owner) judges(ctx context.Context, look markstore.Look, before *marks.Found) error {
	session := look.Key.Session
	if look.Key.Kind != native.MarkKindMark {
		e := o.book.see(session)
		judge := e.JudgeMail
		if look.Key.Kind == native.MarkKindRoles {
			judge = e.JudgeRoles
		}
		act := judge(look.Found, before)
		if act != marks.ActLookAgain {
			delete(o.older, look.Key)
		} else if _, isKnown := o.older[look.Key]; !isKnown {
			o.older[look.Key] = older{found: look.Found, at: time.Now()}
		}
		return o.does(ctx, act, e, look)
	}
	if o.book.see(session).JudgeMark(look.Found, nil) == marks.ActEnd {
		if err := o.w.holds.pass(ctx, o.name+" has read the key of "+session); err != nil {
			return err
		}
	}
	e, refused := o.book.see(session), o.refused[session]
	delete(o.refused, session)
	return o.does(ctx, e.JudgeMark(look.Found, refused), e, look)
}

func (o *owner) does(ctx context.Context, act marks.Act, e entry, look markstore.Look) error {
	session := look.Key.Session
	if _, err := native.DecodeMark(look.Data); err != nil && look.Key.Kind == native.MarkKindMark && (look.Data != nil || act == marks.ActStart) {
		o.unread.Add(1)
	}
	switch act {
	case marks.ActKeep:
		return o.keeps(ctx, e, look)
	case marks.ActMark:
		return o.sets(ctx, e, look)
	case marks.ActEnd:
		return o.endsMark(ctx, e, look)
	case marks.ActStart, marks.ActOver:
		isChanged := o.book.changes(session, e, func(now *entry) {
			now.IsMarkOver = now.IsMarkOver || act == marks.ActOver
			now.starts()
		})
		if isChanged && e.State == marks.AgentSuspending {
			_, err := o.looks(ctx, native.MarkKindMark, session, nil)
			return err
		}
	}
	return nil
}

func (o *owner) keeps(ctx context.Context, e entry, look markstore.Look) error {
	session := look.Key.Session
	mail, roles := e.Mail, e.Roles
	if look.Key.Kind == native.MarkKindMail {
		mail = look.Found
	} else {
		roles = look.Found
	}
	freezes := mail.Data != nil && roles.Data != nil
	if freezes {
		if err := o.w.holds.pass(ctx, o.name+" freezes "+session); err != nil {
			return err
		}
	}
	o.book.changes(session, e, func(now *entry) {
		now.Mail, now.Roles = mail, roles
		if freezes {
			now.State = marks.AgentSuspended
			now.frozen++
			now.agent.freezes()
		}
	})
	return nil
}

func (o *owner) sets(ctx context.Context, e entry, look markstore.Look) error {
	session, id := look.Key.Session, newID()
	isFirst := e.State == marks.AgentSuspending
	if isFirst && !o.book.changes(session, e, func(now *entry) {
		now.takes(id)
		now.Mail, now.Roles = marks.Found{}, marks.Found{}
	}) {
		return nil
	}
	if err := o.w.holds.pass(ctx, o.name+" sets the mark of "+session); err != nil {
		return err
	}
	o.passed = time.Now()
	mark := native.Mark{State: native.MarkStateStands, ID: id, At: time.Now().UTC().Truncate(time.Millisecond), Host: "host", Title: "title of " + session}
	if _, err := o.side.Set(ctx, o.store, look, mark); err != nil {
		if refused := (*markstore.Refused)(nil); errors.As(err, &refused) && !errors.Is(err, markstore.ErrNoStore) {
			o.refused[session] = &look.Found
		}
		return err
	}
	if !isFirst {
		o.book.changes(session, e, func(now *entry) {
			now.takes(id)
			now.starts()
		})
	}
	return nil
}

func (o *owner) endsMark(ctx context.Context, e entry, look markstore.Look) error {
	if err := o.w.holds.pass(ctx, o.name+" ends "+look.Key.Session); err != nil {
		return err
	}
	reason := native.MarkEndResumed
	if e.agent == nil {
		reason = native.MarkEndDeleted
	}
	_, err := o.side.End(ctx, look, reason, time.Now())
	return err
}

func (o *owner) completes(ctx context.Context) error {
	before := o.book.rightIn()
	if before != o.store {
		for _, session := range o.book.sessions() {
			look, err := o.side.Look(ctx, native.MarkKindMark, session)
			if err != nil {
				return err
			}
			e := o.book.see(session)
			act := e.JudgeMark(look.Found, nil)
			if act == marks.ActNone && e.State != marks.AgentRunning && !e.IsMarkOver {
				act = marks.ActMark
			}
			if err := o.does(ctx, act, e, look); err != nil {
				return err
			}
		}
	}
	look, err := o.side.Look(ctx, native.MarkKindComplete, "")
	if err != nil {
		return err
	}
	if !marks.IsCompleteIn(o.store, look.Data) {
		if err := o.w.holds.pass(ctx, o.name+" writes complete"); err != nil {
			return err
		}
		if _, err := o.side.SetComplete(ctx, o.store, look); err != nil {
			return err
		}
	}
	if before != o.store {
		if err := o.w.holds.pass(ctx, o.name+" has written complete"); err != nil {
			return err
		}
		o.book.isRightIn(o.store, before)
	}
	return nil
}

func (o *owner) decides(ctx context.Context, session string) error {
	e, isOff := o.book.see(session), o.isOff.Load()
	runs := func(now *entry) { now.State = marks.AgentRunning }
	switch e.State {
	case marks.AgentRunning:
		if !e.wants || isOff || o.store == "" || o.store != o.book.rightIn() {
			return nil
		}
		runs = func(now *entry) {
			now.Agent, now.since, now.wants = marks.Agent{State: marks.AgentSuspending}, time.Now(), false
		}
	case marks.AgentSuspending:
		if !isOff && time.Since(e.since) <= o.w.ages.giveUp {
			return nil
		}
	case marks.AgentSuspended:
		if isOff || e.resumes {
			o.book.changes(session, e, (*entry).starts)
		}
		return nil
	case marks.AgentStarting:
		if !e.hasStarted && !o.hasNoRoom.Load() {
			o.book.changes(session, e, func(now *entry) {
				now.hasStarted = true
				now.agent.startsAgain()
			})
			return nil
		}
		if !e.hasStarted || !e.agent.hasReportedBack() {
			return nil
		}
	}
	if !o.book.changes(session, e, runs) {
		return nil
	}
	_, err := o.looks(ctx, native.MarkKindMark, session, nil)
	return err
}

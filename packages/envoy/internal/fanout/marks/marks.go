package marks

import (
	"context"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks/markstore"
)

// Store is what Marks reads and writes of the store of marks. A markstore.Store is one.
type Store interface {
	Read(ctx context.Context, owner, session string) (markstore.Reading, error)
	End(ctx context.Context, at markstore.Reading, reason string, when time.Time) (uint64, error)
}

// Marks answers the marks of the sessions of one slice. Its methods are safe for concurrent use, and
// each but Run and Work returns at once.
type Marks struct {
	slice   Slice
	records Records
	store   Store
	now     func() time.Time

	mu                 sync.Mutex
	sessions           map[string]map[string]*mark
	due, woken, busy   map[Name]struct{}
	silent, waiting    map[Name]struct{}
	hasProgressed      bool
	hasStarted, starts bool
	wake               chan struct{}
}

type mark struct {
	at          time.Time
	stands      bool
	answer      native.Answer
	asks, asked uint64
	waitsFor    Position
	waitsID     string
	hasPassed   bool
}

// New returns the marks of slice in store. now is the clock of the answers.
func New(slice Slice, records Records, store Store, now func() time.Time) *Marks {
	return &Marks{slice: slice, records: records, store: store, now: now, sessions: map[string]map[string]*mark{},
		due: map[Name]struct{}{}, woken: map[Name]struct{}{}, busy: map[Name]struct{}{}, silent: map[Name]struct{}{},
		waiting: map[Name]struct{}{}, wake: make(chan struct{}, 1)}
}

// MarkChanged says that owner's mark on session was written, has gone, or cannot be read.
func (m *Marks) MarkChanged(owner, session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.learn(Name{owner, session})
}

func (m *Marks) learn(of Name) {
	owners := m.sessions[of.Session]
	if owners == nil {
		owners = map[string]*mark{}
		m.sessions[of.Session] = owners
	}
	if owners[of.Owner] == nil {
		owners[of.Owner] = &mark{}
	}
	owners[of.Owner].asks++
	m.makeDue(of)
}

// StoreAnswers says that the store of marks answers.
func (m *Marks) StoreAnswers() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for of := range m.silent {
		m.makeDue(of)
	}
	clear(m.silent)
}

// NewestRose says that the slice has copied a message for session. Its marks go before all others that
// are due.
func (m *Marks) NewestRose(session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for owner, known := range m.sessions[session] {
		if known.stands || known.answer.State == native.AnswerStateNone {
			m.woken[Name{owner, session}] = struct{}{}
			m.signal()
		}
	}
}

// ListChanged says that the slice has read an entry on the subject of session's list, or a handover on the subject of
// another session's list whose chain ends at session: unread mail in the mailbox of a session that it replaced wakes
// it too. The sessions of a chain can belong to different slices, and the slice of the last one calls.
func (m *Marks) ListChanged(session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for owner, known := range m.sessions[session] {
		known.asks++
		m.makeDue(Name{owner, session})
	}
}

// Progressed says that the slice has read further in the log, or knows the newest copies again.
func (m *Marks) Progressed() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.waiting) > 0 {
		m.hasProgressed = true
		m.signal()
	}
}

// Started says that the slice has taken over, or that one of its Stores is another one now. No mark is
// worked on before the first call.
func (m *Marks) Started() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hasStarted, m.starts = true, true
	for session, of := range m.sessions {
		for owner, known := range of {
			known.asks++
			m.makeDue(Name{owner, session})
		}
	}
	m.signal()
}

// Minute compares each mark with what the slice knows, and makes those due that differ or that say that
// mail waits. The owner calls it once a minute.
func (m *Marks) Minute() {
	m.mu.Lock()
	defer m.mu.Unlock()
	stores := m.slice.Stores().Digest()
	for session, of := range m.sessions {
		for owner, known := range of {
			if !m.isSettled(session, known, stores) {
				m.makeDue(Name{owner, session})
			}
		}
	}
}

func (m *Marks) isSettled(session string, known *mark, stores string) bool {
	newest, isKnown := m.slice.Newest(session)
	upTo := known.answer.UpTo
	return known.stands && known.answer.State == native.AnswerStateNone && upTo != nil &&
		isKnown && upTo.Copy == newest && upTo.Stores == stores
}

func (m *Marks) makeDue(of Name) {
	m.due[of] = struct{}{}
	m.signal()
}

func (m *Marks) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

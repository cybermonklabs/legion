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

	mu       sync.Mutex
	sessions map[string]map[string]*mark
	due      map[name]struct{}
	hasRoom  bool
	wake     chan struct{}
}

type name struct{ owner, session string }

type mark struct {
	at          time.Time
	stands      bool
	answer      native.Answer
	asks, asked uint64
	waitsFor    Position
	waitsID     string
}

// New returns the marks of slice in store. now is the clock of the answers.
func New(slice Slice, records Records, store Store, now func() time.Time) *Marks {
	return &Marks{slice: slice, records: records, store: store, now: now, sessions: map[string]map[string]*mark{},
		due: map[name]struct{}{}, hasRoom: true, wake: make(chan struct{}, 1)}
}

// MarkChanged says that owner's mark on session was written, has gone, or cannot be read.
func (m *Marks) MarkChanged(owner, session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	of := m.sessions[session]
	if of == nil {
		of = map[string]*mark{}
		m.sessions[session] = of
	}
	if of[owner] == nil {
		of[owner] = &mark{}
	}
	of[owner].asks++
	m.makeDue(name{owner, session})
}

// SetRoom says whether the store of marks has room for a new mark (markstore.News.HasRoom).
func (m *Marks) SetRoom(hasRoom bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.hasRoom = hasRoom
}

// NewestRose says that the slice has copied a message for session.
func (m *Marks) NewestRose(session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for owner, known := range m.sessions[session] {
		if known.stands {
			m.makeDue(name{owner, session})
		}
	}
}

// ListChanged says that the slice has read an entry on the subject of session's list.
func (m *Marks) ListChanged(session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for owner, known := range m.sessions[session] {
		known.asks++
		m.makeDue(name{owner, session})
	}
}

// Progressed says that the slice has read further in the log, or knows the newest copies again.
func (m *Marks) Progressed() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for session, of := range m.sessions {
		for owner, known := range of {
			if known.waitsID != "" {
				m.makeDue(name{owner, session})
			}
		}
	}
}

// Started says that the slice has taken over, or that one of its Stores is another one now.
func (m *Marks) Started() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for session, of := range m.sessions {
		for owner, known := range of {
			known.asks++
			m.makeDue(name{owner, session})
		}
	}
}

// Minute compares each mark with what the slice knows, and makes those due that differ or that say that
// mail waits. The owner calls it once a minute.
func (m *Marks) Minute() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for session, of := range m.sessions {
		for owner, known := range of {
			if !m.isSettled(session, known) {
				m.makeDue(name{owner, session})
			}
		}
	}
}

func (m *Marks) isSettled(session string, known *mark) bool {
	newest, isKnown := m.slice.Newest(session)
	upTo := known.answer.UpTo
	return known.stands && known.answer.State == native.AnswerStateNone && upTo != nil &&
		isKnown && upTo.Copy == newest && upTo.Stores == m.slice.Stores().Digest()
}

func (m *Marks) makeDue(of name) {
	m.due[of] = struct{}{}
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

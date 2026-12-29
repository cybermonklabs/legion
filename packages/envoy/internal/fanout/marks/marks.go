package marks

import (
	"context"
	"maps"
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

// Marks answers the marks of the sessions of one slice. Its methods are safe for concurrent use, and each but Run
// returns at once. It calls the slice under no lock of its own, so a slice may call these methods under its own.
type Marks struct {
	slice   Slice
	records Records
	store   Store
	now     func() time.Time

	mu       sync.Mutex
	sessions map[string]map[string]*mark
	// woken and due are the marks to work on, those that a copy woke first. busy are those that a worker has.
	woken, due, busy map[Name]struct{}
	// failed are due again within a second, unread once the store of marks answers, and waiting once the slice has come
	// further.
	failed, unread, waiting map[Name]struct{}
	hasProgressed           bool
	hasStarted, isSilent    bool
	wake                    chan struct{}
}

// mark is what is known of one owner's mark on a session.
type mark struct {
	at     time.Time
	stands bool
	// waitsSince is since when mail has waited under this mark, by its answer.
	waitsSince time.Time
	// asks counts the events after which the session's record counts anew, and asked those of them that are judged.
	asks, asked uint64
	// waitsFor is the end of the log that the slice has to pass before the mark waitsID gets its first answer.
	waitsFor  Position
	waitsID   string
	hasPassed bool
	// compared is what the answer "nothing waits" was last compared with.
	compared *comparison
	// shown are the stored projects, once isShown says that they are known.
	shown   []byte
	isShown bool
}

type comparison struct {
	newest uint64
	stores Stores
	list   List
}

// New returns the marks of slice in store. now is the clock of the answers.
func New(slice Slice, records Records, store Store, now func() time.Time) *Marks {
	return &Marks{slice: boundedSlice{slice}, records: boundedRecords{records}, store: boundedStore{store}, now: now,
		sessions: map[string]map[string]*mark{}, woken: map[Name]struct{}{}, due: map[Name]struct{}{}, busy: map[Name]struct{}{},
		failed: map[Name]struct{}{}, unread: map[Name]struct{}{}, waiting: map[Name]struct{}{}, wake: make(chan struct{}, workers)}
}

// MarkChanged says that owner's mark on session was written, has gone, or cannot be read.
func (m *Marks) MarkChanged(owner, session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.learns(Name{owner, session})
}

func (m *Marks) learns(of Name) {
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

// Answered says which answers and projects fan-out's bucket holds. A former owner of the slice can write one at any
// time after the present one has started, so a name that is new is worked on, and so are projects where none may be.
func (m *Marks) Answered(keys []native.MarkKeyName) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, key := range keys {
		of := Name{key.Owner, key.Session}
		switch known := m.sessions[of.Session][of.Owner]; {
		case known == nil:
			m.learns(of)
		case key.Kind == native.MarkKindProjects && known.isShown && known.shown == nil:
			known.isShown = false
			m.makeDue(of)
		}
	}
}

// StoreAnswers says that the store of marks answers. After StoreIsSilent and until then, each "nothing waits" of the
// slice counts as a mark that stands, and nothing asks the store.
func (m *Marks) StoreAnswers() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.isSilent = false
	for of := range m.unread {
		m.makeDue(of)
	}
	clear(m.unread)
}

// StoreIsSilent says that the store of marks does not answer. See StoreAnswers.
func (m *Marks) StoreIsSilent() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.isSilent = true
}

// NewestRose says that the slice has copied a message for session. Its marks go before all others that are due, also
// one that is just getting its first answer: that answer can rest on the copy before this one.
func (m *Marks) NewestRose(session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for owner := range m.sessions[session] {
		m.woken[Name{owner, session}] = struct{}{}
		m.signal()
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
	m.progresses()
}

func (m *Marks) progresses() {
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
	m.hasStarted = true
	for session, of := range m.sessions {
		for owner, known := range of {
			known.asks++
			m.makeDue(Name{owner, session})
		}
	}
}

// Minute compares each mark with what the slice knows, and makes those due that differ or that say that mail waits. A
// Watch calls it.
func (m *Marks) Minute() {
	m.mu.Lock()
	all := map[Name]mark{}
	for session, of := range m.sessions {
		for owner, known := range of {
			all[Name{owner, session}] = *known
		}
	}
	m.mu.Unlock()
	stores := m.slice.Stores()
	maps.DeleteFunc(all, func(of Name, known mark) bool { return m.isSettled(of, known, stores) })
	m.mu.Lock()
	defer m.mu.Unlock()
	for of := range all {
		m.makeDue(of)
	}
}

func (m *Marks) isSettled(of Name, known mark, stores Stores) bool {
	newest, isKnown := m.slice.Newest(of.Session)
	return known.stands && isKnown && known.isComparedWith(comparison{newest, stores, m.slice.List(of.Session)})
}

func (k mark) isComparedWith(now comparison) bool {
	return k.compared != nil && k.compared.newest == now.newest && k.compared.stores == now.stores && k.compared.list.equal(now.list)
}

func (m *Marks) makeDue(of Name) {
	m.due[of] = struct{}{}
	m.signal()
}

// signal wakes a worker that has nothing to do. Each place in the channel is for one worker.
func (m *Marks) signal() {
	select {
	case m.wake <- struct{}{}:
	default:
	}
}

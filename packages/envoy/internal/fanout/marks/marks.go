package marks

import (
	"context"
	"hash/crc32"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks/markstore"
)

const (
	// CompareEvery is how often Run compares each mark with what the slice knows, and how often a Watch lists the
	// answers.
	CompareEvery = time.Minute
	// JudgedAnewAfter is how many comparisons lie between two in which a mark is judged anew, whatever is known of it.
	JudgedAnewAfter = 10

	triesAgainEvery = time.Second
	workers         = 8
)

// Store is what Marks reads and writes of the store of marks. A markstore.Store is one.
type Store interface {
	Read(ctx context.Context, owner, session string) (markstore.Reading, error)
	End(ctx context.Context, at markstore.Reading, reason string, when time.Time) (uint64, error)
}

// Marks answers the marks of the sessions of one slice. Its methods are safe for concurrent use, and each but Run
// returns at once. It asks the slice only within Run, and under no lock of its own, so a slice may call these methods
// under its own.
//
// Every method but Run says that something has changed. A slice changes its own memory first and calls after that:
// the other way round, an agent can sleep on until the next comparison.
type Marks struct {
	// CompareEvery replaces the constant of its name, for a test. It is set before Run.
	CompareEvery time.Duration

	slice   Slice
	records Records
	store   Store
	now     func() time.Time

	mu       sync.Mutex
	sessions map[string]map[string]*mark
	queues
	comparisons   uint32
	hasProgressed bool
	hasStarted    bool
	isSilent      bool
	wake          chan struct{}
}

type queues struct {
	woken, due, busy, failed, unread, waiting map[Name]struct{}
}

type mark struct {
	id          string
	at          time.Time
	stands      bool
	waitsSince  time.Time
	asks, asked uint64
	waitsFor    Position
	hasPassed   bool
	compared    *comparison
}

type comparison struct {
	newest uint64
	stores Stores
	list   List
}

// New returns the marks of slice in store. now is the clock of the answers.
func New(slice Slice, records Records, store Store, now func() time.Time) *Marks {
	return &Marks{CompareEvery: CompareEvery, slice: boundedSlice{slice}, records: boundedRecords{records}, store: boundedStore{store},
		now: now, sessions: map[string]map[string]*mark{}, wake: make(chan struct{}, workers),
		queues: queues{woken: map[Name]struct{}{}, due: map[Name]struct{}{}, busy: map[Name]struct{}{},
			failed: map[Name]struct{}{}, unread: map[Name]struct{}{}, waiting: map[Name]struct{}{}}}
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
	m.asks(of, owners[of.Owner])
}

func (m *Marks) asks(of Name, known *mark) {
	known.asks++
	m.makeDue(of)
}

// Answered says which answers and projects fan-out's bucket holds. A former owner of the slice can write one at any
// time after the present one has started, so a name that is new is worked on.
func (m *Marks) Answered(keys []native.MarkKeyName) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, key := range keys {
		if m.sessions[key.Session][key.Owner] == nil {
			m.learns(Name{key.Owner, key.Session})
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
		m.asks(Name{owner, session}, known)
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
	m.hasStarted = true
	for session, of := range m.sessions {
		for owner, known := range of {
			m.asks(Name{owner, session}, known)
		}
	}
}

func (m *Marks) compares() {
	all, hasStarted := m.takesAll()
	if !hasStarted {
		return
	}
	stores := m.slice.Stores()
	maps.DeleteFunc(all, func(of Name, known mark) bool { return m.isSettled(of, known, stores) })
	m.mu.Lock()
	defer m.mu.Unlock()
	for of := range all {
		m.makeDue(of)
	}
}

func (m *Marks) takesAll() (all map[Name]mark, hasStarted bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.comparisons++
	all = map[Name]mark{}
	for session, of := range m.sessions {
		isAnew := crc32.ChecksumIEEE([]byte(session))%JudgedAnewAfter == m.comparisons%JudgedAnewAfter
		for owner, known := range of {
			if isAnew {
				known.asks++
			}
			all[Name{owner, session}] = *known
		}
	}
	return all, m.hasStarted
}

func (m *Marks) isSettled(of Name, known mark, stores Stores) bool {
	newest, isKnown := m.slice.Newest(of.Session)
	return known.stands && isKnown && known.isComparedWith(comparison{newest, stores, m.slice.List(of.Session)})
}

func (k mark) isComparedWith(now comparison) bool {
	return k.asked == k.asks && k.compared != nil && k.compared.newest == now.newest && k.compared.stores == now.stores &&
		k.compared.list.equal(now.list)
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

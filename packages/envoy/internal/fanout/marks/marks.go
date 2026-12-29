package marks

import (
	"context"
	"hash/crc32"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

const (
	// CompareEvery is how often Run compares each mark with what the slice knows, and how often a Watch lists the
	// answers.
	CompareEvery = time.Minute
	// ReadAnewAfter is how many comparisons lie between two in which a mark is read again, whatever is known of it.
	ReadAnewAfter = 10

	triesAgainEvery = time.Second
)

type class int

const (
	background class = iota
	change
	wake
	classes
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
	// CompareEvery and ReadAnewAfter replace the constants of their names, for a test. They are set before Run.
	CompareEvery  time.Duration
	ReadAnewAfter uint32

	slice  Slice
	calls  [classes]calls
	owners marks.Owners
	now    func() time.Time

	mu       sync.Mutex
	sessions map[string]map[string]*mark
	due      [classes]map[Name]struct{}
	// busy, failed, unread and waiting keep the class in which each mark was due.
	busy, failed, unread, waiting map[Name]class
	comparisons                   uint32
	hasProgressed                 bool
	hasStarted                    bool
	isSilent                      bool
	idle                          chan struct{}
}

// kept is what the slice knows of the answer that the bucket holds for a session. Only a reading of the bucket, or a write to
// it, puts another answer in its place. A mark that stands or ends says nothing about that, nor does a reading that fails.
type kept struct {
	// Answer has its id alone where only a later release can read it, and is empty where the bucket holds none.
	native.Answer
	// revision is a number that it had in the bucket at least. A lower one there says that the servers have lost it.
	revision uint64
	// isLost says that the last reading of the bucket has shown something else. The slice has yet to put this one back.
	isLost bool
	// endedID is the mark whose end the slice has read, while the answer to it could not be removed, or while nobody could say
	// which mark the answer is about. That stays true however long this fails, and the end can go by its age meanwhile. It is
	// over once that mark stands again.
	endedID string
	// stores are those under which the slice wrote it, or that it saw first with the mark of one that it has read.
	stores Stores
}

// hasEnded reports whether the end of the answer's own mark is known.
func (k kept) hasEnded() bool { return k.ID != "" && k.ID == k.endedID }

type mark struct {
	id        string
	at        time.Time
	stands    bool
	isMissing bool
	// isHeldBack says that no "nothing waits" may be written, since an operator says that the owner is gone.
	isHeldBack bool
	// foundIn are the stores that the slice saw first with this mark.
	foundIn     Stores
	answer      kept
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

// New returns the marks of slice in store. owners are those of ENVOY_MARK_OWNERS: a mark of theirs that is missing may
// stand for as long as the complete key of its owner does not name the store. now is the clock of the answers.
func New(slice Slice, records Records, store Store, owners marks.Owners, now func() time.Time) *Marks {
	return &Marks{CompareEvery: CompareEvery, ReadAnewAfter: ReadAnewAfter, slice: slice,
		calls:  [classes]calls{boundedCalls(slice, records, store), boundedCalls(slice, records, store), boundedCalls(slice, records, store)},
		owners: owners, now: now, sessions: map[string]map[string]*mark{},
		due:  [classes]map[Name]struct{}{{}, {}, {}},
		busy: map[Name]class{}, failed: map[Name]class{}, unread: map[Name]class{}, waiting: map[Name]class{}, idle: make(chan struct{})}
}

// MarkChanged says that owner's mark on session was written, has gone, or cannot be read.
func (m *Marks) MarkChanged(owner, session string) { m.hears(Name{owner, session}, change) }

func (m *Marks) hears(of Name, as class) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.learns(of, as)
}

func (m *Marks) learns(of Name, as class) {
	owners := m.sessions[of.Session]
	if owners == nil {
		owners = map[string]*mark{}
		m.sessions[of.Session] = owners
	}
	if owners[of.Owner] == nil {
		owners[of.Owner] = &mark{}
	}
	m.asks(of, owners[of.Owner], as)
}

func (m *Marks) asks(of Name, known *mark, as class) {
	known.asks++
	m.makeDue(of, as)
}

// Answered says which answers fan-out's bucket holds. A former owner of the slice can write one at any
// time after the present one has started, so a name that is new is worked on.
func (m *Marks) Answered(keys []native.MarkKeyName) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, key := range keys {
		if m.sessions[key.Session][key.Owner] == nil {
			m.learns(Name{key.Owner, key.Session}, change)
		}
	}
}

func (m *Marks) ownerCompleted(owner string, isGone bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for session, of := range m.sessions {
		if known := of[owner]; known != nil && (known.isMissing || known.isHeldBack && !isGone) {
			m.makeDue(Name{owner, session}, background)
		}
	}
}

// StoreAnswers says that the store of marks answers. After StoreIsSilent and until then, each "nothing waits" of the
// slice counts as a mark that stands, and nothing asks the store.
func (m *Marks) StoreAnswers() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.isSilent = false
	for of, as := range m.unread {
		m.makeDue(of, as)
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
		m.makeDue(Name{owner, session}, wake)
	}
}

// ListChanged says that the slice has read an entry on the subject of session's list, or a handover on the subject of
// another session's list whose chain ends at session: unread mail in the mailbox of a session that it replaced wakes
// it too. The sessions of a chain can belong to different slices, and the slice of the last one calls.
func (m *Marks) ListChanged(session string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for owner, known := range m.sessions[session] {
		m.asks(Name{owner, session}, known, change)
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
	m.asksAll()
	m.signal()
}

func (m *Marks) asksAll() {
	for session, of := range m.sessions {
		for owner, known := range of {
			m.asks(Name{owner, session}, known, background)
		}
	}
}

func (m *Marks) storeIsAnother() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asksAll()
}

func (m *Marks) compares() {
	all, comparisons := m.snapshots()
	if comparisons == 0 {
		return
	}
	stores := m.slice.Stores()
	maps.DeleteFunc(all, func(of Name, known mark) bool {
		isReadAnew := crc32.ChecksumIEEE([]byte(of.Session))%m.ReadAnewAfter == comparisons%m.ReadAnewAfter
		return !isReadAnew && m.isSettled(of, known, stores)
	})
	m.mu.Lock()
	defer m.mu.Unlock()
	for of := range all {
		m.makeDue(of, background)
	}
}

func (m *Marks) snapshots() (all map[Name]mark, comparisons uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.hasStarted {
		return nil, 0
	}
	m.comparisons++
	all = map[Name]mark{}
	for session, of := range m.sessions {
		for owner, known := range of {
			all[Name{owner, session}] = *known
		}
	}
	return all, m.comparisons
}

func (m *Marks) isSettled(of Name, known mark, stores Stores) bool {
	newest, isKnown := m.slice.Newest(of.Session)
	return known.stands && isKnown && known.isComparedWith(comparison{newest, stores, m.slice.List(of.Session)})
}

func (k mark) isComparedWith(now comparison) bool {
	return k.asked == k.asks && k.compared != nil && *k.compared == now
}

func (m *Marks) makeDue(of Name, as class) {
	as = max(as, m.failed[of], m.unread[of], m.waiting[of])
	for higher := as; higher < classes; higher++ {
		if _, isDue := m.due[higher][of]; isDue {
			return
		}
	}
	for lower := range as {
		delete(m.due[lower], of)
	}
	m.due[as][of] = struct{}{}
	m.signal()
}

func (m *Marks) signal() {
	close(m.idle)
	m.idle = make(chan struct{})
}

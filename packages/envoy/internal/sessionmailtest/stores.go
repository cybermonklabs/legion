// Package sessionmailtest is a read service for session mail in memory, for the tests of a client library.
// It answers the calls of a session as the real service does: mailrules decides, and this package keeps the stores and
// the order of the writes. The test gives the time, sets stores back, and loses requests and answers itself.
//
// A record and a list are saved only once the gaps that they need are noted.
// The copies whose loss was told are remembered by their numbers, so a copy that is found and lost again is a new loss.
// A base names a list by its log and its number alone, so one from another log counts as none.
// The limit on the topics of a request is checked here, since mailrules measures only the list that would be stored.
// A short log holds list writes, not no_list answers or reads by the list still in force.
// Fan-out keeps its lists and place apart from the records, so restoring records cannot set delivery back.
//
// It has no replaced sessions, no moves between the paths, no mail that an operator gives again, and no list that expires.
package sessionmailtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const retentionMS int64 = 72 * 60 * 60 * 1000

// Store names a store that Restore sets back by itself.
type Store string

// The stores: the log of all messages, the mailboxes, the records of the sessions with the service's copies of their
// lists, and fan-out's rows with its place.
const (
	Log       Store = "log"
	Mailboxes Store = "mailboxes"
	Records   Store = "records"
	Rows      Store = "rows"
)

// Service is the stores and the answers from them. Its methods can be called from several goroutines.
type Service struct {
	mu            sync.Mutex
	now           func() int64
	log           logStore
	mailboxes     mailboxStore
	records       recordStore
	rows          rowStore
	topics        map[string]mailrules.TopicVerdict
	gapsForbidden bool
	written       uint64
	live          []Frame
}

type recovery struct {
	Before  string
	Through uint64
	At      int64
}

type storedList struct {
	Entry mailrules.ListEntry
	List  mailrules.List
	Scope native.CanonicalScope
}

type logEntry struct {
	Session  string
	List     *storedList
	Topic    string
	Message  native.SessionMailCopy
	StoredAt int64
}

type logStore struct {
	ID       string
	Last     uint64
	Entries  map[uint64]logEntry
	Recovery recovery
}

type mailboxEntry struct {
	Copy     native.SessionMailCopy
	StoredAt int64
	Lost     bool
}

type mailboxStore struct {
	ID       string
	Last     uint64
	Entries  map[string][]mailboxEntry
	Recovery recovery
}

type record struct {
	mailrules.MailboxNumbers
	LogID           string
	RecordsID       string
	RowsID          string
	StatedRecordsID string
	Handled         *mailrules.Handled
}

type listCopy struct {
	RecordsID   string
	Newest      *storedList
	Before      *storedList
	WholeWanted *mailrules.WholeWanted
	LastCount   uint64
}

type recordStore struct {
	ID            string
	Sessions      map[string]record
	Lists         map[string]listCopy
	DeadLetters   map[string]native.SessionRefuseRequest
	SenderNotices map[string]native.SessionRefuseRequest
}

type rowStore struct {
	ID    string
	Place mailrules.LogPosition
	Lists map[string]*storedList
}

// New gives a service with empty stores: log-1, mailbox-1, records-1 and rows-1. now gives the time in milliseconds,
// and must not call the service.
func New(now func() int64) *Service {
	return &Service{
		now:       now,
		log:       logStore{ID: "log-1", Entries: map[uint64]logEntry{}},
		mailboxes: mailboxStore{ID: "mailbox-1", Entries: map[string][]mailboxEntry{}},
		records: recordStore{
			ID: "records-1", Sessions: map[string]record{}, Lists: map[string]listCopy{},
			DeadLetters: map[string]native.SessionRefuseRequest{}, SenderNotices: map[string]native.SessionRefuseRequest{},
		},
		rows:   rowStore{ID: "rows-1", Place: mailrules.LogPosition{LogID: "log-1"}, Lists: map[string]*storedList{}},
		topics: map[string]mailrules.TopicVerdict{},
	}
}

// Snapshot is all stores as they stood at one moment.
type Snapshot struct {
	stores map[Store][]byte
}

// Snapshot keeps all stores as they stand.
func (s *Service) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Snapshot{stores: map[Store][]byte{
		Log: textOf(s.log), Mailboxes: textOf(s.mailboxes), Records: textOf(s.records), Rows: textOf(s.rows),
	}}
}

func textOf(value any) []byte {
	text, err := json.Marshal(value)
	if err != nil {
		panic(fmt.Sprintf("sessionmailtest: a store without a text: %v", err))
	}
	return text
}

func valueOf[T any](text []byte) T {
	var value T
	if err := json.Unmarshal(text, &value); err != nil {
		panic(fmt.Sprintf("sessionmailtest: a store that cannot be read: %v", err))
	}
	return value
}

// Restore sets one store back to a snapshot. id is its identity from then on: the one that it has now for a loss that
// nobody reported, and a new one for a recovery.
func (s *Service) Restore(store Store, from Snapshot, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch store {
	case Log:
		before := s.log
		s.log = valueOf[logStore](from.stores[Log])
		s.log.ID, s.log.Recovery = id, before.Recovery
		if id != before.ID {
			s.log.Recovery = recovery{Before: before.ID, Through: s.log.Last, At: s.now() - retentionMS}
			for _, entry := range s.log.Entries {
				s.log.Recovery.At = max(s.log.Recovery.At, entry.StoredAt)
			}
		}
	case Mailboxes:
		before := s.mailboxes
		s.mailboxes = valueOf[mailboxStore](from.stores[Mailboxes])
		s.mailboxes.ID, s.mailboxes.Recovery = id, before.Recovery
		if id != before.ID {
			s.mailboxes.Recovery = recovery{Before: before.ID, Through: s.mailboxes.Last, At: s.now() - retentionMS}
			for _, entries := range s.mailboxes.Entries {
				for _, entry := range entries {
					if !entry.Lost {
						s.mailboxes.Recovery.At = max(s.mailboxes.Recovery.At, entry.StoredAt)
					}
				}
			}
		}
	case Records:
		s.records = valueOf[recordStore](from.stores[Records])
		s.records.ID = id
	case Rows:
		s.rows = valueOf[rowStore](from.stores[Rows])
		s.rows.ID = id
	default:
		return fmt.Errorf("sessionmailtest: no store %q", store)
	}
	return nil
}

// LogLast is the last number of the log.
func (s *Service) LogLast() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.log.Last
}

// GrowLog raises the last number of the log to last, as messages do that concern no session here.
func (s *Service) GrowLog(last uint64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if last < s.log.Last || last > native.JSONSequenceMax {
		return fmt.Errorf("sessionmailtest: the log is at %d and cannot grow to %d", s.log.Last, last)
	}
	s.log.Last = last
	return nil
}

// Topic says how the service judges verdict.Topic from now on. Without it the topic is judged by its text alone, for a
// session that may follow every topic.
func (s *Service) Topic(verdict mailrules.TopicVerdict) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.topics[verdict.Topic] = verdict
}

// ForbidGaps says whether every write of a gap fails.
func (s *Service) ForbidGaps(forbidden bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gapsForbidden = forbidden
}

// SetLost says whether the servers have lost the copy seq of a session's mailbox. A lost one can be found again.
func (s *Service) SetLost(session string, seq uint64, lost bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	entries := s.mailboxes.Entries[session]
	i := slices.IndexFunc(entries, func(entry mailboxEntry) bool { return entry.Copy.Seq == seq })
	if i < 0 {
		return fmt.Errorf("sessionmailtest: the mailbox of %s has no copy %d", session, seq)
	}
	entries[i].Lost = lost
	return nil
}

// NoteGap writes a gap into a session's record, in its mailbox of now. It gives the gap as it stands there: under
// another Since where the name was taken, and joined with an open one where the record was full.
func (s *Service) NoteGap(session string, gap native.SessionMailPageGap) (native.SessionMailPageGap, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	noted, _ := s.load(session)
	next := mailrules.Gap{
		Kind: gap.Kind, Session: session, MailboxID: s.mailboxes.ID, LastLost: gap.LastLost, Since: int64(gap.Since), To: gap.To,
		OpenStart: gap.OpenStart,
	}
	if !s.note(&noted, mailrules.AddGap, next) {
		return native.SessionMailPageGap{}, errors.New("sessionmailtest: the gap cannot be written")
	}
	s.records.Sessions[session] = noted
	return pageGap(noted.Gaps[len(noted.Gaps)-1]), nil
}

func (s *Service) randomID() string {
	s.written++
	return fmt.Sprintf("%032x", s.written)
}

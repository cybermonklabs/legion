// Package route is fan-out's pure step: from each message of the log, in order, and the session
// lists in force at its place, it decides which sessions get a copy, with which body and kind, which
// sessions wait, which get nothing and why, and whether the message counts as forged. It holds every
// rule of INFRA-7053 that decides a recipient or a body, and it imports no NATS package: the log
// reader brings it messages and the copy writer stores what it decides.
//
// Every copy's Envoy-Message-Id is 64 lowercase hex characters, made in one of three ways. Each hash
// is SHA-256 over a tag and then fields, as main's publication digest is: a text, or the raw bytes of
// a SHA-256, as its length in eight big-endian bytes and then its bytes, a number as its value in
// eight big-endian bytes.
//
//   - A native message, one whose envelope states a sender and that carries a Nats-Msg-Id, takes
//     its publication digest, which hashes neither a log number nor a mailbox.
//   - Any other message takes envoy-message-id-v1 over its subject and then its envelope's event id;
//     without one, over its subject, its stored time in the log in nanoseconds, and the SHA-256 of
//     its stored bytes. A restore of the log keeps both, so every copy of the message, of every kind,
//     keeps one id.
//   - A marker without a message takes envoy-marker-id-v1 over its kind and the session of its
//     mailbox, and then its own fields. A gap's are its reason, its since in milliseconds, the
//     Envoy-Log-Id and Envoy-Change of its header, and its last_lost_log_seq where it names one: a
//     number counts only with its log's identity, and a gap of a later stay is a new notice. A
//     project_removed word's are its project and the Envoy-List-Write id of the list entry that
//     removed it: an entry written back after a recovery of the log keeps its write id, so the word
//     keeps its id.
package route

import (
	"container/heap"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Message is one stored message of the log, as the log reader delivers it: the log's identity and
// the message's number in it; when the log stored it, in nanoseconds since 1970, from the server's
// own data on the message and never from a header; its subject; its header as nats.go decodes it;
// its header block as the log stores it, byte for byte, which the lane rule reads, so the reader
// fills it for every message on an Envoy lane; and its stored body.
type Message struct {
	LogID       string
	Seq         uint64
	StoredAt    int64
	Subject     string
	Header      map[string][]string
	HeaderBlock []byte
	Data        []byte
}

// Copy is one entry route decides to write into one session's mailbox: the session at the end of
// the chain; the context id of its mailbox subject, from the rights of the entry that judged it;
// native's kind word; the number of that entry's first writing and the change by which the session
// came to this path (the entry's came_by); its Envoy-Message-Id, by the package's rules; and the
// encoded copy body or gap. A gap's Envoy-Log-Id is that of the message route applied. Copies of one
// message can share a Body, so nobody may change it.
type Copy struct {
	Session   string
	Context   string
	Kind      string
	ListSeq   uint64
	Change    uint64
	MessageID string
	Body      []byte
}

// The kinds of a copy route makes.
const (
	// KindMessage is the message's stored text, after the cut of what the session may not see and
	// without github_body. Where the message's mention keys pass their bound, the copy goes without
	// them, and a mention may then show twice.
	KindMessage = native.CopyKindMessage
	// KindTooLarge is the listener's word in place of a text whose finished body passes copyrules'
	// bound, with the message's own other fields. Its summary is left out where the message names a
	// project besides its origin_project or route cannot tell. Where the word does not fit with the
	// mention keys they go, and then all of the word but its topic.
	KindTooLarge = native.CopyKindTooLarge
	// KindGap is fan-out's entry that mail may be missing.
	KindGap = native.CopyKindGap
	// KindProjectRemoved is fan-out's word that the session's rights no longer hold a project: the
	// project's key and no text, written with the entry that dropped it.
	KindProjectRemoved = native.CopyKindProjectRemoved
)

// Verdict is everything route decides for one message: its copies, each session's in the order they
// go into its mailbox; the sessions behind, whose copy waits because the list of private projects
// cannot be read; the sessions at the end of a chain that the message reached while that session had
// neither a list nor an end that counts, of which the slice notes the first in the session's row, by
// the message's number and stored time, to write a gap before the session's first copy; the reason
// the message counts as forged, which gets it no copy; and each session that gets nothing, with why.
type Verdict struct {
	Copies     []Copy
	Behind     []string
	BeforeList []string
	Forged     string
	Dropped    []Drop
}

// Drop is a session that gets nothing of a message, and why.
type Drop struct{ Session, Reason string }

// The reasons of a Drop.
const (
	// DropWithheld is a message the session's rights do not let it see.
	DropWithheld = "withheld"
	// DropAnotherSession is a message on a lane of another session.
	DropAnotherSession = "another_session"
	// DropBeforeBorder is a daemon instruction the log stored before the border of instructions.
	DropBeforeBorder = "before_border"
	// DropNoBorder is a daemon instruction while no border of instructions is set.
	DropNoBorder = "no_border"
	// DropUnreadable is a message whose envelope no copy can be built from.
	DropUnreadable = "unreadable"
)

// The kinds of a ListEntry.
const (
	EntryList        = "list"
	EntryOwnEnd      = "own_end"
	EntryMoveBackEnd = "move_back_end"
	EntryHandover    = "handover"
)

// ListEntry is what route reads of one entry on a session's list subject: its kind; its topics and
// rights; the change by which the session came (came_by); the number of its first writing, which a
// repeat keeps, 0 reading as its own number; its Envoy-List-Write and Envoy-List-Write-Before; for a
// handover, the session that gets the direct mail; and its own number and stored time in the log,
// which route sets from the message. An entry counts for the log's own age, 72 hours after the log
// stored it, after which a slice that starts later would not know it; one whose stored time is 0,
// not known, never ends by its age.
type ListEntry struct {
	Session     string
	Kind        string
	Topics      []string
	Rights      Rights
	Change      uint64
	FirstSeq    uint64
	WriteID     string
	WriteBefore string
	Successor   string
	Seq         uint64
	StoredAt    int64
}

// Rights is what route keeps of an entry's rights: their context id, and the projects they hold, of
// which route tells a session each that its next entry drops. The adapter to INFRA-8632's visible
// builds visible's reader from it.
type Rights interface {
	Context() string
	Projects() []string
}

// ListDecoder reads a stored entry on a session's list subject (INFRA-8632's listentry).
type ListDecoder interface {
	DecodeList(subject string, header map[string][]string, body []byte) (ListEntry, error)
}

// Answer is visible's answer for one copy.
type Answer int

// Visible's answers.
const (
	// NotNow is a list of private projects that cannot be read: the session is behind.
	NotNow Answer = iota
	// Whole is the message as it stands.
	Whole
	// Cut is the message without what the session may not see: the data visible returns.
	Cut
	// Withheld is a message the session may not see.
	Withheld
	// AnotherSession is a message on a lane of another session.
	AnotherSession
)

// Judgement is one question to visible: may Session, whose mailbox gets the copy, see the message by
// Rights? Named is the session whose direct name the message bears: the chain's start for direct mail
// along a chain, the parent for a subagent's subject, and empty for mail of a topic.
type Judgement struct {
	Session string
	Named   string
	Rights  Rights
	Message
}

// Visibility judges one copy for one session (INFRA-8632's visible.Judge, through an adapter). Its
// data counts only with Cut: with NotNow fan-out obeys the answer alone.
type Visibility interface {
	Judge(j Judgement) (answer Answer, data []byte, err error)
}

const entryLife = int64(72 * time.Hour)

// Counts are the messages route held back where no Verdict field shows them, counted from New on:
// messages on a subagent's subject whose parent cannot be read, and daemon instructions to an
// owned session stored before the border, or while no border is set.
type Counts struct {
	SubagentUndecoded uint64
	BeforeBorder      uint64
	NoBorder          uint64
}

// Option sets one of route's settings at New.
type Option func(*State)

// InstructionsFrom sets the border of daemon instructions: route copies a message of a daemon's
// instruction lane only if the log stored it at or after from. Without it route copies none.
func InstructionsFrom(from time.Time) Option {
	return func(s *State) { s.border, s.borderSet = from.UnixNano(), true }
}

// CheckSources turns on the check of a message's stated source against the subject it came on.
func CheckSources() Option {
	return func(s *State) { s.checkSources = true }
}

// State is route's knowledge of the entries in force at the place it has read to.
//
// Direct mail, what comes on a session's agent subject, on the four lanes that name it or on a
// subagent's subject for its parent, goes to the end of that session's chain. A handover leads to
// the session it names and on along that one's own handover; it leads nowhere where that one's
// handover was first written before it or that one is back on the old path, and the mail then lies
// in the named session's own mailbox, by the rights its handover repeats. A daemon's instruction
// stays in the mailbox of the session it names. Only a session's own list follows topics: an own
// end, an end by a move back and a handover end them. No follow of a topic reaches a lane that names
// a session.
type State struct {
	lists   ListDecoder
	visible Visibility
	owns    func(session string) bool

	border       int64
	borderSet    bool
	checkSources bool

	sessions map[string]*session
	pending  pendingEntries
	index    topicIndex
	counts   Counts

	matched    []string
	recipients map[string]recipient
	order      []string
	told       []string
	held       Counts
}

type session struct {
	current    *ListEntry
	patterns   []string
	toldLost   bool
	bucketLost bool
}

// New is a State that knows no entry yet.
func New(lists ListDecoder, visible Visibility, opts ...Option) *State {
	s := &State{
		lists:      lists,
		visible:    visible,
		sessions:   map[string]*session{},
		index:      newTopicIndex(),
		recipients: map[string]recipient{},
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// Owns limits copies, waits and drops to the sessions of one slice; nil is every session. Route still
// follows every session's entries and chain, since a chain can cross slices.
func (s *State) Owns(fn func(session string) bool) { s.owns = fn }

// Counts is what route has counted since New.
func (s *State) Counts() Counts { return s.counts }

// Load takes entries in force at a slice's start. Each counts only from its own Seq on: one above
// the first message Apply takes waits until Apply passes its number.
func (s *State) Load(entries []ListEntry) {
	for _, e := range entries {
		heap.Push(&s.pending, &e)
	}
}

// BucketLost marks a session whose row was lost with fan-out's bucket, or came back from a backup.
// Route writes it a bucket_lost gap before its first copy, or with its next entry if that comes
// first, and that entry makes no second gap for the same loss.
func (s *State) BucketLost(sessionID string) {
	ss := s.sessionOf(sessionID)
	ss.bucketLost, ss.toldLost = true, true
}

// ToldLost marks a session whose newest entry a gap has already told lost, so the next entry that
// follows another one than route holds makes no second gap for that loss.
func (s *State) ToldLost(sessionID string) {
	s.sessionOf(sessionID).toldLost = true
}

// Apply takes the next message of the log. A message on a session's list subject changes that
// session's entry from its own number on and gives no copy, but a gap where the list's chain broke
// or the session's row was lost (one that follows another entry than route holds, unless it is that
// same entry written back), and a project_removed word for each project the entry's rights drop.
// Every other message gives its Verdict. An error is an entry that cannot be read, or a judgement
// visible could not make, and the message can be applied again.
func (s *State) Apply(m Message) (Verdict, error) {
	listed, onList := strings.CutPrefix(m.Subject, native.SessionListPrefix)
	s.promote(m.Seq, onList)
	if onList {
		return s.applyEntry(listed, m)
	}
	return s.route(m)
}

func (s *State) sessionOf(id string) *session {
	ss := s.sessions[id]
	if ss == nil {
		ss = &session{}
		s.sessions[id] = ss
	}
	return ss
}

func (s *State) promote(seq uint64, onList bool) {
	for s.pending.Len() > 0 {
		next := s.pending[0]
		if next.Seq > seq || onList && next.Seq == seq {
			break
		}
		heap.Pop(&s.pending)
		if ss := s.sessionOf(next.Session); ss.current == nil || ss.current.Seq < next.Seq {
			s.setCurrent(next.Session, ss, next)
		}
	}
	if onList {
		for s.pending.Len() > 0 && s.pending[0].Seq == seq {
			heap.Pop(&s.pending)
		}
	}
}

func (s *State) setCurrent(id string, ss *session, e *ListEntry) {
	if len(ss.patterns) > 0 {
		s.index.remove(id, ss.patterns)
		ss.patterns = ss.patterns[:0]
	}
	ss.current = e
	if e.Kind == EntryList {
		ss.patterns = topicPatterns(ss.patterns, e.Topics)
		s.index.add(id, ss.patterns)
	}
}

var errEntry = errors.New("route: an entry on a list subject that route cannot read")

func (s *State) applyEntry(listed string, m Message) (Verdict, error) {
	e, err := s.lists.DecodeList(m.Subject, m.Header, m.Data)
	if err != nil {
		return Verdict{}, fmt.Errorf("%w: %s at %d: %w", errEntry, m.Subject, m.Seq, err)
	}
	if err := checkEntry(listed, e); err != nil {
		return Verdict{}, fmt.Errorf("%w: %s at %d: %w", errEntry, m.Subject, m.Seq, err)
	}
	e.Seq, e.StoredAt = m.Seq, m.StoredAt
	ss := s.sessionOf(listed)
	prev := ss.current
	told, lost := ss.toldLost, ss.bucketLost
	ss.toldLost, ss.bucketLost = false, false
	s.setCurrent(listed, ss, &e)
	var verdict Verdict
	var reason string
	switch {
	case lost:
		reason = native.FanoutGapBucketLost
	case prev != nil && prev.WriteID != e.WriteID && e.WriteBefore != prev.WriteID && !told:
		reason = native.FanoutGapListChainBroken
	}
	dropped := droppedProjects(prev, &e)
	if reason == "" && len(dropped) == 0 {
		return verdict, nil
	}
	end, judge, how := s.chainEnd(listed, m.StoredAt)
	if how != reached || !s.owned(end) {
		return verdict, nil
	}
	if reason != "" {
		gap, err := gapCopy(end, judge, reason, m.StoredAt, m.LogID)
		if err != nil {
			return Verdict{}, err
		}
		verdict.Copies = append(verdict.Copies, gap)
	}
	for _, project := range dropped {
		word, err := projectRemovedCopy(end, judge, &e, m, project)
		if err != nil {
			return Verdict{}, fmt.Errorf("route: the word that %s at %d drops project %q: %w", m.Subject, m.Seq, project, err)
		}
		verdict.Copies = append(verdict.Copies, word)
	}
	return verdict, nil
}

func checkEntry(listed string, e ListEntry) error {
	switch {
	case listed == "" || strings.ContainsAny(listed, ".*>"):
		return errors.New("the subject names no session")
	case e.Session != listed:
		return fmt.Errorf("the entry names session %q", e.Session)
	case !slices.Contains([]string{EntryList, EntryOwnEnd, EntryMoveBackEnd, EntryHandover}, e.Kind):
		return fmt.Errorf("the entry is of kind %q", e.Kind)
	case e.Kind != EntryMoveBackEnd && e.Rights == nil:
		return errors.New("the entry holds no rights")
	case e.Kind == EntryHandover && (e.Successor == "" || e.Successor == e.Session):
		return fmt.Errorf("the handover names successor %q", e.Successor)
	}
	return nil
}

func (s *State) owned(id string) bool { return s.owns == nil || s.owns(id) }

func firstSeq(e *ListEntry) uint64 {
	if e.FirstSeq != 0 {
		return e.FirstSeq
	}
	return e.Seq
}

func (s *State) inForce(id string, at int64) *ListEntry {
	ss := s.sessions[id]
	if ss == nil || ss.current == nil {
		return nil
	}
	if e := ss.current; e.StoredAt != 0 && at-e.StoredAt >= entryLife {
		return nil
	}
	return ss.current
}

type pendingEntries []*ListEntry

func (p pendingEntries) Len() int           { return len(p) }
func (p pendingEntries) Less(i, j int) bool { return p[i].Seq < p[j].Seq }
func (p pendingEntries) Swap(i, j int)      { p[i], p[j] = p[j], p[i] }
func (p *pendingEntries) Push(x any)        { *p = append(*p, x.(*ListEntry)) }
func (p *pendingEntries) Pop() any {
	old := *p
	last := old[len(old)-1]
	old[len(old)-1] = nil
	*p = old[:len(old)-1]
	return last
}

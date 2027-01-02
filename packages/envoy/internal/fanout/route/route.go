// Package route is fan-out's pure step: from each message of the log, in order, and the session
// lists in force at its place, it decides which sessions get a copy, with which body and kind, which
// sessions wait, which get nothing and why, and whether the message counts as forged. It holds every
// rule of fan-out that decides a recipient or a body, and it imports no NATS package: the log
// reader brings it messages and the copy writer stores what it decides.
//
// internal/copyform makes the id and the body of a message's copy, for the service that reads one
// message as well, so a host can see that two of them are one message. Every copy of a message has
// one id, of whatever kind. Who may see the message is for internal/visible (NewVisibility).
//
// A marker without a message takes its Envoy-Message-Id from envoy-marker-id-v1 over its kind and
// the session of its mailbox, and then its own fields, as copyform.IDWriter hashes them. A gap's are
// its reason, its since in milliseconds, the Envoy-Log-Id and Envoy-Change of its header, and, each
// where the gap names it, its last_lost_log_seq and the number and stored time of the missing copy's
// message: a number counts only with its log's identity, and a gap of a later stay is a new notice. A
// project_removed word's are its project and the Envoy-List-Write id of the list entry that removed
// it: an entry written back after a recovery of the log keeps its write id, so the word keeps its id.
package route

import (
	"container/heap"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Message is one stored message of the log, as the log reader delivers it: the log's identity and
// the message's number in it; when the log stored it, in nanoseconds since 1970, from the server's
// own data on the message and never from a header; its subject; its header as nats.go decodes it;
// its header block as the log stores it, byte for byte, which the lane rule reads, so the reader
// fills it for every message on an Envoy lane; and its stored body.
//
// First is the name under which the message first came, as bus.FirstSubject reads it: the subject
// itself for all but a message that a listener stored again under another. Where nobody can tell it,
// First is empty, and only a session that may see every project gets the message. RoleCopy says that
// the message is a role's, on a name of an agent's own, and lies in the role's mailbox too.
type Message struct {
	LogID       string
	Seq         uint64
	StoredAt    int64
	Subject     string
	First       string
	RoleCopy    bool
	Header      map[string][]string
	HeaderBlock []byte
	Data        []byte
}

// Copy is one entry route decides to write into one session's mailbox: the session at the end of
// the chain; the context id of its mailbox subject, from the rights of the entry that judged it;
// native's kind word; the number of that entry's first writing and the change by which the session
// came to this path (the entry's came_by); its Envoy-Message-Id, by the package's rules; its
// Envoy-First-Subject, which is the message's first name where that is not its name in the log,
// native.FirstSubjectUnknown where nobody can tell it, and else empty; and the encoded copy body or gap. A
// gap's Envoy-Log-Id is that of the message route applied. Copies of one message can share a Body, so
// nobody may change it.
type Copy struct {
	Session      string
	Context      string
	Kind         string
	ListSeq      uint64
	Change       uint64
	MessageID    string
	FirstSubject string
	Body         []byte
}

// The kinds of a copy route makes.
const (
	// KindMessage is the message's stored text, after the cut of what the session may not see, and
	// without github_body and what a Dispatch event holds for the servers alone. Its mention keys are those
	// whose name is a session id. Where these pass their bound, the copy goes without them, and a mention
	// may then show twice.
	KindMessage = native.SessionMailCopyKindMessage
	// KindTooLarge is Envoy's word in place of a text that is over copyrules.MaxFinishedBody as the copy
	// would hold it. Its size, its repository and its other fields are those of the text that the session
	// may see, never of what is cut out of it. It has the mention keys that a message would have.
	KindTooLarge = native.SessionMailCopyKindTooLarge
	// KindGap is fan-out's entry that mail may be missing.
	KindGap = native.SessionLiveGap
	// KindProjectRemoved is fan-out's word that the session's rights no longer hold a project: the
	// project's key and no text, written with the entry that dropped it.
	KindProjectRemoved = native.SessionMailCopyKindProjectRemoved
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

// ForgedPrivateName is the reason in Verdict.Forged for a message on a private name that is not one of
// a private project's events, or whose text does not tell the event that the name tells.
const ForgedPrivateName = "private_name"

// Drop is a session that gets nothing of a message, and why. Err is always set with DropUnreadable, and
// with DropWithheld where internal/visible has an error (visible.Verdict.Err), as for a text whose
// projects nobody can tell. It is a *frameprojects.Failure where the code that cuts a text failed, which
// the caller logs.
type Drop struct {
	Session, Reason string
	Err             error
}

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
	// DropUnreadable is a message of which no copy can be made, for this session or any other, however
	// often it is tried: a copy cannot hold its text, its name or its first name.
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
// handover, the session that gets the direct mail; its own number and stored time in the log, which
// route sets from the message; and the number from which it counts where that is not its own, as for
// the first list of a session that moved, 0 reading as its own number. An entry counts for the log's
// own age, 72 hours after the log stored it, after which a slice that starts later would not know it;
// one whose stored time is 0, not known, never ends by its age.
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
	CountsFrom  uint64
}

// InForceFrom is the number from which the entry counts. Another message can stand there, so it never says
// which entry this is.
func (e ListEntry) InForceFrom() uint64 {
	if e.CountsFrom != 0 {
		return e.CountsFrom
	}
	return e.Seq
}

// Rights is what route keeps of an entry's rights: their context id, and the projects they hold, of
// which route tells a session each that its next entry drops. A Visibility judges by it what the
// session may see.
type Rights interface {
	Context() string
	Projects() []string
}

// ListDecoder reads an entry on a session's list subject, in the form in which the session side
// stores it.
type ListDecoder interface {
	DecodeList(subject string, header map[string][]string, body []byte) (ListEntry, error)
}

// Answer is visible's answer for one copy.
type Answer = visible.Answer

// Visible's answers.
const (
	// NotNow is a list of private projects that cannot be read: the session is behind.
	NotNow = visible.NotNow
	// Whole is the message as it stands.
	Whole = visible.Whole
	// Cut is the message without what the session may not see: the data visible returns.
	Cut = visible.Cut
	// Withheld is a message the session may not see.
	Withheld = visible.Withheld
	// AnotherSession is an instruction to a session that this one replaced.
	AnotherSession = visible.AnotherSession
)

// Judgement is one question to visible: may Session, whose mailbox gets the copy, see the message by
// Rights? Named is the session whose direct name the message bears: the chain's start for direct mail
// along a chain, the parent for a subagent's subject, and empty for mail of a topic. Replaced are the
// sessions whose direct mail comes to Session along that chain. Copied is the message as internal/visible
// reads it.
type Judgement struct {
	Session  string
	Named    string
	Replaced []string
	Rights   Rights
	Copied   visible.Copy
	Message
}

// Visibility judges how much of one copy one session may see. This package calls it visible. The verdict's data
// and its projects count only with Cut, and its error only with Withheld, where it goes on in Drop.Err: with NotNow
// fan-out obeys the answer alone.
type Visibility interface {
	Judge(j Judgement) visible.Verdict
}

const entryLife = int64(72 * time.Hour)

// Counts are the messages that no Verdict field shows, counted from New on: messages on a subagent's
// subject whose parent cannot be read; daemon instructions to an owned session stored before the
// border, or while no border is set; messages on notifications.agent.<session> for an owned session;
// copies of a role's message, left out since the role's mailbox has the message; and, under every
// name, messages for an owned session of which nobody can tell the first name or the project of the
// text, whoever gets them. In good order Untold stays at zero.
type Counts struct {
	SubagentUndecoded uint64
	BeforeBorder      uint64
	NoBorder          uint64
	AgentName         uint64
	RoleCopies        uint64
	Untold            uint64
}

func (c *Counts) add(held Counts) {
	c.SubagentUndecoded += held.SubagentUndecoded
	c.BeforeBorder += held.BeforeBorder
	c.NoBorder += held.NoBorder
	c.AgentName += held.AgentName
	c.RoleCopies += held.RoleCopies
	c.Untold += held.Untold
}

// Option sets one of route's settings at New.
type Option func(*State)

// InstructionsFrom sets the border of daemon instructions: route copies a message of a daemon's
// instruction lane only if the log stored it at or after from. Without it route copies none.
func InstructionsFrom(from time.Time) Option {
	return func(s *State) { s.border, s.borderSet = from, true }
}

// CheckSources turns on the check of a message's stated source against the subject it came on.
func CheckSources() Option {
	return func(s *State) { s.checkSources = true }
}

// TopicsOf says whose topics route keeps; without it, everybody's. fn has to name each session that Owns may
// ever name, and its answer must not change: route drops another session's topics as it reads the list, and
// Load can bring that list again only under a lower number, which no longer counts.
func TopicsOf(fn func(session string) bool) Option {
	return func(s *State) { s.keeps = fn }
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
// a session, or a closed lane (mailrules.ClosedLane). An event of a private project comes to whoever
// follows it under one of its public names (contracts.PublicSpellings).
type State struct {
	lists   ListDecoder
	visible Visibility
	owns    func(session string) bool
	keeps   func(session string) bool

	border       time.Time
	borderSet    bool
	checkSources bool

	mu       sync.Mutex
	at       uint64
	sessions map[string]*session
	pending  pendingEntries
	index    topicIndex
	counts   Counts

	matched    []string
	recipients map[string]recipient
	order      []string
	held       Counts
}

type session struct {
	current  *ListEntry
	patterns []topicPattern
	toldLost bool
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

// Load takes entries in force at a slice's start. Each counts only from its InForceFrom on: where that
// is above the first message Apply takes, the entry waits until Apply comes to it.
func (s *State) Load(entries []ListEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range entries {
		heap.Push(&s.pending, &e)
	}
}

// ToldLost marks a session whose newest entry a gap has already told lost, so the next entry that
// follows another one than route holds makes no second gap for that loss.
func (s *State) ToldLost(sessionID string) {
	s.sessionOf(sessionID).toldLost = true
}

// Apply takes the next message of the log. A message on a session's list subject changes that
// session's entry from its own number on and gives no copy, but a gap where the list's chain broke
// (unless it is that same entry written back), and a project_removed word for each project the
// entry's rights drop.
// Every other message gives its Verdict. An error is an entry that cannot be read, or a judgement
// visible could not make, and the message can be applied again.
func (s *State) Apply(m Message) (Verdict, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	verdict, err := s.apply(m)
	if err == nil {
		s.at = m.Seq
	}
	return verdict, err
}

func (s *State) apply(m Message) (Verdict, error) {
	listed, onList := strings.CutPrefix(m.Subject, native.SessionListPrefix)
	if !onList {
		s.promote(m.Seq, "")
		return s.route(m)
	}
	s.promote(m.Seq, listed)
	return s.applyEntry(listed, m)
}

func (s *State) sessionOf(id string) *session {
	ss := s.sessions[id]
	if ss == nil {
		ss = &session{}
		s.sessions[id] = ss
	}
	return ss
}

// promote lets each waiting entry count once the log has reached the number from which it counts. The
// message at seq holds listed's own entry itself, so the one of listed that waits for that number is dropped.
func (s *State) promote(seq uint64, listed string) {
	for s.pending.Len() > 0 && s.pending[0].InForceFrom() <= seq {
		next := heap.Pop(&s.pending).(*ListEntry)
		if next.InForceFrom() == seq && next.Session == listed {
			continue
		}
		if ss := s.sessionOf(next.Session); ss.current == nil || ss.current.InForceFrom() < next.InForceFrom() {
			s.setCurrent(next.Session, ss, next)
		}
	}
}

func (s *State) setCurrent(id string, ss *session, e *ListEntry) {
	if len(ss.patterns) > 0 {
		s.index.remove(id, ss.patterns)
		ss.patterns = ss.patterns[:0]
	}
	ss.current = e
	if s.keeps != nil && !s.keeps(id) {
		e.Topics = nil
		return
	}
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
	told := ss.toldLost
	ss.toldLost = false
	s.setCurrent(listed, ss, &e)
	var verdict Verdict
	var reason string
	if prev != nil && prev.WriteID != e.WriteID && e.WriteBefore != prev.WriteID && !told {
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
		gap, err := Gap(end, *judge, native.FanoutGap{Reason: reason, Since: uint64(m.StoredAt / 1e6)}, m.LogID)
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
func (p pendingEntries) Less(i, j int) bool { return p[i].InForceFrom() < p[j].InForceFrom() }
func (p pendingEntries) Swap(i, j int)      { p[i], p[j] = p[j], p[i] }
func (p *pendingEntries) Push(x any)        { *p = append(*p, x.(*ListEntry)) }
func (p *pendingEntries) Pop() any {
	old := *p
	last := old[len(old)-1]
	old[len(old)-1] = nil
	*p = old[:len(old)-1]
	return last
}

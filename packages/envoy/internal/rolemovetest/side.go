package rolemovetest

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const leaseValues = 3

// Side is one side's stores. A test changes the exported fields before a mover reads: Limit is the largest frame that the
// side takes, and 0 for any. LeaderAlone are the ids of the copies for which only the leader was asked. Lacks names the
// messages that the leader has lost with a part of its stream. No reading shows or counts them, and the positions cover
// them all the same. Keeps names those that it cannot delete. Loses does so too, but another server deletes them, and the
// next reading lacks them. ShowsDone has a reading of the log show what the place of the request covers, as a listener may.
type Side struct {
	Gaps        []rolemove.Gap
	Limit       int
	LeaderAlone []string
	Lacks       func(rolemove.Message) bool
	Keeps       func(rolemove.Message) bool
	Loses       func(rolemove.Message) bool
	ShowsDone   bool

	world   *World
	is      rolelease.Side
	silent  bool
	lists   uint8
	streams []*stream
	gone    []rolemove.Message
	holders *holders
	lanes   map[string]rolemove.Lane
	told    []rolelease.Notice
}

// stream is a stream of messages. The log is one with a cutoff for each number, and each stream of role mail one with
// its own. broken has the sequence of each message that no server can read, and says whether anything names its sender.
type stream struct {
	last     uint64
	at       time.Time
	messages []rolemove.Message
	cutoffs  map[uint8][]rolemove.CutoffValue
	broken   map[uint64]bool
}

type holders struct {
	last    uint64
	records map[rolelease.Role]held
	cutoff  []rolemove.CutoffValue
}

type held struct {
	rolemove.Holder
	revision uint64
}

func newSide(w *World, is rolelease.Side) *Side {
	s := &Side{world: w, is: is, holders: &holders{records: map[rolelease.Role]held{}}, lanes: map[string]rolemove.Lane{}}
	streams := 1
	if is == rolelease.SideService {
		streams = int(topology.RoleMailStreams)
	}
	for range streams {
		s.streams = append(s.streams, &stream{cutoffs: map[uint8][]rolemove.CutoffValue{}, broken: map[uint64]bool{}})
	}
	return s
}

func (s *stream) next(w *World) uint64 {
	s.last++
	s.at = w.stamp()
	return s.last
}

// MailStore is the store with the cutoff for a role's messages.
func (s *Side) MailStore(role rolelease.Role) rolemove.Store {
	return s.mailStore(uint8(topology.RoleMailStreamOf(role.Project, role.Name)))
}

func (s *Side) mailStore(number uint8) rolemove.Store {
	if s.is == rolelease.SideListener {
		return rolemove.Store{Kind: rolemove.StoreLog, Number: number}
	}
	return rolemove.Store{Kind: rolemove.StoreMailbox, Number: number}
}

// HolderStore is the store with the holder records and their cutoff.
func (s *Side) HolderStore() rolemove.Store {
	if s.is == rolelease.SideListener {
		return rolemove.Store{Kind: rolemove.StoreClaims}
	}
	return rolemove.Store{Kind: rolemove.StoreLeases}
}

func (s *Side) stream(store rolemove.Store) *stream {
	if store.Kind == rolemove.StoreLog {
		return s.streams[0]
	}
	return s.streams[store.Number]
}

func (s *Side) cutoff(store rolemove.Store) []rolemove.CutoffValue {
	if store == s.HolderStore() {
		return s.holders.cutoff
	}
	return s.stream(store).cutoffs[store.Number]
}

// Cutoff is the last value of a cutoff, and nothing if none stands.
func (s *Side) Cutoff(store rolemove.Store) rolemove.CutoffValue {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	value, _ := newest(s.cutoff(store))
	return value
}

// LoseCutoff takes the last value of a cutoff out of its store.
func (s *Side) LoseCutoff(store rolemove.Store) {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	values := s.cutoff(store)
	if store == s.HolderStore() {
		s.holders.cutoff = values[:max(0, len(values)-1)]
		return
	}
	s.stream(store).cutoffs[store.Number] = values[:max(0, len(values)-1)]
}

// Silence says whether the side gives no answer to a reading.
func (s *Side) Silence(silent bool) {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	s.silent = silent
}

// Send stores a message of a sender as the role's last one, if the cutoff with this revision still is the last one.
func (s *Side) Send(e rolemove.Message, cutoff uint64) rolemove.WriteResult {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	e.Store = s.MailStore(e.Role)
	if s.is == rolelease.SideListener {
		e = inTheLog(e)
	}
	if value, _ := newest(s.cutoff(e.Store)); value.Revision != cutoff {
		return refused("wrong last sequence")
	}
	return s.put(e)
}

// logWindow is how long the log remembers the id of a message. A mailbox takes none again while it has it.
const logWindow = 2 * time.Minute

func (s *Side) put(e rolemove.Message) rolemove.WriteResult {
	to := s.stream(e.Store)
	if i := slices.IndexFunc(to.messages, func(x rolemove.Message) bool {
		return x.StoredID == e.StoredID && (s.is == rolelease.SideService || s.world.now().Sub(x.At) < logWindow)
	}); i >= 0 {
		return done(to.messages[i].Sequence)
	}
	e.Sequence, e.At, e.Subject = to.next(s.world), to.at, e.Role.Mailbox()+"."+e.StoredID
	if s.is == rolelease.SideService {
		e.Mailbox = fmt.Sprintf("mailbox %d", e.Store.Number)
	}
	to.messages = append(to.messages, e)
	return done(e.Sequence)
}

// Mail are the messages that lie unread here, in the order in which they were stored.
func (s *Side) Mail() []rolemove.Message {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	return slices.DeleteFunc(s.mail(), s.isOver)
}

func (s *Side) mail() []rolemove.Message {
	var mail []rolemove.Message
	for _, from := range s.streams {
		mail = append(mail, from.messages...)
	}
	return mail
}

// Take takes each copy of a message away, as a receipt does, and as the word of its end does. It says whether there was
// one.
func (s *Side) Take(which func(rolemove.Message) bool) bool {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	before := len(s.gone)
	for _, from := range s.streams {
		from.messages = slices.DeleteFunc(from.messages, func(e rolemove.Message) bool {
			takes := which(e)
			if takes {
				s.gone = append(s.gone, e)
			}
			return takes
		})
	}
	return len(s.gone) > before
}

// Change changes each message that which names. A mark at the listener takes a sequence of the log, which change gets.
func (s *Side) Change(which func(rolemove.Message) bool, change func(e *rolemove.Message, sequence uint64)) {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	for _, in := range s.streams {
		for i := range in.messages {
			if which(in.messages[i]) {
				change(&in.messages[i], in.next(s.world))
			}
		}
	}
}

// Break makes a message one that the leader lists and that no server can read. knowsSender says whether anything still
// names its sender.
func (s *Side) Break(which func(rolemove.Message) bool, knowsSender bool) {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	for _, in := range s.streams {
		for _, e := range in.messages {
			if which(e) {
				in.broken[e.Sequence] = knowsSender
			}
		}
	}
}

// Holder is who holds a role here, with the revision of the record, 0 for none.
func (s *Side) Holder(role rolelease.Role) (rolemove.Holder, uint64) {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	h := s.holders.records[role]
	return h.Holder, h.revision
}

// SetHolder writes who holds a role over the record with this revision, as a claim does.
func (s *Side) SetHolder(h rolemove.Holder, revision uint64) bool {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	if s.holders.records[h.Lease.Role].revision != revision {
		return false
	}
	s.holders.put(h)
	return true
}

func (h *holders) put(holder rolemove.Holder) uint64 {
	h.last++
	h.records[holder.Lease.Role] = held{holder, h.last}
	return h.last
}

// SetLane puts the record of a lane into the listener's store. Its mark is no proof that somebody has read a message, since
// a mover writes it too. A test that needs such a proof takes the message (Take).
func (s *Side) SetLane(lane rolemove.Lane) {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	lane.Revision = s.lanes[lane.Subject].Revision + 1
	s.lanes[lane.Subject] = lane
}

// Lane is the record of a lane.
func (s *Side) Lane(subject string) rolemove.Lane {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	return s.lanes[subject]
}

// Tell stores a notice in the log, once for each id.
func (s *Side) Tell(notice rolelease.Notice) {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	s.tell(notice)
}

func (s *Side) tell(notice rolelease.Notice) uint64 {
	if !slices.ContainsFunc(s.told, func(n rolelease.Notice) bool { return n.ID == notice.ID }) {
		s.told = append(s.told, notice)
		s.streams[0].next(s.world)
	}
	return s.streams[0].last
}

// Told are the notices of ends in the log, each once.
func (s *Side) Told() []rolelease.Notice {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	return slices.Clone(s.told)
}

// isCovered says whether the place of a request covers a message in the log.
func (s *Side) isCovered(e rolemove.Message, request rolemove.ReadRequest) bool {
	return s.is == rolelease.SideListener && request.Place.Done(e.Sequence, e.At, e.StoredID)
}

// endedAs is the id under which the side still knows a message that was read or has ended. The role service notes the end
// under the id that the copy is stored under, and the copy goes with its name. In the log the copy stays.
func (s *Side) endedAs(e rolemove.Message) string {
	if s.is == rolelease.SideService {
		return e.StoredID
	}
	return cmp.Or(e.Name, rolelease.CopyID(e.Record.From, e.ID, e.Role))
}

func (s *Side) toldOf() []rolemove.Message {
	return slices.DeleteFunc(s.mail(), func(e rolemove.Message) bool {
		end, _ := rolelease.NoticeOf(e.Record, rolelease.EndExpired)
		return !slices.ContainsFunc(s.told, func(n rolelease.Notice) bool { return n.ID == end.ID })
	})
}

// isOver says whether the lanes of a message's role are done with it. A mover marks them so for what it has carried over.
func (s *Side) isOver(e rolemove.Message) bool {
	hasLane := false
	for _, lane := range s.lanes {
		if lane.Role == e.Role && lane.Through < e.Sequence {
			return false
		}
		hasLane = hasLane || lane.Role == e.Role
	}
	return hasLane
}

// Read implements rolemove.Side.
func (s *Side) Read(_ context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	s.world.mu.Lock()
	defer s.world.mu.Unlock()
	if s.silent {
		return rolemove.SideRead{Cause: "no answer"}
	}
	isOurs := func(role rolelease.Role) bool {
		return slices.Contains(request.Small, role.Key()) == (s.world.Group == bus.RoleGroupSmall)
	}
	read := rolemove.SideRead{State: rolemove.ReadFound}
	for _, gap := range s.Gaps {
		if isOurs(gap.Role) {
			read.Gaps = append(read.Gaps, gap)
		}
	}
	for number := range uint8(topology.RoleMailStreams) {
		store := s.mailStore(number)
		read.Cutoffs = append(read.Cutoffs, rolemove.CutoffRead{Store: store, Values: slices.Clone(s.cutoff(store)), Keeps: 1})
	}
	keeps := 1
	if s.is == rolelease.SideService {
		keeps = leaseValues
	}
	read.Cutoffs = append(read.Cutoffs, rolemove.CutoffRead{Store: s.HolderStore(), Values: slices.Clone(s.holders.cutoff), Keeps: keeps})
	s.lists++
	for i := range uint8(topology.RoleMailStreams) {
		store := s.mailStore((i + s.lists) % uint8(topology.RoleMailStreams))
		from := s.stream(store)
		position := rolemove.Position{Store: store, Sequence: from.last, At: from.at}
		for _, e := range from.messages {
			isLeftOut := s.isCovered(e, request) && !s.ShowsDone
			if !isOurs(e.Role) || e.Store != store || isLeftOut || s.Lacks != nil && s.Lacks(e) {
				continue
			}
			if s.isOver(e) {
				continue
			}
			position.Listed++
			knowsSender, isBroken := from.broken[e.Sequence]
			switch {
			case !isBroken:
				read.Messages = append(read.Messages, e)
				position.Read++
			case s.is == rolelease.SideService:
				u := rolemove.Unreadable{
					Role: e.Role, StoredID: e.StoredID, Store: e.Store, Sequence: 1, Subject: e.Subject, Ended: e.Outcome.EndedIn(e.Mailbox),
					LeaderAlone: slices.Contains(s.LeaderAlone, e.StoredID),
				}
				if knowsSender {
					u.ID, u.From = e.ID, e.Record.From.Session
				}
				read.Unreadable = append(read.Unreadable, u)
			}
		}
		read.Positions = append(read.Positions, position)
		if s.is == rolelease.SideListener {
			from.next(s.world)
		}
	}
	for _, sent := range request.Sent {
		if slices.ContainsFunc(slices.Concat(s.gone, s.toldOf()), func(e rolemove.Message) bool { return s.endedAs(e) == sent.ID && !s.isCovered(e, request) }) {
			read.Ended = append(read.Ended, sent.ID)
		}
	}
	slices.SortStableFunc(read.Messages, func(a, b rolemove.Message) int { return a.First.Compare(b.First) })
	for _, role := range slices.SortedFunc(maps.Keys(s.holders.records), func(a, b rolelease.Role) int { return strings.Compare(a.Key(), b.Key()) }) {
		if isOurs(role) {
			read.Holders = append(read.Holders, s.holders.records[role].Holder)
		}
	}
	for _, subject := range slices.Sorted(maps.Keys(s.lanes)) {
		if lane := s.lanes[subject]; isOurs(lane.Role) {
			read.Lanes = append(read.Lanes, lane)
		}
	}
	return read
}

func (s *Side) conditionHolds(own rolemove.OwnCutoff) bool {
	value, stands := newest(s.cutoff(own.Store))
	return stands && value.Revision == own.Revision
}

// WriteCutoff implements rolemove.Side.
func (s *Side) WriteCutoff(_ context.Context, write rolemove.CutoffWrite) rolemove.WriteResult {
	return s.world.write(rolemove.Action{Kind: rolemove.ActionCutoff, Side: s.is, Cutoff: write}, func() rolemove.WriteResult {
		values := s.cutoff(write.Store)
		if value, _ := newest(values); value.Revision != write.Over {
			return refused("wrong last sequence")
		}
		value := rolemove.CutoffValue{Number: write.Number, At: s.world.stamp()}
		switch write.Store.Kind {
		case rolemove.StoreClaims, rolemove.StoreLeases:
			s.holders.last++
			value.Revision = s.holders.last
			keeps := 1
			if write.Store.Kind == rolemove.StoreLeases {
				keeps = leaseValues
			}
			values = append(slices.Clone(values), value)
			s.holders.cutoff = values[max(0, len(values)-keeps):]
		case rolemove.StoreMailbox:
			in := s.stream(write.Store)
			value.Revision, value.Subject = in.next(s.world), fmt.Sprintf("cutoff.%d", write.Number)
			if slices.ContainsFunc(values, func(v rolemove.CutoffValue) bool { return v.Subject == value.Subject }) {
				return refused("maximum messages per subject exceeded")
			}
			in.cutoffs[write.Store.Number] = append(slices.Clone(values), value)
		case rolemove.StoreLog:
			value.Revision = s.streams[0].next(s.world)
			s.streams[0].cutoffs[write.Store.Number] = []rolemove.CutoffValue{value}
		}
		return done(value.Revision)
	})
}

// WriteCopy implements rolemove.Side.
func (s *Side) WriteCopy(_ context.Context, write rolemove.CopyWrite) rolemove.WriteResult {
	return s.world.write(rolemove.Action{Kind: rolemove.ActionCopy, Side: s.is, Copy: write}, func() rolemove.WriteResult {
		if _, err := rolelease.EncodeCopy(write.Message.Record); err != nil {
			return refused(err.Error())
		}
		switch {
		case write.Message.Name == "":
			return refused("the copy has no name")
		case write.Cutoff.Store != write.Message.Store || write.Message.Store != s.MailStore(write.Message.Role):
			return refused("the copy names a cutoff that is not its role's")
		case !s.conditionHolds(write.Cutoff):
			return refused("wrong last sequence")
		case s.Limit > 0 && len(write.Message.Frame) > s.Limit:
			return refused("message size exceeds maximum allowed")
		case s.is == rolelease.SideService && slices.ContainsFunc(s.stream(write.Cutoff.Store).messages, func(e rolemove.Message) bool { return e.StoredID == write.Message.StoredID }):
			return refused("maximum messages per subject exceeded")
		}
		if s.is == rolelease.SideListener {
			return s.put(inTheLog(write.Message))
		}
		return s.put(write.Message)
	})
}

// WriteNotice implements rolemove.Side.
func (s *Side) WriteNotice(_ context.Context, write rolemove.NoticeWrite) rolemove.WriteResult {
	if s.is == rolelease.SideService {
		return wrongSide()
	}
	return s.world.write(rolemove.Action{Kind: rolemove.ActionNotice, Side: s.is, Notice: write}, func() rolemove.WriteResult {
		if !s.conditionHolds(write.Cutoff) {
			return refused("wrong last sequence")
		}
		return done(s.tell(write.Notice))
	})
}

// WriteHolder implements rolemove.Side. The listeners take the person of a holder and what it sees from their own record of
// the session, so what a mover writes of both does not arrive there.
func (s *Side) WriteHolder(_ context.Context, write rolemove.HolderWrite) rolemove.WriteResult {
	return s.world.write(rolemove.Action{Kind: rolemove.ActionHolder, Side: s.is, Holder: write}, func() rolemove.WriteResult {
		if _, err := rolelease.EncodeLease(write.Holder.Lease); err != nil {
			return refused(err.Error())
		}
		if !s.conditionHolds(write.Cutoff) {
			return refused("wrong last sequence")
		}
		h := write.Holder
		if s.is == rolelease.SideListener && h.Lease.Holder != nil {
			holder := *h.Lease.Holder
			holder.Principal, holder.Sees = "", rolelease.Visibility{}
			h.Lease.Holder = &holder
		}
		return done(s.holders.put(h))
	})
}

// Delete implements rolemove.Side.
func (s *Side) Delete(_ context.Context, write rolemove.MailDelete) rolemove.WriteResult {
	if s.is == rolelease.SideListener {
		return wrongSide()
	}
	return s.world.write(rolemove.Action{Kind: rolemove.ActionDelete, Side: s.is, Delete: write}, func() rolemove.WriteResult {
		in := s.stream(write.Store)
		is := func(e rolemove.Message) bool { return e.Subject == write.Subject }
		if i := slices.IndexFunc(in.messages, is); i >= 0 {
			e := in.messages[i]
			_, isBroken := in.broken[e.Sequence]
			loses := s.Loses != nil && s.Loses(e)
			if loses {
				in.messages = slices.DeleteFunc(in.messages, is)
			}
			if loses || isBroken || s.Keeps != nil && s.Keeps(e) {
				return rolemove.WriteResult{
					State: rolemove.WriteRefused, Failure: rolemove.FailureCopyStays, Cause: "the leader lists the copy and cannot delete it",
				}
			}
		}
		in.messages = slices.DeleteFunc(in.messages, is)
		cutoffs := in.cutoffs[write.Store.Number]
		in.cutoffs[write.Store.Number] = slices.DeleteFunc(slices.Clone(cutoffs), func(v rolemove.CutoffValue) bool { return v.Subject == write.Subject })
		return done(in.last)
	})
}

// MarkLane implements rolemove.Side.
func (s *Side) MarkLane(_ context.Context, write rolemove.LaneWrite) rolemove.WriteResult {
	if s.is == rolelease.SideService {
		return wrongSide()
	}
	return s.world.write(rolemove.Action{Kind: rolemove.ActionLane, Side: s.is, Lane: write}, func() rolemove.WriteResult {
		lane := s.lanes[write.Subject]
		if lane.Revision != write.Revision {
			return refused("wrong last sequence")
		}
		s.lanes[write.Subject] = rolemove.Lane{Role: lane.Role, Subject: lane.Subject, Revision: lane.Revision + 1, Through: write.Through}
		return done(lane.Revision + 1)
	})
}

// EndUnread implements rolemove.Side. The notice lies in the listeners' log, as each one does.
func (s *Side) EndUnread(_ context.Context, unread rolemove.Unreadable) rolemove.WriteResult {
	if s.is == rolelease.SideListener {
		return wrongSide()
	}
	return s.world.write(rolemove.Action{Kind: rolemove.ActionEnd, Side: s.is, End: unread}, func() rolemove.WriteResult {
		in := s.stream(unread.Store)
		for i, e := range in.messages {
			knowsSender, isBroken := in.broken[e.Sequence]
			if !isBroken || e.StoredID != unread.StoredID {
				continue
			}
			if e.Outcome.EndedIn(e.Mailbox) {
				return done(in.last)
			}
			in.messages[i].Outcome = &rolelease.Outcome{
				Answer: rolelease.SendAnswer{Result: rolelease.SendStored}, Mailbox: e.Mailbox, Ended: rolelease.EndExpired, Sequence: unread.Sequence, EndedAt: s.world.now(),
			}
			if notice, somebody := rolelease.NoticeOf(e.Record, rolelease.EndExpired); somebody && knowsSender {
				s.world.Listener.tell(notice)
			}
			return done(in.last)
		}
		return refused("the leader has no such copy any more")
	})
}

// NewMessage is a message that a session sends to a role. The same words give the same message, also on another side.
func NewMessage(to rolelease.Role, session, id string, at time.Time) rolemove.Message {
	return NewMessageFrom(rolelease.Sender{Kind: rolelease.CallerSession, Session: session}, to, id, at)
}

// NewMessageFrom is a message that any sender sends to a role.
func NewMessageFrom(from rolelease.Sender, to rolelease.Role, id string, at time.Time) rolemove.Message {
	return rolemove.Message{
		Role: to, ID: id, First: at.UTC().Truncate(time.Millisecond),
		Record: recordOf(from, to, id, rolelease.CopyRecord{
			Origin: "notifications.envoy.role." + to.Name, Mentions: rolelease.Mentions{Placed: true},
			NoticeID: digest("notice", from.Session, id, to.Key())[:32], NoticeEventID: digest("event", from.Session, id, to.Key())[:32],
		}),
		StoredID: rolelease.CopyID(from, id, to), Frame: []byte(id),
	}
}

func recordOf(from rolelease.Sender, to rolelease.Role, id string, said rolelease.CopyRecord) rolelease.CopyRecord {
	record, err := rolelease.NewCopy(rolelease.Message{
		To: to, From: from, ID: id, Origin: said.Origin, Mentions: said.Mentions,
		Public:   func(string) rolelease.Answer { return rolelease.Yes },
		NoticeID: said.NoticeID, NoticeEventID: said.NoticeEventID, DaemonLane: "notifications.envoy.kept.daemon." + to.Project + "." + to.Key(),
	})
	if err != nil {
		panic(err)
	}
	record.Move = said.Move
	return record
}

// inTheLog is a copy as the listeners read it. The log keeps no sender beside the text, and that one names the session at
// most: an operator and a daemon become that session, and somebody without one becomes nobody.
func inTheLog(e rolemove.Message) rolemove.Message {
	from := rolelease.Sender{Kind: rolelease.CallerUnnamed}
	if e.Record.From.Session != "" {
		from = rolelease.Sender{Kind: rolelease.CallerSession, Session: e.Record.From.Session}
	}
	if from != e.Record.From && e.Record.From.Kind != rolelease.CallerDispatch {
		e.Record = recordOf(from, e.Role, e.ID, e.Record)
	}
	return e
}

func digest(words ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(words, "\x00")))
	return hex.EncodeToString(sum[:])
}

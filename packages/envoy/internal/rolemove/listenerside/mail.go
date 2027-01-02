package listenerside

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"strings"
	"time"
	"unique"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const keptForMark = ".cursor."

type mail struct {
	subject string
	seq     uint64
	at      time.Time
	first   time.Time
	role    rolelease.Role
	mark    string
	session string
	msgID   string
	id      string
	sender  string
	event   string
	move    uint64
	name    string
	carried bool
	read    bool
	*text
}

type text struct {
	stored bus.StoredMessage
	item   contracts.Envelope
	frame  []byte
	notice bus.NoticeIdentity
}

func shared(name string) string { return unique.Make(name).Value() }

func logStores() iter.Seq[uint8] {
	return func(yield func(uint8) bool) {
		for number := range uint8(topology.RoleMailStreams) {
			if !yield(number) {
				return
			}
		}
	}
}

func numberOf(role rolelease.Role) uint8 {
	return uint8(topology.RoleMailStreamOf(role.Project, role.Name))
}

func isMark(subject string) bool {
	rest, kept := strings.CutPrefix(subject, bus.KeptRoleForPrefix)
	minutes, _, found := strings.Cut(rest, keptForMark)
	return strings.HasPrefix(subject, bus.KeptCursorPrefix) || kept && found && !strings.Contains(minutes, ".")
}

func laneOfMark(subject string) string {
	if role, ordinary := strings.CutPrefix(subject, bus.KeptCursorPrefix); ordinary {
		return bus.KeptRoleSubject(role)
	}
	return strings.Replace(subject, keptForMark, ".role.", 1)
}

func markOf(lane string) (subject string, ok bool) {
	role, keepFor, ok := bus.ParseKeptRoleSubject(lane)
	switch {
	case !ok:
		return "", false
	case keepFor > 0:
		return bus.KeptRoleForCursorSubject(keepFor, role), true
	}
	return bus.KeptRoleCursorSubject(role), true
}

func roleNamed(name string) (rolelease.Role, error) {
	claim, err := contracts.RoleClaimOf(name)
	if err != nil {
		return rolelease.Role{}, err
	}
	return rolelease.ParseRole(claim.Key)
}

func roleOfMark(subject string) rolelease.Role {
	name, _, _ := bus.ParseKeptRoleSubject(laneOfMark(subject))
	role, _ := roleNamed(name)
	return role
}

func readMail(f found) (*mail, *rolemove.Gap) {
	name, _, lane := bus.ParseKeptRoleSubject(f.subject)
	session := contracts.SubjectSession(f.subject)
	if !lane && session == "" {
		return nil, nil
	}
	frame, refusal := copyrules.ReadStoredFrame(f.subject, f.data)
	if !lane {
		if name = frame.Role(); refusal != "" || name == "" {
			return nil, nil
		}
	}
	role, err := roleNamed(name)
	if err != nil {
		return nil, &rolemove.Gap{Stream: bus.Stream, First: f.seq, Last: f.seq}
	}
	t := &text{frame: f.data, item: frame.Envelope(), stored: bus.StoredMessage{
		Subject: f.subject, Sequence: f.seq, Time: f.at, Data: f.data, MsgID: f.header.Get(nats.MsgIdHdr), Keep: bus.KeepOf(f.subject, f.header),
	}}
	if t.stored.Keep.RoleCopy != "" || lane && bus.WithdrawnKeptFrame(t.stored, t.item, name) {
		return nil, nil
	}
	m := &mail{
		subject: shared(f.subject), seq: f.seq, at: f.at, first: bus.KeptCopyStart(t.stored), role: rolelease.Role{Project: shared(role.Project), Name: shared(role.Name)},
		session: shared(session), msgID: t.stored.MsgID, id: cmp.Or(sentID(t.stored, t.item, name), t.stored.MsgID), sender: shared(t.item.SourceSession), event: t.item.EventID, text: t,
	}
	if lane {
		mark, _ := markOf(f.subject)
		m.mark, m.name = shared(mark), f.header.Get(native.RoleMoveNameHeader)
	}
	m.move, _ = native.ParseRoleGroupNumber(f.header.Get(native.RoleMoveHeader))
	t.notice = bus.NoticeIdentity{Nonce: id.New(), EventID: id.New()}
	if _, unreadable := frame.RoleFrame(); unreadable == nil && (t.item.DedupeKey != m.id || t.item.HolderEpoch != nil) {
		t.item.DedupeKey, t.item.HolderEpoch = m.id, nil
		if said, err := json.Marshal(t.item); err == nil {
			t.frame = said
		}
	}
	return m, nil
}

func sentID(stored bus.StoredMessage, item contracts.Envelope, name string) string {
	key := cmp.Or(stored.Keep.Key, item.DedupeKey)
	if original, _, taken := bus.KeptFrameOriginal(stored, item, name); taken && original != "" {
		key = original
	}
	return strings.TrimPrefix(key, contracts.RoleForwardDedupePrefix)
}

func (m *mail) same(other *mail) bool {
	return m.role == other.role && m.sender == other.sender && (m.id == other.id || m.event != "" && m.event == other.event) && m.sharesMove(other)
}

func (m *mail) sharesMove(other *mail) bool {
	if m.mark != "" && other.mark != "" {
		return m.move == other.move && (m.move == 0 || m.name == other.name)
	}
	lane, forward := m, other
	if lane.mark == "" {
		lane, forward = forward, lane
	}
	return (lane.move == 0 || lane.seq < forward.seq) && lane.sharesName(forward)
}

func (m *mail) moved() bool { return m.move > 0 || m.carried }

func (m *mail) sharesName(other *mail) bool {
	return m.name == other.name || m.name == "" || other.name == "" || !m.moved() && !other.moved()
}

func (m *mail) carriedBy(records []bus.StoredTakeoverRecord) bool {
	return m.session != "" && slices.ContainsFunc(records, func(r bus.StoredTakeoverRecord) bool {
		if r.Record.Previous != m.session {
			return false
		}
		if _, all := bus.TakeoverSuccessor(r.Subject); !all {
			if role, err := roleNamed(r.Record.Role); err != nil || role != m.role {
				return false
			}
		}
		return m.seq < r.Record.Next || r.Record.Finished && m.seq < r.Sequence
	})
}

func (l *logRead) nameForwards() {
	copies := map[twin]string{}
	for _, m := range l.mail {
		if m.move > 0 && m.mark != "" && m.event != "" {
			copies[twin{m.role, m.sender, m.event}] = m.name
		}
	}
	for _, m := range l.mail {
		if name := copies[twin{m.role, m.sender, m.event}]; m.session != "" && name != "" {
			m.name, m.carried = name, true
		}
	}
}

type question struct {
	group     contracts.CutoffGroup
	small     map[string]bool
	place     rolelease.Place
	cutoffs   map[uint8]uint64
	takeovers []bus.StoredTakeoverRecord
	over      passedOver
}

func (q question) asks(role rolelease.Role) bool {
	return q.small[role.Key()] == (q.group == contracts.CutoffSmall)
}

func (l *logRead) waiting(q question) []*mail {
	waiting, asked := make([]*mail, 0, len(l.mail)), map[rolelease.Role]bool{}
	for _, m := range l.mail {
		asks, known := asked[m.role]
		if !known {
			asks = q.asks(m.role)
			asked[m.role] = asks
		}
		if asks && !q.place.Done(m.seq, m.at, m.msgID) && (m.read || !m.carriedBy(q.takeovers)) {
			waiting = append(waiting, m)
		}
	}
	return waiting
}

type judged struct {
	*mail
	end    *rolemove.End
	notice bus.NoticeIdentity
}

func (l *logRead) unread(q question, waiting []*mail) (owed []judged, unknown []string, open map[*mail]bool) {
	byID, byEvent := map[string][]*mail{}, map[string][]*mail{}
	open = map[*mail]bool{}
	for _, m := range waiting {
		if m.read {
			continue
		}
		end, notice, standing := l.standing(m, q.cutoffs[numberOf(m.role)])
		switch standing {
		case bus.KeptDone:
			continue
		case bus.KeptUnknown:
			unknown, open[m] = append(unknown, m.subject), true
			continue
		}
		owed = append(owed, judged{m, end, notice})
		byID[m.id], byEvent[m.event] = append(byID[m.id], m), append(byEvent[m.event], m)
	}
	done := map[*mail]bool{}
	for _, m := range waiting {
		if !m.read || len(owed) == 0 {
			continue
		}
		for _, twins := range [][]*mail{byID[m.id], byEvent[m.event]} {
			for _, other := range twins {
				done[other] = done[other] || m.same(other)
			}
		}
	}
	owed = slices.DeleteFunc(owed, func(m judged) bool { return done[m.mail] })
	for _, m := range owed {
		if m.end == nil {
			open[m.mail] = true
		}
	}
	slices.SortFunc(owed, func(a, b judged) int { return cmp.Compare(a.seq, b.seq) })
	owed = once(owed)
	slices.SortStableFunc(owed, func(a, b judged) int { return a.first.Compare(b.first) })
	return owed, unknown, open
}

func once(owed []judged) []judged {
	kept := owed[:0]
	byID, byEvent := map[string][]int{}, map[string][]int{}
	for _, m := range owed {
		twin := slices.IndexFunc(slices.Concat(byID[m.id], byEvent[m.event]), func(at int) bool { return kept[at].same(m.mail) })
		if twin >= 0 {
			at := slices.Concat(byID[m.id], byEvent[m.event])[twin]
			if kept[at].end == nil && m.end != nil || kept[at].mark == "" && m.mark != "" && kept[at].end == nil {
				kept[at] = m
			}
			continue
		}
		byID[m.id] = append(byID[m.id], len(kept))
		if m.event != "" {
			byEvent[m.event] = append(byEvent[m.event], len(kept))
		}
		kept = append(kept, m)
	}
	return kept
}

func (l *logRead) standing(m *mail, cutoff uint64) (*rolemove.End, bus.NoticeIdentity, bus.KeptStanding) {
	none := bus.NoticeIdentity{}
	if m.mark == "" {
		return nil, none, bus.KeptOwed
	}
	lane := l.markBefore(m.mark, cutoff)
	if lane.unread {
		return nil, none, bus.KeptUnknown
	}
	standing := lane.cursor.Standing(m.seq)
	if standing != bus.KeptOwed {
		return nil, none, standing
	}
	reason, notice := lane.cursor.DeadLetter, lane.cursor.Notice
	if lane.cursor.Claiming != m.seq {
		at := slices.IndexFunc(lane.cursor.Gaps, func(gap bus.KeptGap) bool { return gap.Unconfirmed == m.seq })
		if at < 0 {
			return nil, none, standing
		}
		reason, notice = lane.cursor.Gaps[at].DeadLetter, lane.cursor.Gaps[at].Notice
	}
	if reason == "" {
		return nil, none, standing
	}
	return &rolemove.End{Reason: reason, Store: rolemove.Store{Kind: rolemove.StoreLog, Number: numberOf(m.role)}, Sequence: lane.seq}, notice, standing
}

func (l *logRead) unreadable(q question, role rolelease.Role, lane string, positions []rolemove.Position) (gaps []rolemove.Gap) {
	mark, _ := markOf(lane)
	before := l.markBefore(mark, q.cutoffs[numberOf(role)])
	for _, seq := range q.over.among {
		switch last := len(gaps) - 1; {
		case !before.unread && before.cursor.Standing(seq) == bus.KeptDone:
		case last >= 0 && gaps[last].Last+1 == seq:
			gaps[last].Last = seq
		default:
			gaps = append(gaps, rolemove.Gap{Role: role, Stream: bus.Stream, First: seq, Last: seq})
		}
	}
	if len(gaps) > 0 || len(q.over.among) == 0 {
		positions[numberOf(role)].Listed += int(q.over.counts[lane])
	}
	return gaps
}

func (l *logRead) hold(ctx context.Context, owed []judged) error {
	reads, reading := errgroup.WithContext(ctx)
	reads.SetLimit(atOnce)
	for _, m := range owed {
		if m.text != nil {
			continue
		}
		reads.Go(func() error {
			f, err := l.from.at(reading, m.seq)
			if err != nil {
				return fmt.Errorf("read message %d on %s once more: %w", m.seq, m.subject, err)
			}
			again, _ := readMail(f)
			if again == nil || f.subject != m.subject {
				return fmt.Errorf("message %d is no longer the one on %s that was read before", m.seq, m.subject)
			}
			m.text = again.text
			return nil
		})
	}
	if err := reads.Wait(); err != nil {
		return err
	}
	texts := map[*mail]*text{}
	for _, m := range owed {
		if m.end != nil && m.notice.Nonce != "" && m.notice.EventID != "" {
			m.text.notice = m.notice
		}
		texts[m.mail] = m.text
	}
	for _, m := range l.mail {
		if m.text != nil {
			m.text = texts[m]
		}
	}
	return nil
}

func (l *logRead) lanes(q question) (lanes []rolemove.Lane, gaps []rolemove.Gap) {
	marks := map[string]rolelease.Role{}
	for subject := range l.marks {
		marks[subject] = roleOfMark(subject)
	}
	for _, m := range l.mail {
		if m.mark != "" {
			marks[m.mark] = m.role
		}
	}
	for subject, role := range marks {
		if role == (rolelease.Role{}) || !q.asks(role) {
			continue
		}
		lane, newest := laneOfMark(subject), l.markBefore(subject, 0)
		cursor := newest.cursor
		lanes = append(lanes, rolemove.Lane{
			Role: role, Subject: lane, Revision: newest.seq, Through: cursor.Kept,
			Open: newest.unread || len(cursor.Gaps) > 0 || cursor.Claiming != 0 || cursor.ForwardUnconfirmed != 0,
		})
		before := l.markBefore(subject, q.cutoffs[numberOf(role)])
		for _, gap := range before.cursor.Gaps {
			state := rolemove.ReadFound
			if gap.Cursor != 0 || q.over.counts[lane] > 0 {
				state = rolemove.ReadUnknown
			}
			gaps = append(gaps, rolemove.Gap{Role: role, Stream: bus.Stream, First: gap.From, Last: gap.Through, State: state})
		}
	}
	slices.SortFunc(lanes, func(a, b rolemove.Lane) int { return cmp.Compare(a.Subject, b.Subject) })
	slices.SortFunc(gaps, func(a, b rolemove.Gap) int {
		return cmp.Or(cmp.Compare(a.Role.Key(), b.Role.Key()), cmp.Compare(a.First, b.First))
	})
	return lanes, append(gaps, l.unnamed...)
}

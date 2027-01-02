package rolemove

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

func storesOf(side rolelease.Side) []Store { return append(mailStores(side), holderStore(side)) }

func mailStores(side rolelease.Side) []Store {
	stores := make([]Store, 0, topology.RoleMailStreams+1)
	for number := range topology.RoleMailStreams {
		stores = append(stores, mailStore(side, number))
	}
	return stores
}

func mailStore(side rolelease.Side, number topology.RoleMailStream) Store {
	if side == rolelease.SideListener {
		return Store{Kind: StoreLog, Number: uint8(number)}
	}
	return Store{Kind: StoreMailbox, Number: uint8(number)}
}

func storeOf(side rolelease.Side, role rolelease.Role) Store {
	return mailStore(side, topology.RoleMailStreamOf(role.Project, role.Name))
}

func holderStore(side rolelease.Side) Store {
	if side == rolelease.SideListener {
		return Store{Kind: StoreClaims}
	}
	return Store{Kind: StoreLeases}
}

// with is a copy of the map with one more entry, so that a state that somebody keeps never changes.
func with[V any](values map[Store]V, store Store, value V) map[Store]V {
	next := maps.Clone(values)
	if next == nil {
		next = map[Store]V{}
	}
	next[store] = value
	return next
}

// isForeign says whether another mover wrote a cutoff that holds back the writes of holders. Two starts after two
// different records can have one number, and a late write of the one must not pass on the cutoff of the other. So there a
// cutoff is the mover's own only by the revision that the store named. In step 9 the writes of two movers are the same.
func (m *mover) isForeign(store Store, newest CutoffValue) bool {
	return (store.Kind == StoreClaims || store.Kind == StoreLeases) && m.Step != StepClean && newest.Number > 0 &&
		m.Cuts[store].Revision != newest.Revision
}

// cut gives the writes that are missing until these stores hold cutoffs with this number alone, and else notes them as
// the mover's own. It names a cutoff with a higher number, which another mover has written.
func (m *mover) cut(side rolelease.Side, number uint64, stores ...Store) (plan []Action, higher string) {
	cuts := m.Cuts
	for _, c := range m.side(side).Cutoffs {
		if !slices.Contains(stores, c.Store) {
			continue
		}
		var newest CutoffValue
		if n := len(c.Values); n > 0 {
			newest = c.Values[n-1]
		}
		if newest.Number > number {
			return nil, fmt.Sprintf("the cutoff in %s has the number %d, above %d", c.Store, newest.Number, number)
		}
		own := 0
		for _, v := range slices.Backward(c.Values) {
			if v.Number != number || m.isForeign(c.Store, newest) {
				break
			}
			own++
		}
		if newest.Number == 0 && c.Store == holderStore(side) && !m.mayGoOver(newest.Revision, c.Store) {
			plan = append(plan, Action{Kind: ActionCutoff, Side: side, Cutoff: CutoffWrite{Store: c.Store, Over: newest.Revision}})
			continue
		}
		if own > 0 {
			cuts = with(cuts, c.Store, OwnCutoff{Store: c.Store, Number: number, Revision: newest.Revision})
		}
		for range c.Keeps - own {
			plan = append(plan, Action{Kind: ActionCutoff, Side: side, Cutoff: CutoffWrite{Store: c.Store, Number: number, Over: newest.Revision}})
		}
		for _, v := range c.Values[:len(c.Values)-own] {
			if c.Store.Kind == StoreMailbox && !v.Foreign {
				plan = append(plan, Action{Kind: ActionDelete, Side: side, Delete: MailDelete{Store: c.Store, Subject: v.Subject}})
			}
		}
	}
	m.Cuts = cuts
	return plan, ""
}

// mayGoOver says whether a number may go over an empty cutoff of the holders. Where none stands, the mover may be a late
// one that nothing holds back, and its lower number would hide that from everybody who reads it. So it writes an empty
// value of its own first, then it looks at the group's record, and then its number goes over just that value. The look is
// the one that each step takes at the record before it asks here.
func (m *mover) mayGoOver(revision uint64, store Store) bool {
	return revision > 0 && m.Empty[store] == revision
}

func (m *mover) highestCutoff() uint64 {
	var highest uint64
	for _, side := range m.in.Sides {
		for _, c := range side.Cutoffs {
			for _, v := range c.Values {
				highest = max(highest, v.Number)
			}
		}
	}
	return highest
}

// cutoffStands notes a cutoff that was written. A further write of it goes over just that value.
func (m *mover) cutoffStands(a Action, revision uint64) {
	store := a.Cutoff.Store
	if a.Cutoff.Number == 0 {
		m.Empty = with(m.Empty, store, revision)
		return
	}
	m.Cuts = with(m.Cuts, store, OwnCutoff{Store: store, Number: a.Cutoff.Number, Revision: revision})
	if len(m.Plan) > 0 && m.Plan[0].Kind == ActionCutoff && m.Plan[0].Cutoff.Store == store {
		m.Plan = slices.Clone(m.Plan)
		m.Plan[0].Cutoff.Over = revision
	}
}

// firstCutoff is the place behind which everything in the log is new: the first of the mover's cutoffs there.
func (m *mover) firstCutoff() rolelease.Place {
	var first rolelease.Place
	for _, c := range m.side(rolelease.SideListener).Cutoffs {
		if c.Store.Kind != StoreLog || len(c.Values) == 0 {
			continue
		}
		if v := c.Values[len(c.Values)-1]; first.Number == 0 || v.Revision < first.Number {
			first = rolelease.Place{Number: v.Revision, At: v.At}
		}
	}
	return first
}

// unfit says what on the sides stands in the way of a move, as its start asks and as the stop asks once more.
func (m *mover) unfit() []string {
	var all []string
	here := m.side(m.Leaving)
	for _, h := range here.Holders {
		holder := h.Lease.Holder
		switch {
		case holder == nil:
		case h.Lease.Epoch == 0 || holder.ClaimedAt.IsZero():
			all = append(all, fmt.Sprintf("the record of the role %s has no epoch, or no time of its claim", h.Lease.Role.Key()))
		case m.Leaving == rolelease.SideService && holder.Context != "":
			all = append(all, fmt.Sprintf("a native session holds the role %s, and the listeners cannot serve it", h.Lease.Role.Key()))
		}
	}
	for _, g := range here.Gaps {
		if g.State != ReadFound {
			all = append(all, fmt.Sprintf("the role %s has unread messages in %s from %d to %d that cannot be read", g.Role.Key(), g.Stream, g.First, g.Last))
		}
	}
	for _, u := range here.Unreadable {
		if !u.Ended && (u.LeaderAlone || !slices.Contains(m.Leave, u.StoredID)) {
			all = append(all, cannotBeRead(u))
		}
	}
	for _, role := range m.Held {
		if !slices.ContainsFunc(here.Holders, func(h Holder) bool { return h.Lease.Role == role }) {
			all = append(all, fmt.Sprintf("the leader of the leases has no record of the role %s any more, and this mover has seen its holder", role.Key()))
		}
	}
	return all
}

func cannotBeRead(u Unreadable) string {
	if u.LeaderAlone {
		return fmt.Sprintf("the leader of %s cannot read the copy %s for the role %s, and not each other server was asked for it: the message %q of the sender %q", u.Store, u.StoredID, u.Role.Key(), u.ID, u.From)
	}
	return fmt.Sprintf("no server of %s can read the copy %s for the role %s: the message %q of the sender %q", u.Store, u.StoredID, u.Role.Key(), u.ID, u.From)
}

// missing says which store of a side lists more messages than its reading has, beside the copies that it names as
// unreadable.
func (m *mover) missing(side rolelease.Side) string {
	named := map[Store]int{}
	for _, u := range m.side(side).Unreadable {
		named[u.Store]++
	}
	for _, p := range m.side(side).Positions {
		if p.Read+named[p.Store] < p.Listed {
			return fmt.Sprintf("the leader lists %d unread messages in %s, and gives %d of them", p.Listed, p.Store, p.Read)
		}
	}
	return ""
}

// nameOf names a message on both sides: by its sender, the sender's id and the role. A copy has the name that its mover
// gave it, since the log shows less of its sender.
func nameOf(e Message) string {
	return cmp.Or(e.Name, rolelease.CopyID(e.Record.From, e.ID, e.Role))
}

func namesOf(messages []Message) map[string]bool {
	names := map[string]bool{}
	for _, e := range messages {
		names[nameOf(e)] = true
	}
	return names
}

// copyIDOf is the id of a copy. Without the key a session could guess it, and each try has ids of its own.
func copyIDOf(key []byte, move uint64, name string) string {
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "envoy-role-move-copy-v1 %d %s", move, name)
	return hex.EncodeToString(mac.Sum(nil))
}

// copyID is the id of this mover's copy of a message. The clean-up has ids of its own: the listeners pass over a first copy
// that the record names as void, and a deletion of a first copy in a mailbox can still land.
func (m *mover) copyID(name string) string {
	if m.cleansUp() {
		return copyIDOf(m.Key, m.Own.Number, name)
	}
	return copyIDOf(m.Key, m.Number, name)
}

// copiesOf has the copies for the side there, in turn one for each cutoff, and those for one in the given order.
func (m *mover) copiesOf(messages []Message, there rolelease.Side) []Action {
	var plan []Action
	turns, turn := map[Store]int{}, map[string]int{}
	for _, e := range messages {
		record := e.Record
		record.Move = m.Number
		id := m.copyID(nameOf(e))
		turns[storeOf(there, e.Role)]++
		turn[id] = turns[storeOf(there, e.Role)]
		plan = append(plan, Action{Kind: ActionCopy, Side: there, Copy: CopyWrite{
			Cutoff: m.Cuts[storeOf(there, e.Role)],
			Message: Message{
				Role: e.Role, ID: e.ID, First: e.First, Record: record, Store: storeOf(there, e.Role),
				StoredID: id, Name: nameOf(e), Frame: e.Frame,
			},
		}})
	}
	slices.SortStableFunc(plan, func(a, b Action) int { return turn[a.Copy.Message.StoredID] - turn[b.Copy.Message.StoredID] })
	return plan
}

// doubt remembers a copy whose write had no answer, also if a later one gets one.
func (m *mover) doubt(e Message) {
	c := Copied{Message: nameOf(e), Role: e.Role}
	m.Unsure = append(slices.DeleteFunc(slices.Clone(m.Unsure), func(x Copied) bool { return x.Message == c.Message }), c)
}

// mayStand says whether a store may have refused a copy since an earlier write of it landed without an answer. The next
// reading shows it then, and the copy does not go out again.
func (m *mover) mayStand(e Message) bool {
	i := slices.IndexFunc(m.Unsure, func(c Copied) bool { return c.Message == nameOf(e) })
	if i < 0 || m.Unsure[i].Refused {
		return false
	}
	m.Unsure = slices.Clone(m.Unsure)
	m.Unsure[i].Refused = true
	return true
}

// difference is what the receiving side lacks. void are the ids of the copies whose message was read or has ended, also of
// one whose write had no answer and that no reading shows, since it can still land. doubt says that there is such a copy,
// and order that the copies lie in another order than the messages. A void copy lies in the log twice if the first write
// comes after the minutes for which the log remembers an id. What a sender stored at the service goes as well once the same
// message has ended at the listener, and is no void copy: a move can go on without that.
type difference struct {
	ends, notices, copies, deletes, holders []Action

	void  []string
	doubt string
	order string
}

// cannotEnd says why this try cannot open the side there any more.
func (d difference) cannotEnd(there rolelease.Side) string {
	switch {
	case there == rolelease.SideService:
		return d.doubt
	case len(d.void) > roles.GroupVoidMax:
		return fmt.Sprintf("%d copies in the log are void, and a record names %d at most", len(d.void), roles.GroupVoidMax)
	}
	return ""
}

func (m *mover) compare() difference {
	var d difference
	there := m.side(m.receiving())
	unread, over := m.mail()
	waits, hasEnded := namesOf(unread), namesOf(over)
	stands := map[string]bool{}
	var copies []Message
	for _, e := range there.Messages {
		name := nameOf(e)
		switch {
		case e.Record.Move == m.Number && waits[name]:
			copies = append(copies, e)
		case e.Record.Move == m.Number:
			if !slices.Contains(d.void, e.StoredID) {
				d.void = append(d.void, e.StoredID)
			}
			if e.Store.Kind == StoreMailbox {
				d.deletes = append(d.deletes, Action{Kind: ActionDelete, Side: m.receiving(), Delete: MailDelete{Store: e.Store, Subject: e.Subject}})
			}
			continue
		case e.Record.Move > 0 || m.covers(e):
			continue
		case hasEnded[name] || !waits[name] && m.knowsEnd(e):
			d.deletes = append(d.deletes, m.deletesOf([]Message{e})...)
			continue
		}
		stands[name] = true
	}
	for _, c := range m.Unsure {
		if waits[c.Message] {
			continue
		}
		d.doubt = "a copy for the role " + c.Role.Key() + " had a write without an answer, and its message was read or has ended since"
		if id := m.copyID(c.Message); !slices.Contains(d.void, id) {
			d.void = append(d.void, id)
		}
	}
	d.copies = m.copiesOf(slices.DeleteFunc(slices.Clone(unread), func(e Message) bool { return stands[nameOf(e)] }), m.receiving())
	d.notices = m.noticesOf(over)
	for _, u := range m.side(m.Leaving).Unreadable {
		if slices.Contains(m.Leave, u.StoredID) && !u.Ended && !u.LeaderAlone {
			d.ends = append(d.ends, Action{Kind: ActionEnd, Side: m.Leaving, End: u})
		}
	}
	d.holders = m.holdersToWrite()
	d.order = disorder(unread, copies)
	return d
}

// covers says whether the place that a way back sets covers a message in the log.
func (m *mover) covers(e Message) bool {
	return e.Store.Kind == StoreLog && e.Sequence < m.firstCutoff().Number
}

// sentThere has what senders stored on the side that the group goes to and would go on there: each such message in the
// mailboxes, and in the log the ones that the next place would cover, since the mover copies them.
func (m *mover) sentThere() []Message {
	return slices.DeleteFunc(slices.Clone(m.side(m.receiving()).Messages), func(e Message) bool {
		isCarried := m.covers(e) && !m.Own.Place.Done(e.Sequence, e.At, e.StoredID)
		return e.Record.Move > 0 || e.Store.Kind == StoreLog && !isCarried
	})
}

// asksForEnds says whether the mover has yet to ask the leaving side about one of these messages. Each later reading
// answers too, so the stop needs none of its own for an end that came meanwhile.
func (m *mover) asksForEnds() bool {
	asks := false
	for _, e := range m.sentThere() {
		if sent := (Sent{Role: e.Role, ID: nameOf(e)}); !slices.Contains(m.Asked, sent) {
			m.Asked, asks = append(m.Asked[:len(m.Asked):len(m.Asked)], sent), true
		}
	}
	return asks
}

// knowsEnd says whether a message of the other side was read on the leaving one or has ended there. The copy can be gone
// by then, and the sender of one that ended hears of it there.
func (m *mover) knowsEnd(e Message) bool { return slices.Contains(m.side(m.Leaving).Ended, nameOf(e)) }

// mail has the messages that the group leaves with, in the order in which they were first stored, and those whose end
// has begun there. On a way back the ones of senders in the log go along that the next place would cover. Of a message that
// lies there twice one goes, and none if one of the two has ended: its sender hears of that end.
func (m *mover) mail() (unread, over []Message) {
	here := m.side(m.Leaving)
	for _, e := range here.Messages {
		switch {
		case m.Leaving == rolelease.SideListener && m.Own.Place.Done(e.Sequence, e.At, e.StoredID):
		case m.hasEnded(e):
			over = append(over, e)
		default:
			unread = append(unread, e)
		}
	}
	merged := false
	if m.Leaving == rolelease.SideService {
		for _, e := range m.sentThere() {
			switch {
			case m.knowsEnd(e):
			case m.isOver(e):
				over = append(over, e)
			default:
				unread, merged = append(unread, e), true
			}
		}
	}
	if merged {
		slices.SortStableFunc(unread, func(a, b Message) int { return a.First.Compare(b.First) })
	}
	isNamed := namesOf(over)
	return slices.DeleteFunc(unread, func(e Message) bool {
		name := nameOf(e)
		isTwin := isNamed[name]
		isNamed[name] = true
		return isTwin
	}), over
}

// isOver says whether a message has ended on its side. A mark at the listener counts if it lies before the mover's cutoff.
func (m *mover) isOver(e Message) bool {
	return outcomeEnds(e) || e.End != nil && e.End.Sequence < m.Cuts[e.End.Store].Revision
}

// hasEnded says whether the end of a message on the leaving side counts. In the stop a mark at the listener counts only if
// it lies before the mover's cutoff.
func (m *mover) hasEnded(e Message) bool {
	if m.Leaving == rolelease.SideService {
		return outcomeEnds(e)
	}
	return e.End != nil && (m.Step != StepRest || e.End.Sequence < m.Cuts[e.End.Store].Revision)
}

// noticesOf has one notice for each message of whose end its sender still has to hear. Each copy of a message names that
// end, and only the one that it was noted for says that nobody has told of it.
func (m *mover) noticesOf(over []Message) []Action {
	var plan []Action
	told := slices.Clone(m.Told)
	for _, e := range over {
		reason := untold(e)
		notice, somebody := rolelease.NoticeOf(e.Record, reason)
		if reason != "" && somebody && !slices.Contains(told, nameOf(e)) {
			told = append(told, nameOf(e))
			plan = append(plan, Action{Kind: ActionNotice, Side: rolelease.SideListener, Notice: NoticeWrite{
				Cutoff: m.Cuts[storeOf(rolelease.SideListener, e.Role)], Message: e, Notice: notice,
			}})
		}
	}
	return plan
}

func disorder(unread, copies []Message) string {
	byRole := func(messages []Message, wanted map[string]bool) map[rolelease.Role][]string {
		names := map[rolelease.Role][]string{}
		for _, e := range messages {
			if name := nameOf(e); wanted == nil || wanted[name] {
				names[e.Role] = append(names[e.Role], name)
			}
		}
		return names
	}
	slices.SortFunc(copies, func(a, b Message) int { return int(a.Sequence) - int(b.Sequence) })
	copied := map[string]bool{}
	for _, e := range copies {
		copied[nameOf(e)] = true
	}
	want, have := byRole(unread, copied), byRole(copies, nil)
	for role, names := range want {
		if !slices.Equal(names, have[role]) {
			return "the copies for the role " + role.Key() + " lie in another order than its messages"
		}
	}
	return ""
}

func (m *mover) writeHolder(side rolelease.Side, h Holder) Action {
	return Action{Kind: ActionHolder, Side: side, Holder: HolderWrite{Cutoff: m.Cuts[holderStore(side)], Holder: h}}
}

func (m *mover) holdersToWrite() []Action {
	var plan []Action
	there := map[rolelease.Role]Holder{}
	for _, h := range m.side(m.receiving()).Holders {
		there[h.Lease.Role] = h
	}
	here := map[rolelease.Role]bool{}
	for _, h := range m.side(m.Leaving).Holders {
		here[h.Lease.Role] = true
		if old := there[h.Lease.Role]; !sameHolder(h, old) || m.hasNewPersonOrView(h, old) {
			plan = append(plan, m.writeHolder(m.receiving(), m.carried(h, old, m.receiving())))
		}
	}
	for _, h := range m.side(m.receiving()).Holders {
		if !here[h.Lease.Role] && h.Lease.Holder != nil {
			plan = append(plan, m.writeHolder(m.receiving(), m.released(h)))
		}
	}
	return plan
}

func (h Holder) isHandedBack() bool { return h.HandedBack || !h.Lease.Holder.HandedBackAt.IsZero() }

// sameHolder takes no record and a record without a holder as equal.
func sameHolder(a, b Holder) bool {
	x, y := a.Lease.Holder, b.Lease.Holder
	if x == nil || y == nil {
		return x == y
	}
	return sameClaim(a, b) && a.isHandedBack() == b.isHandedBack()
}

func sameClaim(a, b Holder) bool {
	x, y := a.Lease.Holder, b.Lease.Holder
	return x != nil && y != nil && x.Session == y.Session && x.Process == y.Process && x.ClaimedAt.Equal(y.ClaimedAt) &&
		a.Lease.Epoch == b.Lease.Epoch
}

// hasNewPersonOrView says that the listeners name another person for the holder that both sides have, or other projects
// that it sees. They can record both after the copy. On a way back the two sides can differ for good, since the listeners
// take both from their own records and not from what a mover writes.
func (m *mover) hasNewPersonOrView(h, old Holder) bool {
	if m.receiving() != rolelease.SideService || h.Lease.Holder == nil {
		return false
	}
	from, known := h.Lease.Holder, old.Lease.Holder
	return from.Principal != "" && from.Principal != known.Principal || from.Sees.Known && !sameView(from.Sees, known.Sees)
}

func sameView(a, b rolelease.Visibility) bool {
	return a.Known == b.Known && a.Limited == b.Limited && slices.Equal(a.Projects, b.Projects)
}

// carried is the record of h for the side to, where old stands. What old knows of the same claim stays where h does not
// know it. The context of h stays out: the listeners have none, and while a holder has one no move leaves the service.
func (m *mover) carried(h, old Holder, to rolelease.Side) Holder {
	if h.Lease.Holder == nil {
		old.Lease.Role, old.Lease.Epoch = h.Lease.Role, max(h.Lease.Epoch, old.Lease.Epoch)
		return m.released(old)
	}
	from := h.Lease.Holder
	holder := rolelease.Holder{
		Session: from.Session, Process: from.Process, Principal: from.Principal, Sees: from.Sees, ClaimedAt: from.ClaimedAt, HandedBackAt: from.HandedBackAt,
	}
	if sameClaim(h, old) {
		known := old.Lease.Holder
		holder.Context = known.Context
		if holder.Principal == "" {
			holder.Principal = known.Principal
		}
		if !holder.Sees.Known {
			holder.Sees = known.Sees
		}
	}
	if h.isHandedBack() && holder.HandedBackAt.IsZero() {
		holder.HandedBackAt = m.now()
	}
	next := Holder{Lease: rolelease.Lease{Role: h.Lease.Role, Holder: &holder, Epoch: h.Lease.Epoch, GapAt: old.Lease.GapAt}}
	if to == rolelease.SideListener {
		next.HandedBack, next.RenewedAt, next.NoProcess = h.isHandedBack(), m.now(), from.Process == ""
	}
	return next
}

// holdersToSettle puts on the leaving side who holds each role after two records that contradict each other: the higher
// epoch, and nobody where both sides say different things under one. Every claim then lies above it.
//
// It is done before a record counts again. So a start that goes on for a mover that has ended needs to know nothing of
// it, and goes by the leaving side as in any other move.
func (m *mover) holdersToSettle() []Action {
	var plan []Action
	here := map[rolelease.Role]Holder{}
	for _, h := range m.side(m.Leaving).Holders {
		here[h.Lease.Role] = h
	}
	for _, h := range m.side(m.receiving()).Holders {
		old := here[h.Lease.Role]
		switch {
		case h.Lease.Epoch > old.Lease.Epoch:
			plan = append(plan, m.writeHolder(m.Leaving, m.carried(h, old, m.Leaving)))
		case h.Lease.Epoch == old.Lease.Epoch && old.Lease.Holder != nil && !sameHolder(h, old):
			plan = append(plan, m.writeHolder(m.Leaving, m.released(old)))
		}
	}
	return plan
}

// Disputed is a role that Session holds by its claim on the side HeldAt, while the other side had it as released when two
// different records contradicted each other. ReleasedAt is the time of that release, and zero where the other side has
// nothing of the role.
type Disputed struct {
	Role       rolelease.Role
	Session    string
	HeldAt     rolelease.Side
	ReleasedAt time.Time
}

func (d Disputed) String() string {
	held := fmt.Sprintf("the session %s holds the role %s by its claim at the side %s", d.Session, d.Role.Key(), d.HeldAt)
	if d.ReleasedAt.IsZero() {
		return fmt.Sprintf("%s, and the side %s has nothing of the role", held, other(d.HeldAt))
	}
	return fmt.Sprintf("%s, and the side %s has its release of %s", held, other(d.HeldAt), d.ReleasedAt.UTC().Format(time.RFC3339))
}

// dispute notes the disputed roles before their holders are settled, since both sides say the same after that. A claim
// that is newer than the release answers it. The service has nothing of a role that it never had, so there only a release
// counts.
func (m *mover) dispute() {
	known := [2]map[rolelease.Role]Holder{{}, {}}
	for i, read := range m.in.Sides {
		for _, h := range read.Holders {
			known[i][h.Lease.Role] = h
		}
	}
	for i, side := range []rolelease.Side{rolelease.SideListener, rolelease.SideService} {
		for _, h := range m.side(side).Holders {
			there, found := known[1-i][h.Lease.Role]
			released := there.Lease.ReleasedAt
			switch {
			case h.Lease.Holder == nil || there.Lease.Holder != nil || there.Lease.Epoch >= h.Lease.Epoch:
			case !found && side == rolelease.SideListener:
			case !released.IsZero() && released.Add(clockLimit).Before(h.Lease.Holder.ClaimedAt):
			case slices.ContainsFunc(m.Disputed, func(d Disputed) bool { return d.Role == h.Lease.Role }):
			default:
				m.Disputed = append(m.Disputed[:len(m.Disputed):len(m.Disputed)], Disputed{
					Role: h.Lease.Role, Session: h.Lease.Holder.Session, HeldAt: side, ReleasedAt: released,
				})
			}
		}
	}
}

// mailToSettle puts on the leaving side what lies unread on the receiving one alone as the copy of an earlier move, and
// tells of what has ended there. Where that move was finished, no other copy is left, and this move takes away or covers
// each copy of an earlier one. Where it was not, the message can have been read on the leaving side. The role service says
// so of a message that a sender stored there and of this mover's own copy, and not of a copy that an earlier move brought:
// its end stands under the id of that copy. The listeners say nothing of it here: what they know as read can have moved, and
// a record can have lost the place that tells the two apart. Like the holders the mail is settled before a record counts again.
func (m *mover) mailToSettle() (plan []Action, asks bool) {
	isDone := func(e Message) bool {
		return e.Store.Kind == StoreLog && m.Own.Place.Done(e.Sequence, e.At, e.StoredID)
	}
	known := map[string]bool{}
	for _, e := range m.side(m.Leaving).Messages {
		known[nameOf(e)] = known[nameOf(e)] || !isDone(e)
	}
	var unread, over []Message
	for _, e := range m.side(m.receiving()).Messages {
		switch {
		case e.Record.Move == 0 || isDone(e) || known[nameOf(e)]:
		case m.isOver(e):
			over = append(over, e)
		default:
			unread = append(unread, e)
			known[nameOf(e)] = true
		}
	}
	if m.Leaving == rolelease.SideService {
		unread, asks = m.lacking(unread, m.Leaving)
	}
	return slices.Concat(m.noticesOf(over), m.copiesOf(unread, m.Leaving)), asks
}

// released is h without its holder and with the role's last epoch, since no mover deletes such a record.
func (m *mover) released(h Holder) Holder {
	return Holder{Lease: rolelease.Lease{Role: h.Lease.Role, Epoch: h.Lease.Epoch, ReleasedAt: m.now(), GapAt: h.Lease.GapAt}}
}

// oldRenewals renews what the listener would soon take for a holder that is gone.
func (m *mover) oldRenewals() []Action {
	var plan []Action
	if m.receiving() != rolelease.SideListener {
		return nil
	}
	for _, h := range m.side(rolelease.SideListener).Holders {
		if h.Lease.Holder != nil && m.in.Now.Sub(h.RenewedAt) > renewalAge {
			h.RenewedAt = m.now()
			plan = append(plan, m.writeHolder(rolelease.SideListener, h))
		}
	}
	return plan
}

// lacking has those of the messages that the side at neither has unread nor knows as read or ended, and of whose end this
// mover has told nobody. One that was read there lies there no longer, so the mover asks that side about each of them before
// it says so, under each id that the message can have there.
func (m *mover) lacking(messages []Message, at rolelease.Side) (lacks []Message, asks bool) {
	there := m.side(at)
	known := map[string]bool{}
	for _, e := range there.Messages {
		if e.Store.Kind != StoreLog || !m.Own.Place.Done(e.Sequence, e.At, e.StoredID) {
			known[nameOf(e)] = true
		}
	}
	for _, id := range slices.Concat(there.Ended, m.Late, m.Told) {
		known[id] = true
	}
	for _, e := range messages {
		ids := m.idsOf(e)
		if slices.ContainsFunc(ids, func(id string) bool { return known[id] }) {
			continue
		}
		lacks = append(lacks, e)
		for _, id := range ids {
			if sent := (Sent{Role: e.Role, ID: id}); !slices.Contains(m.Asked, sent) {
				m.Asked, asks = append(m.Asked[:len(m.Asked):len(m.Asked)], sent), true
			}
		}
	}
	return lacks, asks
}

// idsOf has the ids under which a side can know a message as read or ended: its name, and the id of each copy that this
// mover can have made. Once a copy of the role service is read, its end stands under the id of the copy alone. So the
// clean-up also names a copy that an earlier move brought to the side that the group has left.
func (m *mover) idsOf(e Message) []string {
	name := nameOf(e)
	ids := []string{name, copyIDOf(m.Key, m.Number, name)}
	if m.cleansUp() {
		ids = append(ids, m.copyID(name))
		if e.Record.Move > 0 {
			ids = append(ids, e.StoredID)
		}
	}
	return ids
}

func (m *mover) cleansUp() bool { return m.Step == StepClean || m.Step == StepLook }

// withOpen adds to what a reading shows of the side that the group has left the open messages that it lacks, and not those
// of which that side says that they were read or have ended since.
func (m *mover) withOpen(shown []Message) []Message {
	all, ended := slices.Clone(shown), m.side(m.Leaving).Ended
	for _, f := range m.Open {
		e := f.Message
		isShown := slices.ContainsFunc(shown, func(x Message) bool { return x.Store == e.Store && x.Sequence == e.Sequence })
		isDone := f.Refused == "" && (slices.Contains(ended, nameOf(e)) || slices.Contains(ended, e.StoredID))
		if !isShown && !isDone {
			all = append(all, e)
		}
	}
	slices.SortStableFunc(all, func(a, b Message) int { return a.First.Compare(b.First) })
	return all
}

// keepOpen makes the messages the open ones, each once. What a store said of one stays.
func (m *mover) keepOpen(messages []Message) {
	was := m.Open
	m.Open = nil
	for _, e := range messages {
		isSame := func(f Found) bool { return nameOf(f.Message) == nameOf(e) }
		if slices.ContainsFunc(m.Open, isSame) {
			continue
		}
		f := Found{Message: e}
		if i := slices.IndexFunc(was, isSame); i >= 0 {
			f.Refused = was[i].Refused
		}
		m.Open = append(m.Open, f)
	}
}

func (m *mover) refuse(copied Message, cause string) {
	m.Open = slices.Clone(m.Open)
	for i, f := range m.Open {
		if nameOf(f.Message) == nameOf(copied) {
			m.Open[i].Refused = cause
		}
	}
}

func (m *mover) triesAgain() {
	m.Open = slices.Clone(m.Open)
	for i := range m.Open {
		m.Open[i].Refused = ""
	}
}

// toCarry has the open messages whose copy no store has refused.
func (m *mover) toCarry() []Message {
	var all []Message
	for _, f := range m.Open {
		if f.Refused == "" {
			all = append(all, f.Message)
		}
	}
	return all
}

// notCarried names the open messages, each as its sender and its holder know it.
func (m *mover) notCarried() string {
	var all []string
	for _, f := range m.Open {
		all = append(all, fmt.Sprintf("the message %q of the session %q for the role %s stays on the side %s, and the other side does not have it: %s",
			f.Message.ID, f.Message.Record.From.Session, f.Message.Role.Key(), m.Leaving, cmp.Or(f.Refused, "its copy is not written")))
	}
	return sentences(all)
}

// toClear has the deletions of what the leaving side no longer needs to keep, and makes open what the receiving one never
// had. A copy whose end the role service has noted stays only if the receiving side does not know the message: the service
// tells the sender first, and then deletes it itself. Of a message that has gone over nobody may hear that it ended, and of
// one that has ended nobody gets another copy. The copies that have ended are the last to go: only they tell a mover that
// has to finish this clean-up that another copy of the message must not go over. What a store has refused stays as well.
func (m *mover) toClear(shown []Message) (deletes []Action, asks bool) {
	messages := m.withOpen(shown)
	late, asks := m.lacking(messages, m.receiving())
	hasEnded, stays := map[string]bool{}, map[string]bool{}
	for _, e := range late {
		if m.isOver(e) {
			hasEnded[nameOf(e)], stays[e.StoredID] = true, true
		}
	}
	m.keepOpen(slices.DeleteFunc(late, func(e Message) bool { return hasEnded[nameOf(e)] }))
	isRefused := map[string]bool{}
	for _, f := range m.Open {
		isRefused[nameOf(f.Message)] = f.Refused != ""
	}
	var open, ended []Message
	for _, e := range messages {
		switch {
		case stays[e.StoredID] || isRefused[nameOf(e)]:
		case m.isOver(e):
			ended = append(ended, e)
		default:
			open = append(open, e)
		}
	}
	return m.deletesOf(slices.Concat(open, ended)), asks
}

// readAlready has the messages on the leaving side up to where the move has read it.
func (m *mover) readAlready() []Message {
	var all []Message
	for _, e := range m.side(m.Leaving).Messages {
		isDone := e.Store.Kind == StoreLog && m.leftAt().Done(e.Sequence, e.At, e.StoredID)
		if e.Sequence <= m.readUpTo(e.Store) && !isDone {
			all = append(all, e)
		}
	}
	return all
}

// stillThere has all messages that the leaving side still holds. In the log they stay, and the record then sets the place
// behind them.
func (m *mover) stillThere() []Message {
	var all []Message
	for _, e := range m.side(m.Leaving).Messages {
		if m.Leaving == rolelease.SideListener && m.Own.Place.Done(e.Sequence, e.At, e.StoredID) {
			continue
		}
		if e.Sequence > m.LateAt.Sequence {
			m.LateAt = Position{Store: e.Store, Sequence: e.Sequence, At: e.At}
		}
		all = append(all, e)
	}
	return all
}

// deletesOf takes copies out of the mailboxes whose messages the other side has, or knows as read or ended. In the log
// nobody deletes one.
func (m *mover) deletesOf(messages []Message) []Action {
	var plan []Action
	for _, e := range messages {
		name := fmt.Sprintf("%s in %s for the role %s, the message %q of the session %q", e.StoredID, e.Store, e.Role.Key(), e.ID, e.Record.From.Session)
		if e.Store.Kind == StoreMailbox && !slices.Contains(m.Stay, name) {
			plan = append(plan, Action{
				Kind: ActionDelete, Side: rolelease.SideService, Delete: MailDelete{Store: e.Store, Subject: e.Subject}, MayStay: name,
			})
		}
	}
	return plan
}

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

// nameOf names a message on both sides: by its sender, the sender's id and the role.
func nameOf(e Message) string { return cmp.Or(e.Name, rolelease.CopyID(e.Record.From, e.ID, e.Role)) }

// copyIDOf is the id of a copy. Without the key a session could guess it, and each try has ids of its own.
func copyIDOf(key []byte, move uint64, name string) string {
	mac := hmac.New(sha256.New, key)
	fmt.Fprintf(mac, "envoy-role-move-copy-v1 %d %s", move, name)
	return hex.EncodeToString(mac.Sum(nil))
}

// copiesOf has the copies for the side there, in turn one for each cutoff, and those for one in the given order.
func (m *mover) copiesOf(messages []Message, there rolelease.Side) []Action {
	var plan []Action
	turns, turn := map[Store]int{}, map[string]int{}
	for _, e := range messages {
		record := e.Record
		record.Move = m.Number
		turns[storeOf(there, e.Role)]++
		turn[copyIDOf(m.Key, m.Number, nameOf(e))] = turns[storeOf(there, e.Role)]
		plan = append(plan, Action{Kind: ActionCopy, Side: there, Copy: CopyWrite{
			Cutoff: m.Cuts[storeOf(there, e.Role)],
			Message: Message{
				Role: e.Role, ID: e.ID, Name: nameOf(e), First: e.First, Record: record, Store: storeOf(there, e.Role),
				StoredID: copyIDOf(m.Key, m.Number, nameOf(e)), Frame: e.Frame,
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

// difference is what the receiving side lacks. void are the ids of the copies whose message was read or has ended, doubt
// says that the write of one of them can still land, and order that the copies lie in another order than the messages. A
// copy in doubt lies in the log too, and so among void, since its write goes out until the log has confirmed it. It lies
// there twice if the first write comes after the minutes for which the log remembers an id.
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
	waits := map[string]bool{}
	for _, e := range unread {
		waits[nameOf(e)] = true
	}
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
		}
		stands[name] = true
	}
	for _, c := range m.Unsure {
		if !waits[c.Message] {
			d.doubt = "a copy for the role " + c.Role.Key() + " had a write without an answer, and its message was read or has ended since"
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

// mail has the messages that the group leaves with, in the order in which they were first stored, and those whose end
// has begun there. On a way back the ones of senders in the log go along that the next place would cover. Of a message that
// lies there twice one goes, and it is unread while one of the two is.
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
	for _, e := range m.side(rolelease.SideListener).Messages {
		switch {
		case m.Leaving == rolelease.SideListener || e.Record.Move > 0 || !m.covers(e) || m.Own.Place.Done(e.Sequence, e.At, e.StoredID):
		case m.isOver(e):
			over = append(over, e)
		default:
			unread, merged = append(unread, e), true
		}
	}
	if merged {
		slices.SortStableFunc(unread, func(a, b Message) int { return a.First.Compare(b.First) })
	}
	waits := map[string]bool{}
	unread = slices.DeleteFunc(unread, func(e Message) bool {
		name := nameOf(e)
		twice := waits[name]
		waits[name] = true
		return twice
	})
	return unread, slices.DeleteFunc(over, func(e Message) bool { return waits[nameOf(e)] })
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

func (m *mover) noticesOf(over []Message) []Action {
	var plan []Action
	for _, e := range over {
		reason := untold(e)
		notice, somebody := rolelease.NoticeOf(e.Record, reason)
		if reason != "" && somebody && !slices.Contains(m.Told, nameOf(e)) {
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
// each copy of an earlier one. Like the holders it is settled before a record counts again.
func (m *mover) mailToSettle() []Action {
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
	return slices.Concat(m.noticesOf(over), m.copiesOf(unread, m.Leaving))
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

// late has the messages that the leaving side still holds behind what the move has read, those without a copy first. In
// the log they stay, and the record then sets the place behind them. In the mailboxes they go, but for one that has ended:
// the role service still tells its sender.
func (m *mover) late() (copies []Message, deletes []Action) {
	done := map[string]bool{}
	for _, e := range m.side(m.receiving()).Messages {
		done[nameOf(e)] = e.Record.Move == m.Number || done[nameOf(e)]
	}
	for _, name := range m.Late {
		done[name] = true
	}
	for _, e := range m.side(m.Leaving).Messages {
		if m.Leaving == rolelease.SideListener && m.Own.Place.Done(e.Sequence, e.At, e.StoredID) {
			continue
		}
		if outcomeEnds(e) {
			continue
		}
		if e.Sequence > m.LateAt.Sequence {
			m.LateAt = Position{Store: e.Store, Sequence: e.Sequence, At: e.At}
		}
		if m.Leaving == rolelease.SideService {
			deletes = append(deletes, Action{Kind: ActionDelete, Side: m.Leaving, Delete: MailDelete{Store: e.Store, Subject: e.Subject}})
		}
		if !done[nameOf(e)] {
			copies = append(copies, e)
		}
	}
	return copies, deletes
}

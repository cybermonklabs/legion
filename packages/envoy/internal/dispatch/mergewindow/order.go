package mergewindow

// order.go applies a snapshot's explicit merge order (Snapshot.MergeOrders, MergeCompletions,
// OrderUnread, Coverage and Peers) to its window: the ranks each pull request inherits along the
// order (readOrder, receive), and the hold the order of each check unit puts on the subjects at
// its head (orderAt, orderHold.apply). A check run's title and summary are public, so the names it
// prints for an issue of the order keep the key of a private project out (issueName, lenderName).

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// peerUnread is the fact a rank along the merge order is not read for where the pull requests of
// a peer, or their readiness, were not read (Snapshot.Peers, a peer's Unread).
const peerUnread = "the pull requests of another repository"

// anotherProject names an issue of a project Dispatch marks private, other than the dependent's
// own, in a check run's text (issueName, lenderName).
const anotherProject = "an issue of another project"

// orderFacts is the merge order a window applies (readOrder).
type orderFacts struct {
	// orders and completions are the snapshot's MergeOrders and MergeCompletions, with each key
	// that only a peer read added from that peer's.
	orders      map[string]MergeOrder
	completions map[string]MergeCompletion
	// peers is the window of each peer: Snapshot.Peers[k-1] at snap k.
	peers []*window
	// units is every check unit of the window and of its peers, by snap and then head; unitAt is
	// the units of each snap by head, and byIssue the places of each snap's pull requests by the
	// issue their rank names.
	units   []*orderUnit
	unitAt  []map[string]*orderUnit
	byIssue []map[string][]int
	// cycle is the strongly connected component of each issue on a stored cycle (cycles).
	cycle map[string]int
	// notRead is whether every subject of the pass is Not judged for MergeOrderNotRead: the read
	// of the order relation failed, or a waiting unit holds an issue whose order no read answered,
	// so the predecessors it lends to cannot be bounded.
	notRead bool
}

// orderUnit is one check unit: what the check run at head of snapshot snap authorizes (0 for the
// window's own, k for Snapshot.Peers[k-1]). requests is every open pull request at the head, and
// members those and each layer of their landing runs (window.chain), whose merge one entry lands.
// orders is the union, sorted, of the merge_after lists of members' issues, and dependents names
// the member issues whose list names each predecessor of orders. unknown is whether a member's
// issue has an order no read answered, and unread whether a member's issue was not read: a pull
// request counts the orders of the one issue its rank names, and one whose rank was not read
// counts none the window can read.
type orderUnit struct {
	snap       int
	head       string
	requests   []int
	members    []int
	orders     []string
	dependents map[string][]string
	unknown    bool
	unread     bool
}

// hasOrder is whether s carries a merge order for the window to apply: a failed read of the order
// relation, a predecessor in the order of an issue of s or of a peer, or an issue of a pull request
// of s or of a peer whose order no read answered. With MergeOrders nil, as every writer of a
// Snapshot but LoadWindowSnapshot leaves it, or a relation read that found no merge_after link,
// every verdict is the one with no merge order.
func hasOrder(s Snapshot) bool {
	if s.OrderUnread != "" {
		return true
	}
	if s.MergeOrders == nil {
		return false
	}
	ordered := func(snap Snapshot) bool {
		for _, o := range snap.MergeOrders {
			if len(o.After) > 0 {
				return true
			}
		}
		return slices.ContainsFunc(snap.PullRequests, func(p PullRequest) bool {
			k := p.Rank.IssueKey
			return k != "" && !s.MergeOrders[k].Known && !snap.MergeOrders[k].Known
		})
	}
	return ordered(s) || slices.ContainsFunc(s.Peers, ordered)
}

// readOrder applies s's merge order to w: it reads the check units of w and of each peer, the
// stored cycles, and whether the order can be read at all, and then adds to each pull request's
// effective rank (window.sources) what it inherits along the order in the two runs of receive:
// each rank of the first run that no other member is above, and, where the second run gives a
// rank that changes a comparison, a rank not read for each fact it rests on.
func (w *window) readOrder() {
	o := &orderFacts{orders: maps.Clone(w.s.MergeOrders), completions: maps.Clone(w.s.MergeCompletions)}
	if o.orders == nil {
		o.orders = map[string]MergeOrder{}
	}
	if o.completions == nil {
		o.completions = map[string]MergeCompletion{}
	}
	for _, peer := range w.s.Peers {
		for k, v := range peer.MergeOrders {
			if _, ok := o.orders[k]; !ok {
				o.orders[k] = v
			}
		}
		for k, v := range peer.MergeCompletions {
			if _, ok := o.completions[k]; !ok {
				o.completions[k] = v
			}
		}
		o.peers = append(o.peers, newBaseWindow(peer))
	}
	w.order = o
	for snap := range len(o.peers) + 1 {
		win := w.orderWindow(snap)
		at, issues := map[string]*orderUnit{}, map[string][]int{}
		for i, p := range win.prs {
			if p.Rank.Known && p.Rank.IssueKey != "" {
				issues[p.Rank.IssueKey] = append(issues[p.Rank.IssueKey], i)
			}
		}
		for _, head := range slices.Sorted(maps.Keys(win.atHead)) {
			u := o.unit(win, snap, head)
			at[head] = u
			o.units = append(o.units, u)
		}
		o.unitAt = append(o.unitAt, at)
		o.byIssue = append(o.byIssue, issues)
	}
	o.cycle = cycles(o.orders, o.completions)
	o.notRead = w.s.OrderUnread != "" || slices.ContainsFunc(o.units, func(u *orderUnit) bool {
		waits, _ := w.waits(u, true)
		return u.unknown && waits
	})

	lo, hi := w.receive(false), w.receive(true)
	for i := range w.prs {
		low, high := w.effective(0, i, lo), w.effective(0, i, hi)
		var lent []lentRank
		for _, m := range sortedMembers(low) {
			r := lentRank{rank: w.memberRank(m), snap: m.snap, place: m.place, order: true}
			if !slices.ContainsFunc(w.sources[i], r.same) {
				lent = append(lent, r)
			}
		}
		all := slices.Concat(w.sources[i], lent)
		for _, r := range lent {
			if !dominated(r, all) {
				w.sources[i] = append(w.sources[i], r)
			}
		}
		var unread facts
		for _, m := range sortedMembers(high) {
			if _, ok := low[m]; ok {
				continue
			}
			rank := w.memberRank(m)
			if slices.ContainsFunc(all, func(l lentRank) bool { return covers(l.rank, rank) }) {
				continue
			}
			for _, f := range high[m] {
				unread.add(f)
			}
		}
		for _, f := range unread {
			w.sources[i] = append(w.sources[i], lentRank{rank: DeliveryRank{Unread: f}, place: -1, order: true})
		}
	}
}

// unit is the check unit at head of win, the window of snapshot snap.
func (o *orderFacts) unit(win *window, snap int, head string) *orderUnit {
	u := &orderUnit{snap: snap, head: head, requests: win.atHead[head], dependents: map[string][]string{}}
	for _, r := range u.requests {
		run := win.chain[r]
		if run == nil {
			run = []int{r}
		}
		for _, m := range run {
			if !slices.Contains(u.members, m) {
				u.members = append(u.members, m)
			}
		}
	}
	for _, m := range u.members {
		rank := win.prs[m].Rank
		switch {
		case !rank.Known:
			u.unread = true
		case rank.IssueKey == "":
		case !o.orders[rank.IssueKey].Known:
			u.unknown = true
		default:
			for _, x := range o.orders[rank.IssueKey].After {
				if !slices.Contains(u.orders, x) {
					u.orders = append(u.orders, x)
				}
				if !slices.Contains(u.dependents[x], rank.IssueKey) {
					u.dependents[x] = append(u.dependents[x], rank.IssueKey)
				}
			}
		}
	}
	slices.Sort(u.orders)
	return u
}

// orderWindow is the window of snapshot snap: w at 0, and the peer window at k.
func (w *window) orderWindow(snap int) *window {
	if snap == 0 {
		return w
	}
	return w.order.peers[snap-1]
}

// member is one rank receive passes: the own rank of the pull request at place of snapshot snap,
// or, at place -1, the rank of a peer at snap whose pull requests were not read.
type member struct{ snap, place int }

// memberRank is m's delivery rank.
func (w *window) memberRank(m member) DeliveryRank {
	if m.place < 0 {
		return DeliveryRank{Unread: peerUnread}
	}
	return w.orderWindow(m.snap).prs[m.place].Rank
}

// sortedMembers is the members of l by snapshot and then place.
func sortedMembers(l lent) []member {
	return slices.SortedFunc(maps.Keys(l), func(a, b member) int { return cmp.Or(cmp.Compare(a.snap, b.snap), cmp.Compare(a.place, b.place)) })
}

// lent is a set of members, each with the facts, sorted, of the path that lent it with the fewest
// (nil for one whose path reads no fact that was not read).
type lent map[member][]string

// add adds each member of from to l, its facts with each of extra, keeping for each member the
// path with fewer facts, and answers whether l changed.
func (l lent) add(from lent, extra ...string) bool {
	changed := false
	for m, f := range from {
		for _, e := range extra {
			if e != "" && !slices.Contains(f, e) {
				f = append(slices.Clone(f), e)
				slices.Sort(f)
			}
		}
		if old, ok := l[m]; ok && len(old) <= len(f) {
			continue
		}
		l[m] = f
		changed = true
	}
	return changed
}

// readyIn is whether the pull request at place of unit u's snapshot lends in a run of receive, and
// the fact it lends on, by the rule by which a pull request holds others (window.holder, lend):
// ready, and landing on its repository's default branch (landsIn). One on another trunk lends
// nothing. In the second run (hi) one lends too where a fact that rule needs was not read, on that
// fact: its readiness, its trunk (the stack of #<n>), or, for a peer, its GitHub facts.
func (w *window) readyIn(u *orderUnit, place int, hi bool) (bool, string) {
	win := w.orderWindow(u.snap)
	unread := func(fact string) string {
		if u.snap > 0 {
			return peerUnread
		}
		return fact
	}
	lands, known := win.landsIn(u, place)
	if known && !lands {
		return false, ""
	}
	r := win.readiness[place]
	ready, fact := false, ""
	switch {
	case u.snap > 0 && win.s.Unread != "":
		ready, fact = hi, peerUnread
	case r.Ready:
		ready = true
	case r.Unread != "":
		ready, fact = hi, unread(r.Unread)
	}
	if ready && !known {
		ready = hi
		fact = cmp.Or(fact, unread(fmt.Sprintf("the stack of #%d", win.prs[place].Number)))
	}
	return ready, fact
}

// landsIn is whether the pull request at place of w, a member of unit u of w, lands on w's default
// branch, and whether that was read: by its own trunk as read (trunkOf), or as a layer of the
// validated landing run (stackRun) of a request of u that lands there, as lend reads a lower
// layer. A trunk not read, or a default branch not read, is not known.
func (w *window) landsIn(u *orderUnit, place int) (lands, known bool) {
	if w.s.DefaultBranch == "" {
		return false, false
	}
	onDefault := func(p int) bool { return w.trunkKnown[p] && w.trunk[p] == w.s.DefaultBranch }
	if onDefault(place) || slices.ContainsFunc(u.requests, func(r int) bool { return onDefault(r) && slices.Contains(w.stackRun(r), place) }) {
		return true, true
	}
	return false, w.trunkKnown[place]
}

// waits is whether unit u waits in a run of receive: a request at its head lends (readyIn) and
// none is queued, a queued request keeping its success for its stay and lending nothing. Where
// only a request whose readiness was not read lends, the fact it waits on is that one's.
func (w *window) waits(u *orderUnit, hi bool) (bool, string) {
	win := w.orderWindow(u.snap)
	waits, fact := false, ""
	for _, r := range u.requests {
		if win.queued(r) {
			return false, ""
		}
		ready, why := w.readyIn(u, r, hi)
		switch {
		case ready && why == "":
			waits, fact = true, ""
		case ready && !waits:
			waits, fact = true, why
		}
	}
	return waits, fact
}

// effective is the effective rank along the merge order of the pull request at place of snapshot
// snap in a run of receive: the own rank of each member of its effective rank along its stack (its
// own and each ready upper layer's that lands it), and what each one's issue receives.
func (w *window) effective(snap, place int, recv map[string]lent) lent {
	l := lent{}
	for _, s := range w.orderWindow(snap).sources[place] {
		if s.order {
			continue
		}
		if s.rank.Known && s.rank.IssueKey != "" {
			l.add(recv[s.rank.IssueKey])
		}
		l[member{snap, s.place}] = nil
	}
	return l
}

// link is whether a link to predecessor x passes a rank in a run of receive, and the fact it
// passes on: a pending x passes; a complete x does not; an x whose completion was not read passes
// only in the second run (hi), on the fact "the merge of x", named for dependents (issueName).
func (w *window) link(x string, dependents []string, hi bool) (bool, string) {
	c := w.order.completions[x]
	switch {
	case c.Known && c.Complete:
		return false, ""
	case c.Known:
		return true, ""
	}
	return hi, w.mergeFact(x, dependents)
}

// receive is recv of each issue, the least fixpoint of "Effective rank along the order"
// (dispatch://INFRA-7889/artifact/plan-md): each waiting unit lends the effective ranks of its
// members that lend (readyIn) to each predecessor of its orders that is not complete, and each
// issue passes what it receives to each such predecessor among its own links and among the orders
// of the unit of each head its own open pull requests are at, never of a longer run above them. hi
// chooses the run: in the first, a predecessor whose completion was not read is complete and a pull
// request whose readiness was not read is not ready; in the second, the one is pending, the other
// ready, and each member those facts pass carries them. A peer whose load failed (Unread, and no
// pull request) may hold a ready dependent of any issue on an order path into the window's issues,
// so in the second run each such issue lends that peer's rank not read. Each step only adds a
// member, or keeps one with fewer facts, and every member is some pull request's own rank, so it
// ends.
func (w *window) receive(hi bool) map[string]lent {
	o := w.order
	recv := map[string]lent{}
	into := func(x string, from lent, facts ...string) bool {
		if recv[x] == nil {
			recv[x] = lent{}
		}
		return recv[x].add(from, facts...)
	}
	var failed []lent
	var lenders []string
	if hi {
		for k, peer := range o.peers {
			if peer.s.Unread != "" && len(peer.prs) == 0 {
				failed = append(failed, lent{{k + 1, -1}: {peerUnread}})
			}
		}
		if len(failed) > 0 {
			lenders = slices.Sorted(maps.Keys(dependents(w.s)))
		}
	}
	for changed := true; changed; {
		changed = false
		for _, u := range o.units {
			waits, why := w.waits(u, hi)
			if !waits {
				continue
			}
			ranks := lent{}
			win := w.orderWindow(u.snap)
			for _, m := range u.members {
				if ready, fact := w.readyIn(u, m, hi); ready && !win.queued(m) {
					ranks.add(w.effective(u.snap, m, recv), fact, why)
				}
			}
			for _, x := range u.orders {
				if pass, fact := w.link(x, u.dependents[x], hi); pass {
					changed = into(x, ranks, fact) || changed
				}
			}
		}
		for _, ranks := range failed {
			for _, y := range lenders {
				for _, x := range o.orders[y].After {
					if pass, fact := w.link(x, []string{y}, hi); pass {
						changed = into(x, ranks, fact) || changed
					}
				}
			}
		}
		for _, y := range slices.Sorted(maps.Keys(recv)) {
			from := recv[y]
			for _, x := range o.orders[y].After {
				if pass, fact := w.link(x, []string{y}, hi); pass && x != y {
					changed = into(x, from, fact) || changed
				}
			}
			for snap, issues := range o.byIssue {
				win := w.orderWindow(snap)
				for _, p := range issues[y] {
					u := o.unitAt[snap][win.prs[p].Head]
					for _, x := range u.orders {
						if pass, fact := w.link(x, u.dependents[x], hi); pass && x != y {
							changed = into(x, from, fact) || changed
						}
					}
				}
			}
		}
	}
	return recv
}

// cycles is the strongly connected component of each issue on a stored cycle of the merge order
// (Tarjan's algorithm), over the links whose predecessor is pending: storage refuses a cycle, but
// a read can still meet one, and a link to a predecessor complete or not read is no part of one.
func cycles(orders map[string]MergeOrder, completions map[string]MergeCompletion) map[string]int {
	pending := func(x string) bool {
		c := completions[x]
		return c.Known && !c.Complete
	}
	index, low, onStack, found := map[string]int{}, map[string]int{}, map[string]bool{}, map[string]int{}
	var stack []string
	var visit func(k string)
	visit = func(k string) {
		index[k], low[k] = len(index), len(index)
		stack = append(stack, k)
		onStack[k] = true
		for _, x := range orders[k].After {
			if !pending(x) {
				continue
			}
			if _, seen := index[x]; !seen {
				visit(x)
				low[k] = min(low[k], low[x])
			} else if onStack[x] {
				low[k] = min(low[k], index[x])
			}
		}
		if low[k] != index[k] {
			return
		}
		var component []string
		for {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[top] = false
			component = append(component, top)
			if top == k {
				break
			}
		}
		if len(component) > 1 || pending(k) && slices.Contains(orders[k].After, k) {
			for _, m := range component {
				found[m] = index[k]
			}
		}
	}
	for _, k := range slices.Sorted(maps.Keys(orders)) {
		if _, seen := index[k]; !seen {
			visit(k)
		}
	}
	return found
}

// cycleOf is the stored cycle through predecessor x of unit u and an issue of u whose order names
// it, from that issue through x back to it by the fewest pending links, or nil for none.
func (w *window) cycleOf(u *orderUnit, x string) []string {
	o := w.order
	component, ok := o.cycle[x]
	if !ok {
		return nil
	}
	for _, k := range u.dependents[x] {
		if c, ok := o.cycle[k]; !ok || c != component {
			continue
		}
		prev := map[string]string{x: ""}
		for queue := []string{x}; len(queue) > 0; queue = queue[1:] {
			at := queue[0]
			if at == k {
				var back []string
				for n := k; n != ""; n = prev[n] {
					back = append(back, n)
				}
				slices.Reverse(back)
				return append([]string{k}, back...)
			}
			for _, y := range o.orders[at].After {
				if c, ok := o.cycle[y]; ok && c == component {
					if _, seen := prev[y]; !seen {
						prev[y] = at
						queue = append(queue, y)
					}
				}
			}
		}
	}
	return nil
}

// orderHold is what the merge order of a check unit gives each subject at its head that is not
// queued (judgeHead): the order's holders, the facts it was not read for, each predecessor not
// complete, which the check cannot enforce while a queued pull request stays at the head, and
// whether the pass judges no subject (orderFacts.notRead).
type orderHold struct {
	holders    []Holder
	unread     facts
	unfinished []string
	notRead    bool
}

// orderAt is the hold of the merge order of the window's unit at head. Where the order could not
// be read (orderFacts.notRead), every subject is Not judged for MergeOrderNotRead, whatever holds
// it. A subject whose unit holds a pull request whose issue, or that issue's order, was not read
// gets that fact too, and is Not judged unless something holds it. Where the repository's coverage
// is not enforced, a subject whose unit has an order, complete or not, is Not judged naming
// CoverageOf's reason, and no order holds it; a zero Coverage, which no producer filled, reads as
// the zero observation does, unread. Otherwise each predecessor of the unit's orders that is
// pending holds it (holdReason), and each whose completion was not read leaves it Not judged.
func (w *window) orderAt(head string) orderHold {
	var h orderHold
	o := w.order
	if o == nil {
		return h
	}
	if o.notRead {
		h.notRead = true
		h.unread.add(MergeOrderNotRead)
	}
	u := o.unitAt[0][head]
	if u == nil {
		return h
	}
	if u.unknown || u.unread {
		h.unread.add(MergeOrderNotRead)
	}
	for _, x := range u.orders {
		if !o.completions[x].Complete {
			h.unfinished = append(h.unfinished, x)
		}
	}
	if len(u.orders) == 0 {
		return h
	}
	if !w.s.Coverage.Enforced {
		h.unread.add(fmt.Sprintf("merge order not enforced (%s)", cmp.Or(w.s.Coverage.Reason, CoverageUnread)))
		return h
	}
	for _, x := range u.orders {
		switch c := o.completions[x]; {
		case c.Known && c.Complete:
		case !c.Known:
			h.unread.add(w.mergeFact(x, u.dependents[x]))
		default:
			h.holders = append(h.holders, Holder{Number: w.pullOf(x), IssueKey: x, Reason: w.holdReason(u, x)})
		}
	}
	return h
}

// apply is j with h applied, for a subject not queued; queuedHere is whether a queued pull request
// stays at its head, which keeps the head's success for that stay, so the subject's verdict lists
// each predecessor not complete as Unenforced. Where the pass judges no subject (h.notRead), the
// subject is Not judged, h's facts before j's, whatever holds it and at a queued head too: a rank
// along the merge order that was not read may decide any hold or pass j rests on. Otherwise a
// queued head keeps j, and elsewhere h's holders come before j's conflict holders, which stay,
// and h's facts before j's: a subject h holds is Held, and one h has only facts for is Not judged,
// unless a conflict holds it.
func (h orderHold) apply(j judgement, queuedHere bool) judgement {
	if queuedHere {
		j.unenforced = h.unfinished
	}
	if (queuedHere && !h.notRead) || (len(h.holders) == 0 && len(h.unread) == 0) {
		return j
	}
	unread := slices.Clone(h.unread)
	for _, f := range j.unread {
		unread.add(f)
	}
	if h.notRead {
		return judgement{kind: NotJudged, unread: unread, subjectUnread: j.subjectUnread, unenforced: j.unenforced}
	}
	holders := slices.Clone(h.holders)
	if j.kind == Held {
		holders = append(holders, j.holders...)
	}
	if len(holders) > 0 {
		return judgement{kind: Held, holders: holders, unread: unread, subjectUnread: j.subjectUnread}
	}
	return judgement{kind: NotJudged, unread: unread, subjectUnread: j.subjectUnread}
}

// holdReason is why predecessor x, pending, holds the subjects of unit u: unenforceable where its
// open pull request is at u's head, since one entry lands both, or a stored cycle passes through it
// and an issue of u (cycleOf); separate_entry where its open pull request is a lower layer of a
// landing run u lands, which enters first on its own; and order_pending otherwise.
func (w *window) holdReason(u *orderUnit, x string) string {
	places := w.order.byIssue[0][x]
	of := func(p int) bool { return slices.Contains(places, p) }
	switch {
	case w.cycleOf(u, x) != nil, slices.ContainsFunc(u.requests, of):
		return HoldUnenforceable
	case slices.ContainsFunc(u.members, of):
		return HoldSeparateEntry
	}
	return HoldOrderPending
}

// pullOf is the number of the lowest-numbered open pull request of issue x in the window, or 0.
func (w *window) pullOf(x string) int {
	if places := w.order.byIssue[0][x]; len(places) > 0 {
		return w.prs[places[0]].Number
	}
	return 0
}

// issueName is how a check run names issue x of the merge order, whose order dependents name it:
// by its key where its project is a dependent's or a project Dispatch does not mark private, and
// otherwise anotherProject (keyName).
func (w *window) issueName(x string, dependents []string) string {
	return w.keyName(x, func(project string) bool {
		return slices.ContainsFunc(dependents, func(k string) bool { return w.order.orders[k].Project == project })
	})
}

// keyName is how a check run names issue x of the merge order: by its key where its order was read
// and its project is not one Dispatch marks private, or is one of the projects the text speaks for
// (ofProject); otherwise anotherProject. A check run's title and summary are public.
func (w *window) keyName(x string, ofProject func(project string) bool) string {
	o := w.order.orders[x]
	if o.Known && (!o.Private || ofProject(o.Project)) {
		return x
	}
	return anotherProject
}

// mergeFact is the fact a verdict is not read for where the completion of predecessor x, whose
// order dependents name it, was not read: "the merge of x" (issueName), with x's pull request
// number here where its key is not named.
func (w *window) mergeFact(x string, dependents []string) string {
	name := w.issueName(x, dependents)
	if n := w.pullOf(x); name == anotherProject && n > 0 {
		name += fmt.Sprintf(" #%d", n)
	}
	return "the merge of " + name
}

// predecessorName is how a summary line of a subject at head names predecessor x of its unit's
// order (issueName), with the number of its pull request here, if any.
func (w *window) predecessorName(head, x string) string {
	name := w.issueName(x, w.order.unitAt[0][head].dependents[x])
	if n := w.pullOf(x); n > 0 {
		name += fmt.Sprintf(" (#%d)", n)
	}
	return name
}

// predecessorNames is each of keys as predecessorName names it, joined.
func (w *window) predecessorNames(head string, keys []string) string {
	names := make([]string, len(keys))
	for k, x := range keys {
		names[k] = w.predecessorName(head, x)
	}
	return strings.Join(names, " and ")
}

// cycleText is the stored cycle through the issues of cycle, each named by its key where its
// project is the project of an issue of unit u or not private (keyName), as "A merges after B,
// which merges after A".
func (w *window) cycleText(u *orderUnit, cycle []string) string {
	var projects []string
	for _, m := range u.members {
		projects = append(projects, w.prs[m].Rank.Project)
	}
	ofProject := func(project string) bool { return slices.Contains(projects, project) }
	var b strings.Builder
	for k, key := range cycle {
		name := w.keyName(key, ofProject)
		switch k {
		case 0:
		case 1:
			b.WriteString(" merges after ")
		default:
			b.WriteString(", which merges after ")
		}
		b.WriteString(name)
	}
	return b.String()
}

// lenderName is how pull request i's line names the issue whose rank m lends it along the merge
// order: by its key where it is of the project of i's issue or of a project Dispatch does not mark
// private, else anotherProject with the number of its pull request here; a pull request with no
// issue by its number here, or as one of another repository.
func (w *window) lenderName(i int, m lentRank) string {
	r := m.rank
	switch {
	case !r.HasIssue && m.snap == 0:
		return fmt.Sprintf("#%d", w.prs[m.place].Number)
	case !r.HasIssue:
		return "a pull request of another repository"
	}
	if o := w.order.orders[r.IssueKey]; r.Project == w.prs[i].Rank.Project || o.Known && !o.Private {
		return r.IssueKey
	}
	if m.snap == 0 {
		return fmt.Sprintf("%s #%d", anotherProject, w.prs[m.place].Number)
	}
	return anotherProject
}

// completionText is why a pending predecessor has not completed its merge, for its reason
// (MergeCompletion.Reason).
func completionText(reason string) string {
	switch reason {
	case CompletionStillMerging:
		return "its merge work is not finished"
	case CompletionNotMerged:
		return "it has not merged"
	case CompletionClosedUnmerged:
		return "it was closed without a merge"
	case CompletionParked:
		return "it is parked"
	}
	return "it has not completed its merge"
}

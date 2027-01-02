package rolemove_test

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

var role = rolelease.Role{Project: "ACME", Name: "builder"}

var steps = []string{
	"cut off the mail there", "cut off the roles there", "look", "empty", "copy ahead: copy", "copy ahead: holder", "copy ahead: record",
	"cut off the mail here", "cut off the roles here", "copy the rest: notice", "copy the rest: copy", "copy the rest: delete",
	"copy the rest: holder", "copy the rest: record", "empty here", "an older listener",
	"hold back the mail there", "hold back the mail here", "hold back the roles there", "hold back the roles here",
	"settle: holder", "settle: notice", "settle: copy", "settle: record", "another record", "a cutoff that is gone",
}

var moverActions = []string{"moves", "moverStep", "copyMail", "readHolder", "stop"}

// TestTheStepsFollowTheModel gives the state before each step of a mover to rolemove.Next, and compares the write that it
// wants with what the model's mover did. Where the record or a cutoff is no longer the mover's own, the model's late
// writes go on, and the function may neither stop the group nor open a side.
func TestTheStepsFollowTheModel(t *testing.T) {
	t.Parallel()
	r := replay{t: t, counts: map[string]int{}, wrong: map[string]bool{}}
	for _, trace := range traces(t, "role_move_replay_mover", 70) {
		was := decode(t, trace.States[0])
		for _, state := range trace.States[1:] {
			is := decode(t, state)
			r.where = fmt.Sprintf("%s, state %d (%s)", trace.Name, state.Index, is.Action)
			if slices.Contains(moverActions, is.Action) {
				r.mover(was, is)
			}
			was = is
		}
	}
	for _, what := range steps {
		if r.counts[what] == 0 {
			t.Errorf("no trace compares %q", what)
		}
	}
	t.Logf("compared: %v", r.counts)
}

// mover finds the mover that took the step. One that copies, deletes or tells an end stays as it is, so there any of
// those that can do it counts. None deletes before it has stopped the group.
func (r *replay) mover(was, is step) {
	if p, changed := newIn(was.Movers, is.Movers); changed {
		next, _ := newIn(is.Movers, was.Movers)
		what, wrote := p.wrote(was.Now, is.Now, next)
		r.compare(was.Now, p, what, wrote)
		return
	}
	var took *mover
	for _, p := range was.Movers {
		if p.At != "copy ahead" && p.At != "copy the rest" && p.At != "settle" {
			continue
		}
		what, wrote := p.wrote(was.Now, is.Now, p)
		if p.At != "copy the rest" && strings.HasSuffix(what, ": delete") {
			continue
		}
		if took == nil || p.isOwn(was.Now) {
			took = &p
		}
		if p.isOwn(was.Now) && slices.Equal(wrote, decided(was.Now, p, what, wrote)) {
			break
		}
	}
	if took != nil {
		what, wrote := took.wrote(was.Now, is.Now, *took)
		r.compare(was.Now, *took, what, wrote)
	}
}

func (r *replay) compare(w world, p mover, what string, wrote []string) {
	if what == "" {
		return
	}
	switch says := decided(w, p, what, wrote); {
	case !p.hasCutoffs(w):
		r.same("a cutoff that is gone", false, slices.ContainsFunc(says, p.takesAStep))
	case !p.isOwn(w):
		r.same("another record", false, !strings.HasPrefix(p.At, "copy the rest") && slices.ContainsFunc(says, p.takesAStep))
	default:
		r.same(what, fmt.Sprint(wrote), fmt.Sprint(says))
	}
	if what == "copy the rest: record" && p.Leaves == listener {
		r.olderListener(w, p)
	}
}

// takesAStep says whether a write is a record that goes on with the move, and does not give a stop up.
func (p mover) takesAStep(write string) bool {
	return strings.HasPrefix(write, "record") && (p.repairs() || !strings.HasSuffix(write, " "+p.Leaves))
}

func (p mover) receiving() string {
	if p.Leaves == listener {
		return service
	}
	return listener
}

// at is the side and the number of the cutoffs that the mover writes now.
func (p mover) cuts() (side string, number uint64) {
	side, number = p.receiving(), p.Number
	if strings.HasSuffix(p.At, " here") {
		side = p.Leaves
		if strings.HasPrefix(p.At, "cut off") {
			number++
		}
	}
	return side, number
}

// wrote is what the model's mover did in this step, in the words of decided. next is the mover after it.
func (p mover) wrote(was, is world, next mover) (string, []string) {
	there := p.receiving()
	side, number := p.cuts()
	to := there
	if p.At == "settle" {
		to = p.Leaves
	}
	_, copied := newIn(is.Box[to], was.Box[to])
	over, tells := newIn(is.Ended, was.Ended)
	gone := func(side string) []string {
		var all []string
		for i, e := range was.Box[side] {
			if e.By != "service" && !slices.Contains(is.Box[side], e) {
				all = append(all, "delete "+storedID(e, i))
			}
		}
		return slices.Sorted(slices.Values(all))
	}
	switch {
	case p.Carries.Who != "", p.At == "done":
		return "", nil
	case strings.Contains(p.At, "the mail") && was.MailCut[side].standing() == number:
		return "", nil
	case strings.Contains(p.At, "the mail"):
		return p.At, []string{fmt.Sprintf("cutoff %d of the mail at %s", number, side)}
	case strings.Contains(p.At, "the roles"):
		found := was.newest(side)
		if found.Number == 0 && (p.Phase == "reads" || p.Phase == "empties" || found != p.Over) {
			number = 0
		}
		return p.At, []string{fmt.Sprintf("cutoff %d of the roles at %s", number, side)}
	case p.At == "look":
		var old []string
		for i, e := range was.Box[there] {
			if there == service && e.By == "mover" && uint64(e.Era) < p.Number {
				old = append(old, "delete "+storedID(e, i))
			}
		}
		return p.At, slices.Sorted(slices.Values(old))
	case p.At == "empty":
		return p.At, gone(there)
	case p.At == "empty here":
		return p.At, gone(p.Leaves)
	case next.Carries.Who != "":
		return p.At + ": holder", []string{fmt.Sprintf("holder %s to %s", next.Carries.Who, to)}
	case is.Note != was.Note:
		return p.At + ": record", []string{fmt.Sprintf("record %d %s", is.Note.Number, is.Note.Side)}
	case tells:
		return p.At + ": notice", []string{"notice " + over}
	case copied:
		e := is.Box[to][len(is.Box[to])-1]
		return p.At + ": copy", []string{fmt.Sprintf("copy %d of %s to %s", e.Era, e.Of, to)}
	}
	return p.At + ": delete", gone(there)
}

// storedID has the form of a copy's id, since a record takes no other.
func storedID(e entry, i int) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s-%d-%d", e.Of, e.Era, i)))
}

// isOwn says whether the group's record is the one that this mover wrote last.
func (p mover) isOwn(w world) bool {
	switch p.At {
	case "cut off the mail here", "cut off the roles here", "copy the rest":
		return w.Note.Side == moving && w.Note.Number == p.Number+1
	case "empty here":
		return w.Note.Number == p.Number+2
	}
	if p.repairs() {
		return w.isApart()
	}
	return w.Note.Side == p.Leaves && w.Note.Number == p.Number
}

func (p mover) repairs() bool { return strings.HasPrefix(p.At, "hold back") || p.At == "settle" }

func (w world) isApart() bool { return w.Note.Side == moving && w.Note.Leaves == "nobody" }

// signs is the name under which the model's mover writes its cutoffs of the holders.
func (p mover) signs() int64 {
	if p.repairs() {
		return -int64(p.Number)
	}
	return int64(p.Number)
}

// owns says whether each value of the cutoff of the holders has this number, and the last one is the mover's own.
func (p mover) owns(w world, side string, number uint64) bool {
	values := w.RoleCut[side]
	_, _, keeps := stores(side)
	return (w.keepsOne() || len(values) == keeps) && w.newest(side).By == p.signs() &&
		!slices.ContainsFunc(values, func(v value) bool { return v.Number != number })
}

// hasCutoffs says whether the cutoffs that the mover has written still stand.
func (p mover) hasCutoffs(w world) bool {
	there := p.receiving()
	mail := func(side string, number uint64) bool { return w.MailCut[side].standing() == number }
	higher := func(side string, number uint64) bool {
		return w.MailCut[side].standing() > number || w.newest(side).Number > number
	}
	isOwn := mail(there, p.Number) && p.owns(w, there, p.Number)
	switch p.At {
	case "cut off the mail there":
		return !higher(there, p.Number)
	case "cut off the roles there":
		return mail(there, p.Number) && !higher(there, p.Number)
	case "cut off the mail here":
		return isOwn && !higher(p.Leaves, p.Number+1)
	case "cut off the roles here":
		return isOwn && mail(p.Leaves, p.Number+1) && !higher(p.Leaves, p.Number+1)
	case "copy the rest":
		return isOwn && mail(p.Leaves, p.Number+1) && p.owns(w, p.Leaves, p.Number+1)
	case "empty here":
		return p.owns(w, p.Leaves, p.Number+1)
	case "hold back the mail there":
		return !higher(there, p.Number) && !higher(p.Leaves, p.Number)
	case "hold back the mail here":
		return mail(there, p.Number) && !higher(there, p.Number) && !higher(p.Leaves, p.Number)
	case "hold back the roles there":
		return mail(there, p.Number) && mail(p.Leaves, p.Number) && !higher(there, p.Number) && !higher(p.Leaves, p.Number)
	case "hold back the roles here":
		return isOwn && mail(p.Leaves, p.Number) && !higher(p.Leaves, p.Number)
	case "settle":
		return isOwn && mail(p.Leaves, p.Number) && p.owns(w, p.Leaves, p.Number)
	}
	return isOwn
}

const key = "a key for the ids of copies"

var (
	clock = stored.Add(time.Hour)
	began = clock.Add(-30 * time.Minute)
)

func revision(v value) uint64 {
	if v == (value{}) {
		return 0
	}
	return v.Number*10_000 + uint64(v.By+100)*10 + uint64(v.Nth)
}

// decided has the writes that the function wants in this state, as far as the model's step tells them apart: the first
// one, each delete, and of what it copies ahead the one that the model has copied. Both sides are cut off after two
// different records in any order, so there the write that the model has done counts if it is one of them. A start takes
// its number from the clock, and in the model it is the next one. Either way it is above each cutoff of the mover.
func decided(w world, p mover, what string, wrote []string) []string {
	state, in := p.state(w), w.input(p)
	if strings.HasPrefix(what, "copy ahead") && what != "copy ahead: record" {
		state.BeganAt = clock
	}
	d := rolemove.Next(state, in)
	if len(d.State.Asked) > 0 {
		d = rolemove.Next(d.State, in)
	}
	var all []string
	for _, a := range d.State.Plan {
		if what == "settle: record" && a.Note.Record.Number > p.Number {
			a.Note.Record.Number = p.Number + 1
		}
		all = append(all, inWords(a))
	}
	only := func(kind string) []string {
		return slices.Sorted(slices.Values(slices.DeleteFunc(all, func(write string) bool { return !strings.HasPrefix(write, kind) })))
	}
	switch {
	case strings.HasSuffix(what, ": holder"):
		return only("holder")
	case what == "look", strings.HasPrefix(what, "empty"), strings.HasSuffix(what, ": delete"):
		return only("delete")
	case strings.HasPrefix(what, "hold back") && slices.Contains(all, wrote[0]):
		return wrote
	}
	return all[:min(1, len(all))]
}

func inWords(a rolemove.Action) string {
	switch a.Kind {
	case rolemove.ActionNote:
		return fmt.Sprintf("record %d %s", a.Note.Record.Number, a.Note.Record.Side)
	case rolemove.ActionCutoff:
		of := "the mail"
		if a.Cutoff.Store.Kind == rolemove.StoreClaims || a.Cutoff.Store.Kind == rolemove.StoreLeases {
			of = "the roles"
		}
		return fmt.Sprintf("cutoff %d of %s at %s", a.Cutoff.Number, of, a.Side)
	case rolemove.ActionCopy:
		return fmt.Sprintf("copy %d of %s to %s", a.Copy.Message.Record.Move, a.Copy.Message.ID, a.Side)
	case rolemove.ActionNotice:
		return "notice " + a.Notice.Message.ID
	case rolemove.ActionDelete:
		return "delete " + a.Delete.Subject
	case rolemove.ActionLane:
		return fmt.Sprintf("lane %d", a.Lane.Through)
	}
	who := "nobody"
	if h := a.Holder.Holder.Lease.Holder; h != nil {
		who = h.Session
	}
	return fmt.Sprintf("holder %s to %s", who, a.Side)
}

func stores(side string) (mail func(uint8) rolemove.Store, holders rolemove.Store, keeps int) {
	kind, of, keeps := rolemove.StoreLog, rolemove.StoreClaims, 1
	if side == service {
		kind, of, keeps = rolemove.StoreMailbox, rolemove.StoreLeases, 3
	}
	return func(k uint8) rolemove.Store { return rolemove.Store{Kind: kind, Number: k} }, rolemove.Store{Kind: of}, keeps
}

func (p mover) state(w world) rolemove.State {
	there := p.receiving()
	s := rolemove.State{
		Group: bus.RoleGroupRest, Goal: rolelease.Side(there), Key: []byte(key), Number: p.Number, Leaving: rolelease.Side(p.Leaves),
		BeganAt: began, CutAt: began, StopAt: clock, Cuts: map[rolemove.Store]rolemove.OwnCutoff{}, Empty: map[rolemove.Store]uint64{},
	}
	s.Own = roles.Group{Side: roles.GroupSide(p.Leaves), Number: p.Number, StartedAt: began, Goal: roles.GroupSide(there), Place: placed(w.Place)}
	stopped := s.Own
	stopped.Side, stopped.From, stopped.Number = roles.GroupMoving, s.Own.Side, p.Number+1
	switch p.At {
	case "copy ahead":
		s.Step = rolemove.StepAhead
	case "cut off the mail here", "cut off the roles here":
		s.Step, s.Own = rolemove.StepCutLeaving, stopped
	case "copy the rest":
		s.Step, s.Own = rolemove.StepRest, stopped
	case "empty here":
		s.Step = rolemove.StepClean
		s.Own.Side, s.Own.Number, s.Own.Read = s.Own.Goal, p.Number+2, slices.Repeat([]uint64{(p.Number+2)*eachCutoff - 1}, int(topology.RoleMailStreams))
	default:
		s.Step = rolemove.StepCutReceiving
		if p.repairs() {
			s.Step, s.Own = rolemove.StepRepair, roles.Group{}
		}
	}
	for side, number := range map[string]uint64{there: p.Number, p.Leaves: p.Number + 1} {
		if p.repairs() {
			number = p.Number
		}
		mail, holders, _ := stores(side)
		if v := w.newest(side); v.Number == number && v.By == p.signs() {
			s.Cuts[holders] = rolemove.OwnCutoff{Store: holders, Number: number, Revision: revision(v)}
		}
		for k := range uint8(topology.RoleMailStreams) {
			if w.MailCut[side].standing() == number {
				s.Cuts[mail(k)] = rolemove.OwnCutoff{Store: mail(k), Number: number, Revision: number * eachCutoff}
			}
		}
		if (p.Phase == "asks" || p.Phase == "writes") && p.Over.Number == 0 {
			s.Empty[holders] = revision(p.Over)
		}
	}
	return s
}

func (w world) input(p mover) rolemove.Input {
	record := func(n note) roles.Group {
		if own := p.state(w).Own; own.Number == n.Number {
			own.Read = p.state(w).Own.Read
			return own
		}
		g := roles.Group{Side: roles.GroupSide(n.Side), Number: n.Number, Place: placed(w.Place)}
		if n.Side == moving {
			g.From = roles.GroupSide(n.Leaves)
		}
		if n.Started {
			g.StartedAt, g.Goal = began, roles.GroupSide(p.receiving())
		}
		return g
	}
	read := func(g roles.Group) rolemove.NoteRead {
		return rolemove.NoteRead{State: rolemove.ReadFound, Revision: g.Number, At: clock, Answer: roles.GroupAnswer{Said: roles.GroupGood, Group: g}}
	}
	first, second := record(w.Note), record(w.Note)
	if w.isApart() {
		first = roles.Group{Side: roles.GroupListener, Number: w.Note.Number}
		second = roles.Group{Side: roles.GroupService, Number: w.Note.Number, StartedAt: began, Goal: roles.GroupService}
	}
	small := read(roles.Group{Side: roles.GroupListener, Number: 1})
	return rolemove.Input{
		Now: clock, NotesAt: clock, Checked: new([]string),
		Notes: &rolemove.NotesRead{Small: [2]rolemove.NoteRead{small, small}, Rest: [2]rolemove.NoteRead{read(first), read(second)}},
		Sides: [2]*rolemove.SideRead{w.read(listener), w.read(service)},
	}
}

// read is what a side's stores show of this state. Each cutoff of the mail has the number of the model's one, and a
// message lies behind the cutoff that stood when it was stored. What was read or has ended is known on both sides, as the
// model's mover takes it. After two different records the model asks neither side.
func (w world) read(side string) *rolemove.SideRead {
	mail, holders, keeps := stores(side)
	of := mail(uint8(topology.RoleMailStreamOf(role.Project, role.Name)))
	s := &rolemove.SideRead{State: rolemove.ReadFound}
	for k := range uint8(topology.RoleMailStreams) {
		c := rolemove.CutoffRead{Store: mail(k), Keeps: 1}
		if n := w.MailCut[side].standing(); n > 0 {
			c.Values = []rolemove.CutoffValue{{Number: n, Revision: n * eachCutoff, At: stored, Subject: "a cutoff"}}
		}
		s.Cutoffs = append(s.Cutoffs, c)
	}
	c := rolemove.CutoffRead{Store: holders, Keeps: keeps}
	values := w.RoleCut[side]
	if w.keepsOne() {
		values = slices.Repeat(values, keeps)
	}
	for i, v := range values {
		before := uint64(0)
		if w.keepsOne() {
			before = uint64(len(values) - 1 - i)
		}
		c.Values = append(c.Values, rolemove.CutoffValue{Number: v.Number, Revision: revision(v) - before, At: stored})
	}
	s.Cutoffs = append(s.Cutoffs, c)
	for k := range uint8(topology.RoleMailStreams) {
		s.Positions = append(s.Positions, rolemove.Position{Store: mail(k), Sequence: w.MailCut[side].standing() * eachCutoff, At: stored})
	}
	from := rolelease.Sender{Kind: rolelease.CallerSession, Principal: "a principal", Session: "sender"}
	for _, id := range w.Stored {
		isOver := slices.Contains(w.Ended, id) || slices.Contains(w.Read, id)
		if isOver && !w.isApart() && !slices.ContainsFunc(w.Box[side], func(e entry) bool { return e.Of == id }) {
			s.Ended = append(s.Ended, rolelease.CopyID(from, id, role))
		}
	}
	for i, e := range w.Box[side] {
		if e.By == "service" {
			continue
		}
		record, err := rolelease.NewCopy(rolelease.Message{
			To: role, From: from, ID: e.Of, Origin: "a.subject", Mentions: rolelease.Mentions{Placed: true},
			Public:   func(string) rolelease.Answer { return rolelease.Yes },
			NoticeID: strings.Repeat("a", 32), NoticeEventID: strings.Repeat("b", 32),
		})
		if err != nil {
			panic(err)
		}
		if e.By == "mover" {
			// The copies of a finished move lie behind no cutoff, and each move has a number.
			record.Move = max(1, uint64(e.Era))
		}
		m := rolemove.Message{
			Role: role, ID: e.Of, First: stored.Add(time.Duration(slices.Index(w.Stored, e.Of)) * time.Second), Record: record, Store: of,
			StoredID: storedID(e, i), Subject: storedID(e, i), Sequence: numbered(uint64(e.Era), i), At: stored,
		}
		switch e.Ends {
		case noMark:
		case receipt:
			m.Outcome = &rolelease.Outcome{
				Answer: rolelease.SendAnswer{Result: rolelease.SendStored}, Ended: rolelease.EndConfirmed, Sequence: m.Sequence, EndedAt: stored,
			}
		default:
			m.End = &rolemove.End{Reason: rolelease.EndExpired, Store: of, Sequence: numbered(uint64(e.Ends), i)}
		}
		s.Messages = append(s.Messages, m)
		s.Positions[of.Number].Listed++
		s.Positions[of.Number].Read++
	}
	slices.SortStableFunc(s.Messages, func(a, b rolemove.Message) int { return a.First.Compare(b.First) })
	if h := w.Holder[side]; h.Who != "" {
		lease := rolelease.Lease{Role: role, Epoch: h.Epoch + 1}
		if h.Who != "nobody" {
			lease.Holder = &rolelease.Holder{Session: h.Who, ClaimedAt: stored}
		}
		s.Holders = []rolemove.Holder{{Lease: lease, RenewedAt: clock}}
	}
	return s
}

// olderListener is a listener of an older release that starts once the move has ended. It knows no place and no cutoff,
// and gives out what its lanes do not show as done.
func (r *replay) olderListener(w world, p mover) {
	opened := rolemove.Next(p.state(w), w.input(p)).State.Plan
	if len(opened) == 0 || opened[0].Kind != rolemove.ActionNote || opened[0].Note.Record.Side != roles.GroupService {
		return
	}
	state, in := p.state(w), w.input(p)
	state.Step, state.Own = rolemove.StepClean, opened[0].Note.Record
	now := rolemove.NoteRead{State: rolemove.ReadFound, Revision: 1, At: clock, Answer: roles.GroupAnswer{Said: roles.GroupGood, Group: state.Own}}
	in.Notes.Rest = [2]rolemove.NoteRead{now, now}
	in.Sides[0].Lanes = []rolemove.Lane{{Role: role, Subject: "the lane", Revision: 1}}
	through := uint64(0)
	for _, a := range rolemove.Next(state, in).State.Plan {
		if a.Kind == rolemove.ActionLane {
			through = a.Lane.Through
		}
	}
	for i, e := range w.Box[listener] {
		if e.By != "service" {
			r.same("an older listener", true, numbered(uint64(e.Era), i) <= through)
		}
	}
}

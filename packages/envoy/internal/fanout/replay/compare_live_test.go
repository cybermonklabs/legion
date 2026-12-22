//go:build natslive

package replay_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The acknowledgement rule, where the arm's form differs from the model's. An owner acknowledges
// only the deliveries it holds, and after a takeover or a restore of ENVOY_NOTIFICATIONS it may
// hold none of the sources the model has acknowledged. So at every state the arm's acknowledgement
// floor is at or below the model's, and equal to it after each commit step in which the arm's own
// commit acknowledged a delivery it holds, which a move of the floor during that step shows
// (ackedOwn).
//
// The router's unrouted sources. The router acknowledges, through its own checkpoint, a source that
// concerns no partition without any owner (router.Router.CommitStep), where the model's owner
// acknowledges each source and passes it with its checkpoint. So the router arm's floor may pass
// the model's over sources the whole trace leaves unrouted (unroutedSources): data sources that no
// state of the trace, any later owner's steps included, holds a copy or marker of in any mailbox.
// Each other source past the model's floor is a difference. And no owner's checkpoint passes an
// unrouted source that no routed one follows, so each side's checkpoint is weighed at the newest
// routed record at or before it (routedThrough).

// entry is one message of a context's mailbox as the comparison weighs it: its kind and the model
// position of the source it names, 0 for a marker that names none. The model keys a copy by its
// mailbox, kind and source, and the comparison does too, never by a copy id.
type entry struct {
	kind string
	src  int
}

// view is fan-out's state as the comparison weighs it, in the model's terms.
type view struct {
	// ownerTerm and ownerPhase are the owner key's; revisions is, for each model term whose process
	// is neither idle nor retired, whether the owner key is still at the revision its state batches
	// are conditional on.
	ownerTerm  int
	ownerPhase string
	revisions  map[int]bool
	// checkpoint and acked are the newest record the checkpoint and the acknowledgement floor have
	// passed, a record a restore lost aside; ackedOwn is whether the arm's own commit moved its
	// floor in the step that led to the state.
	checkpoint, acked int
	ackedOwn          bool
	// copied is the newest record whose copy step completed, a record a restore lost aside; the
	// router arm's owners hold theirs within their runs, which the comparison does not read.
	copied *int
	// copyFence and mailboxFence are each fence's term and the count of its stream's model
	// messages stored before the term installed it.
	copyFence, mailboxFence modelFence
	rebuilding              bool
	roles                   map[int]string
	// mailboxes are each context's messages, oldest first, a repeat of an earlier message of its
	// mailbox aside: the model's rebuild stores repeats a receiver answers as already applied, and
	// the arm's copy ids may leave them out. Consecutive stream_replaced markers are one, and so are
	// consecutive rebuild_complete markers: the model's restore of both streams writes one marker of
	// each kind where the arm writes one for each stream's recovery record. The arm's term markers,
	// which the model leaves out, are weighed by their own rule (termMarkerDiffs).
	mailboxes map[string][]entry
}

// compare is the difference between the model's state st and the arm's, "" where they agree.
func (r *replay) compare(st modelState) string {
	if r.absorbed && st.fanout.rebuildTo > 0 {
		return ""
	}
	mailboxes := map[string][]mailboxMessage{}
	for _, c := range modelContexts {
		mailboxes[c] = r.w.mailbox(c)
	}
	m, a := r.modelView(st), r.armView(st, mailboxes)
	if r.kind == "router" {
		r.deposedAgree(st, m, &a)
	}
	var diffs []string
	add := func(field string, model, arm any) {
		if fmt.Sprint(model) != fmt.Sprint(arm) {
			diffs = append(diffs, fmt.Sprintf("  %s: model %v, arm %v", field, model, arm))
		}
	}
	add("owner term", m.ownerTerm, a.ownerTerm)
	add("owner phase", m.ownerPhase, a.ownerPhase)
	add("owner key at each process's revision", m.revisions, a.revisions)
	add("checkpoint", r.routedThrough(m.checkpoint), r.routedThrough(a.checkpoint))
	switch {
	case a.acked > m.acked && !r.unroutedThrough(m.acked, a.acked):
		diffs = append(diffs, fmt.Sprintf("  acknowledged through: model %d, arm %d, past the model's", m.acked, a.acked))
	case a.ackedOwn && a.acked < m.acked:
		diffs = append(diffs, fmt.Sprintf("  acknowledged through, after the arm's own commit: model %d, arm %d", m.acked, a.acked))
	}
	if a.copied != nil {
		add("copied through", *m.copied, *a.copied)
	}
	add("copy fence (term, model records before it)", m.copyFence, a.copyFence)
	add("mailbox fence (term, model messages before it)", m.mailboxFence, a.mailboxFence)
	add("a rebuild runs", m.rebuilding, a.rebuilding)
	add("processes", m.roles, a.roles)
	for _, c := range modelContexts {
		for _, diff := range termMarkerDiffs(mailboxes[c]) {
			diffs = append(diffs, fmt.Sprintf("  term markers of %s: %s", c, diff))
		}
		model := m.mailboxes[c]
		if fmt.Sprint(model) != fmt.Sprint(a.mailboxes[c]) {
			if kept, excused := r.excuse(st, c, a.mailboxes[c]); excused != nil {
				model = kept
				for _, q := range excused {
					if !r.excused[q] {
						r.excused[q] = true
						r.t.Logf("%s state %d: excused resolver-era observation: context %s, model mailbox message %d, %s; the arm's mailbox holds no such message",
							r.name, st.index, c, q, r.excusable(st, c)[q])
					}
				}
			}
		}
		add("mailbox of "+c, model, a.mailboxes[c])
	}
	return strings.Join(diffs, "\n")
}

// deposedAgree takes, in the router arm, a process the arm stopped as the model's active process
// of its term where that term is below the owner key's and the model's process stores nothing
// more. In this layout every route of a partition reaches every live owner of it, so a deposed
// owner takes the new term's first route and stops at its write, which the new term's owner key or
// fence refuses, where the model's process of the deposed term goes on until a step of its own is
// refused. The two agree only while the arm's process stopped at such a refusal, so it stored
// nothing past the model's state, which the rest of the comparison weighs, and each later step the
// model takes of that process stores nothing, each of its writes refused.
func (r *replay) deposedAgree(st modelState, m view, a *view) {
	for term, role := range a.roles {
		if role != "stopped" || m.roles[term] != "active" || term >= a.ownerTerm {
			continue
		}
		if stop := r.arm.stopped(term); !errors.Is(stop, store.ErrSuperseded) && !errors.Is(stop, store.ErrFenceRefused) {
			continue
		}
		if !r.storesNothingLater(st, term) {
			continue
		}
		a.roles[term] = "active"
		if !r.deposed[term] {
			r.deposed[term] = true
			r.t.Logf("%s state %d: the arm's process of term %d stopped at a refused write after the takeover (%v); the model's goes on storing nothing", r.name, st.index, term, r.arm.stopped(term))
		}
	}
}

// storesNothingLater reports whether each step the trace takes of term's process after st, while
// the model holds that process active, leaves the stream, every mailbox, the checkpoint and the
// acknowledgement floor as they were.
func (r *replay) storesNothingLater(st modelState, term int) bool {
	for i := 1; i < len(r.trace); i++ {
		before, s := r.trace[i-1], r.trace[i]
		if s.index <= st.index {
			continue
		}
		if before.fanout.procs[term].role != "active" {
			return true
		}
		if t, err := s.pickInt("t"); err != nil || t != term {
			continue
		}
		if len(s.stream) != len(before.stream) || len(s.items) != len(before.items) ||
			s.fanout.cpSeq != before.fanout.cpSeq || s.fanout.acked != before.fanout.acked {
			return false
		}
	}
	return true
}

// termMarkerDiffs are where a context's mailbox, msgs in stream order, departs from the term-marker
// rule: an owner writes a term marker before its term's first write on a mailbox subject, and
// before its first write there after a restore that gave ENVOY_MAILBOXES another identity. So a
// term marker lies between each two stored writes of different writers (mailboxMessage.writer),
// and before a subject's first write, and none lies between two writes of one writer. A term
// marker no write follows before the next marker or the subject's end comes before a write the
// stream did not keep: one the mailbox fence refused, one its duplicate window held, or one a
// restore or an expiry took.
func termMarkerDiffs(msgs []mailboxMessage) []string {
	var diffs []string
	var prev *mailboxMessage
	marker := uint64(0)
	for i := range msgs {
		m := &msgs[i]
		if m.kind == native.MarkerTerm {
			marker = m.seq
			continue
		}
		first := prev == nil || prev.writer != m.writer
		switch {
		case first && marker == 0:
			diffs = append(diffs, fmt.Sprintf("the %s at %d, its writer's (%s) first write on the subject, has no term marker before it", m.kind, m.seq, m.writer))
		case !first && marker != 0:
			diffs = append(diffs, fmt.Sprintf("the term marker at %d lies between two writes of one writer (%s), at %d and %d", marker, m.writer, prev.seq, m.seq))
		}
		prev, marker = m, 0
	}
	return diffs
}

// excusable are the model mailbox messages of context c at st, by their model position, that the
// comparison excuses where the arm's mailbox lacks them, each with what it is: the stream_replaced
// marker that lateReplacedMarker stored, and the registration marker and each copy of a
// registration whose record the source landed again after a restore lost it (relanded).
func (r *replay) excusable(st modelState, c string) map[int]string {
	// Both are resolver-era observations, which fan-out makes only once it adopts catch-up's
	// resolver: the model marks a context by its head at the restore, and gives a re-landed
	// registration the pair of the record that landed again.
	out := map[int]string{}
	if q, p := lateMarker(r.trace, st.index, c); q > 0 {
		out[q] = fmt.Sprintf("the stream_replaced marker that lateReplacedMarker stored after the registration at model record %d", p)
	}
	for i, it := range st.items {
		if it.ctx != c {
			continue
		}
		switch it.kind {
		case "register":
			if relanded(st, it.src) {
				out[i+1] = fmt.Sprintf("the registration marker of model record %d, the registration the source landed again for the lost record %d", it.src, st.stream[it.src-1].rev)
			}
		case "copy":
			if p := inForce(st, c, it.src); p > 0 && relanded(st, p) {
				out[i+1] = fmt.Sprintf("the copy of model record %d that the registration at model record %d takes, a registration the source landed again for the lost record %d", it.src, p, st.stream[p-1].rev)
			}
		}
	}
	return out
}

// relanded reports whether model record p is a registration that the source landed again after a
// restore of ENVOY_NOTIFICATIONS lost its record: its revision names the lost record, where every
// other registration's names its own position.
func relanded(st modelState, p int) bool {
	e := st.stream[p-1]
	return e.kind == "register" && e.rev != p
}

// excuse is context c's mailbox as the model holds it at st with each excusable message that arm,
// the arm's mailbox, lacks left out, and the positions of those it left out, where that mailbox is
// arm; nil otherwise.
func (r *replay) excuse(st modelState, c string, arm []entry) ([]entry, []int) {
	excusable := r.excusable(st, c)
	var entries []entry
	var excused []int
	for i, it := range st.items {
		if it.ctx != c || it.expired {
			continue
		}
		e := entry{it.kind, it.src}
		if _, ok := excusable[i+1]; ok && !slices.Contains(arm, e) {
			excused = append(excused, i+1)
			continue
		}
		entries = append(entries, e)
	}
	kept := weigh(entries)
	if len(excused) == 0 || fmt.Sprint(kept) != fmt.Sprint(arm) {
		return nil, nil
	}
	return kept, excused
}

// lateMarker is the model mailbox position of context c's stream_replaced marker that
// lateReplacedMarker stored by state through, and the registration record it follows, the record
// that copy step handled; 0 for none. A copy step stores a stream_replaced marker only there
// (promise's copyStep), always after the trace's one restore, so its position stands from then on.
func lateMarker(states []modelState, through int, c string) (q, p int) {
	for i := 1; i < len(states) && states[i].index <= through; i++ {
		before, s := states[i-1], states[i]
		if s.action != "copyStep" {
			continue
		}
		for j := len(before.items); j < len(s.items); j++ {
			if s.items[j].ctx == c && s.items[j].kind == native.GapKindStreamReplaced {
				t, _ := s.pickInt("t")
				return j + 1, before.fanout.procs[t].cur
			}
		}
	}
	return 0, 0
}

// unroutedThrough reports whether each model record after from, through to, is one the router arm
// may acknowledge without any owner (unroutedSources).
func (r *replay) unroutedThrough(from, to int) bool {
	for p := from + 1; p <= to; p++ {
		if !r.unrouted[p] {
			return false
		}
	}
	return true
}

// routedThrough is the newest model record at or before p that is not unrouted (unroutedSources),
// 0 for none.
func (r *replay) routedThrough(p int) int {
	for ; p > 0 && r.unrouted[p]; p-- {
	}
	return p
}

// unroutedSources are the model records of states that the router arm may acknowledge without any owner:
// for the router arm alone, each message record that no state of the trace holds a mailbox message
// of, by its position; none for the scan arm, whose owners acknowledge every source.
func unroutedSources(kind string, states []modelState) map[int]bool {
	out := map[int]bool{}
	if kind != "router" {
		return out
	}
	last := states[len(states)-1]
	for p, src := range last.stream {
		if src.kind == "msg" {
			out[p+1] = true
		}
	}
	for _, s := range states {
		for _, it := range s.items {
			delete(out, it.src)
		}
	}
	return out
}

// live is the newest record at or before p that no restore lost, 0 for none.
func live(st modelState, p int) int {
	for ; p > 0; p-- {
		if p <= len(st.stream) && !st.stream[p-1].lost {
			return p
		}
	}
	return 0
}

// keptBefore is how many of the model's first n records no restore lost: the model's stream keeps
// a record a restore lost in its place, which the arm's stream no longer holds, so the comparison
// weighs the copy fence's position by the records that both hold before it.
func keptBefore(st modelState, n int) int {
	kept := 0
	for _, src := range st.stream[:min(max(n, 0), len(st.stream))] {
		if !src.lost {
			kept++
		}
	}
	return kept
}

// modelView is the model's state st as the comparison weighs it.
func (r *replay) modelView(st modelState) view {
	f := st.fanout
	v := view{
		ownerTerm: f.ownerTerm, ownerPhase: f.ownerPhase, revisions: map[int]bool{},
		checkpoint: live(st, f.cpSeq), acked: live(st, f.acked),
		copyFence: modelFence{term: f.copyFence.term, at: keptBefore(st, f.copyFence.at)}, mailboxFence: f.mboxFence, rebuilding: f.rebuildTo > 0,
		roles: map[int]string{}, mailboxes: map[string][]entry{},
	}
	copied := 0
	if n := len(f.copied); n > 0 {
		copied = live(st, f.copied[n-1])
	}
	v.copied = &copied
	for term, p := range f.procs {
		v.roles[term] = p.role
		if p.role != "idle" && p.role != "retired" {
			v.revisions[term] = f.ownerRev == p.orev
		}
	}
	for _, c := range modelContexts {
		var entries []entry
		for _, it := range st.items {
			if it.ctx == c && !it.expired {
				entries = append(entries, entry{it.kind, it.src})
			}
		}
		v.mailboxes[c] = weigh(entries)
	}
	return v
}

// armView is the arm's state as the comparison weighs it in the model's terms, beside the model's
// state st, with each context's mailbox as mailboxes holds it: after a commit step its
// acknowledgement floor is read once the server has taken the acknowledgements the arm sent.
func (r *replay) armView(st modelState, mailboxes map[string][]mailboxMessage) view {
	v := view{revisions: map[int]bool{}, roles: map[int]string{}, mailboxes: map[string][]entry{}}
	identity := r.identity()
	if data, rev, ok := r.w.stateKey("owner.0"); ok {
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
		if err != nil {
			r.t.Fatalf("decode the owner key: %v", err)
		}
		v.ownerTerm, v.ownerPhase = r.modelTerm(owner.Term), string(owner.Phase)
		for term := range st.fanout.procs {
			if role := r.role(term); role != "idle" && role != "retired" {
				v.revisions[term] = rev == r.orev[term]
			}
		}
	}
	if data, _, ok := r.w.stateKey("checkpoint.0"); ok {
		cp, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](data)
		if err != nil {
			r.t.Fatalf("decode the checkpoint: %v", err)
		}
		v.checkpoint = live(st, r.modelAt(cp.SourceStreamID, cp.SourceSeq))
	}
	floor := r.w.ackFloor()
	if st.action == "commitStep" {
		floor = r.awaitAck()
	}
	v.acked = r.modelAt(identity, floor)
	v.ackedOwn = st.action == "commitStep" && floor != r.floor
	r.floor = floor
	if _, ok := r.arm.settled(1); ok {
		for term := range st.fanout.procs {
			if seq, _ := r.arm.settled(term); seq > 0 {
				r.copied = max(r.copied, r.modelAt(identity, seq))
			}
		}
		copied := live(st, r.copied)
		v.copied = &copied
	}
	if fence, ok := r.w.last(bus.Stream, native.CopyFenceSubject(0)); ok {
		version, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](fence.Data)
		if err != nil {
			r.t.Fatalf("decode the copy fence: %v", err)
		}
		before := 0
		for p := 1; p <= len(r.records); p++ {
			if seq, ok := r.seqIn(p, identity); ok && seq < fence.Sequence {
				before++
			}
		}
		v.copyFence = modelFence{term: r.modelTerm(version.Term), at: before}
	}
	if fence, ok := r.w.last(native.MailboxStream, native.MailboxFenceSubject(0)); ok {
		version, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](fence.Data)
		if err != nil {
			r.t.Fatalf("decode the mailbox fence: %v", err)
		}
		before := 0
		for _, seq := range r.armItems() {
			if seq < fence.Sequence {
				before++
			}
		}
		v.mailboxFence = modelFence{term: r.modelTerm(version.Term), at: before}
	}
	v.rebuilding = len(r.rebuilding) > 0
	for term := range st.fanout.procs {
		v.roles[term] = r.role(term)
	}
	for _, c := range modelContexts {
		var entries []entry
		for _, m := range mailboxes[c] {
			if !r.baseline[m.seq] && m.kind != native.MarkerTerm {
				entries = append(entries, r.entryOf(c, m))
			}
		}
		v.mailboxes[c] = weigh(entries)
	}
	return v
}

// role is model term's process in the arm as the model names it: retired once a restart replaced
// it, and otherwise the arm's (arm.role).
func (r *replay) role(term int) string {
	if r.retired[term] {
		return "retired"
	}
	return r.arm.role(term)
}

// modelTerm is the model's term of the arm's term, its negation where the replay made no
// acquisition of it.
func (r *replay) modelTerm(term uint64) int {
	if t, ok := r.terms[term]; ok {
		return t
	}
	return -int(term)
}

// entryOf is the arm's mailbox message m of context c in the model's terms.
func (r *replay) entryOf(c string, m mailboxMessage) entry {
	switch m.kind {
	case "copy", "register":
		return entry{m.kind, r.modelOf(m.sourceStream, m.sourceSeq)}
	case native.GapKindRepositoryWithheld:
		return entry{m.kind, r.withheldSource(c, m.msgID)}
	}
	return entry{m.kind, 0}
}

// withheldSource is the model position of the source a repository_withheld marker of context c
// withholds, read from its Nats-Msg-Id, the marker id of its kind, its mailbox and its source
// (native.FanoutMarkerID); 0 where no model record's marker has that id.
func (r *replay) withheldSource(c, msgID string) int {
	for p := 1; p <= len(r.records); p++ {
		rec := r.records[p-1]
		identities := []string{rec.identity}
		for _, link := range r.links {
			if slices.Contains(identities, link.From) && rec.seq <= link.RestoredThrough {
				identities = append(identities, link.To)
			}
		}
		for _, identity := range identities {
			id, err := native.FanoutMarkerID(native.FanoutMarker{
				Kind: native.GapKindRepositoryWithheld, MailboxSubject: mailboxOf(r.t, c),
				GapStreamID: identity, GapFirstSeq: rec.seq,
			})
			if err != nil {
				continue
			}
			rest, found := strings.CutPrefix(msgID, native.FanoutMsgIDPrefix+id)
			if found && (rest == "" || strings.HasPrefix(rest, ":")) {
				return p
			}
		}
	}
	return 0
}

// weigh is a mailbox's entries as the comparison weighs them: a repeat of an earlier entry that
// names a source aside, and consecutive stream_replaced or rebuild_complete markers taken as one.
func weigh(entries []entry) []entry {
	var out []entry
	for _, e := range entries {
		switch {
		case e.src > 0 && slices.Contains(out, e):
		case (e.kind == native.GapKindStreamReplaced || e.kind == "rebuild_complete") && len(out) > 0 && out[len(out)-1] == e:
		default:
			out = append(out, e)
		}
	}
	return out
}

// sortUnique sorts seqs and drops repeats.
func sortUnique(seqs *[]uint64) {
	slices.Sort(*seqs)
	*seqs = slices.Compact(*seqs)
}

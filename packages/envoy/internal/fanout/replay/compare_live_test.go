//go:build natslive

package replay_test

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The replay's two rules where the arm's form differs from the model's, as INFRA-8633's architect
// decided them (dispatch://INFRA-8633/comment/1b95fb29-9c08-431b-8d52-da58d4047b11 and
// dispatch://INFRA-8633/comment/15881f88-2e05-48c5-8082-e86845b8a54c).
//
// The restart mapping. The model's restartOwner keeps the owner's term and installs a new mailbox
// fence. The arm restarts an owner only by activating its holder again, which takes the next term
// (store.Contender.TakeOwnerKey) and installs both fences again, so no write of the old process can
// land. So the arm's term after a restart stands for the same model term, which must have risen by
// exactly one (restartOwner). The model installs no copy fence at a restart, so the copy fence's
// position is weighed at the first arm version of its model term (fenceAt). The model keeps the
// mailbox fences in ENVOY_MAILBOXES and the copy fence outside ENVOY_NOTIFICATIONS: a restore that
// puts back an older mailbox fence stops the model's process and the arm's owner alike, and the
// model's forced restartOwner activates the holder again (reactivate); a restore that puts back
// only the copy fence's older version stops the arm's owner alone (store.ErrRestored), which is
// activated again at once, its new mailbox fence version standing for the model's fence in force
// (mailboxFenceAt). Every other stop is a difference the comparison reports.
//
// The acknowledgement rule. An owner acknowledges only the deliveries it holds, and after a
// takeover or a restore of ENVOY_NOTIFICATIONS it may hold none of the sources the model has
// acknowledged. So at every state the arm's acknowledgement floor is at or below the model's, and
// equal to it after each commit step in which the arm's own commit acknowledged a delivery it
// holds, which a move of the floor during that step shows (ackedOwn).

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
	// is not idle, whether the owner key is still at the revision its state batches are
	// conditional on.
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
	// each kind where the arm writes one for each stream's recovery record.
	mailboxes map[string][]entry
}

// compare is the difference between the model's state st and the arm's, "" where they agree.
func (r *replay) compare(st modelState) string {
	if r.absorbed && st.fanout.rebuildTo > 0 {
		return ""
	}
	m, a := r.modelView(st), r.armView(st)
	var diffs []string
	add := func(field string, model, arm any) {
		if fmt.Sprint(model) != fmt.Sprint(arm) {
			diffs = append(diffs, fmt.Sprintf("  %s: model %v, arm %v", field, model, arm))
		}
	}
	add("owner term", m.ownerTerm, a.ownerTerm)
	add("owner phase", m.ownerPhase, a.ownerPhase)
	add("owner key at each process's revision", m.revisions, a.revisions)
	add("checkpoint", m.checkpoint, a.checkpoint)
	switch {
	case a.acked > m.acked:
		diffs = append(diffs, fmt.Sprintf("  acknowledged through: model %d, arm %d, past the model's", m.acked, a.acked))
	case a.ackedOwn && a.acked != m.acked:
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
		add("mailbox of "+c, m.mailboxes[c], a.mailboxes[c])
	}
	return strings.Join(diffs, "\n")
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

// modelView is the model's state st as the comparison weighs it.
func (r *replay) modelView(st modelState) view {
	f := st.fanout
	v := view{
		ownerTerm: f.ownerTerm, ownerPhase: f.ownerPhase, revisions: map[int]bool{},
		checkpoint: live(st, f.cpSeq), acked: live(st, f.acked),
		copyFence: f.copyFence, mailboxFence: f.mboxFence, rebuilding: f.rebuildTo > 0,
		roles: map[int]string{}, mailboxes: map[string][]entry{},
	}
	copied := 0
	if n := len(f.copied); n > 0 {
		copied = live(st, f.copied[n-1])
	}
	v.copied = &copied
	for term, p := range f.procs {
		v.roles[term] = p.role
		if p.role != "idle" {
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
// state st: after a commit step its acknowledgement floor is waited for up to st's.
func (r *replay) armView(st modelState) view {
	v := view{revisions: map[int]bool{}, roles: map[int]string{}, mailboxes: map[string][]entry{}}
	identity := r.identity()
	if data, rev, ok := r.w.stateKey("owner.0"); ok {
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](data)
		if err != nil {
			r.t.Fatalf("decode the owner key: %v", err)
		}
		v.ownerTerm, v.ownerPhase = r.modelTerm(owner.Term), string(owner.Phase)
		for term := range st.fanout.procs {
			if role := r.arm.role(term); role != "idle" {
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
	want := uint64(0)
	if p := live(st, st.fanout.acked); p > 0 {
		want, _ = r.seqIn(p, identity)
	}
	floor := r.w.ackFloor()
	if st.action == "commitStep" {
		floor = r.awaitAck(want)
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
		term := r.modelTerm(version.Term)
		first := r.fenceAt(bus.Stream, term, fence.Sequence)
		before := 0
		for p := 1; p <= len(r.records); p++ {
			if seq, ok := r.seqIn(p, identity); ok && seq < first {
				before++
			}
		}
		v.copyFence = modelFence{term: term, at: before}
	}
	if fence, ok := r.w.last(native.MailboxStream, native.MailboxFenceSubject(0)); ok {
		version, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](fence.Data)
		if err != nil {
			r.t.Fatalf("decode the mailbox fence: %v", err)
		}
		term := r.modelTerm(version.Term)
		first := r.mailboxFenceAt(fence.Sequence)
		before := 0
		for _, seq := range r.armItems() {
			if seq < first {
				before++
			}
		}
		v.mailboxFence = modelFence{term: term, at: before}
	}
	v.rebuilding = len(r.rebuilding) > 0
	for term := range st.fanout.procs {
		v.roles[term] = r.arm.role(term)
	}
	for _, c := range modelContexts {
		var entries []entry
		for _, m := range r.w.mailbox(c) {
			if !r.baseline[m.seq] {
				entries = append(entries, r.entryOf(c, m))
			}
		}
		v.mailboxes[c] = weigh(entries)
	}
	return v
}

// fenceAt is the sequence of the first version of stream's fence the arm stored under model term,
// by the restart mapping; seq, the current version's, records it where none is recorded yet. The
// comparison runs after every step, so the first version it records is the term's first install.
func (r *replay) fenceAt(stream string, term int, seq uint64) uint64 {
	key := fenceKey{stream: stream, term: term}
	if first, ok := r.fences[key]; ok {
		return first
	}
	r.fences[key] = seq
	return seq
}

// mailboxFenceAt is the sequence of the arm's mailbox fence version that stands for the version at
// seq: itself, unless the arm installed it where the model installed none.
func (r *replay) mailboxFenceAt(seq uint64) uint64 {
	if first, ok := r.mailboxFences[seq]; ok {
		return first
	}
	return seq
}

// fenceKey is a fence by its stream and the model term of its version.
type fenceKey struct {
	stream string
	term   int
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

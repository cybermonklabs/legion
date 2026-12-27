package scan

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The partition's state in envoy_fanout. A state batch carries, beside the checkpoint, the keys of
// the core's state that changed: each context's, context.<partition>.<sid>.<ctx> (listenerwire.FanoutContextState),
// and each project's authority as the partition applied it, authority.<partition>.<project>
// (listenerwire.FanoutAuthorityState); the checkpoint itself carries the newest pass and the
// mapped agent-input cut. An owner reads them back at its activation, as of the checkpoint it
// recovers.

// stateQuantum is how far a context's stored presence or absence clock may lag the core's before
// a state batch writes the context again. A session's presence and every absent context's clock
// move each second; written at each move they would rewrite every such key once a second. A
// successor's presence reader reads again every presence after the position the checkpoint names,
// and an absence clock stored up to this much short only retires its context that much later.
const stateQuantum = time.Minute

// contextKey is the key of envoy_fanout that holds key's context state.
func contextKey(partition uint32, key protocol.ContextKey) string {
	return store.ContextPrefix(partition) + key.Session + "." + key.Context
}

// saved are the state keys of envoy_fanout as the owner last read or committed them: each
// context's value, and each project's authority and each session's owed wakes as encoded.
type saved struct {
	contexts  map[protocol.ContextKey]listenerwire.FanoutContextState
	authority map[string][]byte
	wakes     map[string][]byte
}

// readState decodes the witnessed saved state before reading mutable context keys. Incomplete
// registered hydration keeps its metadata and is re-derived as a session hold before any decision.
func (p *Partition) readState(ctx context.Context, rec *store.Recovery) (protocol.State, saved, error) {
	checkpoint := rec.Checkpoint
	state := protocol.State{
		Contexts:  map[protocol.ContextKey]protocol.ContextState{},
		Presence:  map[string]time.Time{},
		Authority: map[string]listenerwire.FanoutAuthorityState{},
	}
	kept := saved{contexts: map[protocol.ContextKey]listenerwire.FanoutContextState{}, authority: map[string][]byte{}, wakes: map[string][]byte{}}
	if checkpoint != nil {
		if checkpoint.LastPassSeq != nil {
			// A checkpoint written before pass_control_stream_id was declared names no ENVOY_CONTROL
			// identity, so its pass decides nothing (protocol.Pass).
			state.LastPass = &protocol.Pass{
				Seq: *checkpoint.LastPassSeq, At: checkpoint.LastPassAt,
				Control: checkpoint.PassControlStreamID, Notifications: checkpoint.PassStreamID,
			}
		}
		if checkpoint.CutStreamID != "" && checkpoint.CutSeq != nil {
			state.Cut = &protocol.Position{StreamID: checkpoint.CutStreamID, Seq: *checkpoint.CutSeq}
		}
	}
	contextPrefix, authorityPrefix, wakePrefix := store.ContextPrefix(p.partition), store.AuthorityKey(p.partition, ""), store.WakePrefix(p.partition)
	keys, err := p.owner.RecoveredState()
	if err != nil {
		return protocol.State{}, saved{}, err
	}
	contexts, authority, wakeKeys := map[string][]byte{}, map[string][]byte{}, map[string][]byte{}
	for key, data := range keys {
		if name, ok := strings.CutPrefix(key, contextPrefix); ok {
			contexts[name] = data
		} else if name, ok := strings.CutPrefix(key, authorityPrefix); ok {
			authority[name] = data
		} else if strings.HasPrefix(key, wakePrefix) {
			wakeKeys[key] = data
		}
	}
	for _, key := range slices.Sorted(maps.Keys(contexts)) {
		sid, ctxID, ok := strings.Cut(key, ".")
		if !ok || native.FanoutPartition(sid, p.cfg.Partitions) != p.partition {
			continue
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutContextState](contexts[key])
		if err != nil {
			return protocol.State{}, saved{}, fmt.Errorf("scan: partition %d's context state %s: %w", p.partition, key, err)
		}
		ck := protocol.ContextKey{Session: sid, Context: ctxID}
		if record, ok := writerRecordOf(value); ok {
			p.writers[ck] = record
		}
		if p.storedHold(sid, ctxID, value) {
			kept.contexts[ck] = value
			continue
		}
		st, err := p.heads.Resume(ctx, sid, ctxID, value)
		if err != nil {
			return protocol.State{}, saved{}, fmt.Errorf("scan: partition %d's context %s/%s: %w", p.partition, sid, ctxID, err)
		}
		if hydrated, hydrationErr := p.heads.Hydrate(ctx, sid, ctxID, st); hydrationErr == nil {
			st = hydrated
		} else if st.Status == listenerwire.FanoutContextStatusRegistered {
			p.log.Warn("the saved context is recovered without copy authority; hydration will retry", "session", sid, "context", ctxID, "error", hydrationErr)
		} else {
			return protocol.State{}, saved{}, fmt.Errorf("scan: partition %d's context %s/%s: %w", p.partition, sid, ctxID, hydrationErr)
		}
		state.Contexts[ck] = st
		kept.contexts[ck] = value
		if value.PresenceAt.After(state.Presence[sid]) {
			state.Presence[sid] = value.PresenceAt
		}
	}
	for project, data := range authority {
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutAuthorityState](data)
		if err != nil {
			return protocol.State{}, saved{}, fmt.Errorf("scan: partition %d's authority of %s: %w", p.partition, project, err)
		}
		encoded, err := listenerwire.EncodeFanout(value)
		if err != nil {
			return protocol.State{}, saved{}, err
		}
		state.Authority[project] = value
		kept.authority[project] = encoded
	}
	owed := make(map[string]listenerwire.FanoutWake, len(wakeKeys))
	for key, data := range wakeKeys {
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutWake](data)
		if err != nil {
			return protocol.State{}, saved{}, fmt.Errorf("scan: partition %d's wake key %s: %w", p.partition, key, err)
		}
		if key != store.WakeKey(p.partition, value.Session) {
			return protocol.State{}, saved{}, fmt.Errorf("scan: partition %d's wake key %s holds the wakes of the session %s, whose key is %s", p.partition, key, value.Session, store.WakeKey(p.partition, value.Session))
		}
		owed[value.Session] = value
		kept.wakes[value.Session] = data
	}
	p.wakes = owed
	return state, kept, nil
}

// changes are the state keys a state batch carrying state writes, each with its encoded value, and
// the keys as they stand once it commits: each context a head put in force whose state changed,
// or whose presence or absence clock moved stateQuantum or more since it was written, each project
// whose authority changed, and each session whose owed wakes changed, with a nil value where the
// session is owed none any more. A context of a held session carries its hold position, and a
// held context whose head is not in force its held value, in each batch through, the batch's
// checkpoint, until the hold's drain has caught up and through passes it. A held, unread value
// holds nothing but the hold position, so the batch that drops the position purges its key
// instead, where the stored value is still that form and the state holds no head of its context
// in force: a later activation would otherwise restore the hold from it and drain it again. A key
// holding anything more is never purged.
func (p *Partition) changes(state protocol.State, through uint64) (map[string][]byte, saved, error) {
	changed := map[string][]byte{}
	next := saved{contexts: maps.Clone(p.saved.contexts), authority: maps.Clone(p.saved.authority), wakes: maps.Clone(p.saved.wakes)}
	write := func(key protocol.ContextKey, value listenerwire.FanoutContextState) error {
		if h := p.holds[key.Session]; h != nil && h.baselineWire != nil && !(h.caughtUp && through >= h.joinedAt) {
			if baseline, ok := h.baselineWire[key.Context]; ok {
				baseline.PresenceAt = value.PresenceAt
				value = baseline
			}
		}
		p.markValue(&value, key, through)
		if value.Status == "" && value.HoldSeq == nil {
			if before, ok := next.contexts[key]; ok && heldUnread(before) {
				changed[contextKey(p.partition, key)] = nil
				delete(next.contexts, key)
			}
			return nil
		}
		p.writerValue(&value, key, through)
		if before, ok := next.contexts[key]; ok {
			// A field a later release wrote is kept and written back unchanged.
			value.Unknown = before.Unknown
			if !moved(before, value) {
				return nil
			}
		}
		encoded, err := listenerwire.EncodeFanout(value)
		if err != nil {
			return fmt.Errorf("scan: partition %d's state of %s/%s: %w", p.partition, key.Session, key.Context, err)
		}
		changed[contextKey(p.partition, key)] = encoded
		next.contexts[key] = value
		return nil
	}
	for key, st := range state.Contexts {
		value, ok := store.ContextStateValue(st, state.Presence[key.Session])
		if !ok {
			continue
		}
		if err := write(key, value); err != nil {
			return nil, saved{}, err
		}
	}
	for sid, h := range p.holds {
		for ctx, value := range h.values {
			key := protocol.ContextKey{Session: sid, Context: ctx}
			if _, ok := state.Contexts[key]; ok {
				continue
			}
			if err := write(key, value); err != nil {
				return nil, saved{}, err
			}
		}
	}
	for project, value := range state.Authority {
		encoded, err := listenerwire.EncodeFanout(value)
		if err != nil {
			return nil, saved{}, fmt.Errorf("scan: partition %d's authority of %s: %w", p.partition, project, err)
		}
		if bytes.Equal(next.authority[project], encoded) {
			continue
		}
		changed[store.AuthorityKey(p.partition, project)] = encoded
		next.authority[project] = encoded
	}
	for sid, value := range p.wakes {
		encoded, err := listenerwire.EncodeFanout(value)
		if err != nil {
			return nil, saved{}, fmt.Errorf("scan: partition %d's wakes owed to %s: %w", p.partition, sid, err)
		}
		if bytes.Equal(next.wakes[sid], encoded) {
			continue
		}
		changed[store.WakeKey(p.partition, sid)] = encoded
		next.wakes[sid] = encoded
	}
	for sid := range next.wakes {
		if _, ok := p.wakes[sid]; !ok {
			changed[store.WakeKey(p.partition, sid)] = nil
			delete(next.wakes, sid)
		}
	}
	return changed, next, nil
}

// reconcile adds to changed what makes the partition's context, authority and wake keys in
// envoy_fanout, as the last recovery in place read them (restoredDisk), what next holds: each key
// of next whose encoded value the read lacks or holds otherwise, with next's metadata, the fields
// a later release wrote among them, and a purge of each context key of the partition's sessions,
// by the rule the activation reads them by (readState), and each wake key the read holds and next
// lacks. A project's authority the read holds and next lacks stays: no batch purges an authority
// key, so the read's is no key the owner took away, and the store writes the owner's live
// visibility floors (store.Owner.CommitRepair).
func (p *Partition) reconcile(changed map[string][]byte, next saved) error {
	want := make(map[string][]byte, len(next.contexts)+len(next.authority)+len(next.wakes))
	for key, value := range next.contexts {
		encoded, err := listenerwire.EncodeFanout(value)
		if err != nil {
			return fmt.Errorf("scan: partition %d's state of %s/%s: %w", p.partition, key.Session, key.Context, err)
		}
		want[contextKey(p.partition, key)] = encoded
	}
	for project, encoded := range next.authority {
		want[store.AuthorityKey(p.partition, project)] = encoded
	}
	for sid, encoded := range next.wakes {
		want[store.WakeKey(p.partition, sid)] = encoded
	}
	for key, encoded := range want {
		if _, ok := changed[key]; ok {
			continue
		}
		if stored, ok := p.restoredDisk[key]; ok && bytes.Equal(stored, encoded) {
			continue
		}
		changed[key] = encoded
	}
	contexts, wakes := store.ContextPrefix(p.partition), store.WakePrefix(p.partition)
	for key := range p.restoredDisk {
		if _, ok := want[key]; ok {
			continue
		}
		if _, ok := changed[key]; ok {
			continue
		}
		if name, ok := strings.CutPrefix(key, contexts); ok {
			if sid, _, ok := strings.Cut(name, "."); !ok || native.FanoutPartition(sid, p.cfg.Partitions) != p.partition {
				continue
			}
		} else if !strings.HasPrefix(key, wakes) {
			continue
		}
		changed[key] = nil
	}
	return nil
}

// moved reports whether a context's state now differs from before, as written, enough to write
// it again: any field of its head in force or of the newest head read, or its presence or absence
// clock by stateQuantum.
func moved(before, now listenerwire.FanoutContextState) bool {
	head := func(v listenerwire.FanoutContextState) listenerwire.FanoutContextState {
		v.PresenceAt, v.AbsenceMs = time.Time{}, 0
		return v
	}
	if !reflect.DeepEqual(head(before), head(now)) {
		return true
	}
	presence := now.PresenceAt.Sub(before.PresenceAt)
	absence := time.Duration(now.AbsenceMs)*time.Millisecond - time.Duration(before.AbsenceMs)*time.Millisecond
	return presence.Abs() >= stateQuantum || absence.Abs() >= stateQuantum || before.PresenceAt.IsZero() != now.PresenceAt.IsZero()
}

func heldUnread(v listenerwire.FanoutContextState) bool {
	return v.Status == "" && v.Change == "" && v.Cut == nil && v.Revision == nil && v.Epoch == nil && v.Parts == nil &&
		len(v.Accepted) == 0 && len(v.Follows) == 0 && v.CutStreamID == "" && v.RegistrationOrigin == "" && v.RegistrationRevision == nil && v.RetiredSeq == nil &&
		v.WriterKind == "" && v.WriterStreamID == "" && v.WriterStartSeq == nil && v.WriterMailboxStreamID == "" &&
		v.WriterFirstSeq == nil && v.WriterLastSeq == nil && v.WriterSettledAt.IsZero() &&
		v.RebuildEndStreamID == "" && v.RebuildEndSeq == nil && len(v.RebuildEndRecoveryIDs) == 0 && len(v.Unknown) == 0
}

const writerKept = 96 * time.Hour

type writerRecord struct {
	kind      listenerwire.FanoutWriterKind
	start     protocol.Position
	mailboxes string
	first     uint64
	last      uint64
	settledAt time.Time
}

func writerRecordOf(value listenerwire.FanoutContextState) (*writerRecord, bool) {
	if value.WriterKind == "" || value.WriterStartSeq == nil || value.WriterFirstSeq == nil || value.WriterLastSeq == nil {
		return nil, false
	}
	return &writerRecord{
		kind: value.WriterKind, start: protocol.Position{StreamID: value.WriterStreamID, Seq: *value.WriterStartSeq},
		mailboxes: value.WriterMailboxStreamID, first: *value.WriterFirstSeq, last: *value.WriterLastSeq, settledAt: value.WriterSettledAt,
	}, true
}

func (p *Partition) noteWriter(o *owed, w protocol.Write, seq uint64) {
	if o.writer == "" {
		return
	}
	mailboxes, _ := p.cw.NewestWrite()
	key := protocol.ContextKey{Session: w.Session, Context: w.Context}
	r := p.writers[key]
	if r == nil || !r.settledAt.IsZero() || r.kind != o.writer || r.start != o.writerStart || r.mailboxes != mailboxes {
		r = &writerRecord{kind: o.writer, start: o.writerStart, mailboxes: mailboxes, first: seq, last: seq}
		p.writers[key] = r
	}
	r.first, r.last = min(r.first, seq), max(r.last, seq)
}

func (p *Partition) writerValue(value *listenerwire.FanoutContextState, key protocol.ContextKey, through uint64) {
	value.WriterKind, value.WriterStreamID, value.WriterStartSeq = "", "", nil
	value.WriterMailboxStreamID, value.WriterFirstSeq, value.WriterLastSeq, value.WriterSettledAt = "", nil, nil, time.Time{}
	r := p.writers[key]
	if r == nil {
		return
	}
	now := p.clock.Now()
	if r.settledAt.IsZero() && p.writerSettled(r, key, through) {
		r.settledAt = now
	}
	if !r.settledAt.IsZero() && now.Sub(r.settledAt) >= writerKept {
		delete(p.writers, key)
		return
	}
	start, first, last := r.start.Seq, r.first, r.last
	value.WriterKind, value.WriterStreamID, value.WriterStartSeq = r.kind, r.start.StreamID, &start
	value.WriterMailboxStreamID, value.WriterFirstSeq, value.WriterLastSeq, value.WriterSettledAt = r.mailboxes, &first, &last, r.settledAt
}

func (p *Partition) writerSettled(r *writerRecord, key protocol.ContextKey, through uint64) bool {
	if r.kind == listenerwire.FanoutWriterKindBackfill {
		return through >= r.start.Seq
	}
	h := p.holds[key.Session]
	return h == nil || h.caughtUp && through >= h.joinedAt
}

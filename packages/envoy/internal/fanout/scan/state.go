package scan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The partition's state in envoy_fanout. A state batch carries, beside the checkpoint, the keys of
// the core's state that changed: each context's, context.<sid>.<ctx> (listenerwire.FanoutContextState),
// and each project's authority as the partition applied it, authority.<partition>.<project>
// (listenerwire.FanoutAuthorityState); the checkpoint itself carries the newest pass and the
// mapped agent-input cut. An owner reads them back at its activation, as of the checkpoint it
// recovers.

// stateStream is envoy_fanout's stream.
const stateStream = "KV_" + topology.FanoutStateBucket

// kvOperationHeader is the header of a message that deletes or purges its key.
const kvOperationHeader = "KV-Operation"

// stateQuantum is how far a context's stored presence or absence clock may lag the core's before
// a state batch writes the context again. A session's presence and every absent context's clock
// move each second; written at each move they would rewrite every such key once a second. A new
// owner reads the presence bucket's tail itself before it weighs absence, and an absence clock
// stored up to this much short only retires its context that much later.
const stateQuantum = time.Minute

// stateSubject is key's subject in envoy_fanout.
func stateSubject(key string) string { return "$KV." + topology.FanoutStateBucket + "." + key }

// contextKey is the key of envoy_fanout that holds key's context state.
func contextKey(key protocol.ContextKey) string { return "context." + key.Session + "." + key.Context }

// authorityKey is the key of envoy_fanout that holds project's authority as partition applied it.
func authorityKey(partition uint32, project string) string {
	return "authority." + strconv.FormatUint(uint64(partition), 10) + "." + project
}

// saved are the state keys of envoy_fanout as the owner last read or committed them: each
// context's value, and each project's authority as encoded.
type saved struct {
	contexts  map[protocol.ContextKey]listenerwire.FanoutContextState
	authority map[string][]byte
}

// readState reads the partition's state as of checkpoint, nil for none, at envoy_fanout's leader:
// each context of the partition's sessions, each project's authority as the partition applied it,
// and from the checkpoint the newest pass and the mapped cut; and answers it with the keys as read.
// A registered context's scope and cut come from the record in force, which the context's record
// sequence names, read from ENVOY_NOTIFICATIONS' leader through the adapter of context records;
// a context whose record in force the stream no longer holds, or the adapter cannot read, is left
// out, as no record speaks for it, and its key is left as it is until a later record of it.
func (p *Partition) readState(ctx context.Context, checkpoint *listenerwire.FanoutCheckpoint) (protocol.State, saved, error) {
	state := protocol.State{
		Contexts:  map[protocol.ContextKey]protocol.ContextState{},
		Presence:  map[string]time.Time{},
		Authority: map[string]listenerwire.FanoutAuthorityState{},
	}
	kept := saved{contexts: map[protocol.ContextKey]listenerwire.FanoutContextState{}, authority: map[string][]byte{}}
	if checkpoint != nil {
		if checkpoint.LastPassSeq != nil {
			state.LastPass = &protocol.Pass{Seq: *checkpoint.LastPassSeq, At: checkpoint.LastPassAt}
		}
		if checkpoint.CutStreamID != "" && checkpoint.CutSeq != nil {
			state.Cut = &protocol.Position{StreamID: checkpoint.CutStreamID, Seq: *checkpoint.CutSeq}
		}
	}
	contexts, err := p.readKeys(ctx, "context.")
	if err != nil {
		return protocol.State{}, saved{}, err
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
		st, ok, err := p.contextState(ctx, ck, value)
		if err != nil {
			return protocol.State{}, saved{}, err
		}
		if !ok {
			continue
		}
		state.Contexts[ck] = st
		kept.contexts[ck] = value
		if value.PresenceAt.After(state.Presence[sid]) {
			state.Presence[sid] = value.PresenceAt
		}
	}
	authority, err := p.readKeys(ctx, authorityKey(p.partition, ""))
	if err != nil {
		return protocol.State{}, saved{}, err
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
	return state, kept, nil
}

// contextState is the core's state of key's context from its stored value. A retired context
// needs nothing more. A registered one takes its scope and cut from the record in force, at the
// value's record sequence: a registration's cut is its own sequence where it names none. It is
// false where that record cannot be read.
func (p *Partition) contextState(ctx context.Context, key protocol.ContextKey, value listenerwire.FanoutContextState) (protocol.ContextState, bool, error) {
	st := protocol.ContextState{
		Status:    value.Status,
		RecordSeq: value.RecordSeq,
		LastSeq:   value.RecordSeq,
		Topics:    slices.Clone(value.Topics),
		Absence:   time.Duration(value.AbsenceMs) * time.Millisecond,
	}
	if value.Status != listenerwire.FanoutContextStatusRegistered {
		return st, true, nil
	}
	subject, err := native.ContextSubject(key.Session, key.Context)
	if err != nil {
		return protocol.ContextState{}, false, fmt.Errorf("scan: the context subject of %s/%s: %w", key.Session, key.Context, err)
	}
	msg, err := bus.NextBySubject(ctx, p.js, bus.Stream, subject, value.RecordSeq)
	switch {
	case errors.Is(err, jetstream.ErrMsgNotFound) || err == nil && msg.Sequence != value.RecordSeq:
		p.log.Warn("the stream no longer holds a context's record in force; the context takes nothing until its next record",
			"session", key.Session, "context", key.Context, "record_seq", value.RecordSeq)
		return protocol.ContextState{}, false, nil
	case err != nil:
		return protocol.ContextState{}, false, fmt.Errorf("scan: read the record in force of %s/%s at %d: %w", key.Session, key.Context, value.RecordSeq, err)
	}
	rec, err := p.cfg.Contexts.Record(p.sourceOf(msg.Sequence, msg.Subject, msg.Time, msg.Header, msg.Data))
	if err != nil {
		p.log.Warn("the adapter of context records read no record in force for a context; the context takes nothing until its next record",
			"session", key.Session, "context", key.Context, "record_seq", value.RecordSeq, "error", err)
		return protocol.ContextState{}, false, nil
	}
	st.Scope = rec.Scope
	st.Scope.Projects = slices.Clone(rec.Scope.Projects)
	st.Cut = rec.Cut
	if st.Cut == 0 && rec.Kind == protocol.RecordRegistration {
		st.Cut = value.RecordSeq
	}
	return st, true, nil
}

// readKeys reads every key of envoy_fanout under prefix that holds a value, by its name after the
// prefix, at the stream's leader: each message on the prefix's subjects in the stream's order, one
// read each, until none is left. A key a later message deletes or purges holds no value.
func (p *Partition) readKeys(ctx context.Context, prefix string) (map[string][]byte, error) {
	filter := stateSubject(prefix) + ">"
	out := map[string][]byte{}
	for next := uint64(1); ; {
		msg, err := bus.NextBySubject(ctx, p.js, stateStream, filter, next)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("scan: read %s's keys under %s: %w", topology.FanoutStateBucket, prefix, err)
		}
		next = msg.Sequence + 1
		key := strings.TrimPrefix(msg.Subject, stateSubject(prefix))
		if msg.Header.Get(kvOperationHeader) != "" {
			delete(out, key)
			continue
		}
		out[key] = msg.Data
	}
}

// changes are the state keys a state batch carrying state writes, each with its encoded value, and
// the keys as they stand once it commits: each context with a record in force whose record,
// status or topics changed, or whose presence or absence clock moved stateQuantum or more since
// it was written, and each project whose authority changed.
func (p *Partition) changes(state protocol.State) (map[string][]byte, saved, error) {
	changed := map[string][]byte{}
	next := saved{contexts: maps.Clone(p.saved.contexts), authority: maps.Clone(p.saved.authority)}
	for key, st := range state.Contexts {
		if st.Status != listenerwire.FanoutContextStatusRegistered && st.Status != listenerwire.FanoutContextStatusRetired {
			continue
		}
		value := listenerwire.FanoutContextState{
			RecordSeq:  st.RecordSeq,
			Status:     st.Status,
			Topics:     slices.Clone(st.Topics),
			PresenceAt: state.Presence[key.Session],
			AbsenceMs:  uint64(st.Absence / time.Millisecond),
		}
		if value.Topics == nil {
			value.Topics = []string{}
		}
		if before, ok := next.contexts[key]; ok && !moved(before, value) {
			continue
		}
		encoded, err := listenerwire.EncodeFanout(value)
		if err != nil {
			return nil, saved{}, fmt.Errorf("scan: partition %d's state of %s/%s: %w", p.partition, key.Session, key.Context, err)
		}
		changed[contextKey(key)] = encoded
		next.contexts[key] = value
	}
	for project, value := range state.Authority {
		encoded, err := listenerwire.EncodeFanout(value)
		if err != nil {
			return nil, saved{}, fmt.Errorf("scan: partition %d's authority of %s: %w", p.partition, project, err)
		}
		if bytes.Equal(next.authority[project], encoded) {
			continue
		}
		changed[authorityKey(p.partition, project)] = encoded
		next.authority[project] = encoded
	}
	return changed, next, nil
}

// moved reports whether a context's state now differs from before, as written, enough to write
// it again: its record, status or topics, or its presence or absence clock by stateQuantum.
func moved(before, now listenerwire.FanoutContextState) bool {
	if before.RecordSeq != now.RecordSeq || before.Status != now.Status || !slices.Equal(before.Topics, now.Topics) {
		return true
	}
	presence := now.PresenceAt.Sub(before.PresenceAt)
	absence := time.Duration(now.AbsenceMs)*time.Millisecond - time.Duration(before.AbsenceMs)*time.Millisecond
	return presence.Abs() >= stateQuantum || absence.Abs() >= stateQuantum || before.PresenceAt.IsZero() != now.PresenceAt.IsZero()
}

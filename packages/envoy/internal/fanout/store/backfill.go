package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Backfill is the executor of a moved session's activation backfill: the reads the protocol core
// holds a registration that activates a transfer for (protocol.PendingBackfill, then
// protocol.PendingBackfillAuthority where a repository's event is among the sources), each from
// ENVOY_NOTIFICATIONS' leader, and the stores of the copies and markers the core then owes, in
// order. The core takes no further source of the partition while it holds the registration, and
// the owner's arm takes none until Store has stored every write, so the backfill reaches the
// registering context's mailbox, in stored order, before any later copy.
//
// What the backfill copies is the core's plan: the start, floor_unknown and followed subjects that
// catch-up's registration record copied from its transfer key, which the core's hold names. The
// executor reads no transfer record, nor anything a client writes: only the retained sources the
// hold names, the authority records it names, and the stream's first sequence and its stored time.
type Backfill struct {
	owner *Owner
	core  *protocol.Partition
	// sources are the retained sources the backfill read, by sequence, which its copies copy.
	sources map[uint64]protocol.Source
	// result is what the core made of the registration once it no longer held it; stored is how
	// many of its writes Store has handled.
	result *protocol.Result
	stored int
}

// Backfill is the executor of the backfill core holds its registration for. A core that holds no
// registration for a backfill read refuses it.
func (o *Owner) Backfill(core *protocol.Partition) (*Backfill, error) {
	pending := core.Pending()
	if pending == nil || pending.Kind != protocol.PendingBackfill {
		return nil, errors.New("store: the protocol core holds no registration for a backfill read")
	}
	return &Backfill{owner: o, core: core, sources: map[uint64]protocol.Source{}}, nil
}

// Resume reads what the core's hold waits for and resumes the core with it, for the backfill's
// sources and then for their authority, and answers what the registration made: the writes it owes,
// in order, its withheld sources and its context. Where the core still holds the registration,
// because the first pass record after a backfilled repository's event is not stored yet, the
// answer's Pending is set and Resume reads again at its next call. A stopped owner reads nothing
// and answers its stop.
func (b *Backfill) Resume(ctx context.Context) (protocol.Result, error) {
	if b.result != nil {
		return *b.result, nil
	}
	for {
		if err := b.owner.Err(); err != nil {
			return protocol.Result{}, err
		}
		pending := b.core.Pending()
		if pending == nil {
			return protocol.Result{}, errors.New("store: the protocol core no longer holds the backfill's registration")
		}
		var read protocol.Read
		var err error
		switch pending.Kind {
		case protocol.PendingBackfill:
			read, err = b.readSources(ctx, *pending)
		case protocol.PendingBackfillAuthority:
			read, err = b.readAuthority(ctx, *pending)
		default:
			return protocol.Result{}, fmt.Errorf("store: the protocol core holds the registration for a %s read, which no backfill makes", pending.Kind)
		}
		if err != nil {
			return protocol.Result{}, err
		}
		result, err := b.core.Resume(read)
		if err != nil {
			return protocol.Result{}, err
		}
		switch {
		case result.Pending == nil:
			b.result = &result
			return result, nil
		case pending.Kind == protocol.PendingBackfillAuthority:
			return result, nil
		}
	}
}

// Store stores the copies and markers the backfill owes into the registering context's mailbox
// through w, in the order owed, from the first not yet stored, and answers each one's sequence of
// ENVOY_MAILBOXES. A store that fails is its error, and the next Store begins with it; the owner's
// arm stores no later copy meanwhile. A wake the result owes is the arm's to send, and Store passes
// over it.
func (b *Backfill) Store(ctx context.Context, w *CopyWriter) ([]uint64, error) {
	if b.result == nil {
		return nil, errors.New("store: the backfill has not been resumed to the writes it owes")
	}
	var seqs []uint64
	for ; b.stored < len(b.result.Writes); b.stored++ {
		write := b.result.Writes[b.stored]
		if write.Kind != protocol.WriteCopy && write.Kind != protocol.WriteMarker {
			continue
		}
		src := b.sources[write.Source.Seq]
		if write.Kind == protocol.WriteCopy && src.Seq == 0 {
			return seqs, fmt.Errorf("store: the backfill owes a copy of the source at %d, which it did not read", write.Source.Seq)
		}
		seq, err := w.Store(ctx, write, src)
		if err != nil {
			return seqs, err
		}
		seqs = append(seqs, seq)
	}
	return seqs, nil
}

// readSources is the backfill's read of its sources: every source stored after pending.After and
// before pending.Before on each of pending.Subjects, in stored order, each once, and the stream's
// first sequence.
func (b *Backfill) readSources(ctx context.Context, pending protocol.Pending) (protocol.Read, error) {
	state, err := streamState(ctx, b.owner.h.js, bus.Stream)
	if err != nil {
		return protocol.Read{}, err
	}
	for _, subject := range pending.Subjects {
		if err := b.readSubject(ctx, pending, subject, pending.After+1, pending.Before); err != nil {
			return protocol.Read{}, err
		}
	}
	return protocol.Read{Sources: b.inOrder(), FirstSeq: state.FirstSeq}, nil
}

// readAuthority is the backfill's read of the authority its repository events need: the pass
// records stored at or after pending.Since through the first after pending.Through, the change
// records stored at or after pending.Since up to that pass record, in stored order, and the stored
// time of the stream's first sequence.
func (b *Backfill) readAuthority(ctx context.Context, pending protocol.Pending) (protocol.Read, error) {
	state, err := streamState(ctx, b.owner.h.js, bus.Stream)
	if err != nil {
		return protocol.Read{}, err
	}
	read := protocol.Read{FirstSeq: state.FirstSeq}
	if state.FirstSeq > 0 {
		first, err := bus.NextBySubject(ctx, b.owner.h.js, bus.Stream, ">", state.FirstSeq)
		switch {
		case errors.Is(err, jetstream.ErrMsgNotFound):
		case err != nil:
			return protocol.Read{}, fmt.Errorf("store: read %s's first message: %w", bus.Stream, err)
		default:
			read.FirstStoredAt = first.Time
		}
	}
	records := map[uint64]protocol.Source{}
	// The pass records are read first: through is the first pass record after pending.Through, 0
	// while the stream holds none, and the read of the change records stops at it.
	var through uint64
	subjects := slices.Clone(pending.Subjects)
	rank := func(subject string) int {
		if subject == native.AuthorityPassSubject {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(subjects, func(a, b string) int { return cmp.Compare(rank(a), rank(b)) })
	for _, subject := range subjects {
		msg, err := bus.NextBySubjectSince(ctx, b.owner.h.js, bus.Stream, subject, pending.Since)
		for err == nil && (through == 0 || msg.Sequence <= through) {
			records[msg.Sequence] = b.source(pending, msg)
			if subject == native.AuthorityPassSubject && msg.Sequence > pending.Through {
				through = msg.Sequence
				break
			}
			msg, err = bus.NextBySubject(ctx, b.owner.h.js, bus.Stream, subject, msg.Sequence+1)
		}
		if err != nil && !errors.Is(err, jetstream.ErrMsgNotFound) {
			return protocol.Read{}, fmt.Errorf("store: read the authority records on %s: %w", subject, err)
		}
	}
	for _, seq := range slices.Sorted(maps.Keys(records)) {
		read.Sources = append(read.Sources, records[seq])
	}
	return read, nil
}

// readSubject reads every source on subject stored at or after from and before before, keeping
// each among the backfill's sources.
func (b *Backfill) readSubject(ctx context.Context, pending protocol.Pending, subject string, from, before uint64) error {
	for next := from; next < before; {
		msg, err := bus.NextBySubject(ctx, b.owner.h.js, bus.Stream, subject, next)
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("store: read the backfill's sources on %s after %d: %w", subject, from-1, err)
		}
		if msg.Sequence >= before {
			return nil
		}
		b.sources[msg.Sequence] = b.source(pending, msg)
		next = msg.Sequence + 1
	}
	return nil
}

// source is msg, read for pending, as the core takes a source: its stream's identity is the held
// registration's.
func (b *Backfill) source(pending protocol.Pending, msg *jetstream.RawStreamMsg) protocol.Source {
	return protocol.Source{
		StreamID: pending.Source.StreamID,
		Seq:      msg.Sequence,
		Subject:  msg.Subject,
		StoredAt: msg.Time,
		Header:   msg.Header,
		Data:     msg.Data,
	}
}

// inOrder is the backfill's sources in stored order.
func (b *Backfill) inOrder() []protocol.Source {
	sources := make([]protocol.Source, 0, len(b.sources))
	for _, seq := range slices.Sorted(maps.Keys(b.sources)) {
		sources = append(sources, b.sources[seq])
	}
	return sources
}

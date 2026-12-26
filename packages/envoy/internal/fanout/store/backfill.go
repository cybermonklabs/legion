package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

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
// in order, its withheld sources and its context. A read that answers no message before its bound,
// the registration for the sources or the first pass record after the last backfilled repository's
// event for their authority, is Resume's error: the core still holds the registration, takes none
// of the read, and Resume reads again at its next call. A stopped owner reads nothing and answers
// its stop.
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
// ENVOY_MAILBOXES. The registration owns each of them, whatever older source it names: a nonce key
// one needs settles with the registration. A store that fails is its error, and the next Store
// begins with it; the owner's arm stores no later copy meanwhile. A wake the result owes is the
// arm's to send, and Store passes over it.
func (b *Backfill) Store(ctx context.Context, w *CopyWriter) ([]uint64, error) {
	return b.StoreProgress(ctx, w, RecipientWriter{})
}

func (b *Backfill) StoreProgress(ctx context.Context, w *CopyWriter, writer RecipientWriter) ([]uint64, error) {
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
		if write.Kind == protocol.WriteMarker && src.Seq == 0 {
			src.StreamID, src.Seq = write.Source.StreamID, write.Source.Seq
		}
		if write.Kind == protocol.WriteCopy && src.Seq == 0 {
			return seqs, fmt.Errorf("store: the backfill owes a copy of the source at %d, which it did not read", write.Source.Seq)
		}
		var seq uint64
		var err error
		if writer.Kind != "" {
			seq, err = w.StoreProgress(ctx, write, src, writer)
		} else {
			seq, err = w.storeOwned(ctx, write, src, b.result.Source.Seq)
		}
		if err != nil {
			return seqs, err
		}
		seqs = append(seqs, seq)
	}
	return seqs, nil
}

// readSources is the backfill's read of its sources: every source stored after pending.After and
// before pending.Before on one of pending.Subjects (protocol.TopicHolds), in stored order, each
// once, a source on a writer's lane with the header block it reads again (LaneBlocks.withBlock), and
// the stream's first sequence. It reads every message of the range with the filter ">",
// from pending.After+1, and ends only at an answer at or past pending.Before, the registration: a
// filtered read cannot take the registration itself, so a "no message" would end it at an unknown
// point, and fan-out's grant holds no CONSUMER.CREATE for a consumer that could. A "no message"
// before the registration is no answer, the read's error, and so is a failed or refused read of a
// lane source's block; the core takes none of the range until a read reaches it.
func (b *Backfill) readSources(ctx context.Context, pending protocol.Pending) (protocol.Read, error) {
	status, err := b.owner.h.status(ctx, bus.Stream, "")
	if err != nil {
		return protocol.Read{}, err
	}
	for next := pending.After + 1; next < pending.Before; {
		msg, err := b.owner.h.client.NextBySubject(ctx, bus.Stream, ">", next)
		err = CountUnreadable(b.owner.h.api.Unreadable, bus.Stream, err)
		if errors.Is(err, bus.ErrNoMessage) {
			return protocol.Read{}, fmt.Errorf("store: the backfill's read after %d answered no message before the registration at %d", next-1, pending.Before)
		}
		if err != nil {
			return protocol.Read{}, fmt.Errorf("store: read the backfill's sources after %d: %w", next-1, err)
		}
		if msg.Sequence >= pending.Before {
			break
		}
		if slices.ContainsFunc(pending.Subjects, func(subject string) bool { return protocol.TopicHolds(subject, msg.Subject) }) {
			src := b.source(pending, msg)
			if protocol.OnWriterLane(protocol.Classify(msg.Subject)) {
				if src, err = (LaneBlocks{Client: b.owner.h.client}).withBlock(ctx, src); err != nil {
					return protocol.Read{}, fmt.Errorf("store: read again the header block of the backfill's source at %d on a writer's lane: %w", msg.Sequence, err)
				}
			}
			b.sources[msg.Sequence] = src
		}
		next = msg.Sequence + 1
	}
	return protocol.Read{Sources: b.inOrder(), FirstSeq: status.FirstSequence}, nil
}

// readAuthority is the backfill's read of the authority its repository events need, each message
// by sequence at ENVOY_NOTIFICATIONS' leader (chainReader): the first pass record after
// pending.Through, or after pending.PassAfter, a pass that decided nothing for a backfilled event,
// where that is later; the pass chain back from it past the first backfilled repository event,
// pending.After, to a pass record stored before pending.Since; the index each of those passes
// after pending.After names; and each of pending.Keys' chains back from each record those indexes
// name to its first record at or below pending.After. It reads too the stored time of the stream's
// first sequence and fan-out's clock, by which, with contracts.ClockSkewBound, the core takes a
// window of passes as aged out. A walk leaves out a message the leader does not answer only where
// it is proved aged out, and the core withholds a source whose authority needs it; any other "no
// message", and a stream that holds no pass record after pending.Through yet, is the read's error,
// and the core keeps the registration held. So no decision rests on a range read that a skip
// could end at an older and wider set.
func (b *Backfill) readAuthority(ctx context.Context, pending protocol.Pending) (protocol.Read, error) {
	c, err := newChainReader(ctx, b.owner, pending.Source.StreamID)
	if err != nil {
		return protocol.Read{}, err
	}
	read := protocol.Read{FirstSeq: c.first, ReadAt: c.readAt}
	if c.first > 0 {
		first, err := b.owner.h.client.NextBySubject(ctx, bus.Stream, ">", c.first)
		err = CountUnreadable(b.owner.h.api.Unreadable, bus.Stream, err)
		if err != nil {
			return protocol.Read{}, fmt.Errorf("store: read %s's first message at %d: %w", bus.Stream, c.first, err)
		}
		read.FirstStoredAt = first.Time
	}
	from := max(pending.Through, pending.PassAfter)
	start, _, found, err := c.firstPassAfter(ctx, from)
	if err != nil {
		return protocol.Read{}, err
	}
	if !found {
		return protocol.Read{}, fmt.Errorf("store: the stream holds no pass record after %d, past the backfill's last repository event at %d, yet", from, pending.Through)
	}
	if err := c.passesBack(ctx, start, func(pass protocol.Source) bool {
		return pass.Seq < pending.After && pass.StoredAt.Before(pending.Since)
	}); err != nil {
		return protocol.Read{}, err
	}
	walked := map[uint64]bool{}
	for _, src := range c.sources() {
		if src.Subject != native.AuthorityPassSubject || src.Seq <= pending.After {
			continue
		}
		link, err := passLink(src)
		if err != nil {
			return protocol.Read{}, fmt.Errorf("store: the pass subject's message at %d: %w", src.Seq, err)
		}
		if link.Validation || walked[link.Record.AuthorityIndexSeq] {
			continue
		}
		walked[link.Record.AuthorityIndexSeq] = true
		index, err := c.index(ctx, link.Record.AuthorityIndexSeq, src.StoredAt)
		if err != nil {
			return protocol.Read{}, err
		}
		indexAt := c.read[link.Record.AuthorityIndexSeq].StoredAt
		for _, key := range pending.Keys {
			if seq, listed := index[key]; listed {
				if _, _, err := c.keyBack(ctx, key, seq, indexAt, pending.After); err != nil {
					return protocol.Read{}, err
				}
			}
		}
	}
	read.Sources, read.RaceWrites = c.sources(), c.raceWrites
	return read, nil
}

// source is msg, read for pending, as the core takes a source: its stream's identity is the held
// registration's.
func (b *Backfill) source(pending protocol.Pending, msg bus.SubjectMessage) protocol.Source {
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

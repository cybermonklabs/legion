package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The reads of the authority chains. Each record on a key's authority subject and on the pass
// subject names the message stored before it there, and a validation record names the message its
// writer proved last, so a reader that goes back in time walks each chain by message get at
// ENVOY_NOTIFICATIONS' leader, never by a filtered range read: a range read that skips a record
// answers the next one, and a decision would fall under an older and wider set. The one forward
// read, of the pass subject alone, finds a pass record after a source, and the walk back along the
// pass chain then proves which pass is the first after it.

// chainReader reads the messages of the authority chains by sequence at ENVOY_NOTIFICATIONS'
// leader, as sources under the identity streamID, each once, for the protocol core
// (protocol.PendingPass, protocol.PendingBackfillAuthority) and for partition 0's proof of its
// standing (AuthorityWriter.prove).
type chainReader struct {
	client   *bus.Client
	streamID string
	// first is the stream's first sequence and readAt fan-out's clock when the read began: a message
	// a walk names that the stream does not hold is aged out where it is below first, or where the
	// message naming it was stored more than protocol.RetentionAge and contracts.ClockSkewBound
	// before readAt.
	first  uint64
	readAt time.Time
	read   map[uint64]protocol.Source
}

// newChainReader reads the stream's first sequence at its leader, the bound of its aged-out proof.
func newChainReader(ctx context.Context, client *bus.Client, streamID string, now time.Time) (*chainReader, error) {
	status, err := client.StreamStatus(ctx, bus.Stream, "")
	if err != nil {
		return nil, err
	}
	return &chainReader{client: client, streamID: streamID, first: status.FirstSequence, readAt: now, read: map[uint64]protocol.Source{}}, nil
}

// at is the message at seq, on subject, which a message stored at namer names; false where the
// stream no longer holds it and it is proved aged out. One the stream does not hold that nothing
// proves aged out is ErrUndecided: a "no message" may be a failed load or a stale peer's. A message
// on another subject is refused.
func (c *chainReader) at(ctx context.Context, seq uint64, subject string, namer time.Time) (protocol.Source, bool, error) {
	if src, ok := c.read[seq]; ok {
		if src.Subject != subject {
			return protocol.Source{}, false, fmt.Errorf("store: the authority chain of %s names the message at %d, which is on %s", subject, seq, src.Subject)
		}
		return src, true, nil
	}
	msg, err := c.client.MessageAt(ctx, bus.Stream, seq)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		if seq < c.first || namer.Before(c.readAt.Add(-(protocol.RetentionAge + contracts.ClockSkewBound))) {
			return protocol.Source{}, false, nil
		}
		return protocol.Source{}, false, fmt.Errorf("store: %w: %s's authority chain names the message at %d, which the stream's leader does not answer and nothing proves aged out", ErrUndecided, subject, seq)
	case err != nil:
		return protocol.Source{}, false, fmt.Errorf("store: read the authority chain of %s at %d: %w", subject, seq, err)
	case msg.Subject != subject:
		return protocol.Source{}, false, fmt.Errorf("store: the authority chain of %s names the message at %d, which is on %s", subject, seq, msg.Subject)
	}
	return c.keep(msg), true, nil
}

// keep takes msg into the read.
func (c *chainReader) keep(msg bus.SubjectMessage) protocol.Source {
	src := protocol.Source{StreamID: c.streamID, Seq: msg.Sequence, Subject: msg.Subject, StoredAt: msg.Time, Header: msg.Header, Data: msg.Data}
	c.read[msg.Sequence] = src
	return src
}

// sources is the read in stored order.
func (c *chainReader) sources() []protocol.Source {
	out := make([]protocol.Source, 0, len(c.read))
	for _, seq := range slices.Sorted(maps.Keys(c.read)) {
		out = append(out, c.read[seq])
	}
	return out
}

// passLink is src, a message of the pass subject, as a link of the pass chain.
func passLink(src protocol.Source) (listenerwire.CatchupChainLink[listenerwire.CatchupPassRecord], error) {
	return listenerwire.DecodeCatchupChained[listenerwire.CatchupPassRecord](src.Seq, src.Header[listenerwire.CatchupAuthorityValidationHeader], src.Data)
}

// keyLink is src, a message of a key's authority subject, as a link of that key's chain.
func keyLink(src protocol.Source) (listenerwire.CatchupChainLink[listenerwire.CatchupRepositoryAuthorityRecord], error) {
	return listenerwire.DecodeCatchupChained[listenerwire.CatchupRepositoryAuthorityRecord](src.Seq, src.Header[listenerwire.CatchupAuthorityValidationHeader], src.Data)
}

// firstPassAfter is the first pass record stored after sequence after, with the record: a forward
// read of the pass subject alone finds one, passing over validation records, and the walk back
// along the pass chain from it to after proves it first, or reaches the earlier one the forward
// read skipped. False where the stream holds no pass record after after yet: the read answers no
// message, which decides nothing.
func (c *chainReader) firstPassAfter(ctx context.Context, after uint64) (protocol.Source, listenerwire.CatchupPassRecord, bool, error) {
	var first protocol.Source
	var rec listenerwire.CatchupPassRecord
	for next := after + 1; first.Seq == 0; {
		msg, err := c.client.NextBySubject(ctx, bus.Stream, native.AuthorityPassSubject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return protocol.Source{}, listenerwire.CatchupPassRecord{}, false, nil
		}
		if err != nil {
			return protocol.Source{}, listenerwire.CatchupPassRecord{}, false, fmt.Errorf("store: read the first pass record after %d: %w", after, err)
		}
		src := c.keep(msg)
		link, err := passLink(src)
		if err != nil {
			return protocol.Source{}, listenerwire.CatchupPassRecord{}, false, fmt.Errorf("store: the pass subject's message at %d: %w", src.Seq, err)
		}
		if link.Validation {
			next = src.Seq + 1
			continue
		}
		first, rec = src, link.Record
	}
	for named, namer := rec.PredecessorSeq, first.StoredAt; named > after; {
		src, found, err := c.at(ctx, named, native.AuthorityPassSubject, namer)
		if err != nil {
			return protocol.Source{}, listenerwire.CatchupPassRecord{}, false, err
		}
		if !found {
			return protocol.Source{}, listenerwire.CatchupPassRecord{}, false, fmt.Errorf("store: %w: the pass chain back from %d to %d names the message at %d, which aged out of the stream", ErrUndecided, first.Seq, after, named)
		}
		link, err := passLink(src)
		if err != nil {
			return protocol.Source{}, listenerwire.CatchupPassRecord{}, false, fmt.Errorf("store: the pass subject's message at %d: %w", src.Seq, err)
		}
		if !link.Validation {
			first, rec = src, link.Record
		}
		named, namer = link.Names, src.StoredAt
	}
	return first, rec, true, nil
}

// passesBack walks the pass chain back from from, a pass record, taking each message it reaches,
// until a pass record for which stop holds, the chain's start, or a message proved aged out.
func (c *chainReader) passesBack(ctx context.Context, from protocol.Source, stop func(protocol.Source) bool) error {
	link, err := passLink(from)
	if err != nil {
		return fmt.Errorf("store: the pass subject's message at %d: %w", from.Seq, err)
	}
	for named, namer := link.Names, from.StoredAt; named != 0; {
		src, found, err := c.at(ctx, named, native.AuthorityPassSubject, namer)
		if err != nil || !found {
			return err
		}
		if link, err = passLink(src); err != nil {
			return fmt.Errorf("store: the pass subject's message at %d: %w", src.Seq, err)
		}
		if !link.Validation && stop(src) {
			return nil
		}
		named, namer = link.Names, src.StoredAt
	}
	return nil
}

// index is the authority index at seq, which a message stored at namer names, each key it lists
// with the sequence of the key's record; one the stream does not hold is ErrUndecided, since a
// pass record names an index that is newer than the pass's own rewrite of every set.
func (c *chainReader) index(ctx context.Context, seq uint64, namer time.Time) (map[string]uint64, error) {
	src, found, err := c.at(ctx, seq, native.AuthorityIndexSubject, namer)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("store: %w: the authority index at %d aged out of the stream", ErrUndecided, seq)
	}
	index, err := listenerwire.DecodeCatchup[listenerwire.CatchupAuthorityIndex](src.Data)
	if err != nil {
		return nil, fmt.Errorf("store: the authority index at %d: %w", seq, err)
	}
	keys := make(map[string]uint64, len(index.Keys))
	for _, key := range index.Keys {
		keys[key.Key] = key.Seq
	}
	return keys, nil
}

// keyBack walks key's chain back from its record at from, which a message stored at namer names,
// taking each message it reaches, until its first record at or below below, the chain's start or a
// message proved aged out. A message an earlier walk took is read from the read again. It answers
// the record it stopped at, at or below below, with its sequence; zero where none.
func (c *chainReader) keyBack(ctx context.Context, key string, from uint64, namer time.Time, below uint64) (uint64, listenerwire.CatchupRepositoryAuthorityRecord, error) {
	subject := native.AuthorityRecordPrefix + key
	for named := from; named != 0; {
		src, found, err := c.at(ctx, named, subject, namer)
		if err != nil || !found {
			return 0, listenerwire.CatchupRepositoryAuthorityRecord{}, err
		}
		link, err := keyLink(src)
		if err != nil {
			return 0, listenerwire.CatchupRepositoryAuthorityRecord{}, fmt.Errorf("store: %s's authority message at %d: %w", key, src.Seq, err)
		}
		if !link.Validation && named <= below {
			return named, link.Record, nil
		}
		named, namer = link.Names, src.StoredAt
	}
	return 0, listenerwire.CatchupRepositoryAuthorityRecord{}, nil
}

// ReadPass is what the core holds a GitHub source for a pass waits for (protocol.PendingPass), read
// by sequence at ENVOY_NOTIFICATIONS' leader: the first pass record after the source, proved first
// by the walk back along the pass chain, the authority index it names, and the record that index
// names for each of the pending's keys after the source. A stream that holds no pass record after
// the source yet answers a read that holds none, and the core keeps the source held. A message the
// read needs that the leader does not answer is the read's error, ErrUndecided among them, and the
// source stays held until a later read.
func (o *Owner) ReadPass(ctx context.Context, pending protocol.Pending) (protocol.Read, error) {
	c, err := newChainReader(ctx, o.h.client, pending.Source.StreamID, o.clock.Now())
	if err != nil {
		return protocol.Read{}, err
	}
	pass, rec, found, err := c.firstPassAfter(ctx, pending.After)
	if err != nil || !found {
		return protocol.Read{}, err
	}
	index, err := c.index(ctx, rec.AuthorityIndexSeq, pass.StoredAt)
	if err != nil {
		return protocol.Read{}, err
	}
	indexAt := c.read[rec.AuthorityIndexSeq].StoredAt
	for _, key := range pending.Keys {
		if seq, listed := index[key]; listed && seq > pending.After {
			if _, _, err := c.keyBack(ctx, key, seq, indexAt, seq); err != nil {
				return protocol.Read{}, err
			}
			if _, ok := c.read[seq]; !ok {
				return protocol.Read{}, fmt.Errorf("store: %w: the authority index at %d names %s's record at %d, which aged out of the stream", ErrUndecided, rec.AuthorityIndexSeq, key, seq)
			}
		}
	}
	return protocol.Read{Sources: c.sources()}, nil
}

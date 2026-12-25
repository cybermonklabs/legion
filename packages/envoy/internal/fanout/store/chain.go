package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/metrics"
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
//
// A validation record's claim is the server's only where its check of the record's expectation
// holds. At nats-server v2.15.4 a store that expects the subject's last sequence Q is refused when
// the leader cannot read that last sequence, except where Q is 0, whose check takes the failed read
// as an empty subject (stream.go, jetstream_batching.go); and where a message can leave a subject
// other than from its front, by a delete or a per-message TTL, the leader can take an older Q for
// the subject's last with no error (filestore.go recalculateForSubj). So a record that expects a
// message stands as stored only where a reading of the stream shows deletes, purges and
// per-message TTLs denied, under which a message leaves a subject by the stream's age alone, and
// one that expects 0 can be a race write stored over a message its check could not read, such as
// a deposed owner's over the current owner's record: a walk or a writer takes it only once one
// complete scan of its subject finds no message before it (ValidationClaims), and otherwise the
// walk goes on from the subject's last real message before it.

// ErrClaimUnavailable is wrapped by the error of a read or a write that needs a validation record's
// claim and cannot check it yet: ENVOY_NOTIFICATIONS' settings allow a delete, a purge or a
// per-message TTL, under which a message can leave a subject other than by age, so neither the
// server's check of the record's expectation nor the front of a scan holds; claimShortfalls scans
// in a row of the subject of a record that expects 0 were not complete, as where the leader holds
// a message it does not hand over; or the replica's check of the same record is under way. The
// caller reads again later.
var ErrClaimUnavailable = errors.New("store: a validation record's claim cannot be checked yet")

// claimReads are the reads at ENVOY_NOTIFICATIONS' leader a validation record's check makes
// (checkClaim): the owner's bus.Client.
type claimReads interface {
	NextBySubject(ctx context.Context, stream, filter string, seq uint64) (bus.SubjectMessage, error)
	MessageAt(ctx context.Context, stream string, seq uint64) (bus.SubjectMessage, error)
	StreamStatus(ctx context.Context, stream, filter string) (bus.StreamStatus, error)
}

// checkClaim is the message a walk reads after the validation record at x on subject, which
// expects expected, with the identity of the stream that holds them, read at ENVOY_NOTIFICATIONS'
// leader: expected where the record's claim holds, and otherwise the subject's last real message
// before x, which a race write hides. A record that expects a message stands as stored where one
// STREAM.INFO filtered to the subject (bus.Client.StreamStatus) shows the stream's settings
// denying deletes, purges and per-message TTLs (frontOnly), and one that expects 0 is checked by
// one scan of its subject (checkZeroClaim).
func checkClaim(ctx context.Context, reads claimReads, unreadable *metrics.Counter, subject string, x, expected uint64) (uint64, string, error) {
	if expected == 0 {
		return checkZeroClaim(ctx, reads, unreadable, subject, x)
	}
	status, err := reads.StreamStatus(ctx, bus.Stream, subject)
	if err != nil {
		return 0, "", fmt.Errorf("store: read %s's settings for the validation record at %d on %s: %w", bus.Stream, x, subject, err)
	}
	if err := frontOnly(status, subject, x); err != nil {
		return 0, "", err
	}
	return expected, status.ID, nil
}

// frontOnly is nil where status, a reading of ENVOY_NOTIFICATIONS, shows a message leaving a
// subject only by the stream's age: deletes, purges and per-message TTLs denied. Otherwise it is
// ErrClaimUnavailable for the validation record at x on subject.
func frontOnly(status bus.StreamStatus, subject string, x uint64) error {
	if status.DeniesDeletes && status.DeniesPurges && !status.AllowsMessageTTL {
		return nil
	}
	return fmt.Errorf("store: %w: %s allows deletes (%t), purges (%t) or per-message TTLs (%t), under which neither the server's check of the validation record at %d on %s nor a scan's front holds",
		ErrClaimUnavailable, bus.Stream, !status.DeniesDeletes, !status.DeniesPurges, status.AllowsMessageTTL, x, subject)
}

// checkZeroClaim is subject's last real message before the validation record at x, which expects
// 0, with the identity of the stream that holds them, from one scan of the subject at
// ENVOY_NOTIFICATIONS' leader: 0 where the subject holds no message before x, so the claim holds,
// and otherwise the last of them, which a race write hides.
//
// The scan reads the subject's messages by next_by_subj (bus.Client.NextBySubject) from sequence 0
// on until a read answers no message. A read of a next message can pass over a message whose load
// fails and answer a later one (filestore.go firstMatching), so the scan is taken only where it is
// complete. After it, one STREAM.INFO filtered to the subject (bus.Client.StreamStatus) reads the
// subject's count, the stream's first and last sequences F and L and its settings; the scan reads
// on through L, and a get by sequence of each scanned message, oldest first, finds the front, the
// oldest one the stream still holds: one that answers no message below F left by age. The front is
// the reason the count can be compared at all, and it holds only where a message leaves a subject
// by age alone, so a reading whose settings allow a delete, a purge or a per-message TTL is
// unavailable (frontOnly); under the settings it takes, a message at or above F is still held, so
// one that answers no message there is a message the leader cannot load, and the scan is not
// complete. The scan is complete where the count equals the scanned messages from the front through
// L. A read that answers no message before x, or one the leader shows a message for but cannot read
// (bus.ErrUnreadableSubject), ends the scan short, and so falls short. Any scan that is not
// complete is made again: a sound subject can fall short once, since the reading samples L before
// it counts the subject and counts a message landing between above L, and on a busy stream L moves
// with every write, so no reading repeats. claimShortfalls such scans in a row, whatever L does,
// are ErrClaimUnavailable, counted on unreadable as an unreadable subject.
func checkZeroClaim(ctx context.Context, reads claimReads, unreadable *metrics.Counter, subject string, x uint64) (uint64, string, error) {
	var count, held, last uint64
	for range claimShortfalls {
		scanned, err := scanOn(ctx, reads, subject, nil, 0, 0)
		if err != nil {
			return 0, "", fmt.Errorf("store: scan %s for the validation record at %d: %w", subject, x, err)
		}
		status, err := reads.StreamStatus(ctx, bus.Stream, subject)
		if err != nil {
			return 0, "", fmt.Errorf("store: read %s's count for the validation record at %d: %w", subject, x, err)
		}
		if err := frontOnly(status, subject, x); err != nil {
			return 0, "", err
		}
		last = status.LastSequence
		if scanned, err = scanOn(ctx, reads, subject, scanned, lastOf(scanned)+1, last); err != nil {
			return 0, "", fmt.Errorf("store: scan %s through %d for the validation record at %d: %w", subject, last, x, err)
		}
		front, whole, err := frontOf(ctx, reads, scanned, status.FirstSequence)
		if err != nil {
			return 0, "", fmt.Errorf("store: read the front of %s's scan for the validation record at %d: %w", subject, x, err)
		}
		count, held = status.Subjects[subject], uint64(len(scanned)-front)
		if !whole || count != held {
			continue
		}
		at, found := slices.BinarySearch(scanned, x)
		switch {
		case !found:
			return 0, "", fmt.Errorf("store: %w: the complete scan of %s holds no validation record at %d", ErrUndecided, subject, x)
		case at == 0:
			return 0, status.ID, nil
		}
		return scanned[at-1], status.ID, nil
	}
	unreadable.Inc([2]string{"stream", bus.Stream}, [2]string{"writer", guardWriter})
	return 0, "", fmt.Errorf("store: %w: %d scans of %s in a row were not complete, the last reading %d messages from its front through %d while the leader counts %d",
		ErrClaimUnavailable, claimShortfalls, subject, held, last, count)
}

// claimShortfalls is how many scans of a validation record's subject in a row that are not
// complete answer its check unavailable (checkZeroClaim).
const claimShortfalls = 3

// scanOn appends to scanned, subject's messages in stored order, each further one
// ENVOY_NOTIFICATIONS' leader answers to a next_by_subj read from from on, until a read answers no
// message or an unreadable subject or, where through is not 0, one past through.
func scanOn(ctx context.Context, reads claimReads, subject string, scanned []uint64, from, through uint64) ([]uint64, error) {
	for next := from; ; {
		msg, err := reads.NextBySubject(ctx, bus.Stream, subject, next)
		switch {
		case errors.Is(err, bus.ErrNoMessage), errors.Is(err, bus.ErrUnreadableSubject):
			return scanned, nil
		case err != nil:
			return nil, err
		case through != 0 && msg.Sequence > through:
			return scanned, nil
		}
		scanned = append(scanned, msg.Sequence)
		next = msg.Sequence + 1
	}
}

// frontOf is the index in scanned, one subject's messages in stored order, of the oldest a read by
// sequence at ENVOY_NOTIFICATIONS' leader still finds, len(scanned) where it finds none: a message
// it answers no message for below first, the stream's first sequence, left by age. whole is false
// where one at or above first answers no message: the leader holds it and cannot load it.
func frontOf(ctx context.Context, reads claimReads, scanned []uint64, first uint64) (int, bool, error) {
	for i, seq := range scanned {
		_, err := reads.MessageAt(ctx, bus.Stream, seq)
		switch {
		case err == nil:
			return i, true, nil
		case !errors.Is(err, bus.ErrNoMessage):
			return 0, false, err
		case seq >= first:
			return i, false, nil
		}
	}
	return len(scanned), true, nil
}

// lastOf is the last of seqs, 0 for none.
func lastOf(seqs []uint64) uint64 {
	if len(seqs) == 0 {
		return 0
	}
	return seqs[len(seqs)-1]
}

// ValidationClaims are one replica's checks of validation records (checkClaim), which each of its
// owners shares (Config.ValidationClaims), by the record's stream identity and sequence: a stored
// message never changes, so a claim that held holds for good and one that failed fails for good,
// and each record is checked once in the replica. The zero value holds no check.
type ValidationClaims struct {
	mu sync.Mutex
	// checked is the message a walk reads after each checked record; running is each record whose
	// check is under way.
	checked map[claimKey]uint64
	running map[claimKey]bool
}

// claimKey is a validation record by the identity of the ENVOY_NOTIFICATIONS that stores it and its
// sequence there.
type claimKey struct {
	identity string
	seq      uint64
}

// next is the message a walk reads after the validation record at x on subject, which expects
// expected: expected where its claim holds, and otherwise the subject's last real message before
// x. It takes the result of an earlier check of the record under identity, or makes one check
// through reads (checkClaim), of which it takes nothing where the check read another identity than
// identity (ErrUndecided). Where identity is "", for a record its writer just stored, it looks no
// earlier check up and keeps the result under the identity the check read. A read of a record
// whose check is under way is ErrClaimUnavailable. A check that answers an error, unavailable
// among them, keeps nothing, since only a settled claim, held or failed, holds for good: the next
// read checks again.
func (v *ValidationClaims) next(ctx context.Context, reads claimReads, unreadable *metrics.Counter, identity, subject string, x, expected uint64) (uint64, error) {
	key := claimKey{identity: identity, seq: x}
	v.mu.Lock()
	if v.checked == nil {
		v.checked, v.running = map[claimKey]uint64{}, map[claimKey]bool{}
	}
	if next, ok := v.checked[key]; ok {
		v.mu.Unlock()
		return next, nil
	}
	if v.running[key] {
		v.mu.Unlock()
		return 0, fmt.Errorf("store: %w: the check of the validation record at %d on %s is under way", ErrClaimUnavailable, x, subject)
	}
	v.running[key] = true
	v.mu.Unlock()
	next, read, err := checkClaim(ctx, reads, unreadable, subject, x, expected)
	v.mu.Lock()
	defer v.mu.Unlock()
	delete(v.running, key)
	switch {
	case err != nil:
		return 0, err
	case identity != "" && read != identity:
		return 0, fmt.Errorf("store: %w: %s's identity is %q, not %q, under which the validation record at %d on %s was read", ErrUndecided, bus.Stream, read, identity, x, subject)
	}
	v.checked[claimKey{identity: read, seq: x}] = next
	return next, nil
}

// chainReader reads the messages of the authority chains by sequence at ENVOY_NOTIFICATIONS'
// leader, as sources under the identity streamID, each once, for the protocol core
// (protocol.PendingPass, protocol.PendingBackfillAuthority) and for partition 0's proof of its
// standing (AuthorityWriter.prove). It takes each validation record through its replica's checks
// (Config.ValidationClaims) under identity, the stream's identity in the STREAM.INFO reading that
// began the read, and keeps each race write it passed, with the subject's last real message before
// it, for the core (protocol.Read.RaceWrites).
type chainReader struct {
	owner      *Owner
	client     *bus.Client
	streamID   string
	identity   string
	raceWrites map[uint64]uint64
	// first is the stream's first sequence and readAt fan-out's clock when the read began: a message
	// a walk names that the stream does not hold is aged out where it is below first, or where the
	// message naming it was stored more than protocol.RetentionAge and contracts.ClockSkewBound
	// before readAt.
	first  uint64
	readAt time.Time
	read   map[uint64]protocol.Source
}

// newChainReader reads the stream's first sequence and identity at its leader through o's
// handles, the bound of its aged-out proof and the identity of its validation records' checks.
func newChainReader(ctx context.Context, o *Owner, streamID string) (*chainReader, error) {
	status, err := o.h.status(ctx, bus.Stream, "")
	if err != nil {
		return nil, err
	}
	return &chainReader{
		owner: o, client: o.h.client, streamID: streamID, identity: status.ID, raceWrites: map[uint64]uint64{},
		first: status.FirstSequence, readAt: o.clock.Now(), read: map[uint64]protocol.Source{},
	}, nil
}

// past is the sequence a walk back along src's chain reads after src, whose link is a validation
// record where validation holds, naming names: the message a record names by its writer's
// acknowledgement; and for a validation record, the message it expects where its claim holds, and
// otherwise, a race write, its subject's last real message before it (ValidationClaims).
func (c *chainReader) past(ctx context.Context, src protocol.Source, validation bool, names uint64) (uint64, error) {
	if !validation {
		return names, nil
	}
	next, err := c.owner.cfg.ValidationClaims.next(ctx, c.client, c.owner.h.api.Unreadable, c.identity, src.Subject, src.Seq, names)
	if err == nil && next != names {
		c.raceWrites[src.Seq] = next
	}
	return next, err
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
// along the pass chain from it to after (past) proves it first, or reaches the earlier one the
// forward read skipped. False where the stream holds no pass record after after yet: the read
// answers no message, which decides nothing.
func (c *chainReader) firstPassAfter(ctx context.Context, after uint64) (protocol.Source, listenerwire.CatchupPassRecord, bool, error) {
	var first protocol.Source
	var rec listenerwire.CatchupPassRecord
	for next := after + 1; first.Seq == 0; {
		msg, err := c.client.NextBySubject(ctx, bus.Stream, native.AuthorityPassSubject, next)
		err = CountUnreadable(c.owner.h.api.Unreadable, bus.Stream, err)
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
		if named, err = c.past(ctx, src, link.Validation, link.Names); err != nil {
			return protocol.Source{}, listenerwire.CatchupPassRecord{}, false, err
		}
		namer = src.StoredAt
	}
	return first, rec, true, nil
}

// passesBack walks the pass chain back from from, a pass record (past), taking each message it
// reaches, until a pass record for which stop holds, the chain's start, or a message proved aged
// out.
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
		if named, err = c.past(ctx, src, link.Validation, link.Names); err != nil {
			return err
		}
		namer = src.StoredAt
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

// keyBack walks key's chain back from its record at from (past), which a message stored at namer
// names, taking each message it reaches, until its first record at or below below, the chain's
// start or a message proved aged out. A message an earlier walk took is read from the read again.
// It answers the record it stopped at, at or below below, with its sequence; zero where none.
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
		if named, err = c.past(ctx, src, link.Validation, link.Names); err != nil {
			return 0, listenerwire.CatchupRepositoryAuthorityRecord{}, err
		}
		namer = src.StoredAt
	}
	return 0, listenerwire.CatchupRepositoryAuthorityRecord{}, nil
}

// ReadPass is what the core holds a GitHub source for a pass waits for (protocol.PendingPass), read
// by sequence at ENVOY_NOTIFICATIONS' leader: the first pass record after the source, or after
// pending.PassAfter, a pass that decided nothing for it, where that is later, proved first by the
// walk back along the pass chain, the authority index it names, and the record that index names
// for each of the pending's keys after the source. A stream that holds no such pass record yet
// answers a read that holds none, and the core keeps the source held. A message the read needs that
// the leader does not answer is the read's error, ErrUndecided among them, and the source stays
// held until a later read.
func (o *Owner) ReadPass(ctx context.Context, pending protocol.Pending) (protocol.Read, error) {
	c, err := newChainReader(ctx, o, pending.Source.StreamID)
	if err != nil {
		return protocol.Read{}, err
	}
	pass, rec, found, err := c.firstPassAfter(ctx, max(pending.After, pending.PassAfter))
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
	return protocol.Read{Sources: c.sources(), RaceWrites: c.raceWrites}, nil
}

package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// RecoveryMetadataPrefix is the start of the stream-configuration metadata key under which a
// restore records itself in the stream it restored: RecoveryMetadataPrefix and the identity it gave
// the stream (bus.StreamIDMetadataKey), which it writes beside it, whose value is the record as a
// JSON object of recovery_id, previous_stream_id (the identity the restored snapshot held, empty
// where it held none), stream_id (the new identity) and restored_through (the restored stream's
// last sequence before any writer resumed). A stream restored from a snapshot of a stream that was
// itself restored keeps the records the snapshot's configuration held beside its own, so the
// stream's records are its chain of restores, one link for each.
const RecoveryMetadataPrefix = "envoy_recovery."

// RecoveryRecords reads the chain of recovery records of one of the streams fan-out recovers from:
// ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES or envoy_fanout's stream. A restore writes its record into
// the restored stream's configuration with the stream's new identity, and reads it back before it
// releases the stream's writers. The record's stored form is a pending agreement with the stores'
// owner, so fan-out reads it through this interface, whose reader now is the stream
// configuration's (StreamRecords).
type RecoveryRecords interface {
	// Read is stream's identity and its chain of recovery records, as they stand now.
	Read(ctx context.Context, stream string) (Chain, error)
}

// Chain is one stream's identity and the recovery records of the restores that led to it, each a
// protocol.RecoveryLink: a restore that replaced the stream of identity From with the stream of
// identity To, which keeps each message at or below RestoredThrough at its sequence. It is the
// core's chain of recovery records (protocol.Config.Recovery), through which the core maps the
// agent-input cut.
type Chain struct {
	// Stream is the stream the chain is of, and Identity its identity now, "" where it names none.
	Stream   string
	Identity string
	// links are the chain's links by the identity each restore gave the stream.
	links map[string]protocol.RecoveryLink
}

// NewChain is stream's chain at identity, of links. It refuses a link that names no recovery id of
// at most listenerwire.FanoutRecoveryIDMaxBytes printable characters, a To that is no stream
// identity, a From that is neither a stream identity nor empty (a snapshot that held no identity),
// a link from an identity to itself, two links to one identity, and links where the stream names no
// identity of its own.
func NewChain(stream, identity string, links ...protocol.RecoveryLink) (Chain, error) {
	c := Chain{Stream: stream, Identity: identity}
	if len(links) == 0 {
		return c, nil
	}
	if !native.ValidStreamID(identity) {
		return Chain{}, fmt.Errorf("store: %s holds recovery records and names no identity of its own, but %q", stream, identity)
	}
	c.links = make(map[string]protocol.RecoveryLink, len(links))
	for _, link := range links {
		switch {
		case !validRecoveryID(link.RecoveryID):
			return Chain{}, fmt.Errorf("store: %s's recovery record of %q names the recovery id %q, which is no word of at most %d printable bytes", stream, link.To, link.RecoveryID, listenerwire.FanoutRecoveryIDMaxBytes)
		case !native.ValidStreamID(link.To):
			return Chain{}, fmt.Errorf("store: %s's recovery record %s names %q, which is no stream identity", stream, link.RecoveryID, link.To)
		case link.From != "" && !native.ValidStreamID(link.From):
			return Chain{}, fmt.Errorf("store: %s's recovery record %s names the previous identity %q, which is no stream identity", stream, link.RecoveryID, link.From)
		case link.From == link.To:
			return Chain{}, fmt.Errorf("store: %s's recovery record %s replaces %q with itself", stream, link.RecoveryID, link.To)
		}
		if _, ok := c.links[link.To]; ok {
			return Chain{}, fmt.Errorf("store: %s holds two recovery records of %q", stream, link.To)
		}
		c.links[link.To] = link
	}
	return c, nil
}

// validRecoveryID reports whether id is a recovery id a rebuild_complete marker names and a
// checkpoint keeps: one word of characters that print, with no white space, of at most
// listenerwire.FanoutRecoveryIDMaxBytes bytes.
func validRecoveryID(id string) bool {
	return id != "" && len(id) <= listenerwire.FanoutRecoveryIDMaxBytes && utf8.ValidString(id) &&
		!strings.ContainsFunc(id, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) })
}

// LinkTo is the recovery record whose restore gave the stream identity, and false where none did.
func (c Chain) LinkTo(identity string) (protocol.RecoveryLink, bool) {
	link, ok := c.links[identity]
	return link, ok
}

// Restore is the recovery record of the restore that gave the stream its identity now, and false
// where no restore did.
func (c Chain) Restore() (protocol.RecoveryLink, bool) {
	return c.LinkTo(c.Identity)
}

// restores is the record of the restore that gave the stream its identity now, alone, or none.
func (c Chain) restores() []protocol.RecoveryLink {
	if link, ok := c.Restore(); ok {
		return []protocol.RecoveryLink{link}
	}
	return nil
}

// Map is p, a position under an identity of the stream before its restores, mapped to the stream's
// identity now: at the lower of its sequence and each link's restored_through on the way, since the
// restored stream reuses the sequences above it (protocol.MapCut). It is false where no chain of
// records links p's identity to the stream's.
func (c Chain) Map(p protocol.Position) (protocol.Position, bool) {
	return protocol.MapCut(p, c.Identity, c)
}

// FirstStored is the position p, of a message of the stream, names in the identity of the stream
// that first stored that message: a sequence at or below a restore's restored_through keeps the
// identity it held before that restore, link by link, as far as the chain leads. A position
// publication id names it, so a rebuild computes the digest and copy id the copy had before.
func (c Chain) FirstStored(p protocol.Position) protocol.Position {
	for range len(c.links) {
		link, ok := c.links[p.StreamID]
		if !ok || p.Seq > link.RestoredThrough || link.From == "" {
			return p
		}
		p.StreamID = link.From
	}
	return p
}

// path is each restore that led from identity from to the stream's identity now, newest first, and
// the lowest restored_through among them; false where no chain of records leads from it.
func (c Chain) path(from string) ([]protocol.RecoveryLink, uint64, bool) {
	var links []protocol.RecoveryLink
	through := uint64(math.MaxUint64)
	id := c.Identity
	for range len(c.links) + 1 {
		if id == from {
			return links, through, true
		}
		link, ok := c.links[id]
		if !ok {
			return nil, 0, false
		}
		links = append(links, link)
		through = min(through, link.RestoredThrough)
		id = link.From
	}
	return nil, 0, false
}

// newSince is a link of c that before, the same stream's chain as read earlier, does not hold: a
// restore since that read. It is false where there is none.
func (c Chain) newSince(before Chain) (protocol.RecoveryLink, bool) {
	for _, to := range slices.Sorted(maps.Keys(c.links)) {
		if held, ok := before.links[to]; !ok || held != c.links[to] {
			return c.links[to], true
		}
	}
	return protocol.RecoveryLink{}, false
}

// StreamRecords is the RecoveryRecords that reads each stream's chain from the stream's
// configuration through js: one stream information request, which the stream's leader answers, of
// the stream's identity (bus.StreamIDMetadataKey) and each record under RecoveryMetadataPrefix. A
// record that does not decode, or whose key names another identity than its stream_id, refuses the
// read, so no writer resumes on a chain it cannot weigh.
func StreamRecords(js jetstream.JetStream) RecoveryRecords { return streamRecords{js: js} }

type streamRecords struct{ js jetstream.JetStream }

// recoveryRecord is a recovery record as a stream's configuration holds it.
type recoveryRecord struct {
	RecoveryID       string  `json:"recovery_id"`
	PreviousStreamID string  `json:"previous_stream_id"`
	StreamID         string  `json:"stream_id"`
	RestoredThrough  *uint64 `json:"restored_through"`
}

func (r streamRecords) Read(ctx context.Context, stream string) (Chain, error) {
	ctx, cancel := bounded(ctx, r.js)
	defer cancel()
	s, err := r.js.Stream(ctx, stream)
	if err != nil {
		return Chain{}, fmt.Errorf("store: read %s's recovery records: %w", stream, bus.Reconnecting(err))
	}
	metadata := s.CachedInfo().Config.Metadata
	var links []protocol.RecoveryLink
	for _, key := range slices.Sorted(maps.Keys(metadata)) {
		identity, ok := strings.CutPrefix(key, RecoveryMetadataPrefix)
		if !ok {
			continue
		}
		var record recoveryRecord
		if err := json.Unmarshal([]byte(metadata[key]), &record); err != nil {
			return Chain{}, fmt.Errorf("store: %s's recovery record %s: %w", stream, key, err)
		}
		if record.StreamID != identity || record.RestoredThrough == nil {
			return Chain{}, fmt.Errorf("store: %s's recovery record %s names the identity %q and restored_through %v, want %q and a sequence", stream, key, record.StreamID, record.RestoredThrough, identity)
		}
		links = append(links, protocol.RecoveryLink{
			RecoveryID:      record.RecoveryID,
			From:            record.PreviousStreamID,
			To:              record.StreamID,
			RestoredThrough: *record.RestoredThrough,
		})
	}
	return NewChain(stream, metadata[bus.StreamIDMetadataKey], links...)
}

// recoveryStreams are the chains a copy writer reads at its owner's activation and after each
// writer hold: ENVOY_NOTIFICATIONS', whose identities its position publication ids name;
// ENVOY_MAILBOXES', read back before the identity its copies name; and envoy_fanout's, whose restore
// takes the partition's checkpoint back.
type recoveryStreams struct {
	read                            bool
	notifications, mailboxes, state Chain
}

// readRecoveryStreams reads each of recoveryStreams' chains through records.
func readRecoveryStreams(ctx context.Context, records RecoveryRecords) (recoveryStreams, error) {
	out := recoveryStreams{read: true}
	for _, read := range []struct {
		stream string
		chain  *Chain
	}{{bus.Stream, &out.notifications}, {native.MailboxStream, &out.mailboxes}, {stateStream, &out.state}} {
		chain, err := records.Read(ctx, read.stream)
		if err != nil {
			return recoveryStreams{}, err
		}
		*read.chain = chain
	}
	return out, nil
}

// newSince is a restore of one of the streams since before, as newSince says of each chain.
func (s recoveryStreams) newSince(before recoveryStreams) (string, protocol.RecoveryLink, bool) {
	for _, pair := range [][2]Chain{{s.notifications, before.notifications}, {s.mailboxes, before.mailboxes}, {s.state, before.state}} {
		if link, ok := pair[0].newSince(pair[1]); ok {
			return pair[0].Stream, link, true
		}
	}
	return "", protocol.RecoveryLink{}, false
}

// Recovery is a partition's recovery at its owner's activation (CopyWriter.Recover): where its
// rebuild starts and ends, the restores it recovers from and the gap markers owed before any later
// copy. The arm recovers the partition's core with After as its State.Applied and Chain as its
// Config.Recovery, and has the writer rebuild from it (CopyWriter.Rebuild) before it processes any
// later source. Its next checkpoint names the identities the writer reads now only once Rebuild has
// returned, and it advances to the recovered checkpoint no earlier, so an activation that stops
// before the rebuild passes Through recovers again.
type Recovery struct {
	// Chain is ENVOY_NOTIFICATIONS' chain of recovery records, as the writer read it before writers
	// resumed: the core maps the agent-input cut through it, as the writer maps each position
	// publication id (Chain.FirstStored).
	Chain Chain
	// Checkpoint is the partition's checkpoint as envoy_fanout's leader holds it, nil before any.
	Checkpoint *listenerwire.FanoutCheckpoint
	// After is the source position the rebuild starts after, under Chain.Identity: at or before the
	// oldest source whose copies the restored mailbox stream may lack, the lowest of the restored
	// checkpoint, the source position recorded at ENVOY_MAILBOXES' restored_through and
	// ENVOY_NOTIFICATIONS' restored_through, and never a checkpoint newer than the mailbox stream.
	After protocol.Position
	// Through is the restore boundary: ENVOY_NOTIFICATIONS' last sequence when the recovery was
	// read. Where no restore is owed it is After, and the rebuild decides nothing.
	Through uint64
	// Restores are the recovery records of the restores the rebuild recovers from, each recovery id
	// a rebuild_complete marker's once the rebuild passes Through.
	Restores []protocol.RecoveryLink
	// Gaps are the gap markers owed in each registered mailbox of the partition before any later
	// copy, each with no mailbox, in order: a stream_replaced marker naming ENVOY_MAILBOXES' new
	// identity at the first sequence past its restored tail; a stream_replaced marker naming a
	// replaced identity of ENVOY_NOTIFICATIONS at the first sequence the restore may have lost that
	// the partition never decided; and a retention marker at the first source after the checkpoint
	// that the stream no longer holds.
	Gaps []Marker
	// held are the partition's copies of the source the restored mailbox stream's newest copy of the
	// partition names, which that stream holds at or below its restored tail, each sequence by copy
	// id: the rebuild decides that source again, and takes each of these as stored.
	held map[string]uint64
}

// Recover is the partition's recovery at its owner's activation, read before the writer stores
// anything: the chains of recovery records the writer read before ENVOY_MAILBOXES' identity, read
// again first where a writer hold may have come since; the partition's checkpoint at envoy_fanout's
// leader; and ENVOY_NOTIFICATIONS' first and last sequences at its leader.
//
// A restore is owed where the checkpoint names another identity of ENVOY_NOTIFICATIONS or of
// ENVOY_MAILBOXES than the stream's now, or where envoy_fanout's restore took the checkpoint back:
// the checkpoint is stored at or below that restore's restored_through. The rebuild then starts
// after the lowest of: the checkpoint, mapped through ENVOY_NOTIFICATIONS' chain to its identity
// now, so no checkpoint of an old identity is reused for the sequences its restore lets the stream
// reuse; and, for a new mailbox identity, the source position the partition's newest copy at or
// below that stream's restored_through records, so the rebuild never starts after a checkpoint newer
// than the mailbox stream. An identity of either stream that no chain of records links to the
// checkpoint's leaves the rebuild to start before the first source the stream holds. Where
// retention took sources after that start, the rebuild starts before the first one left, behind a
// retention marker.
func (w *CopyWriter) Recover(ctx context.Context) (*Recovery, error) {
	if err := w.owner.Err(); err != nil {
		return nil, err
	}
	w.mu.Lock()
	err := w.readAfterHold(ctx)
	streams := w.streams
	w.mu.Unlock()
	if err != nil {
		return nil, err
	}
	checkpoint, checkpointSeq, err := readCheckpoint(ctx, w.client, w.owner.cfg.Partition)
	if err != nil {
		return nil, err
	}
	tail, err := streamState(ctx, w.js, bus.Stream)
	if err != nil {
		return nil, err
	}
	floor := tail.FirstSeq
	if floor > 0 {
		floor--
	}
	source := streams.notifications
	rec := &Recovery{Chain: source, Checkpoint: checkpoint, After: protocol.Position{StreamID: source.Identity, Seq: floor}}
	restored := false
	if checkpoint != nil {
		if restored, err = w.recoverCheckpoint(ctx, rec, streams, *checkpoint, floor); err != nil {
			return nil, err
		}
	}
	if link, ok := streams.state.Restore(); ok && checkpointSeq <= link.RestoredThrough {
		restored = true
		rec.Restores = append(rec.Restores, link)
	}
	if rec.After.Seq < floor {
		rec.Gaps = append(rec.Gaps, Marker{Kind: native.GapKindRetention, Gap: protocol.Position{StreamID: source.Identity, Seq: rec.After.Seq + 1}})
		rec.After.Seq = floor
	}
	rec.Through = rec.After.Seq
	if restored {
		rec.Through = max(tail.LastSeq, rec.After.Seq)
	}
	return rec, nil
}

// recoverCheckpoint sets rec's start, restores and gaps from the partition's checkpoint and the
// chains of both streams, and reports whether a restore of either stream is owed: rec.After is the
// checkpoint, mapped to ENVOY_NOTIFICATIONS' identity now, lowered for a new ENVOY_MAILBOXES
// identity to before the source of the partition's newest copy the restored stream holds, and
// floor, before the first source the stream holds, where no chain links the checkpoint's identity
// of either stream to the one now.
func (w *CopyWriter) recoverCheckpoint(ctx context.Context, rec *Recovery, streams recoveryStreams, checkpoint listenerwire.FanoutCheckpoint, floor uint64) (bool, error) {
	source, mailboxes := streams.notifications, streams.mailboxes
	restored := false
	after := checkpoint.SourceSeq
	var sourceGap *Marker
	if checkpoint.SourceStreamID != source.Identity {
		restored = true
		gap := Marker{Kind: native.GapKindStreamReplaced, Gap: protocol.Position{StreamID: checkpoint.SourceStreamID, Seq: checkpoint.SourceSeq + 1}}
		links, through, linked := source.path(checkpoint.SourceStreamID)
		if linked {
			after = min(checkpoint.SourceSeq, through)
			gap.Gap.Seq = max(checkpoint.SourceSeq, through) + 1
		} else {
			after = floor
			links = source.restores()
		}
		rec.Restores = append(rec.Restores, links...)
		sourceGap = &gap
	}
	if checkpoint.MailboxStreamID != mailboxes.Identity {
		restored = true
		gap := Marker{Kind: native.GapKindStreamReplaced, Gap: protocol.Position{StreamID: mailboxes.Identity, Seq: 1}}
		start := floor
		links, through, linked := mailboxes.path(checkpoint.MailboxStreamID)
		if !linked {
			links = mailboxes.restores()
			if len(links) > 0 {
				through, linked = links[0].RestoredThrough, true
			}
		}
		if linked {
			gap.Gap.Seq = links[0].RestoredThrough + 1
			newest, held, found, err := newestCopy(ctx, w.client, w.owner.cfg.Partition, through)
			if err != nil {
				return false, err
			}
			if mapped, ok := source.Map(newest); found && ok && mapped.Seq > 0 {
				start = mapped.Seq - 1
				rec.held = held
			}
		}
		rec.Restores = append(rec.Restores, links...)
		rec.Gaps = append(rec.Gaps, gap)
		after = min(after, start)
	}
	if sourceGap != nil {
		rec.Gaps = append(rec.Gaps, *sourceGap)
	}
	rec.After.Seq = after
	return restored, nil
}

// RebuildArm is the owner's arm as a rebuild drives it, with the core it recovered for the rebuild:
// the core takes the recovery's After as its State.Applied and its Chain as its Config.Recovery.
type RebuildArm interface {
	// Process processes src, the partition's next source, as the arm processes each source it
	// takes: it fills a context record's value through its adapter of the stored record, decides
	// src with its core, resolves any read the core holds src for, and stores each copy and marker
	// src owes with the writer, in the order owed.
	Process(ctx context.Context, src protocol.Source) error
	// State is the core's state as of the last source it decided.
	State() protocol.State
}

// Rebuild rebuilds the partition's copies from rec, the recovery Recover answered, through arm. It
// stores rec's gap markers in each registered mailbox of the partition, as arm's core holds it, in
// rec's order; hands arm each message of ENVOY_NOTIFICATIONS after rec.After through rec.Through, in
// stream order, read at the stream's leader, each as a source of rec.Chain's identity; and, once
// the rebuild has passed rec.Through, stores a rebuild_complete marker of each recovery id of
// rec.Restores in each registered mailbox, after the rebuilt copies. Each store is the writer's:
// a copy of the source the restored mailbox stream's newest copy of the partition names, which that
// stream holds at or below its restored tail, is taken as stored there, since a restored stream's
// duplicate window need not hold its id; and any other copy is stored under its copy id. An error
// leaves the rest unstored, so the activation that recovers next rebuilds again.
func (w *CopyWriter) Rebuild(ctx context.Context, rec *Recovery, arm RebuildArm) error {
	if err := w.storeInRegistered(ctx, arm, rec.Gaps); err != nil {
		return err
	}
	w.mu.Lock()
	w.held = rec.held
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		w.held = nil
		w.mu.Unlock()
	}()
	for next := rec.After.Seq + 1; next <= rec.Through; {
		msg, err := w.client.NextBySubject(ctx, bus.Stream, ">", next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return fmt.Errorf("store: read the source at %d to rebuild: %w", next, err)
		}
		if msg.Sequence > rec.Through {
			break
		}
		src := protocol.Source{
			StreamID: rec.Chain.Identity, Seq: msg.Sequence, Subject: msg.Subject,
			StoredAt: msg.Time, Header: msg.Header, Data: msg.Data,
		}
		if err := arm.Process(ctx, src); err != nil {
			return fmt.Errorf("store: rebuild the source at %d: %w", msg.Sequence, err)
		}
		next = msg.Sequence + 1
	}
	var completes []Marker
	for _, link := range rec.Restores {
		m := Marker{Kind: native.MarkerRebuildComplete, RecoveryID: link.RecoveryID}
		if !slices.Contains(completes, m) {
			completes = append(completes, m)
		}
	}
	return w.storeInRegistered(ctx, arm, completes)
}

// storeInRegistered stores each of markers in each registered mailbox of the partition, as arm's
// core holds it now, in ascending order of context, each marker in every mailbox before the next.
func (w *CopyWriter) storeInRegistered(ctx context.Context, arm RebuildArm, markers []Marker) error {
	if len(markers) == 0 {
		return nil
	}
	state := arm.State()
	var mailboxes []string
	for _, key := range slices.SortedFunc(maps.Keys(state.Contexts), func(a, b protocol.ContextKey) int {
		return cmp.Or(cmp.Compare(a.Session, b.Session), cmp.Compare(a.Context, b.Context))
	}) {
		if state.Contexts[key].Status != listenerwire.FanoutContextStatusRegistered {
			continue
		}
		mailbox, err := native.SessionMailboxSubject(key.Session, key.Context)
		if err != nil {
			return err
		}
		mailboxes = append(mailboxes, mailbox)
	}
	for _, m := range markers {
		for _, mailbox := range mailboxes {
			m.Mailbox = mailbox
			if _, err := w.StoreMarker(ctx, m); err != nil {
				return fmt.Errorf("store: store the %s marker in %s: %w", m.Kind, mailbox, err)
			}
		}
	}
	return nil
}

// readCheckpoint is partition's checkpoint and the sequence of envoy_fanout's stream that holds it,
// read at the stream's leader; nil and 0 where the partition has none.
func readCheckpoint(ctx context.Context, client *bus.Client, partition uint32) (*listenerwire.FanoutCheckpoint, uint64, error) {
	msg, err := client.LastBySubject(ctx, stateStream, stateSubject(CheckpointKey(partition)))
	if errors.Is(err, bus.ErrNoMessage) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("store: read partition %d's checkpoint: %w", partition, err)
	}
	if nats.Header(msg.Header).Get(kvOperationHeader) != "" {
		return nil, 0, nil
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		return nil, 0, fmt.Errorf("store: partition %d's checkpoint at %d: %w", partition, msg.Sequence, err)
	}
	return &checkpoint, msg.Sequence, nil
}

// streamState is stream's state, read with its information at its leader.
func streamState(ctx context.Context, js jetstream.JetStream, stream string) (jetstream.StreamState, error) {
	ctx, cancel := bounded(ctx, js)
	defer cancel()
	s, err := js.Stream(ctx, stream)
	if err != nil {
		return jetstream.StreamState{}, fmt.Errorf("store: read %s's state: %w", stream, bus.Reconnecting(err))
	}
	return s.CachedInfo().State, nil
}

// newestCopyWindow is how many sequences of ENVOY_MAILBOXES newestCopy reads first below the
// sequence it starts at, doubling each time it has not found every copy it looks for there.
const newestCopyWindow = 64

// heldCopy is one of the partition's copies a session mailbox holds: the source position it
// records, its copy id and its sequence.
type heldCopy struct {
	source protocol.Position
	id     string
	seq    uint64
}

// newestCopy is the source position the partition's newest copy at or below seq in ENVOY_MAILBOXES
// records (Envoy-Source-Stream-Id and Envoy-Source-Seq), with the sequence of each of the
// partition's copies of that source at or below seq, by copy id; false where the stream holds no
// copy of the partition there. A copy is the partition's when its stored header names the
// partition's mailbox fence as its condition, and a marker records no source. An owner stores the
// copies of its sources in their order, so every copy of that source lies above the partition's
// newest copy of an earlier one. It reads the session mailboxes' messages at the stream's leader,
// in stream order, in windows below seq that double in width, down to a copy of an earlier source.
func newestCopy(ctx context.Context, client *bus.Client, partition uint32, seq uint64) (protocol.Position, map[string]uint64, bool, error) {
	fence := native.MailboxFenceSubject(uint64(partition))
	var newest protocol.Position
	held := map[string]uint64{}
	found := false
	for high, width := seq, uint64(newestCopyWindow); high > 0; width *= 2 {
		low := uint64(1)
		if high > width {
			low = high - width + 1
		}
		var copies []heldCopy
		for next := low; next <= high; {
			msg, err := client.NextBySubject(ctx, native.MailboxStream, native.SessionMailboxPrefix+">", next)
			if errors.Is(err, bus.ErrNoMessage) {
				break
			}
			if err != nil {
				return protocol.Position{}, nil, false, fmt.Errorf("store: read %s at %d for the partition's newest copy: %w", native.MailboxStream, next, err)
			}
			if msg.Sequence > high {
				break
			}
			if c, ok := partitionCopy(msg, fence); ok {
				copies = append(copies, c)
			}
			next = msg.Sequence + 1
		}
		if !found && len(copies) > 0 {
			newest, found = copies[len(copies)-1].source, true
		}
		for i := len(copies) - 1; i >= 0; i-- {
			if copies[i].source != newest {
				return newest, held, true, nil
			}
			held[copies[i].id] = copies[i].seq
		}
		high = low - 1
	}
	return newest, held, found, nil
}

// partitionCopy is msg, a message of a session mailbox, as a copy conditional on fence: the source
// position it records, its copy id, its Nats-Msg-Id with no envoy-fanout: before it and no nonce
// after it, and its sequence; false for a marker or another partition's copy.
func partitionCopy(msg bus.SubjectMessage, fence string) (heldCopy, bool) {
	header := nats.Header(msg.Header)
	if header.Get(native.HeaderNatsExpectedLastSubjectSequenceSubject) != fence || header.Get(native.HeaderPublicationDigest) == "" {
		return heldCopy{}, false
	}
	stream := header.Get(native.HeaderSourceStreamID)
	seq, ok := native.ParseSequence(header.Get(native.HeaderSourceSeq))
	id, isFanout := strings.CutPrefix(header.Get(jetstream.MsgIDHeader), native.FanoutMsgIDPrefix)
	id, _, _ = strings.Cut(id, ":")
	if !ok || !native.ValidStreamID(stream) || !isFanout || id == "" {
		return heldCopy{}, false
	}
	return heldCopy{source: protocol.Position{StreamID: stream, Seq: seq}, id: id, seq: msg.Sequence}, true
}

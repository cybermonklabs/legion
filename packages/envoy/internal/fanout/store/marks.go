package store

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The marks store adapter (Marks): a partition's reads and writes of envoy_session_marks and
// envoy_session_ends, each made on the replica's pinned connection (PinnedClient), never on its
// shared, reconnecting one, so no write goes on over a connection that reaches a store restored
// since the partition read it. The adapter reads each mark store's identity, and reconcile-gen, at
// the leader before its first write, again on each new pinned connection and at least each
// bucketCheckEvery, and refuses every write once either identity or the generation changed
// (ErrMarksIdentityChanged): the reconcile then opens a new adapter. Each write of envoy_fanout's
// mark keys goes through the owner (Owner.WriteOwnKey, PurgeOwnKey), fenced on its owner key. A
// mark's write is the copy first, then the record, so a crash between them leaves a copy with no
// record for the reconcile to find; a key of either mark store goes only by STREAM.MSG.DELETE of its
// one message by sequence, after a leader read of the stream's identity and of the key at that
// sequence, never by a key-value delete, a purge or a roll-up. Every listing pages.

// MarkWriteHooks are the adapter's test seams, each nil in production (MarksConfig.Hooks).
type MarkWriteHooks struct {
	// BeforeWriteBack runs before the write-back of a refused create's copy (Marks.WriteBack).
	BeforeWriteBack func(sid string)
	// BeforeRecordWrite runs between a mark's copy write and its record put (Marks.Write).
	BeforeRecordWrite func(sid string)
	// TimeOutRecordWrite, where it answers true, holds a record put as one past its timeout: the
	// adapter answers Unknown without sending it and sends it later, ahead of any resend
	// (Marks.PutRecordAgain), or right after the next leader read of the record (Marks.Record).
	TimeOutRecordWrite func(sid string) bool
	// DropRecordAnswer, where it answers true, answers a record put Unknown in place of its answer,
	// the stream's or, for a create, the guard's.
	DropRecordAnswer func(sid string) bool
	// AfterRecordRead runs after each leader read of a record answers.
	AfterRecordRead func(sid string)
}

// MarksConfig is what a partition's marks store adapter runs with.
type MarksConfig struct {
	// Partition is the partition the adapter writes for, of Partitions in all: its own sessions'
	// keys of envoy_fanout are those native.FanoutPartition gives it (ListOwn).
	Partition, Partitions uint32
	// Clock is the clock of the identity reads' interval and of the times the adapter's values
	// carry; nil is clock.Real.
	Clock clock.Clock
	// Logger takes what the adapter reports; nil is slog.Default.
	Logger *slog.Logger
	// Unreadable counts each subject the guard's reads find listed and unreadable, as
	// Config.Unreadable does; nil counts nothing.
	Unreadable *metrics.Counter
	// Hooks are the adapter's test seams.
	Hooks MarkWriteHooks
}

// The streams of envoy_session_marks and envoy_session_ends.
const (
	marksStream = "KV_" + native.MarksBucket
	endsStream  = "KV_" + native.EndsBucket
)

func marksSubject(key string) string { return "$KV." + native.MarksBucket + "." + key }

func endsSubject(key string) string { return "$KV." + native.EndsBucket + "." + key }

// ErrMarksIdentityChanged is wrapped by the error of each write of an adapter whose read of a mark
// store's identity, or of reconcile-gen, differs from the one it opened with: a repair or restore
// of a bucket while fan-out kept its connection. The adapter writes nothing more; the reconcile
// opens a new one. A record read that finds envoy_session_marks' identity moved wraps it too.
var ErrMarksIdentityChanged = errors.New("store: a mark store's identity or reconcile generation changed since the adapter opened")

// MarksIdentity is what the adapter reads of the mark stores at their leaders: envoy_session_marks'
// and envoy_session_ends' identities (bus.StreamIDMetadataKey) and reconcile-gen's generation, 0
// where the key holds none.
type MarksIdentity struct {
	Marks, Ends  string
	ReconcileGen uint64
}

// Marks is one partition's marks store adapter, on the replica's pinned connection.
type Marks struct {
	pinned *PinnedClient
	cfg    MarksConfig
	clock  clock.Clock
	log    *slog.Logger

	mu sync.Mutex
	// opened is the identity the adapter opened with, and current its latest read, on client,
	// due again at checkAt; js is client's JetStream.
	opened, current MarksIdentity
	client          *bus.Client
	js              jetstream.JetStream
	checkAt         time.Time
	// held is each record put held past its timeout (MarkWriteHooks.TimeOutRecordWrite), by session.
	held map[string]*nats.Msg
}

// OpenMarks opens partition cfg.Partition's adapter on pinned's client, reading each mark store's
// identity and reconcile-gen at the leader. A store whose stream carries no identity is refused.
func OpenMarks(ctx context.Context, pinned *PinnedClient, cfg MarksConfig) (*Marks, error) {
	if pinned == nil {
		return nil, errors.New("store: the marks store adapter needs the replica's pinned connection")
	}
	if cfg.Partitions == 0 || cfg.Partition >= cfg.Partitions {
		return nil, fmt.Errorf("store: partition %d is not one of %d", cfg.Partition, cfg.Partitions)
	}
	m := &Marks{pinned: pinned, cfg: cfg, clock: cmp.Or[clock.Clock](cfg.Clock, clock.Real()), log: cmp.Or(cfg.Logger, slog.Default()), held: map[string]*nats.Msg{}}
	if _, err := m.connection(ctx); err != nil {
		return nil, err
	}
	m.opened = m.current
	return m, nil
}

// Identity is the mark stores' identity as the adapter last read it.
func (m *Marks) Identity() MarksIdentity {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}

// Opened is the mark stores' identity the adapter opened with: once Identity differs from it, the
// adapter refuses every write.
func (m *Marks) Opened() MarksIdentity {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opened
}

// connection is the pinned client now, with the mark stores' identity read again on it where it is
// a new client or bucketCheckEvery has passed since the last read.
func (m *Marks) connection(ctx context.Context) (*bus.Client, error) {
	client := m.pinned.Client()
	if client == nil {
		return nil, fmt.Errorf("store: the replica's pinned connection is not dialled: %w", bus.ErrUnavailable)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if client == m.client && m.clock.Now().Before(m.checkAt) {
		return client, nil
	}
	identity, err := readMarksIdentity(ctx, client, m.log, m.cfg.Unreadable)
	if err != nil {
		return nil, err
	}
	js, err := jetstream.New(client.Connection())
	if err != nil {
		return nil, fmt.Errorf("store: open JetStream on the pinned connection: %w", err)
	}
	m.client, m.js, m.current, m.checkAt = client, js, identity, m.clock.Now().Add(bucketCheckEvery)
	return client, nil
}

// writeConnection is connection, refused with ErrMarksIdentityChanged where the identity read
// differs from the one the adapter opened with.
func (m *Marks) writeConnection(ctx context.Context) (*bus.Client, jetstream.JetStream, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return nil, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.current != m.opened {
		return nil, nil, fmt.Errorf("%w: opened under %+v, now %+v", ErrMarksIdentityChanged, m.opened, m.current)
	}
	return client, m.js, nil
}

// readMarksIdentity reads both mark stores' identities and reconcile-gen at their leaders on client.
func readMarksIdentity(ctx context.Context, client *bus.Client, log *slog.Logger, unreadable *metrics.Counter) (MarksIdentity, error) {
	var identity MarksIdentity
	for _, store := range []struct {
		stream string
		id     *string
	}{{marksStream, &identity.Marks}, {endsStream, &identity.Ends}} {
		status, err := client.StreamStatus(ctx, store.stream, "")
		if err != nil {
			return MarksIdentity{}, fmt.Errorf("store: read %s's identity: %w", store.stream, err)
		}
		if status.ID == "" {
			return MarksIdentity{}, fmt.Errorf("store: %s carries no identity (%s)", store.stream, bus.StreamIDMetadataKey)
		}
		*store.id = status.ID
	}
	msg, found, err := ReadLast(ctx, client, log, unreadable, marksStream, marksSubject(native.ReconcileGenKey), native.ReconcileGenKey)
	if err != nil {
		return MarksIdentity{}, fmt.Errorf("store: read %s: %w", native.ReconcileGenKey, err)
	}
	if found && !marker(msg) {
		gen, err := native.DecodeReconcileGen(msg.Data)
		if err != nil {
			return MarksIdentity{}, fmt.Errorf("store: %s at %d: %w", native.ReconcileGenKey, msg.Sequence, err)
		}
		identity.ReconcileGen = gen.Generation
	}
	return identity, nil
}

// marker reports whether msg deletes or purges its key (kvOperationHeader).
func marker(msg bus.SubjectMessage) bool {
	return nats.Header(msg.Header).Get(kvOperationHeader) != ""
}

// Record is mark.<sid> as a leader read answers it: whether it holds a value, the value, its
// revision, and envoy_session_marks' identity as a read at its leader confirmed it after the
// record's read.
type Record struct {
	Found    bool
	Value    []byte
	Revision uint64
	StreamID string
}

// Record reads mark.<sid> at envoy_session_marks' leader: a stream message get of its last
// message, and after a "no message" answer the guard's reads (ReadLast), so a no-message answer
// counts as absent only where a filtered STREAM.INFO of the leader confirms it. Any other answer is
// bus.ErrUnavailable. A record put held past its timeout is sent right after the read answers. The
// read counts only under the identity the adapter opened with, the one the reconcile's gate judged
// (confirmOpened): a read of a bucket repaired or restored since answers ErrMarksIdentityChanged.
func (m *Marks) Record(ctx context.Context, sid string) (Record, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return Record{}, fmt.Errorf("store: read mark.%s: %w: %w", sid, bus.ErrUnavailable, err)
	}
	key := native.MarkRecordKeyPrefix + sid
	msg, found, err := ReadLast(ctx, client, m.log, m.cfg.Unreadable, marksStream, marksSubject(key), key)
	if err != nil {
		return Record{}, fmt.Errorf("store: read %s at its leader: %w: %w", key, bus.ErrUnavailable, err)
	}
	m.sendHeld(client, sid)
	if hook := m.cfg.Hooks.AfterRecordRead; hook != nil {
		hook(sid)
	}
	identity, err := m.confirmOpened(ctx, client)
	if err != nil {
		return Record{}, fmt.Errorf("store: read %s: %w", key, err)
	}
	record := Record{StreamID: identity}
	if found && !marker(msg) {
		record.Found, record.Value, record.Revision = true, msg.Data, msg.Sequence
	}
	return record, nil
}

// confirmOpened reads envoy_session_marks' identity at its leader on client after a read of the
// bucket, and answers it where it is still the one the adapter opened with. The adapter's periodic
// read and the reconcile's gate both lag a repair or restore, so a read in between would answer
// from the new bucket under the old gate; where the identity moved, it is noted as the adapter's
// current one, so every write is refused at once, and the read answers ErrMarksIdentityChanged.
func (m *Marks) confirmOpened(ctx context.Context, client *bus.Client) (string, error) {
	status, err := client.StreamStatus(ctx, marksStream, "")
	if err != nil {
		return "", fmt.Errorf("read %s's identity: %w: %w", marksStream, bus.ErrUnavailable, err)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if status.ID == m.opened.Marks {
		return status.ID, nil
	}
	if client == m.client {
		m.current.Marks = status.ID
	}
	return "", fmt.Errorf("%w: %s reads %s, opened under %s", ErrMarksIdentityChanged, marksStream, status.ID, m.opened.Marks)
}

// MarkWrite is one write of a mark: its session, the copy markcopy.<sid> gets and the revision of
// the copy its writer read (0 for none), and the record mark.<sid> gets and the record's revision
// its writer read (0 for a create).
type MarkWrite struct {
	Session    string
	Copy       []byte
	CopyLast   uint64
	Record     []byte
	RecordLast uint64
}

// Write writes w in the copy rules' write order: the copy, through owner.WriteOwnKey, conditioned
// on its revision and fenced on the owner key, so a deposed owner's copy is refused; then the
// record on the pinned connection, by compare-and-set on its revision, a create, and the
// reconcile's rebuild of a missing record, through bus.CreateIfAbsent's guard. An error is the
// copy's, or the adapter's before it, and no record put was sent; otherwise the WriteResult is the
// record put's.
func (m *Marks) Write(ctx context.Context, owner *Owner, w MarkWrite) (WriteResult, error) {
	client, _, err := m.writeConnection(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := owner.WriteOwnKey(ctx, native.MarkCopyKeyPrefix+w.Session, w.Copy, w.CopyLast); err != nil {
		return nil, fmt.Errorf("store: write the copy of %s's mark: %w", w.Session, err)
	}
	if hook := m.cfg.Hooks.BeforeRecordWrite; hook != nil {
		hook(w.Session)
	}
	return m.putRecord(ctx, client, w, w.RecordLast, true), nil
}

// PutRecordAgain sends Write's record put of w again, byte for byte, conditioned on expected, on
// the pinned connection, writing no copy: a create's resend goes through bus.CreateIfAbsent again,
// with that put as its write function, so it keeps the guard, and a value the guard finds is a
// refusal as a 10071 is. A put held past its timeout is sent first, on the same connection, so it
// reaches the stream ahead of this one.
func (m *Marks) PutRecordAgain(ctx context.Context, owner *Owner, w MarkWrite, expected uint64) (WriteResult, error) {
	if err := owner.Err(); err != nil {
		return nil, err
	}
	client, _, err := m.writeConnection(ctx)
	if err != nil {
		return nil, err
	}
	m.sendHeld(client, w.Session)
	return m.putRecord(ctx, client, w, expected, false), nil
}

// errHeldPastTimeout is the answer of a record put held past its timeout
// (MarkWriteHooks.TimeOutRecordWrite).
var errHeldPastTimeout = errors.New("store: the record put is held past its timeout")

// errAnswerDropped is the answer of a record put whose answer a test drops
// (MarkWriteHooks.DropRecordAnswer).
var errAnswerDropped = errors.New("store: the record put's answer was dropped")

// putRecord puts w's record on client, conditioned on last, or through the guard for a create, and
// answers its WriteResult. A first put that TimeOutRecordWrite holds is kept, not sent.
func (m *Marks) putRecord(ctx context.Context, client *bus.Client, w MarkWrite, last uint64, first bool) WriteResult {
	subject := marksSubject(native.MarkRecordKeyPrefix + w.Session)
	put := func(ctx context.Context, last uint64) (uint64, error) {
		if hold := m.cfg.Hooks.TimeOutRecordWrite; first && hold != nil && hold(w.Session) {
			m.mu.Lock()
			m.held[w.Session] = &nats.Msg{Subject: subject, Data: w.Record, Header: nats.Header{
				jetstream.ExpectedStreamHeader:      []string{marksStream},
				jetstream.ExpectedLastSubjSeqHeader: []string{strconv.FormatUint(last, 10)},
			}}
			m.mu.Unlock()
			return 0, errHeldPastTimeout
		}
		return client.PublishIfLastSubjectSequence(ctx, marksStream, bus.SubjectWrite{Subject: subject, Data: w.Record}, "", last)
	}
	var seq uint64
	var err error
	if w.RecordLast == 0 {
		seq, err = bus.CreateIfAbsent(ctx, m.api(client), marksStream, subject, guardWriter, put)
	} else {
		seq, err = put(ctx, last)
	}
	if drop := m.cfg.Hooks.DropRecordAnswer; drop != nil && drop(w.Session) {
		return Unknown{Err: errAnswerDropped}
	}
	return writeResultOf(seq, err)
}

// sendHeld sends the record put of sid held past its timeout, if one is, on client's connection.
func (m *Marks) sendHeld(client *bus.Client, sid string) {
	m.mu.Lock()
	msg := m.held[sid]
	delete(m.held, sid)
	m.mu.Unlock()
	if msg == nil {
		return
	}
	if err := client.Connection().PublishMsg(msg); err != nil {
		m.log.Warn("a record put held past its timeout could not be sent", "subject", msg.Subject, "error", err)
	}
}

// api is the guard's reach on client's connection.
func (m *Marks) api(client *bus.Client) bus.JetStreamAPI {
	return bus.JetStreamAPI{Requests: client.Connection(), Unreadable: m.cfg.Unreadable}
}

// WriteBack writes copy back to sid's markcopy.<sid> at its revision last after a refused create,
// through owner.WriteOwnKey, or, where copy is nil, the write-back finding no prior, purges the key
// (owner.PurgeOwnKey), and answers the sequence its write is stored at.
func (m *Marks) WriteBack(ctx context.Context, owner *Owner, sid string, copy []byte, last uint64) (uint64, error) {
	if hook := m.cfg.Hooks.BeforeWriteBack; hook != nil {
		hook(sid)
	}
	key := native.MarkCopyKeyPrefix + sid
	if copy == nil {
		return owner.PurgeOwnKey(ctx, key, last)
	}
	return owner.WriteOwnKey(ctx, key, copy, last)
}

// MarkDelete is one delete of a mark's record: its session, the sequence of the record's one
// message, and the tombstone its copy becomes first, at the copy's revision its writer read.
type MarkDelete struct {
	Session   string
	Seq       uint64
	Tombstone []byte
	CopyLast  uint64
}

// Delete deletes d's record: its copy becomes the tombstone first, through owner.WriteOwnKey, then
// the record's one message goes by STREAM.MSG.DELETE of its sequence, after a leader read of
// envoy_session_marks' identity and of mark.<sid> at that sequence (deleteAt).
func (m *Marks) Delete(ctx context.Context, owner *Owner, d MarkDelete) error {
	client, js, err := m.writeConnection(ctx)
	if err != nil {
		return err
	}
	if _, err := owner.WriteOwnKey(ctx, native.MarkCopyKeyPrefix+d.Session, d.Tombstone, d.CopyLast); err != nil {
		return fmt.Errorf("store: write the tombstone of %s's mark: %w", d.Session, err)
	}
	return m.deleteAt(ctx, client, js, marksStream, m.opened.Marks, native.MarkRecordKeyPrefix+d.Session, d.Seq)
}

// deleteAt deletes the message of stream at seq, which must be key's, by STREAM.MSG.DELETE of its
// sequence, after a leader read of stream's identity, which must be identity, and of the message at
// seq, which must be key's value, or for held.<sid> any message on it, the marker that a key-value
// delete or purge marker is too. A read that answers no message decides nothing (ErrUndecided).
func (m *Marks) deleteAt(ctx context.Context, client *bus.Client, js jetstream.JetStream, stream, identity, key string, seq uint64) error {
	status, err := client.StreamStatus(ctx, stream, "")
	if err != nil {
		return fmt.Errorf("store: read %s's identity before the delete of %s at %d: %w", stream, key, seq, err)
	}
	if status.ID != identity {
		return fmt.Errorf("%w: %s is under %q, the adapter opened under %q; the delete of %s at %d sends nothing", ErrMarksIdentityChanged, stream, status.ID, identity, key, seq)
	}
	subject := "$KV." + strings.TrimPrefix(stream, "KV_") + "." + key
	msg, err := client.MessageAt(ctx, stream, seq)
	switch {
	case errors.Is(err, bus.ErrNoMessage):
		return fmt.Errorf("%w: %s at %d answered no message before the delete of %s: %w", ErrUndecided, stream, seq, key, err)
	case err != nil:
		return fmt.Errorf("store: read %s at %d before the delete of %s: %w", stream, seq, key, err)
	case msg.Subject != subject || (marker(msg) && !strings.HasPrefix(key, native.HeldKeyPrefix)):
		return fmt.Errorf("store: %s at %d holds %s (a marker %t), not %s's value; the delete sends nothing", stream, seq, msg.Subject, marker(msg), key)
	}
	if err := deleteBySequence(ctx, js, stream, seq); err != nil {
		return fmt.Errorf("store: delete %s at %d of %s: %w", key, seq, stream, err)
	}
	return nil
}

// CreateHeld creates held.<sid> in envoy_session_marks as the empty marker at expectation 0, and
// answers its sequence. Any message on its subject is the marker, a key-value delete or purge marker
// among them, so the create is refused with bus.ErrSubjectExists while the guard's read
// (bus.ReadSubject) lists one, and goes through bus.CreateIfAbsent once it lists none.
func (m *Marks) CreateHeld(ctx context.Context, sid string) (uint64, error) {
	value, err := native.EncodeHeld(native.Held{})
	if err != nil {
		return 0, err
	}
	key := native.HeldKeyPrefix + sid
	client, _, err := m.writeConnection(ctx)
	if err != nil {
		return 0, err
	}
	read, err := bus.ReadSubject(ctx, m.api(client), marksStream, marksSubject(key), guardWriter)
	if err != nil {
		return 0, err
	}
	if read.Listed {
		return 0, &bus.SubjectExistsError{Stream: marksStream, Subject: marksSubject(key), Seq: read.Seq}
	}
	return m.PutMarksKey(ctx, key, value, 0)
}

// DeleteHeld deletes held.<sid>'s one message at seq (deleteAt).
func (m *Marks) DeleteHeld(ctx context.Context, sid string, seq uint64) error {
	client, js, err := m.writeConnection(ctx)
	if err != nil {
		return err
	}
	return m.deleteAt(ctx, client, js, marksStream, m.opened.Marks, native.HeldKeyPrefix+sid, seq)
}

// ReadHeld reads held.<sid> at envoy_session_marks' leader (ReadLast). Any message on its subject is
// the marker, a key-value delete or purge marker among them, since the empty marker's body is a
// marker's zero bytes too: Found holds for each, Revision its sequence.
func (m *Marks) ReadHeld(ctx context.Context, sid string) (FanoutKey, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return FanoutKey{}, err
	}
	key := native.HeldKeyPrefix + sid
	msg, found, err := ReadLast(ctx, client, m.log, m.cfg.Unreadable, marksStream, marksSubject(key), key)
	if err != nil || !found {
		return FanoutKey{}, err
	}
	return FanoutKey{Found: true, Value: msg.Data, Revision: msg.Sequence}, nil
}

// DeleteRecordAt deletes mark.<sid>'s one message at seq (deleteAt) and writes no copy: the
// reconcile's delete of a record whose copy is a tombstone already, or of one a repair of
// envoy_session_marks alone brought back with neither a copy nor a tombstone.
func (m *Marks) DeleteRecordAt(ctx context.Context, sid string, seq uint64) error {
	client, js, err := m.writeConnection(ctx)
	if err != nil {
		return err
	}
	return m.deleteAt(ctx, client, js, marksStream, m.opened.Marks, native.MarkRecordKeyPrefix+sid, seq)
}

// PutFence puts fanout-fence in envoy_session_marks, a plain put every owner makes, and answers its
// acknowledged sequence, the fence F a contender's record reads reach (ReadRecordsUpTo).
func (m *Marks) PutFence(ctx context.Context) (uint64, error) {
	_, js, err := m.writeConnection(ctx)
	if err != nil {
		return 0, err
	}
	value, err := native.EncodeFanoutFence(native.FanoutFence{Partition: uint64(m.cfg.Partition), PutAt: m.clock.Now()})
	if err != nil {
		return 0, err
	}
	ack, err := js.Publish(ctx, marksSubject(native.FanoutFenceKey), value, jetstream.WithExpectStream(marksStream))
	if err != nil {
		return 0, fmt.Errorf("store: put %s: %w", native.FanoutFenceKey, err)
	}
	return ack.Sequence, nil
}

// PutMarksKey writes value to key of envoy_session_marks, held.<sid>, reconcile-gen,
// fanout-identity or ends-identity, conditioned on its last sequence being last on the pinned
// connection, a first put (last 0) through bus.CreateIfAbsent's guard, and answers its sequence.
func (m *Marks) PutMarksKey(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	held, isHeld := strings.CutPrefix(key, native.HeldKeyPrefix)
	if !(isHeld && held != "" && !strings.Contains(held, ".")) && key != native.ReconcileGenKey && key != native.FanoutIdentityKey && key != native.EndsIdentityKey {
		return 0, fmt.Errorf("store: %q is no key of envoy_session_marks the adapter puts", key)
	}
	client, _, err := m.writeConnection(ctx)
	if err != nil {
		return 0, err
	}
	put := func(ctx context.Context, last uint64) (uint64, error) {
		return client.PublishIfLastSubjectSequence(ctx, marksStream, bus.SubjectWrite{Subject: marksSubject(key), Data: value}, "", last)
	}
	if last != 0 {
		return put(ctx, last)
	}
	return bus.CreateIfAbsent(ctx, m.api(client), marksStream, marksSubject(key), guardWriter, put)
}

// recordsPerRead is the most mark.<sid> subjects one multi_last direct get names beside
// fanout-fence: nats-server v2.15.4 answers 413 above 1,024 (getDirectMulti).
const recordsPerRead = 1023

// ReadRecordsUpTo reads mark.<sid> of each of sids by multi_last direct gets of at most
// recordsPerRead subjects each, every one naming fanout-fence beside them, so every answer that
// holds the fence ends with its end of batch. A get names no up_to_seq, which a lagging copy would
// echo back: each answer is accepted only where the end of batch's Nats-UpTo-Sequence, the last
// sequence the answering copy holds, reaches upTo, the fence's sequence F, and nothing is pending.
// It answers each session's Record, Found false where its get answered none.
func (m *Marks) ReadRecordsUpTo(ctx context.Context, sids []string, upTo uint64) (map[string]Record, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return nil, err
	}
	identity := m.Identity().Marks
	records := make(map[string]Record, len(sids))
	for start := 0; start < len(sids); start += recordsPerRead {
		chunk := sids[start:min(start+recordsPerRead, len(sids))]
		subjects := make([]string, 0, len(chunk)+1)
		for _, sid := range chunk {
			subjects = append(subjects, marksSubject(native.MarkRecordKeyPrefix+sid))
			records[sid] = Record{StreamID: identity}
		}
		subjects = append(subjects, marksSubject(native.FanoutFenceKey))
		read, err := directMultiLastUpTo(ctx, client, subjects, upTo)
		if err != nil {
			return nil, fmt.Errorf("store: read %d records of %s up to %d: %w", len(chunk), marksStream, upTo, err)
		}
		for _, sid := range chunk {
			if msg, ok := read[marksSubject(native.MarkRecordKeyPrefix+sid)]; ok && !marker(msg) {
				records[sid] = Record{Found: true, Value: msg.Data, Revision: msg.Sequence, StreamID: identity}
			}
		}
	}
	return records, nil
}

// directMultiLastUpTo is one multi_last direct get of subjects on envoy_session_marks with no
// up_to_seq, accepted only where its end of batch names a Nats-UpTo-Sequence of at least upTo and
// nothing pending; any other end decides nothing (ErrUndecided).
func directMultiLastUpTo(ctx context.Context, client *bus.Client, subjects []string, upTo uint64) (map[string]bus.SubjectMessage, error) {
	body, err := json.Marshal(struct {
		Subjects []string `json:"multi_last"`
	}{subjects})
	if err != nil {
		return nil, err
	}
	conn := client.Connection()
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, bus.RequestTimeout)
		defer cancel()
	}
	sub, err := conn.SubscribeSync(conn.NewInbox())
	if err != nil {
		return nil, bus.Reconnecting(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := sub.SetPendingLimits(len(subjects)+1, 64<<20); err != nil {
		return nil, err
	}
	if err := conn.PublishRequest("$JS.API.DIRECT.GET."+marksStream, sub.Subject, body); err != nil {
		return nil, bus.Reconnecting(err)
	}
	out := make(map[string]bus.SubjectMessage, len(subjects))
	for {
		msg, err := sub.NextMsgWithContext(ctx)
		if err != nil {
			return nil, err
		}
		if status := msg.Header.Get("Status"); status != "" {
			reached, parseErr := strconv.ParseUint(msg.Header.Get("Nats-UpTo-Sequence"), 10, 64)
			if status != "204" || msg.Header.Get("Nats-Num-Pending") != "0" || parseErr != nil || reached < upTo {
				return nil, fmt.Errorf("%w: the direct get ended with status %s %q, pending %q, up to %q, below %d or short",
					ErrUndecided, status, msg.Header.Get("Description"), msg.Header.Get("Nats-Num-Pending"), msg.Header.Get("Nats-UpTo-Sequence"), upTo)
			}
			return out, nil
		}
		subject := msg.Header.Get("Nats-Subject")
		seq, err := strconv.ParseUint(msg.Header.Get("Nats-Sequence"), 10, 64)
		if err != nil || msg.Header.Get("Nats-Stream") != marksStream {
			return nil, fmt.Errorf("store: the direct get answered a message of %q at %q", msg.Header.Get("Nats-Stream"), msg.Header.Get("Nats-Sequence"))
		}
		out[subject] = bus.SubjectMessage{Subject: subject, Header: msg.Header, Data: msg.Data, Sequence: seq}
	}
}

// EndKeyRead is what a read of an owner's end key answers: exactly one of EndKey, NoEndKey and
// EndKeyUnknown.
type EndKeyRead interface{ endKeyRead() }

// EndKey is an owner's end key that passes the end reader's header rule: its value at its sequence.
type EndKey struct {
	Seq uint64
	End native.MarkEnd
}

// NoEndKey is an owner's end key that holds no value, or one whose stored header block or value
// the end reader would withhold, which ends no mark.
type NoEndKey struct{}

// EndKeyUnknown is a read of an owner's end key that decided nothing, Err why.
type EndKeyUnknown struct{ Err error }

func (EndKey) endKeyRead()        {}
func (NoEndKey) endKeyRead()      {}
func (EndKeyUnknown) endKeyRead() {}

// EndKey reads owner's end key of sid, end.<owner>.<sid> of envoy_session_ends, at the stream's
// leader (bus.Client.LastBySubject), a no-message answer confirmed by a filtered STREAM.INFO as
// Record confirms one, and reads the stored header block at its sequence (StoredHeaderBlock): a
// block that fails listenerwire.CheckOwnerEndKey, or a value the end codec refuses, reads as
// NoEndKey, as the end reader withholds it, and a read that fails as EndKeyUnknown. An owner or
// session no end key can name is an error.
func (m *Marks) EndKey(ctx context.Context, owner, sid string) (EndKeyRead, error) {
	key, err := native.MarkEndKey(owner, sid, false)
	if err != nil {
		return nil, err
	}
	client, err := m.connection(ctx)
	if err != nil {
		return EndKeyUnknown{Err: err}, nil
	}
	msg, found, err := ReadLast(ctx, client, m.log, m.cfg.Unreadable, endsStream, endsSubject(key), key)
	switch {
	case err != nil:
		return EndKeyUnknown{Err: err}, nil
	case !found || marker(msg):
		return NoEndKey{}, nil
	}
	block, err := client.StoredHeaderBlock(ctx, endsStream, msg.Sequence)
	if err != nil {
		return EndKeyUnknown{Err: fmt.Errorf("store: read the header block of %s at %d: %w", key, msg.Sequence, err)}, nil
	}
	if err := listenerwire.CheckOwnerEndKey(block); err != nil {
		m.log.Warn("an owner's end key holds a header block the end reader withholds; it ends no mark", "key", key, "seq", msg.Sequence, "error", err)
		return NoEndKey{}, nil
	}
	end, err := native.DecodeMarkEnd(msg.Data)
	if err != nil {
		m.log.Warn("an owner's end key holds a value the end codec refuses; it ends no mark", "key", key, "seq", msg.Sequence, "error", err)
		return NoEndKey{}, nil
	}
	return EndKey{Seq: msg.Sequence, End: end}, nil
}

// DeleteEndKey deletes key's one message of envoy_session_ends at seq (deleteAt).
func (m *Marks) DeleteEndKey(ctx context.Context, key string, seq uint64) error {
	if _, err := native.ParseEndKey(key); err != nil {
		return err
	}
	client, js, err := m.writeConnection(ctx)
	if err != nil {
		return err
	}
	return m.deleteAt(ctx, client, js, endsStream, m.opened.Ends, key, seq)
}

// ListMarks lists the keys under prefix of bucket, envoy_session_marks or envoy_session_ends, at
// the stream's leader at one sequence (bus.Client.ListSubjects).
func (m *Marks) ListMarks(ctx context.Context, bucket, prefix string) (bus.SubjectListing, error) {
	if bucket != native.MarksBucket && bucket != native.EndsBucket {
		return bus.SubjectListing{}, fmt.Errorf("store: %s is no mark store", bucket)
	}
	client, err := m.connection(ctx)
	if err != nil {
		return bus.SubjectListing{}, err
	}
	return client.ListSubjects(ctx, "KV_"+bucket, "$KV."+bucket+"."+prefix+">")
}

// ListOwn lists the partition's own sessions' keys of envoy_fanout under prefix, markcopy. or
// markheld., each page at or past minSeq, the larger of the partition's last mark write there and
// its owner key's revision (bus.Client.ListOwnKeys); a key of another partition's session
// (native.FanoutPartition) is left out.
func (m *Marks) ListOwn(ctx context.Context, prefix string, minSeq uint64) (bus.SubjectListing, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return bus.SubjectListing{}, err
	}
	listing, err := client.ListOwnKeys(ctx, stateStream, stateSubject(prefix+">"), minSeq)
	if err != nil {
		return bus.SubjectListing{}, err
	}
	maps.DeleteFunc(listing.Subjects, func(subject string, _ uint64) bool {
		sid := strings.TrimPrefix(subject, stateSubject(prefix))
		return native.FanoutPartition(sid, m.cfg.Partitions) != m.cfg.Partition
	})
	return listing, nil
}

// AnyFanoutKey reports whether any key of envoy_fanout under prefix exists, of any partition, as
// the stream's leader pages them (bus.Client.StreamStatus), with no fence.
func (m *Marks) AnyFanoutKey(ctx context.Context, prefix string) (bool, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return false, err
	}
	status, err := client.StreamStatus(ctx, stateStream, stateSubject(prefix+">"))
	if err != nil {
		return false, err
	}
	return len(status.Subjects) > 0, nil
}

// FanoutKey is a key of envoy_fanout as a leader read answers it: whether it holds a value, the
// value and its revision.
type FanoutKey struct {
	Found    bool
	Value    []byte
	Revision uint64
}

// ReadFanoutKey reads key of envoy_fanout at its stream's leader (ReadLast): a purge marker is the
// key holding no value.
func (m *Marks) ReadFanoutKey(ctx context.Context, key string) (FanoutKey, error) {
	client, err := m.connection(ctx)
	if err != nil {
		return FanoutKey{}, err
	}
	msg, found, err := ReadLast(ctx, client, m.log, m.cfg.Unreadable, stateStream, stateSubject(key), key)
	if err != nil {
		return FanoutKey{}, err
	}
	if !found || marker(msg) {
		return FanoutKey{}, nil
	}
	return FanoutKey{Found: true, Value: msg.Data, Revision: msg.Sequence}, nil
}

// WriteResult is what a record put of a mark store answers: exactly one of Stored, Refused,
// HeldBack and Unknown.
type WriteResult interface{ writeResult() }

// Stored is a put the stream stored at Revision.
type Stored struct{ Revision uint64 }

// Refused is a put the stream refused for a stated reason: 10071 (WrongLastSequence), 10176,
// 10199, 10077 for a full stream (Full), a code not listed among HeldBack's and Unknown's, and the
// guard's read of a value at a create, which counts as 10071. Nothing was stored.
type Refused struct{ Reason Reason }

// HeldBack is a put the server held back, 10210, 10167, 10163 or a 10077 other than a full
// stream's, which the caller's loop sends again. Nothing was stored.
type HeldBack struct{ Reason Reason }

// Unknown is a put whose outcome is not known: no answer, a lost connection, 10164, which answers
// while another write of the subject is still in flight, and the guard's ErrCreateUnknown and
// unreadable subject. The caller settles it by sending the put again (PutRecordAgain), never by a
// leader read alone.
type Unknown struct{ Err error }

// Reason is a refusal's JetStream error code and description.
type Reason struct {
	Code        int
	Description string
}

func (Stored) writeResult()   {}
func (Refused) writeResult()  {}
func (HeldBack) writeResult() {}
func (Unknown) writeResult()  {}

// The JetStream error codes a mark store's put is answered with (nats-server v2.15.4
// server/jetstream_errors_generated.go).
const (
	jsWrongLastSequence         = 10071
	jsAtomicTooManyInflight     = 10210
	jsTooManyRequests           = 10167
	jsLastSequenceNotReady      = 10163
	jsWrongLastSequenceConstant = 10164
)

// maxBytesExceeded is the description of a 10077 that a stream at its byte limit answers.
const maxBytesExceeded = "maximum bytes exceeded"

// WrongLastSequence reports whether the refusal is 10071: the record moved past the revision the
// put names.
func (r Refused) WrongLastSequence() bool { return r.Reason.Code == jsWrongLastSequence }

// Full reports whether the refusal is a full stream's: 10077, "maximum bytes exceeded".
func (r Refused) Full() bool {
	return r.Reason.Code == jsStreamStoreFailed && r.Reason.Description == maxBytesExceeded
}

// writeResultOf is the WriteResult of a put that answered seq and err.
func writeResultOf(seq uint64, err error) WriteResult {
	if err == nil {
		return Stored{Revision: seq}
	}
	if errors.Is(err, bus.ErrSubjectExists) {
		return Refused{Reason{Code: jsWrongLastSequence, Description: bus.ErrSubjectExists.Error()}}
	}
	if errors.Is(err, bus.ErrCreateUnknown) || errors.Is(err, bus.ErrUnreadableSubject) {
		return Unknown{Err: err}
	}
	var refusal *jetstream.APIError
	if !errors.As(err, &refusal) {
		return Unknown{Err: err}
	}
	reason := Reason{Code: int(refusal.ErrorCode), Description: refusal.Description}
	switch reason.Code {
	case jsWrongLastSequenceConstant:
		return Unknown{Err: err}
	case jsAtomicTooManyInflight, jsTooManyRequests, jsLastSequenceNotReady:
		return HeldBack{reason}
	case jsStreamStoreFailed:
		if reason.Description != maxBytesExceeded {
			return HeldBack{reason}
		}
	}
	return Refused{reason}
}

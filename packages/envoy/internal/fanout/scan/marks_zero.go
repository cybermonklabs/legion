package scan

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/marksobject"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// Partition 0's tasks, beside the partition's reconcile (marks_restore.go), and every partition's
// repair report. Partition 0's owner alone writes reconcile-gen, marks-reconciled, the four identity
// records and wake-key, and stores every restore wake, each before the write that records the change
// it answers, so a crash between them leaves the change visible and the step is made again.
//
// Each step it reads both mark stores' identities, envoy_fanout's, its end durable and wake-key, and,
// only while wake-key does not read as fan-out's own, the marks-on object. Before the buckets exist
// it writes marks-reconciled for what exists; on a never-on stack it settles with no gate; while
// wake-key is missing and the object reads present it creates wake-key once its setting is on or any
// mark is listed; a wake-key whose first_wake_owed is set gets its restore wake and then the flag's
// clearing. A reconcile under a new identity raises reconcile-gen and writes marks-reconciled naming
// no marks identity, and once every owner key records a current gate it ends the generation and
// writes the identity records and then marks-reconciled naming both. A new identity of
// envoy_session_ends gets its restore wake, the purge of the answered keys of every earlier
// identity, and then both ends-identity records. An unreadable identity record of envoy_fanout or
// wake-key is purged once its hold has stood UnreadablePurgeAfter. Fan-out takes envoy_fanout's
// mark-family keys as its own only where wake-key reads or the object reads present; otherwise each
// such key is planted and the planted_key series names it. While the object reads present and
// envoy_session_marks is missing on a stack with no copy and no wake-key, it writes nothing, since a
// held restore can bring marks back.

// DefaultUnreadablePurgeAfter is how long partition 0 holds an unreadable identity record of
// envoy_fanout or wake-key before it purges it.
const DefaultUnreadablePurgeAfter = time.Hour

// zeroEvery is the longest partition 0's tasks and the repair report wait between two steps.
const zeroEvery = time.Second

// zeroWriter names partition 0's guarded creates in envoy_session_marks (bus.CreateIfAbsent).
const zeroWriter = "fanout"

// The steps MarksHooks.AtZeroStep names.
const (
	stepWakeKeyCreate   = "wake-key-create"
	stepRestoreWake     = "restore-wake"
	stepFlagClear       = "flag-clear"
	stepMarksReconciled = "marks-reconciled"
	stepEndsIdentity    = "ends-identity"
)

// holdPlantedKey is the reconcile's hold of a mark-family key fan-out takes as planted, of a
// marks-on object read absent that meets a mark.* record, and of a failed read that would judge one.
const holdPlantedKey = "planted_key"

// The planted_key series' keys while a read that would judge a mark key fails and that failure holds:
// objectHoldKey for the marks-on object, recordsHoldKey for the mark.* records.
const (
	objectHoldKey  = "marks-on-object"
	recordsHoldKey = "mark-records"
)

// The streams and subjects of the mark stores as partition 0 reads them.
const (
	marksKVStream = "KV_" + native.MarksBucket
	endsKVStream  = "KV_" + native.EndsBucket
)

func fanoutSubject(key string) string { return "$KV." + native.FanoutBucket + "." + key }

func marksKeySubject(key string) string { return "$KV." + native.MarksBucket + "." + key }

// MarksObject reads the stack's marks-on object (marksobject.Reader): None for the setting none,
// Present, Absent, or an error for a failed read.
type MarksObject interface {
	Read(ctx context.Context) (marksobject.State, error)
	None() bool
}

// markFamily is whether fan-out takes envoy_fanout's mark-family keys as its own.
type markFamily int

const (
	// familyUnknown is a failed marks-on read while wake-key does not read: fan-out acts on no
	// mark-family key.
	familyUnknown markFamily = iota
	// familyOwn is wake-key read under a setting that names the object, or the object present.
	familyOwn
	// familyPlanted is wake-key absent, or any wake-key under none, with the object absent.
	familyPlanted
)

// wakeKeyState is what a leader read of wake-key found.
type wakeKeyState int

const (
	wakeAbsent wakeKeyState = iota
	wakeReads
	// wakeUnreadable is a wake-key listed and unreadable, or one that does not decode.
	wakeUnreadable
)

// wakeKeyRead is a read of wake-key: its state, and where it reads its value and revision.
type wakeKeyRead struct {
	state    wakeKeyState
	value    native.WakeKeyValue
	revision uint64
}

// keyRead is a leader read of one key: found with a value at its revision, or unreadable, listed
// with no message to read.
type keyRead struct {
	found, unreadable bool
	value             []byte
	revision          uint64
}

// zeroState is partition 0's tasks' state and every partition's repair report, under mu.
type zeroState struct {
	mu   sync.Mutex
	wake chan struct{}
	// unreadableSince is when partition 0 first found each identity record of envoy_fanout or
	// wake-key unreadable in its current hold, by key.
	unreadableSince map[string]time.Time
	// planted are the planted_key holds partition 0's judgement set, and plantedLogged the revision
	// each planted key was last logged at.
	planted       map[string]bool
	plantedLogged map[string]uint64
	// endsWoken is the identity of envoy_session_ends whose restore wake partition 0 stored.
	endsWoken string
	// flagPaid are the wake-keys whose first wake partition 0 stored, and marksPurged whether it
	// purged an unreadable marks-identity whose reconcile has not yet ended.
	flagPaid    map[[native.WakeKeyBytes]byte]bool
	marksPurged bool
	// repair is the partition's repair report.
	repair repairState
}

// repairState is a partition's repair report: the settle a reconcile under a new identity of
// envoy_session_marks handed it, waiting for its window's start (begin); the window of its
// marks-repair.<partition> key (window); the copies flagged restored under that repair, each with
// the version of the record it holds, as read at readAt; the marks identity marks-reconciled last
// named (seenMarks); and, for partition 0, when it reads the partitions' counts next.
type repairState struct {
	loaded    bool
	begin     *reconcileSettled
	window    *repairWindow
	flagged   map[string]uint64
	readAt    time.Time
	seenMarks string
	pollAt    time.Time
}

// repairWindow is the value of the partition's marks-repair.<partition> key at its revision.
type repairWindow struct {
	value    native.MarksRepairPartition
	revision uint64
}

// purgeAfter, restoredWindow and repairPoll are the configured times, each its default where zero.
func (l *marksLoop) purgeAfter() time.Duration {
	return cmp.Or(l.cfg.UnreadablePurgeAfter, DefaultUnreadablePurgeAfter)
}

func (l *marksLoop) restoredWindow() time.Duration {
	return cmp.Or(l.cfg.RestoredRecordWindow, topology.RestoredRecordWindow)
}

func (l *marksLoop) repairPoll() time.Duration {
	return cmp.Or(l.cfg.RepairReportPoll, topology.RepairReportPoll)
}

// atZeroStep runs MarksHooks.AtZeroStep before step.
func (l *marksLoop) atZeroStep(step string) {
	if hook := l.p.cfg.MarksHooks.AtZeroStep; hook != nil {
		hook(step)
	}
}

// readKey reads key's last message in stream at its leader on the partition's connection: a key
// with no message or whose last is its purge marker is not found, and one the leader lists and
// cannot read is unreadable.
func (l *marksLoop) readKey(ctx context.Context, stream, subject, key string) (keyRead, error) {
	msg, found, err := store.ReadLast(ctx, l.p.client, l.p.log, l.p.cfg.Unreadable, stream, subject, key)
	switch {
	case errors.Is(err, store.ErrKeyUnavailable):
		return keyRead{unreadable: true}, nil
	case err != nil:
		return keyRead{}, err
	case !found || nats.Header(msg.Header).Get(kvOperationHeader) != "":
		return keyRead{}, nil
	}
	return keyRead{found: true, value: msg.Data, revision: msg.Sequence}, nil
}

func (l *marksLoop) readFanoutKey(ctx context.Context, key string) (keyRead, error) {
	return l.readKey(ctx, fanoutStateStream, fanoutSubject(key), key)
}

func (l *marksLoop) readMarksKey(ctx context.Context, key string) (keyRead, error) {
	return l.readKey(ctx, marksKVStream, marksKeySubject(key), key)
}

// readWakeKey reads wake-key at envoy_fanout's leader.
func (l *marksLoop) readWakeKey(ctx context.Context) (wakeKeyRead, error) {
	k, err := l.readFanoutKey(ctx, native.WakeKeyKey)
	switch {
	case err != nil:
		return wakeKeyRead{}, err
	case k.unreadable:
		return wakeKeyRead{state: wakeUnreadable}, nil
	case !k.found:
		return wakeKeyRead{state: wakeAbsent}, nil
	}
	v, err := native.DecodeWakeKeyValue(k.value)
	if err != nil {
		return wakeKeyRead{state: wakeUnreadable, revision: k.revision}, nil
	}
	return wakeKeyRead{state: wakeReads, value: v, revision: k.revision}, nil
}

// objectNone reports whether the setting is none.
func (l *marksLoop) objectNone() bool {
	return l.cfg.MarksOnObject != nil && l.cfg.MarksOnObject.None()
}

// objectState reads the marks-on object; a configuration that names no reader is a failed read.
func (l *marksLoop) objectState(ctx context.Context) (marksobject.State, error) {
	if l.cfg.MarksOnObject == nil {
		return 0, marksobject.ErrNoSetting
	}
	return l.cfg.MarksOnObject.Read(ctx)
}

// ownWake reports whether w is a wake-key fan-out takes as its own: one that reads, under a setting
// that names the object.
func (l *marksLoop) ownWake(w wakeKeyRead) bool {
	return w.state == wakeReads && !l.objectNone()
}

// markFamily is whether fan-out takes envoy_fanout's mark-family keys as its own now.
func (l *marksLoop) markFamily(ctx context.Context) markFamily {
	w, err := l.readWakeKey(ctx)
	if err == nil && l.ownWake(w) {
		return familyOwn
	}
	return familyOf(l.objectState(ctx))
}

// familyOf is the family a marks-on read gives while wake-key does not read as fan-out's own.
func familyOf(state marksobject.State, err error) markFamily {
	switch {
	case err != nil:
		return familyUnknown
	case state == marksobject.Present:
		return familyOwn
	}
	return familyPlanted
}

// streamID is stream's identity at its leader, "" where the stream does not exist.
func (l *marksLoop) streamID(ctx context.Context, stream string) (string, error) {
	status, err := l.p.client.StreamStatus(ctx, stream, "")
	switch {
	case errors.Is(err, bus.ErrNoStream):
		return "", nil
	case err != nil:
		return "", err
	case status.ID == "":
		return "", fmt.Errorf("scan: %s carries no identity (%s)", stream, bus.StreamIDMetadataKey)
	}
	return status.ID, nil
}

// endDurable reports whether the partition's end durable on envoy_session_ends exists.
func (l *marksLoop) endDurable(ctx context.Context) (bool, error) {
	name := "envoy-fanout-" + native.EndsBucket + "-p" + listenerwire.PartitionToken(l.p.partition)
	_, err := l.p.js.Consumer(ctx, endsKVStream, name)
	switch {
	case errors.Is(err, jetstream.ErrConsumerNotFound), errors.Is(err, jetstream.ErrStreamNotFound):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, nil
}

// beforeBuckets reports whether the partition is in the branch before the buckets exist: a mark
// bucket or its end durable missing, wake-key absent and the marks-on object read absent.
func (l *marksLoop) beforeBuckets(ctx context.Context, w wakeKeyRead) bool {
	if w.state != wakeAbsent {
		return false
	}
	if state, err := l.objectState(ctx); err != nil || state == marksobject.Present {
		return false
	}
	missing, err := l.bucketsMissing(ctx)
	return err == nil && missing
}

// bucketsMissing reports whether either mark bucket or the partition's end durable is missing.
func (l *marksLoop) bucketsMissing(ctx context.Context) (bool, error) {
	for _, stream := range []string{marksKVStream, endsKVStream} {
		id, err := l.streamID(ctx, stream)
		if err != nil {
			return false, err
		}
		if id == "" {
			return true, nil
		}
	}
	durable, err := l.endDurable(ctx)
	return !durable, err
}

// markState is the gate's answer past the setting and the guard: On where wake-key reads as
// fan-out's own and the marks store opens; Off in the branch before the buckets exist; Held in every
// other case, where the mark state cannot be read: a failed marks-on read, a wake-key missing or
// unreadable, or a mark store missing while wake-key reads.
func (l *marksLoop) markState(ctx context.Context) GateAnswer {
	w, err := l.readWakeKey(ctx)
	if err != nil {
		return Held{}
	}
	if l.ownWake(w) {
		if _, err := l.markStore(ctx); err != nil {
			return Held{}
		}
		return On{}
	}
	if l.beforeBuckets(ctx, w) {
		return Off{Reason: offNoBuckets}
	}
	return Held{}
}

// restoreWake takes what a partition's reconcile under a new identity settled, before it records
// its gate. Partition 0 stores the restore wake the change owes, on each owner lane, once wake-key
// reads: a new envoy_session_marks owes the wake of its identity, and a new envoy_fanout alone only
// the one wake-key's first_wake_owed owes; with no wake-key and none to create no wake is owed, and
// an unreadable wake-key answers an error, so the reconcile records no gate until its purge. Every
// partition then begins its repair report for a new envoy_session_marks made while the marks-on
// object reads present, off the reconcile's goroutine.
func (p *Partition) restoreWake(ctx context.Context, s reconcileSettled) error {
	l := p.marks
	marksChanged := s.Changed == native.MarkHeldChangeMarks || s.Changed == native.MarkHeldChangeBoth
	if p.partition == 0 {
		w, err := l.ensureWakeKey(ctx)
		if err != nil {
			return err
		}
		if w.state == wakeUnreadable {
			return errors.New("scan: wake-key cannot be read, so the restore wake waits for its purge")
		}
		if l.ownWake(w) {
			if marksChanged && !l.flagStandsIn(s, w) {
				if err := l.storeRestoreWake(ctx, w.value.Key[:], native.MarksBucket, s.After.Marks); err != nil {
					return err
				}
			}
			if err := l.payFirstWake(ctx, w); err != nil {
				return err
			}
		}
	}
	if marksChanged && l.objectPresent(ctx) {
		z := &l.zero
		z.mu.Lock()
		settled := s
		z.repair.begin = &settled
		z.mu.Unlock()
		l.signalZero()
	}
	return nil
}

// flagStandsIn reports whether the restore wake wake-key's first_wake_owed owes stands in for that of
// a new envoy_session_marks: where no marks-identity was recorded, as at a first start or an empty
// start of envoy_fanout, which loses wake-key with it, so its create's first wake reaches every
// owner, unless partition 0 purged that record, whose path keeps wake-key and owes the wake.
func (l *marksLoop) flagStandsIn(s reconcileSettled, w wakeKeyRead) bool {
	z := &l.zero
	z.mu.Lock()
	defer z.mu.Unlock()
	return s.Before.Marks == "" && !z.marksPurged && (w.value.FirstWakeOwed || z.flagPaid[w.value.Key])
}

// objectPresent reports whether the marks-on object reads present: as a wake-key fan-out takes as
// its own shows, which it creates only then, or as a read finds it.
func (l *marksLoop) objectPresent(ctx context.Context) bool {
	if w, err := l.readWakeKey(ctx); err == nil && l.ownWake(w) {
		return true
	}
	state, err := l.objectState(ctx)
	return err == nil && state == marksobject.Present
}

// storeRestoreWake stores the restore wake of bucket's identity on each owner lane OwnerLanes names,
// keyed by key, ENVOY_NOTIFICATIONS' duplicate window merging a wake stored again. A lane accepts any
// publish of fan-out's, so the wake goes only while the owner key still holds the owner's revision:
// an owner deposed since it read what owed the wake stores none, its successor deciding afresh.
func (l *marksLoop) storeRestoreWake(ctx context.Context, key []byte, bucket, identity string) error {
	l.atZeroStep(stepRestoreWake)
	holder, err := l.readFanoutKey(ctx, store.OwnerKey(l.p.partition))
	switch {
	case err != nil:
		return err
	case !holder.found || holder.revision != l.p.owner.Revision():
		return fmt.Errorf("scan: partition %d's owner key moved past the owner's revision %d, so a deposed owner stores no restore wake", l.p.partition, l.p.owner.Revision())
	}
	for _, owner := range l.cfg.OwnerLanes {
		if _, err := StoreRestoreWake(ctx, l.p.js, key, owner, bucket, identity); err != nil {
			return err
		}
	}
	l.p.log.Info("partition 0 stored the restore wake", "bucket", bucket, "stream_id", identity, "owners", len(l.cfg.OwnerLanes))
	return nil
}

// StoreRestoreWake stores the restore wake of bucket's new identity on owner's lane in
// ENVOY_NOTIFICATIONS through js, a marks_restored message naming the bucket and its identity,
// under marks.RestoreWakeID keyed by key and no condition, so the duplicate window merges a wake
// stored again.
func StoreRestoreWake(ctx context.Context, js jetstream.JetStream, key []byte, owner, bucket, identity string) (*jetstream.PubAck, error) {
	data, err := native.EncodeLaneMessage(native.LaneMessage{MarksRestored: &native.MarksRestored{Bucket: bucket, StreamID: identity}})
	if err != nil {
		return nil, err
	}
	id := marks.RestoreWakeID(key, owner, bucket, identity)
	ack, err := js.PublishMsg(ctx, &nats.Msg{Subject: native.OwnerWakePrefix + owner, Header: nats.Header{native.HeaderNatsMsgID: []string{id}}, Data: data})
	if err != nil {
		return nil, fmt.Errorf("scan: store the restore wake of %s's identity %s on %s's lane: %w", bucket, identity, owner, err)
	}
	return ack, nil
}

// payFirstWake stores the restore wake w's first_wake_owed owes, of envoy_fanout's identity, and
// then clears the flag by compare-and-set at w's revision; a flag fan-out does not honour, under
// none, owes nothing.
func (l *marksLoop) payFirstWake(ctx context.Context, w wakeKeyRead) error {
	if !w.value.FirstWakeOwed || !l.ownWake(w) {
		return nil
	}
	fanout, err := l.streamID(ctx, fanoutStateStream)
	if err != nil {
		return err
	}
	if err := l.storeRestoreWake(ctx, w.value.Key[:], native.FanoutBucket, fanout); err != nil {
		return err
	}
	z := &l.zero
	z.mu.Lock()
	z.flagPaid[w.value.Key] = true
	z.mu.Unlock()
	l.atZeroStep(stepFlagClear)
	cleared := w.value
	cleared.FirstWakeOwed = false
	value, err := native.EncodeWakeKeyValue(cleared)
	if err != nil {
		return err
	}
	if _, err := l.p.owner.WriteOwnKey(ctx, native.WakeKeyKey, value, w.revision); err != nil {
		return fmt.Errorf("scan: clear wake-key's first_wake_owed: %w", err)
	}
	return nil
}

// ensureWakeKey reads wake-key and, where it is missing, creates it as section 6 allows: the
// marks-on object read present, and partition 0's setting on or any mark.* or markcopy.* listed.
// A refused create reads the stored key and answers it.
func (l *marksLoop) ensureWakeKey(ctx context.Context) (wakeKeyRead, error) {
	w, err := l.readWakeKey(ctx)
	if err != nil || w.state != wakeAbsent {
		return w, err
	}
	if state, err := l.objectState(ctx); err != nil || state != marksobject.Present {
		return w, nil
	}
	if !l.cfg.Setting {
		any, err := l.anyMark(ctx)
		if err != nil || !any {
			return w, err
		}
	}
	return l.createWakeKey(ctx)
}

// anyMark reports whether a listing across every partition finds a mark.* in
// envoy_session_marks or a markcopy.* in envoy_fanout.
func (l *marksLoop) anyMark(ctx context.Context) (bool, error) {
	records, err := l.listMarkRecords(ctx)
	switch {
	case errors.Is(err, bus.ErrNoStream):
	case err != nil:
		return false, err
	case len(records.Subjects) > 0:
		return true, nil
	}
	return l.lists(ctx, fanoutStateStream, fanoutSubject(native.MarkCopyKeyPrefix+">"))
}

// createWakeKey creates wake-key at expectation 0 with fresh random bytes and first_wake_owed set,
// and answers the key that stands after it: its own, or the stored key a refused create read.
func (l *marksLoop) createWakeKey(ctx context.Context) (wakeKeyRead, error) {
	v := native.WakeKeyValue{FirstWakeOwed: true}
	if _, err := rand.Read(v.Key[:]); err != nil {
		return wakeKeyRead{}, err
	}
	value, err := native.EncodeWakeKeyValue(v)
	if err != nil {
		return wakeKeyRead{}, err
	}
	l.atZeroStep(stepWakeKeyCreate)
	seq, err := l.p.owner.WriteOwnKey(ctx, native.WakeKeyKey, value, 0)
	if err != nil {
		if errors.Is(err, bus.ErrSubjectExists) {
			return l.readWakeKey(ctx)
		}
		return wakeKeyRead{}, fmt.Errorf("scan: create wake-key: %w", err)
	}
	l.p.log.Info("partition 0 created wake-key", "revision", seq)
	return wakeKeyRead{state: wakeReads, value: v, revision: seq}, nil
}

// startZero starts partition 0's tasks, on partition 0, and the partition's repair report, each
// beside the partition's steps until it halts, whatever the partition's setting.
func (l *marksLoop) startZero() {
	if !l.configured {
		return
	}
	z := &l.zero
	z.mu.Lock()
	z.wake = make(chan struct{}, 1)
	z.unreadableSince, z.planted, z.plantedLogged = map[string]time.Time{}, map[string]bool{}, map[string]uint64{}
	z.flagPaid = map[[native.WakeKeyBytes]byte]bool{}
	z.mu.Unlock()
	if l.p.partition == 0 {
		l.p.runs.Go(func() { l.runEvery(l.p.running, l.zeroStep) })
	}
	l.p.runs.Go(func() { l.runEvery(l.p.running, l.repairStep) })
}

// signalZero wakes partition 0's tasks and the repair report.
func (l *marksLoop) signalZero() {
	select {
	case l.zero.wake <- struct{}{}:
	default:
	}
}

// runEvery runs step until ctx ends, at least each zeroEvery of the partition's clock and of real
// time, and at once when signalZero wakes it.
func (l *marksLoop) runEvery(ctx context.Context, step func(context.Context)) {
	for ctx.Err() == nil {
		step(ctx)
		select {
		case <-ctx.Done():
		case <-l.zero.wake:
		case <-l.p.clock.After(zeroEvery):
		case <-time.After(zeroEvery):
		}
	}
}

// zeroRead is what one step of partition 0's tasks read: envoy_fanout's identity, wake-key, the
// marks-on object where wake-key does not read as fan-out's own, each mark store's identity, ""
// where it does not exist, whether envoy_session_marks' did not answer (marksUnread), and whether
// the end durable exists.
type zeroRead struct {
	fanout, marks, ends string
	marksUnread         bool
	durable             bool
	wake                wakeKeyRead
	object              marksobject.State
	objectErr           error
}

// family is the read's mark family.
func (r zeroRead) family(own bool) markFamily {
	if own {
		return familyOwn
	}
	return familyOf(r.object, r.objectErr)
}

// objectAbsent reports whether the read found the object absent, or the setting none.
func (r zeroRead) objectAbsent() bool {
	return r.objectErr == nil && (r.object == marksobject.Absent || r.object == marksobject.None)
}

// zeroObserve reads what a step of partition 0's tasks needs.
func (l *marksLoop) zeroObserve(ctx context.Context) (zeroRead, error) {
	var r zeroRead
	var err error
	if r.fanout, err = l.streamID(ctx, fanoutStateStream); err != nil {
		return r, err
	}
	if r.wake, err = l.readWakeKey(ctx); err != nil {
		return r, err
	}
	if !l.ownWake(r.wake) {
		r.object, r.objectErr = l.objectState(ctx)
	}
	if r.marks, err = l.streamID(ctx, marksKVStream); err != nil {
		r.marksUnread = true
		return r, err
	}
	if r.ends, err = l.streamID(ctx, endsKVStream); err != nil {
		return r, err
	}
	if r.ends != "" {
		if r.durable, err = l.endDurable(ctx); err != nil {
			return r, err
		}
	}
	return r, nil
}

// holdUnread is a step in which envoy_session_marks' status did not answer: while the marks-on
// object reads absent, the planted keys are judged from what does, so a listing of mark.* that does
// not answer shuts the gate where it holds it.
func (l *marksLoop) holdUnread(ctx context.Context, r zeroRead) {
	if !r.marksUnread || r.family(l.ownWake(r.wake)) != familyPlanted {
		return
	}
	j, err := l.judge(ctx, r, familyPlanted)
	if err != nil {
		return
	}
	l.notePlanted(j.planted)
	if j.holdGate {
		l.shutGate(ctx, r)
	}
}

// zeroStep is one step of partition 0's tasks.
func (l *marksLoop) zeroStep(ctx context.Context) {
	r, err := l.zeroObserve(ctx)
	if err != nil {
		if ctx.Err() == nil {
			l.p.log.Debug("partition 0's tasks could not read the mark stores; they read them again", "error", err)
		}
		l.holdUnread(ctx, r)
		return
	}
	own := l.ownWake(r.wake)
	family := r.family(own)
	if r.marks != "" {
		if err := l.createGeneration(ctx); err != nil {
			l.p.log.Warn("partition 0 could not create reconcile-gen; it tries again", "error", err)
			return
		}
	}
	missing := r.marks == "" || r.ends == "" || !r.durable
	if r.wake.state == wakeAbsent && r.objectAbsent() && missing {
		planted, err := l.plantedFanoutKeys(ctx, r)
		if err != nil {
			return
		}
		l.notePlanted(planted)
		l.settleBeforeBuckets(ctx, r)
		return
	}
	l.purgeUnreadable(ctx, r, family)
	j, err := l.judge(ctx, r, family)
	if err != nil {
		l.p.log.Debug("partition 0 could not judge the stack's mark keys; it reads them again", "error", err)
		return
	}
	l.notePlanted(j.planted)
	switch {
	case family == familyUnknown:
		return
	case j.holdGate:
		l.shutGate(ctx, r)
		return
	case j.undecided:
		return
	case !own && j.neverOn && missing:
		l.settleBeforeBuckets(ctx, r)
		return
	case !own && j.neverOn:
		l.settleNeverOn(ctx, r)
	}
	if !own {
		w, err := l.ensureWakeKey(ctx)
		if err != nil {
			l.p.log.Warn("partition 0 could not create wake-key; it tries again", "error", err)
			return
		}
		r.wake = w
		own = l.ownWake(w)
	}
	if own {
		if err := l.payFirstWake(ctx, r.wake); err != nil {
			l.p.log.Warn("partition 0 could not store wake-key's first wake; it stores it again", "error", err)
			return
		}
	} else if j.neverOn {
		return
	}
	l.reconcileStep(ctx, r)
	l.endsRule(ctx, r, own)
}

// judgement is partition 0's judgement of the stack's mark keys while wake-key does not read as
// fan-out's own: the planted keys it names, with their revisions, whether the stack is never-on,
// whether a setting of none or an absent object meets a stack that still has marks, which holds the
// partitions' gate, and whether the step can decide nothing and writes nothing.
type judgement struct {
	planted   map[string]uint64
	neverOn   bool
	holdGate  bool
	undecided bool
}

// judge judges the stack's mark keys. Once wake-key reads as fan-out's own every key is a real
// mark's. A failed marks-on read judges nothing and names the object. Otherwise, with the object
// absent, each mark-family key of envoy_fanout is planted, wake-key too, and mark.* holds the gate
// as plantedRecords says. The stack is never-on where no real mark.*, markcopy.* or held.* key is
// listed and no wake-key fan-out takes as its own stands; with the object present and
// envoy_session_marks missing that is undecided, since a held restore can bring marks back.
func (l *marksLoop) judge(ctx context.Context, r zeroRead, family markFamily) (judgement, error) {
	var j judgement
	switch family {
	case familyOwn:
		if l.ownWake(r.wake) {
			return j, nil
		}
	case familyUnknown:
		j.planted = map[string]uint64{objectHoldKey: 0}
		return j, nil
	}
	if family == familyPlanted {
		var err error
		if j.planted, err = l.plantedFanoutKeys(ctx, r); err != nil {
			return j, err
		}
		p, err := l.plantedRecords(ctx, r.wake)
		if err != nil {
			return j, err
		}
		maps.Copy(j.planted, p.records)
		j.holdGate, j.undecided = p.holdGate, p.unlisted
		if p.unlisted && p.holdGate {
			j.planted[recordsHoldKey] = 0
		}
		switch {
		case j.holdGate || j.undecided:
			return j, nil
		case r.marks == "":
			j.neverOn = true
			return j, nil
		}
		held, err := l.lists(ctx, marksKVStream, marksKeySubject(native.HeldKeyPrefix+">"))
		j.neverOn = !held
		return j, err
	}
	if r.wake.state != wakeAbsent {
		return j, nil
	}
	if r.marks == "" {
		copies, err := l.lists(ctx, fanoutStateStream, fanoutSubject(native.MarkCopyKeyPrefix+">"))
		j.undecided = !copies
		return j, err
	}
	found, err := l.markKeys(ctx)
	j.neverOn = !found
	return j, err
}

// plantedFanoutKeys are envoy_fanout's mark-family keys with their revisions, each planted while the
// object reads absent and no wake-key fan-out takes as its own stands: markcopy.*, markheld.*,
// answered.*, marks-repair.<partition>, marks-repair, and wake-key where one is listed.
func (l *marksLoop) plantedFanoutKeys(ctx context.Context, r zeroRead) (map[string]uint64, error) {
	planted := map[string]uint64{}
	if r.wake.state != wakeAbsent {
		planted[native.WakeKeyKey] = r.wake.revision
	}
	for _, prefix := range []string{native.MarkCopyKeyPrefix, native.MarkHeldKeyPrefix, native.AnsweredKeyPrefix, native.MarksRepairKeyPrefix} {
		listing, err := l.p.client.ListSubjects(ctx, fanoutStateStream, fanoutSubject(prefix+">"))
		if err != nil {
			return nil, err
		}
		for subject := range listing.Subjects {
			key := strings.TrimPrefix(subject, fanoutSubject(""))
			k, err := l.readFanoutKey(ctx, key)
			if err != nil {
				return nil, err
			}
			if k.found || k.unreadable {
				planted[key] = k.revision
			}
		}
	}
	k, err := l.readFanoutKey(ctx, native.MarksRepairKey)
	if err != nil {
		return nil, err
	}
	if k.found || k.unreadable {
		planted[native.MarksRepairKey] = k.revision
	}
	return planted, nil
}

// recordDecodes reports whether key of envoy_session_marks reads and decodes as a mark record, with
// its revision; a read that fails counts as one that decodes, so it never makes a real record
// planted.
func (l *marksLoop) recordDecodes(ctx context.Context, key string) (bool, uint64) {
	k, err := l.readMarksKey(ctx, key)
	if err != nil {
		return true, 0
	}
	if !k.found {
		return false, k.revision
	}
	_, err = native.DecodeMarkRecord(k.value)
	return err == nil, k.revision
}

// notePlanted sets the planted_key holds to planted, each key named once with its revision in a
// warn log line, and clears every hold of a key no longer planted.
func (l *marksLoop) notePlanted(planted map[string]uint64) {
	z := &l.zero
	z.mu.Lock()
	var set, cleared []string
	for key, rev := range planted {
		if !z.planted[key] {
			set = append(set, key)
		}
		if logged, ok := z.plantedLogged[key]; !ok || logged != rev {
			z.plantedLogged[key] = rev
			if key != objectHoldKey {
				l.p.log.Warn("partition 0 takes a mark key as planted and acts on none of it", "key", key, "revision", rev)
			}
		}
	}
	for key := range z.planted {
		if _, ok := planted[key]; !ok {
			cleared = append(cleared, key)
			delete(z.plantedLogged, key)
		}
	}
	z.planted = map[string]bool{}
	for key := range planted {
		z.planted[key] = true
	}
	z.mu.Unlock()
	for _, key := range set {
		l.reconcileHold(holdPlantedKey, key, true)
	}
	for _, key := range cleared {
		l.reconcileHold(holdPlantedKey, key, false)
	}
}

// generation is reconcile-gen as partition 0 reads it: its value, an absent key reading as
// generation 0 ended, and its revision, 0 where absent.
type generation struct {
	value    native.ReconcileGen
	revision uint64
}

// readGeneration reads reconcile-gen at envoy_session_marks' leader.
func (l *marksLoop) readGeneration(ctx context.Context) (generation, error) {
	k, err := l.readMarksKey(ctx, native.ReconcileGenKey)
	switch {
	case err != nil:
		return generation{}, err
	case k.unreadable:
		return generation{}, fmt.Errorf("scan: %s cannot be read", native.ReconcileGenKey)
	case !k.found:
		return generation{value: native.ReconcileGen{Ended: true}}, nil
	}
	g, err := native.DecodeReconcileGen(k.value)
	if err != nil {
		return generation{}, fmt.Errorf("scan: %s at %d: %w", native.ReconcileGenKey, k.revision, err)
	}
	return generation{value: g, revision: k.revision}, nil
}

// createGeneration creates reconcile-gen at generation 0 with ended true where it is absent.
func (l *marksLoop) createGeneration(ctx context.Context) error {
	g, err := l.readGeneration(ctx)
	if err != nil || g.revision != 0 {
		return err
	}
	err = l.putGeneration(ctx, native.ReconcileGen{Ended: true}, 0)
	if errors.Is(err, bus.ErrSubjectExists) {
		return nil
	}
	return err
}

// putGeneration puts reconcile-gen to value at its revision last, 0 to create it.
func (l *marksLoop) putGeneration(ctx context.Context, value native.ReconcileGen, last uint64) error {
	data, err := native.EncodeReconcileGen(value)
	if err != nil {
		return err
	}
	_, err = l.putMarksKey(ctx, native.ReconcileGenKey, data, last)
	return err
}

// putMarksKey writes value to key of envoy_session_marks on the replica's pinned connection,
// conditioned on its last sequence being last, a create (last 0) through bus.CreateIfAbsent's guard.
// It waits js's DefaultTimeout at most, as the owner's writes do, so a put whose answer is lost
// ends and the step reads the key again at its next pass, never later than the client's own wait.
func (l *marksLoop) putMarksKey(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	client := l.p.cfg.Pinned.Client()
	if client == nil {
		return 0, fmt.Errorf("scan: the replica's pinned connection is not dialled: %w", bus.ErrUnavailable)
	}
	ctx, cancel := context.WithTimeout(ctx, l.p.js.Options().DefaultTimeout)
	defer cancel()
	put := func(ctx context.Context, last uint64) (uint64, error) {
		return client.PublishIfLastSubjectSequence(ctx, marksKVStream, bus.SubjectWrite{Subject: marksKeySubject(key), Data: value}, "", last)
	}
	if last != 0 {
		return put(ctx, last)
	}
	api := bus.JetStreamAPI{Requests: client.Connection(), Unreadable: l.p.cfg.Unreadable}
	return bus.CreateIfAbsent(ctx, api, marksKVStream, marksKeySubject(key), zeroWriter, put)
}

// reconciledRead is marks-reconciled as partition 0 reads it: its value where it decodes, and its
// revision, 0 where absent; one that does not decode reads as not reconciled.
type reconciledRead struct {
	value    native.MarksReconciled
	decodes  bool
	revision uint64
}

func (l *marksLoop) readReconciled(ctx context.Context) (reconciledRead, error) {
	k, err := l.readFanoutKey(ctx, native.MarksReconciledKey)
	switch {
	case err != nil:
		return reconciledRead{}, err
	case k.unreadable:
		return reconciledRead{}, fmt.Errorf("scan: %s cannot be read", native.MarksReconciledKey)
	case !k.found:
		return reconciledRead{}, nil
	}
	m, err := native.DecodeMarksReconciled(k.value)
	return reconciledRead{value: m, decodes: err == nil, revision: k.revision}, nil
}

// writeReconciled writes marks-reconciled to want where it differs from what was read.
func (l *marksLoop) writeReconciled(ctx context.Context, read reconciledRead, want native.MarksReconciled) error {
	if read.decodes && read.value == want {
		return nil
	}
	data, err := native.EncodeMarksReconciled(want)
	if err != nil {
		return err
	}
	if _, err := l.p.owner.WriteOwnKey(ctx, native.MarksReconciledKey, data, read.revision); err != nil {
		return fmt.Errorf("scan: write %s: %w", native.MarksReconciledKey, err)
	}
	return nil
}

// writeIdentity writes the identity record key, of envoy_fanout or, inMarks, of
// envoy_session_marks, to name id where it does not.
func (l *marksLoop) writeIdentity(ctx context.Context, key string, inMarks bool, id string) error {
	read := l.readFanoutKey
	if inMarks {
		read = l.readMarksKey
	}
	k, err := read(ctx, key)
	switch {
	case err != nil:
		return err
	case k.unreadable:
		return fmt.Errorf("scan: %s cannot be read", key)
	case k.found:
		if rec, err := native.DecodeIdentityRecord(k.value); err == nil && rec.StreamID == id {
			return nil
		}
	}
	data, err := native.EncodeIdentityRecord(native.IdentityRecord{StreamID: id})
	if err != nil {
		return err
	}
	if inMarks {
		_, err = l.putMarksKey(ctx, key, data, k.revision)
	} else {
		_, err = l.p.owner.WriteOwnKey(ctx, key, data, k.revision)
	}
	if err != nil {
		return fmt.Errorf("scan: write %s: %w", key, err)
	}
	return nil
}

// writeFanoutIdentity writes fanout-identity in envoy_session_marks to name envoy_fanout's identity
// fanout and marks, the identity of envoy_session_marks it is written under, where it does not name
// both: a later restore of envoy_fanout rolls marks-identity back, and this record, in the store that
// was not restored, still shows envoy_session_marks unchanged.
func (l *marksLoop) writeFanoutIdentity(ctx context.Context, fanout, marks string) error {
	k, err := l.readMarksKey(ctx, native.FanoutIdentityKey)
	switch {
	case err != nil:
		return err
	case k.unreadable:
		return fmt.Errorf("scan: %s cannot be read", native.FanoutIdentityKey)
	}
	want := native.FanoutIdentityRecord{StreamID: fanout, MarksStreamID: marks}
	if k.found {
		if rec, err := native.DecodeFanoutIdentityRecord(k.value); err == nil && rec == want {
			return nil
		}
	}
	data, err := native.EncodeFanoutIdentityRecord(want)
	if err != nil {
		return err
	}
	if _, err := l.putMarksKey(ctx, native.FanoutIdentityKey, data, k.revision); err != nil {
		return fmt.Errorf("scan: write %s: %w", native.FanoutIdentityKey, err)
	}
	return nil
}

// settleBeforeBuckets is the branch before the buckets exist: reconcile-gen, where
// envoy_session_marks exists, ended, and marks-reconciled naming envoy_fanout's identity,
// envoy_session_marks' where it exists, and the generation reconcile-gen holds, 0 where absent.
func (l *marksLoop) settleBeforeBuckets(ctx context.Context, r zeroRead) {
	var gen uint64
	if r.marks != "" {
		g, err := l.endGeneration(ctx)
		if err != nil {
			l.p.log.Warn("partition 0 could not end reconcile-gen before the buckets exist; it tries again", "error", err)
			return
		}
		gen = g
	}
	read, err := l.readReconciled(ctx)
	if err == nil {
		err = l.writeReconciled(ctx, read, native.MarksReconciled{MarksStreamID: r.marks, FanoutStreamID: r.fanout, Generation: gen})
	}
	if err != nil {
		l.p.log.Warn("partition 0 could not write marks-reconciled before the buckets exist; it tries again", "error", err)
	}
}

// endGeneration answers the generation reconcile-gen holds, first putting the same generation with
// ended true where it holds ended false.
func (l *marksLoop) endGeneration(ctx context.Context) (uint64, error) {
	g, err := l.readGeneration(ctx)
	if err != nil {
		return 0, err
	}
	if !g.value.Ended {
		if err := l.putGeneration(ctx, native.ReconcileGen{Generation: g.value.Generation, Ended: true}, g.revision); err != nil {
			return 0, err
		}
	}
	return g.value.Generation, nil
}

// settleNeverOn is the never-on settle: no gate and no generation; reconcile-gen ended, the four
// identity records, and marks-reconciled naming both identities and the generation reconcile-gen
// holds, written without waiting for any owner key.
func (l *marksLoop) settleNeverOn(ctx context.Context, r zeroRead) {
	err := func() error {
		gen, err := l.endGeneration(ctx)
		if err != nil {
			return err
		}
		if err := l.writeIdentity(ctx, native.MarksIdentityKey, false, r.marks); err != nil {
			return err
		}
		if err := l.writeFanoutIdentity(ctx, r.fanout, r.marks); err != nil {
			return err
		}
		if err := l.writeEndsIdentities(ctx, r.ends); err != nil {
			return err
		}
		read, err := l.readReconciled(ctx)
		if err != nil {
			return err
		}
		return l.writeReconciled(ctx, read, native.MarksReconciled{MarksStreamID: r.marks, FanoutStreamID: r.fanout, Generation: gen})
	}()
	if err != nil {
		l.p.log.Warn("partition 0's never-on settle stopped; it settles again", "error", err)
	}
}

// writeEndsIdentities writes both ends-identity records to name ends, envoy_fanout's first.
func (l *marksLoop) writeEndsIdentities(ctx context.Context, ends string) error {
	inFanout, err := l.readFanoutKey(ctx, native.EndsIdentityKey)
	if err != nil {
		return err
	}
	inMarks, err := l.readMarksKey(ctx, native.EndsIdentityKey)
	if err != nil {
		return err
	}
	if a, ok := identityOf(inFanout); ok && a == ends {
		if b, ok := identityOf(inMarks); ok && b == ends {
			return nil
		}
	}
	l.atZeroStep(stepEndsIdentity)
	if err := l.writeIdentity(ctx, native.EndsIdentityKey, false, ends); err != nil {
		return err
	}
	return l.writeIdentity(ctx, native.EndsIdentityKey, true, ends)
}

// shutGate holds every partition's gate while a setting of none or an absent object meets a stack
// that still has marks: marks-reconciled names no marks identity, at the generation it names.
func (l *marksLoop) shutGate(ctx context.Context, r zeroRead) {
	read, err := l.readReconciled(ctx)
	if err == nil && read.decodes && read.value.MarksStreamID == "" {
		return
	}
	if err == nil {
		err = l.writeReconciled(ctx, read, native.MarksReconciled{FanoutStreamID: r.fanout, Generation: read.value.Generation})
	}
	if err != nil {
		l.p.log.Warn("partition 0 could not shut the gate on a stale setting; it tries again", "error", err)
	}
}

// reconcileStep is partition 0's part of a reconcile under a new identity: where marks-reconciled
// does not name both identities and the generation reconcile-gen holds, ended, partition 0 raises
// the generation, unless it finds its own reconcile under way, and once every owner key records a
// current gate it ends the generation and writes marks-identity, fanout-identity and then
// marks-reconciled naming both.
func (l *marksLoop) reconcileStep(ctx context.Context, r zeroRead) {
	err := func() error {
		g, err := l.readGeneration(ctx)
		if err != nil {
			return err
		}
		read, err := l.readReconciled(ctx)
		if err != nil {
			return err
		}
		m := read.value
		if read.decodes && m.MarksStreamID == r.marks && m.FanoutStreamID == r.fanout && m.Generation == g.value.Generation && g.value.Ended {
			return nil
		}
		under := read.decodes && m.MarksStreamID == "" && m.Generation == g.value.Generation
		if under {
			current, err := l.gatesCurrent(ctx, r, m.Generation)
			if err != nil {
				return err
			}
			if current {
				return l.endReconcile(ctx, r, g, read)
			}
			if !g.value.Ended {
				return nil
			}
		}
		return l.raiseGeneration(ctx, r.fanout, g, read)
	}()
	if err != nil {
		l.p.log.Warn("partition 0's part of the reconcile stopped; it tries again", "error", err)
	}
}

// raiseGeneration makes the generation's first two writes: reconcile-gen to the higher of its own
// generation and marks-reconciled's plus one with ended false, then marks-reconciled naming no
// marks identity and that generation.
func (l *marksLoop) raiseGeneration(ctx context.Context, fanout string, g generation, read reconciledRead) error {
	next := max(g.value.Generation, read.value.Generation) + 1
	if err := l.putGeneration(ctx, native.ReconcileGen{Generation: next}, g.revision); err != nil {
		return fmt.Errorf("scan: raise %s to %d: %w", native.ReconcileGenKey, next, err)
	}
	l.p.log.Info("partition 0 raised the reconcile's generation", "generation", next)
	return l.writeReconciled(ctx, read, native.MarksReconciled{FanoutStreamID: fanout, Generation: next})
}

// endReconcile records the reconcile once every gate is current: reconcile-gen ended, then
// marks-identity, fanout-identity and marks-reconciled naming both identities. Its step comes after
// every restore wake of the reconcile, which partition 0 stores before its own gate, so a crash
// before the identity records leaves the change visible and the wake is stored again.
func (l *marksLoop) endReconcile(ctx context.Context, r zeroRead, g generation, read reconciledRead) error {
	l.atZeroStep(stepMarksReconciled)
	if !g.value.Ended {
		if err := l.putGeneration(ctx, native.ReconcileGen{Generation: g.value.Generation, Ended: true}, g.revision); err != nil {
			return fmt.Errorf("scan: end generation %d: %w", g.value.Generation, err)
		}
	}
	if err := l.writeIdentity(ctx, native.MarksIdentityKey, false, r.marks); err != nil {
		return err
	}
	if err := l.writeFanoutIdentity(ctx, r.fanout, r.marks); err != nil {
		return err
	}
	if err := l.writeReconciled(ctx, read, native.MarksReconciled{MarksStreamID: r.marks, FanoutStreamID: r.fanout, Generation: g.value.Generation}); err != nil {
		return err
	}
	z := &l.zero
	z.mu.Lock()
	z.marksPurged = false
	z.mu.Unlock()
	return nil
}

// gatesCurrent reports whether every partition's owner key records a gate of generation gen and
// both current identities under the owner key's own term.
func (l *marksLoop) gatesCurrent(ctx context.Context, r zeroRead, gen uint64) (bool, error) {
	for partition := range l.p.cfg.Partitions {
		key := store.OwnerKey(partition)
		k, err := l.readFanoutKey(ctx, key)
		if err != nil {
			return false, err
		}
		if !k.found {
			return false, nil
		}
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](k.value)
		if err != nil {
			return false, nil
		}
		if !gateCurrent(owner, r.marks, r.fanout, gen) {
			return false, nil
		}
	}
	return true, nil
}

// gateCurrent reports whether owner's gate counts: its generation and identities current and its
// term the owner key's.
func gateCurrent(owner listenerwire.FanoutOwner, marksID, fanoutID string, gen uint64) bool {
	g := owner.Gate
	return g != nil && g.ReconcileGen == gen && g.MarksStreamID == marksID && g.FanoutStreamID == fanoutID && g.Term == owner.Term
}

// endsRule is the ends rule. A current identity of envoy_session_ends that differs from either
// ends-identity record is a change, and a missing record one only where the other is missing too or
// differs. Partition 0 stores the restore wake of that identity once wake-key reads as fan-out's own,
// as soon as a record changes or answers unreadable while the other does not show it unchanged; and
// once both records read, it purges every answered key of an earlier identity and then writes both
// records, envoy_fanout's first.
func (l *marksLoop) endsRule(ctx context.Context, r zeroRead, own bool) {
	if r.ends == "" {
		return
	}
	err := func() error {
		inFanout, err := l.readFanoutKey(ctx, native.EndsIdentityKey)
		if err != nil {
			return err
		}
		inMarks, err := l.readMarksKey(ctx, native.EndsIdentityKey)
		if err != nil {
			return err
		}
		fanoutID, fanoutReads := identityOf(inFanout)
		marksID, marksReads := identityOf(inMarks)
		same := func(id string, reads bool) bool { return reads && id == r.ends }
		missing := func(k keyRead) bool { return !k.found && !k.unreadable }
		changed := (fanoutReads && fanoutID != r.ends) || (marksReads && marksID != r.ends) ||
			(missing(inFanout) && (missing(inMarks) || (marksReads && marksID != r.ends))) ||
			(missing(inMarks) && (missing(inFanout) || (fanoutReads && fanoutID != r.ends)))
		unreadable := (!fanoutReads && !missing(inFanout) && !same(marksID, marksReads)) ||
			(!marksReads && !missing(inMarks) && !same(fanoutID, fanoutReads))
		if !changed && !unreadable {
			if missing(inFanout) || missing(inMarks) {
				// A missing record beside an equal one is no change: it is written again, with no
				// restore wake and no purge of answered keys.
				return l.writeEndsIdentities(ctx, r.ends)
			}
			return nil
		}
		if own {
			z := &l.zero
			z.mu.Lock()
			woken := z.endsWoken == r.ends
			z.mu.Unlock()
			if !woken {
				if err := l.storeRestoreWake(ctx, r.wake.value.Key[:], native.EndsBucket, r.ends); err != nil {
					return err
				}
				z.mu.Lock()
				z.endsWoken = r.ends
				z.mu.Unlock()
			}
		}
		if !changed || (!fanoutReads && !missing(inFanout)) || (!marksReads && !missing(inMarks)) {
			return nil
		}
		if err := l.purgeEarlierAnswered(ctx, r.ends); err != nil {
			return err
		}
		return l.writeEndsIdentities(ctx, r.ends)
	}()
	if err != nil {
		l.p.log.Warn("partition 0's ends rule stopped; it runs again", "error", err)
	}
}

// identityOf is the identity record k names, false where it is missing or cannot be read.
func identityOf(k keyRead) (string, bool) {
	if !k.found {
		return "", false
	}
	rec, err := native.DecodeIdentityRecord(k.value)
	if err != nil {
		return "", false
	}
	return rec.StreamID, true
}

// purgeEarlierAnswered purges every answered key of envoy_fanout, of every partition, whose
// ends_stream_id is an identity of envoy_session_ends other than ends.
func (l *marksLoop) purgeEarlierAnswered(ctx context.Context, ends string) error {
	listing, err := l.p.client.ListSubjects(ctx, fanoutStateStream, fanoutSubject(native.AnsweredKeyPrefix+">"))
	if err != nil {
		return err
	}
	for _, subject := range slices.Sorted(maps.Keys(listing.Subjects)) {
		key := strings.TrimPrefix(subject, fanoutSubject(""))
		k, err := l.readFanoutKey(ctx, key)
		if err != nil {
			return err
		}
		if !k.found {
			continue
		}
		a, err := native.DecodeEndAnswered(k.value)
		if err != nil || a.EndsStreamID == ends {
			continue
		}
		if _, err := l.p.owner.PurgeOwnKey(ctx, key, k.revision); err != nil {
			return fmt.Errorf("scan: purge %s of an earlier identity of envoy_session_ends: %w", key, err)
		}
	}
	return nil
}

// purgeUnreadable purges marks-identity and envoy_fanout's ends-identity, and wake-key under a
// setting that names the object, once each has been unreadable for UnreadablePurgeAfter, each held
// meanwhile in the reconcile's series; a purged marks-identity raises the generation at once, since
// the stream identities, and so marks-reconciled, stay the same. Under none, or while the marks-on
// read fails, an unreadable wake-key is kept, and nothing is removed.
func (l *marksLoop) purgeUnreadable(ctx context.Context, r zeroRead, family markFamily) {
	keepWake := l.objectNone() || family == familyUnknown
	now := l.p.clock.Now()
	for _, key := range []string{native.MarksIdentityKey, native.EndsIdentityKey, native.WakeKeyKey} {
		unreadable := r.wake.state == wakeUnreadable
		if key != native.WakeKeyKey {
			k, err := l.readFanoutKey(ctx, key)
			if err != nil {
				continue
			}
			_, reads := identityOf(k)
			unreadable = k.unreadable || (k.found && !reads)
		}
		z := &l.zero
		z.mu.Lock()
		since, held := z.unreadableSince[key]
		switch {
		case !unreadable:
			delete(z.unreadableSince, key)
		case !held:
			since = now
			z.unreadableSince[key] = now
		}
		z.mu.Unlock()
		if key != native.MarksIdentityKey {
			l.reconcileHold(holdReconcilePut, key, unreadable && !(key == native.WakeKeyKey && keepWake))
		}
		if !unreadable || now.Before(since.Add(l.purgeAfter())) || (key == native.WakeKeyKey && keepWake) {
			continue
		}
		if _, err := l.p.owner.PurgeUnreadableKey(ctx, key); err != nil {
			l.p.log.Warn("partition 0 could not purge an unreadable key; it purges it again", "key", key, "error", err)
			continue
		}
		l.p.log.Warn("partition 0 purged a key that stayed unreadable", "key", key, "since", since)
		z.mu.Lock()
		delete(z.unreadableSince, key)
		if key == native.MarksIdentityKey {
			z.marksPurged = true
		}
		z.mu.Unlock()
		l.reconcileHold(holdReconcilePut, key, false)
		if key == native.MarksIdentityKey {
			g, err := l.readGeneration(ctx)
			if err == nil {
				var read reconciledRead
				if read, err = l.readReconciled(ctx); err == nil {
					err = l.raiseGeneration(ctx, r.fanout, g, read)
				}
			}
			if err != nil {
				l.p.log.Warn("partition 0 could not raise the generation after a purge; its reconcile raises it", "error", err)
			}
		}
	}
}

// repairKey is the partition's marks-repair.<partition> key.
func (l *marksLoop) repairKey() string {
	return native.MarksRepairKeyPrefix + listenerwire.PartitionToken(l.p.partition)
}

// repairStep is one step of the partition's repair report: at its first step it takes the window its
// marks-repair.<partition> key holds; a settle handed it begins a window, kept where the key already
// names the repair, and so does a marks-reconciled that names a new marks identity with no settle
// handed, as partition 0's never-on settle writes it with no gate and no partition's reconcile; the
// window closes at window_start plus the restored-record window, with the copies still flagged
// restored as untouched; and from its own window's close partition 0 reads every partition's counts
// each RepairReportPoll until it writes marks-repair.
func (l *marksLoop) repairStep(ctx context.Context) {
	z := &l.zero
	z.mu.Lock()
	loaded := z.repair.loaded
	z.mu.Unlock()
	if !loaded {
		w, err := l.readRepairWindow(ctx)
		if err != nil {
			return
		}
		z.mu.Lock()
		z.repair.loaded, z.repair.window = true, w
		z.mu.Unlock()
	}
	l.noteSettledWithNoGate(ctx)
	z.mu.Lock()
	begin := z.repair.begin
	z.mu.Unlock()
	if begin != nil {
		if err := l.beginWindow(ctx, *begin); err != nil {
			if ctx.Err() == nil {
				l.p.log.Debug("the partition's repair window waits", "error", err)
			}
		} else {
			z.mu.Lock()
			if z.repair.begin == begin {
				z.repair.begin = nil
			}
			z.mu.Unlock()
		}
	}
	l.countFlagged(ctx, false)
	l.closeWindow(ctx)
	if l.p.partition == 0 {
		l.sumRepair(ctx)
	}
}

// noteSettledWithNoGate hands the repair report a settle where marks-reconciled names a marks
// identity other than the one the partition last read there while no window or settle of it stands:
// the never-on settle's, which gates no partition, so none reconciles and its settle completes when
// marks-reconciled names it. The first read only takes the identity it names.
func (l *marksLoop) noteSettledWithNoGate(ctx context.Context) {
	read, err := l.readReconciled(ctx)
	if err != nil || !read.decodes || read.value.MarksStreamID == "" {
		return
	}
	m := read.value
	z := &l.zero
	z.mu.Lock()
	seen := z.repair.seenMarks
	z.repair.seenMarks = m.MarksStreamID
	handed := z.repair.begin != nil && z.repair.begin.After.Marks == m.MarksStreamID
	named := z.repair.window != nil && z.repair.window.value.MarksStreamID == m.MarksStreamID
	z.mu.Unlock()
	if seen == "" || seen == m.MarksStreamID || handed || named || !l.objectPresent(ctx) {
		return
	}
	settled := reconcileSettled{
		Changed: native.MarkHeldChangeMarks, After: native.MarkIdentities{Marks: m.MarksStreamID, Fanout: m.FanoutStreamID},
		Generation: m.Generation, SettledAt: l.p.clock.Now(),
	}
	z.mu.Lock()
	if z.repair.begin == nil {
		z.repair.begin = &settled
	}
	z.mu.Unlock()
}

// readRepairWindow reads the partition's marks-repair.<partition>, nil where it holds none.
func (l *marksLoop) readRepairWindow(ctx context.Context) (*repairWindow, error) {
	k, err := l.readFanoutKey(ctx, l.repairKey())
	if err != nil || !k.found {
		return nil, err
	}
	v, err := native.DecodeMarksRepairPartition(k.value)
	if err != nil {
		return &repairWindow{revision: k.revision}, nil
	}
	return &repairWindow{value: v, revision: k.revision}, nil
}

// beginWindow begins the window of the repair s settled: where the partition's key already names
// that repair's identity, its stored window stands; otherwise its window_start is when the partition
// reads partition 0's gate recorded under the repair's identities, of whatever generation, which
// partition 0 records only after it stored the restore wake, where wake-key reads, and the settle's
// completion where it does not, so a repair that owes no restore wake waits for none.
func (l *marksLoop) beginWindow(ctx context.Context, s reconcileSettled) error {
	z := &l.zero
	z.mu.Lock()
	w := z.repair.window
	z.mu.Unlock()
	if w != nil && w.value.MarksStreamID == s.After.Marks {
		return nil
	}
	start := s.SettledAt
	wake, err := l.readWakeKey(ctx)
	if err != nil {
		return err
	}
	if l.ownWake(wake) {
		k, err := l.readFanoutKey(ctx, store.OwnerKey(0))
		if err != nil {
			return err
		}
		owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](k.value)
		if !k.found || err != nil || owner.Gate == nil || owner.Gate.MarksStreamID != s.After.Marks || owner.Gate.FanoutStreamID != s.After.Fanout || owner.Gate.Term != owner.Term {
			return errors.New("scan: partition 0 has not yet recorded its gate after the restore wake")
		}
		start = l.p.clock.Now()
	}
	value := native.MarksRepairPartition{MarksStreamID: s.After.Marks, WindowStart: start, Restored: s.Restored}
	var revision uint64
	if w != nil {
		revision = w.revision
	}
	data, err := native.EncodeMarksRepairPartition(value)
	if err != nil {
		return err
	}
	seq, err := l.p.owner.WriteOwnKey(ctx, l.repairKey(), data, revision)
	if err != nil {
		if fresh, rerr := l.readRepairWindow(ctx); rerr == nil {
			z.mu.Lock()
			z.repair.window = fresh
			z.mu.Unlock()
		}
		return fmt.Errorf("scan: write %s: %w", l.repairKey(), err)
	}
	z.mu.Lock()
	z.repair.window = &repairWindow{value: value, revision: seq}
	z.repair.flagged = nil
	z.mu.Unlock()
	return nil
}

// flaggedEvery is how often the partition reads its flagged copies again for the restored-untouched
// series; the window's close reads them at once.
const flaggedEvery = 5 * time.Second

// countFlagged takes the partition's copies flagged restored under its repair's identity: its own
// copies, listed once the window begins, and after that only those still flagged, read again each
// flaggedEvery, or at once where exact, since no write but the reconcile's flags a copy and any
// later write of a copy replaces the flag.
func (l *marksLoop) countFlagged(ctx context.Context, exact bool) {
	z := &l.zero
	z.mu.Lock()
	w, flagged, readAt := z.repair.window, z.repair.flagged, z.repair.readAt
	z.mu.Unlock()
	if w == nil || w.value.MarksStreamID == "" || (flagged != nil && len(flagged) == 0) {
		return
	}
	now := l.p.clock.Now()
	if flagged != nil && !exact && now.Before(readAt.Add(flaggedEvery)) {
		return
	}
	sids := slices.Collect(maps.Keys(flagged))
	if flagged == nil {
		listing, err := l.p.client.ListOwnKeys(ctx, fanoutStateStream, fanoutSubject(native.MarkCopyKeyPrefix+">"), l.p.owner.Revision())
		if err != nil {
			return
		}
		for subject := range listing.Subjects {
			if sid := strings.TrimPrefix(subject, fanoutSubject(native.MarkCopyKeyPrefix)); native.FanoutPartition(sid, l.p.cfg.Partitions) == l.p.partition {
				sids = append(sids, sid)
			}
		}
	}
	next := map[string]uint64{}
	for _, sid := range sids {
		k, err := l.readFanoutKey(ctx, native.MarkCopyKeyPrefix+sid)
		if err != nil {
			return
		}
		if !k.found {
			continue
		}
		c, err := native.DecodeMarkCopy(k.value)
		if err == nil && c.Record != nil && c.Record.Ended == nil && c.Restored == w.value.MarksStreamID {
			next[sid] = c.Record.Version
		}
	}
	z.mu.Lock()
	if z.repair.window == w {
		z.repair.flagged, z.repair.readAt = next, now
	}
	z.mu.Unlock()
}

// restoredFlagged is the partition's copies flagged restored as last read, each with the version
// of the record it holds.
func (l *marksLoop) restoredFlagged() map[string]uint64 {
	z := &l.zero
	z.mu.Lock()
	defer z.mu.Unlock()
	return maps.Clone(z.repair.flagged)
}

// untouchedLocked is the count of the partition's restored standing records no owner's mark or
// end has touched since the restore wake: each flagged copy whose session's view, where the
// partition holds one, still holds a standing record of the flagged version. A mark or an end that
// lands changes the view at once, before the next read of the copies. l.mu is held.
func (l *marksLoop) untouchedLocked(flagged map[string]uint64) int {
	n := 0
	for sid, version := range flagged {
		if v, ok := l.views[sid]; ok {
			if rec, standing := standingRecord(v); !standing || rec.Version != version {
				continue
			}
		}
		n++
	}
	return n
}

// closeWindow closes the partition's open window once window_start plus the restored-record window
// has passed: untouched, the copies still flagged, by compare-and-set at the key's revision.
func (l *marksLoop) closeWindow(ctx context.Context) {
	z := &l.zero
	z.mu.Lock()
	w := z.repair.window
	z.mu.Unlock()
	if w == nil || w.value.MarksStreamID == "" || w.value.Untouched != nil {
		return
	}
	if l.p.clock.Now().Before(w.value.WindowStart.Add(l.restoredWindow())) {
		return
	}
	l.countFlagged(ctx, true)
	z.mu.Lock()
	flagged, read := z.repair.flagged, z.repair.window == w && z.repair.flagged != nil
	z.mu.Unlock()
	if !read {
		return
	}
	value := w.value
	untouched := uint64(len(flagged))
	value.Untouched = &untouched
	data, err := native.EncodeMarksRepairPartition(value)
	if err != nil {
		return
	}
	seq, err := l.p.owner.WriteOwnKey(ctx, l.repairKey(), data, w.revision)
	if err != nil {
		l.p.log.Warn("the partition could not close its repair window; it closes it again", "error", err)
		return
	}
	z.mu.Lock()
	if z.repair.window == w {
		z.repair.window = &repairWindow{value: value, revision: seq}
		z.repair.flagged = flagged
		z.repair.pollAt = time.Time{}
	}
	z.mu.Unlock()
}

// sumRepair is partition 0's sum of the repair's counts: from its own window's close it reads every
// partition's marks-repair.<partition> once each RepairReportPoll, and once every key names the
// repair's identity with its window closed it writes marks-repair by compare-and-set, holding that
// identity, the sums of restored and untouched and closed_at, the time of that write.
func (l *marksLoop) sumRepair(ctx context.Context) {
	z := &l.zero
	z.mu.Lock()
	w, pollAt := z.repair.window, z.repair.pollAt
	z.mu.Unlock()
	now := l.p.clock.Now()
	if w == nil || w.value.Untouched == nil || now.Before(pollAt) {
		return
	}
	identity := w.value.MarksStreamID
	k, err := l.readFanoutKey(ctx, native.MarksRepairKey)
	if err != nil {
		return
	}
	if k.found {
		if m, err := native.DecodeMarksRepair(k.value); err == nil && m.MarksStreamID == identity {
			return
		}
	}
	z.mu.Lock()
	z.repair.pollAt = now.Add(l.repairPoll())
	z.mu.Unlock()
	var restored, untouched uint64
	for partition := range l.p.cfg.Partitions {
		pk, err := l.readFanoutKey(ctx, native.MarksRepairKeyPrefix+listenerwire.PartitionToken(partition))
		if err != nil || !pk.found {
			return
		}
		v, err := native.DecodeMarksRepairPartition(pk.value)
		if err != nil || v.MarksStreamID != identity || v.Untouched == nil {
			return
		}
		restored += v.Restored
		untouched += *v.Untouched
	}
	data, err := native.EncodeMarksRepair(native.MarksRepair{MarksStreamID: identity, Restored: restored, Untouched: untouched, ClosedAt: l.p.clock.Now()})
	if err != nil {
		return
	}
	if _, err := l.p.owner.WriteOwnKey(ctx, native.MarksRepairKey, data, k.revision); err != nil {
		l.p.log.Warn("partition 0 could not write marks-repair; it reads the counts again", "error", err)
		z.mu.Lock()
		z.repair.pollAt = time.Time{}
		z.mu.Unlock()
	}
}

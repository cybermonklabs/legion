package store

// A write through a bucket handle given its caller's context (bus.KeyValue.CreateWithin,
// UpdateWithin, PutWithin, DeleteWithin, and so DeleteAt's and DeleteAtRead's deletes) goes through
// the handle's jetstream handle, not its legacy one, and every write of the registries takes that
// route. So a test that injects a fault into a write injects it into both: each legacy wrapper
// below that holds a write fault has a jetstream twin holding the same fault over the wrapper's own
// state, and every handle a test builds over such a wrapper takes the twin as its jetstream handle
// (withTwin, useKV and swapRoleBucketHandle, through watchHandleFor).

import (
	"context"
	"errors"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// withTwin is a handle over kv, a test's legacy wrapper, and base's jetstream handle and streams,
// that handle wrapped in kv's jetstream twin when kv has one (watchHandleFor).
func withTwin(kv natsgo.KeyValue, base bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv, watchHandleFor(kv, base.WatchHandle()), base.Streams())
}

// watchingKV is a legacy wrapper whose write faults have a jetstream twin: watching wraps the
// bucket's jetstream handle in it.
type watchingKV interface {
	watching(inner jetstream.KeyValue) jetstream.KeyValue
}

// watchingTwin is a wrapper of another package with a jetstream twin, testnats.RacedKeyValue and
// kvchunktest's HeadFailing and ChunkFailing among them: its method is exported, since an
// unexported one is no method of another package's type.
type watchingTwin interface {
	Watching(inner jetstream.KeyValue) jetstream.KeyValue
}

// twinned is the jetstream handle watchHandleFor installs beside a wrapper with a twin: the twin,
// over own, the jetstream handle it was installed over.
type twinned struct {
	jetstream.KeyValue
	own jetstream.KeyValue
}

// watchHandleFor is the jetstream handle to install beside kv in place of inner, the one installed
// now: kv's twin over inner when kv has one, and inner otherwise. A twin an earlier swap installed
// is taken off first (twinned), since kv replaces that swap's wrapper: a test that puts another
// wrapper over the bucket's own legacy handle, or that handle back, would otherwise keep the
// earlier wrapper's fault on the jetstream handle.
func watchHandleFor(kv natsgo.KeyValue, inner jetstream.KeyValue) jetstream.KeyValue {
	if earlier, ok := inner.(twinned); ok {
		inner = earlier.own
	}
	switch twin := kv.(type) {
	case watchingKV:
		return twinned{KeyValue: twin.watching(inner), own: inner}
	case watchingTwin:
		return twinned{KeyValue: twin.Watching(inner), own: inner}
	}
	return inner
}

func (kv *racingInterestWrite) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racingInterestWriteJS{KeyValue: inner, kv: kv}
}

type racingInterestWriteJS struct {
	jetstream.KeyValue
	kv *racingInterestWrite
}

func (j *racingInterestWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.racing()
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (j *racingInterestWriteJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	j.kv.racing()
	return j.KeyValue.Put(ctx, key, value)
}

func (j *racingInterestWriteJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	j.kv.racing()
	return j.KeyValue.Create(ctx, key, value, opts...)
}

func (kv *racingUpdateKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racingUpdateJS{KeyValue: inner, kv: kv}
}

type racingUpdateJS struct {
	jetstream.KeyValue
	kv *racingUpdateKeyValue
}

func (j *racingUpdateJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	kv := j.kv
	if kv.hooking {
		return j.KeyValue.Update(ctx, key, value, revision)
	}
	kv.updates++
	if kv.updates == 1 {
		kv.hooking = true
		kv.beforeFirstUpdate()
		kv.hooking = false
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *putBeforeDeleteKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &putBeforeDeleteJS{KeyValue: inner, kv: kv}
}

type putBeforeDeleteJS struct {
	jetstream.KeyValue
	kv *putBeforeDeleteKeyValue
}

func (j *putBeforeDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.kv.deletes++
	if j.kv.deletes == 1 {
		j.kv.beforeDelete()
	}
	return j.KeyValue.Delete(ctx, key, opts...)
}

func (kv *failingKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &failingJS{KeyValue: inner, kv: kv}
}

type failingJS struct {
	jetstream.KeyValue
	kv *failingKeyValue
}

func (j *failingJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	j.kv.puts++
	if j.kv.failPutAt == j.kv.puts {
		return 0, j.kv.err
	}
	return j.KeyValue.Put(ctx, key, value)
}

func (j *failingJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.updates++
	if j.kv.failUpdateAt == j.kv.updates {
		return 0, j.kv.err
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *afterRoleWriteKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &afterRoleWriteJS{KeyValue: inner, kv: kv}
}

type afterRoleWriteJS struct {
	jetstream.KeyValue
	kv *afterRoleWriteKeyValue
}

func (j *afterRoleWriteJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	revision, err := j.KeyValue.Put(ctx, key, value)
	if err == nil && j.kv.after != nil {
		j.kv.after()
	}
	return revision, err
}

func (j *afterRoleWriteJS) Update(ctx context.Context, key string, value []byte, last uint64) (uint64, error) {
	revision, err := j.KeyValue.Update(ctx, key, value, last)
	if err == nil && j.kv.after != nil {
		j.kv.after()
	}
	return revision, err
}

func (kv *racingWriteOverNoEntry) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racingWriteOverNoEntryJS{KeyValue: inner, kv: kv}
}

// racingWriteOverNoEntryJS is racingWriteOverNoEntry's jetstream twin: its writes over no entry
// count with the wrapper's, and the first runs beforeFirstWrite and is answered the refusal the
// jetstream handle answers such a write, jetstream.ErrKeyExists, which bus.KeyValue reads as
// nats.ErrKeyExists.
type racingWriteOverNoEntryJS struct {
	jetstream.KeyValue
	kv *racingWriteOverNoEntry
}

func (j *racingWriteOverNoEntryJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if revision == 0 && j.kv.racing() {
		return 0, jetstream.ErrKeyExists
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *racingDeleteKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racingDeleteJS{KeyValue: inner, kv: kv}
}

type racingDeleteJS struct {
	jetstream.KeyValue
	kv *racingDeleteKeyValue
}

func (j *racingDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.kv.deletes++
	if j.kv.deletes == 1 {
		j.kv.beforeFirstDelete()
		return j.kv.err
	}
	return j.KeyValue.Delete(ctx, key, opts...)
}

func (kv *interleavingWriteKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &interleavingWriteJS{KeyValue: inner, kv: kv}
}

// interleavingWriteJS is interleavingWriteKeyValue's jetstream twin: the writes that land through
// it count with the wrapper's, and the first runs afterFirstWrite.
type interleavingWriteJS struct {
	jetstream.KeyValue
	kv *interleavingWriteKeyValue
}

func (j *interleavingWriteJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return j.kv.wrote(j.KeyValue.Put(ctx, key, value))
}

func (j *interleavingWriteJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.kv.wrote(j.KeyValue.Create(ctx, key, value, opts...))
}

func (j *interleavingWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.kv.wrote(j.KeyValue.Update(ctx, key, value, revision))
}

func (kv *endedContextRoleKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &endedContextRoleJS{KeyValue: inner, kv: kv}
}

type endedContextRoleJS struct {
	jetstream.KeyValue
	kv *endedContextRoleKeyValue
}

func (j *endedContextRoleJS) Delete(context.Context, string, ...jetstream.KVDeleteOpt) error {
	j.kv.mu.Lock()
	j.kv.deletes++
	j.kv.mu.Unlock()
	j.kv.end()
	return errors.New("nats: no responders available for request")
}

func (kv *blockedDeleteRoleKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &blockedDeleteRoleJS{KeyValue: inner, kv: kv}
}

type blockedDeleteRoleJS struct {
	jetstream.KeyValue
	kv *blockedDeleteRoleKeyValue
}

func (j *blockedDeleteRoleJS) Delete(context.Context, string, ...jetstream.KVDeleteOpt) error {
	j.kv.mu.Lock()
	j.kv.deletes++
	j.kv.mu.Unlock()
	j.kv.first.Do(func() { close(j.kv.sent) })
	<-j.kv.release
	return errors.New("nats: no responders available for request")
}

func (kv *refusedGetRoleKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &refusedGetRoleJS{KeyValue: inner, kv: kv}
}

type refusedGetRoleJS struct {
	jetstream.KeyValue
	kv *refusedGetRoleKeyValue
}

func (j *refusedGetRoleJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.kv.mu.Lock()
	j.kv.deletes++
	j.kv.mu.Unlock()
	return j.KeyValue.Delete(ctx, key, opts...)
}

func (kv *racingEachDeleteKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racingEachDeleteJS{KeyValue: inner, kv: kv}
}

type racingEachDeleteJS struct {
	jetstream.KeyValue
	kv *racingEachDeleteKeyValue
}

func (j *racingEachDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.kv.deletes++
	if j.kv.deletes <= j.kv.racedDeletes {
		j.kv.beforeDelete()
	}
	return j.KeyValue.Delete(ctx, key, opts...)
}

func (kv *racingEachUpdateKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racingEachUpdateJS{KeyValue: inner, kv: kv}
}

type racingEachUpdateJS struct {
	jetstream.KeyValue
	kv *racingEachUpdateKeyValue
}

func (j *racingEachUpdateJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	kv := j.kv
	if !kv.racing && kv.races < kv.racedUpdates {
		kv.races++
		kv.racing = true
		kv.beforeUpdate()
		kv.racing = false
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *afterGetKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &afterGetJS{KeyValue: inner, kv: kv}
}

type afterGetJS struct {
	jetstream.KeyValue
	kv *afterGetKeyValue
}

func (j *afterGetJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if j.kv.update != nil {
		return j.kv.update(key, value, revision)
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *unstoredWinKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &unstoredWinJS{KeyValue: inner, kv: kv}
}

// unstoredWinJS is unstoredWinKeyValue's jetstream twin: its updates land the other claim first
// and arm the stale read after a failed write, as the wrapper's do (unstoredWinKeyValue.writing).
type unstoredWinJS struct {
	jetstream.KeyValue
	kv *unstoredWinKeyValue
}

func (j *unstoredWinJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.kv.writing(func() (uint64, error) { return j.KeyValue.Update(ctx, key, value, revision) })
}

func (kv *sweepRoleKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &sweepRoleJS{KeyValue: inner, kv: kv}
}

// sweepRoleJS is sweepRoleKeyValue's jetstream twin: its deletes count with the wrapper's, run its
// hook and take its failures (sweepRoleKeyValue.deleting), so a deregistration's deletes count
// whichever handle sends them.
type sweepRoleJS struct {
	jetstream.KeyValue
	kv *sweepRoleKeyValue
}

func (j *sweepRoleJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if err := j.kv.deleting(key); err != nil {
		return err
	}
	return j.KeyValue.Delete(ctx, key, opts...)
}

func (kv *countedKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &countedJS{KeyValue: inner, kv: kv}
}

type countedJS struct {
	jetstream.KeyValue
	kv *countedKeyValue
}

func (j *countedJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if j.kv.failUpdates.Load() {
		return 0, errClaimWriteFailed
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *beforeDeleteKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &beforeDeleteJS{KeyValue: inner, kv: kv}
}

// beforeDeleteJS is beforeDeleteKeyValue's jetstream twin: before runs once, ahead of the first
// delete through either handle.
type beforeDeleteJS struct {
	jetstream.KeyValue
	kv *beforeDeleteKeyValue
}

func (j *beforeDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if before := j.kv.before; before != nil {
		j.kv.before = nil
		before()
	}
	return j.KeyValue.Delete(ctx, key, opts...)
}

func (kv *conflictingInterestKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &conflictingInterestJS{KeyValue: inner, kv: kv}
}

// conflictingInterestJS is conflictingInterestKV's jetstream twin: before each create or update
// the other writer writes the key through the legacy handle, and the write counts with the
// wrapper's.
type conflictingInterestJS struct {
	jetstream.KeyValue
	kv *conflictingInterestKV
}

func (j *conflictingInterestJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	j.kv.writes++
	j.kv.race(key)
	return j.KeyValue.Create(ctx, key, value, opts...)
}

func (j *conflictingInterestJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.writes++
	j.kv.race(key)
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *countedUpdates) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &countedUpdatesJS{KeyValue: inner, kv: kv}
}

// countedUpdatesJS is countedUpdates' jetstream twin: each update records the revision it is
// fenced on with the wrapper's.
type countedUpdatesJS struct {
	jetstream.KeyValue
	kv *countedUpdates
}

func (j *countedUpdatesJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.mu.Lock()
	j.kv.last = append(j.kv.last, revision)
	j.kv.mu.Unlock()
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv deleteFailingKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return deleteFailingJS{KeyValue: inner, kv: kv}
}

// deleteFailingJS is deleteFailingKeyValue's jetstream twin: a delete of the wrapper's key times
// out.
type deleteFailingJS struct {
	jetstream.KeyValue
	kv deleteFailingKeyValue
}

func (j deleteFailingJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if key == j.kv.key {
		return natsgo.ErrTimeout
	}
	return j.KeyValue.Delete(ctx, key, opts...)
}

func (kv headRefusingKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return headRefusingJS{KeyValue: inner, kv: kv}
}

// headRefusingJS is headRefusingKeyValue's jetstream twin: a create or update of the wrapper's key
// is refused with errStorageRefused.
type headRefusingJS struct {
	jetstream.KeyValue
	kv headRefusingKeyValue
}

func (j headRefusingJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	if key == j.kv.key {
		return 0, errStorageRefused
	}
	return j.KeyValue.Create(ctx, key, value, opts...)
}

func (j headRefusingJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key == j.kv.key {
		return 0, errStorageRefused
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *racingHeadKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &racingHeadJS{KeyValue: inner, kv: kv}
}

// racingHeadJS is racingHeadKeyValue's jetstream twin: race runs once, just before the first
// compare-and-swap of the wrapper's key through either handle.
type racingHeadJS struct {
	jetstream.KeyValue
	kv *racingHeadKeyValue
}

func (j *racingHeadJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key == j.kv.key && !j.kv.raced {
		j.kv.raced = true
		j.kv.race()
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv stopRefusingKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return stopRefusingJS{KeyValue: inner, kv: kv}
}

// stopRefusingJS is stopRefusingKeyValue's jetstream twin: an update of the wrapper's key is
// refused with bus.ErrTooLarge.
type stopRefusingJS struct {
	jetstream.KeyValue
	kv stopRefusingKeyValue
}

func (j stopRefusingJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if key == j.kv.key {
		return 0, bus.ErrTooLarge
	}
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *writingAfterDeleteKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &writingAfterDeleteJS{KeyValue: inner, kv: kv}
}

// writingAfterDeleteJS is writingAfterDeleteKeyValue's jetstream twin: once a delete of the
// wrapper's key through either handle has landed, after runs, once.
type writingAfterDeleteJS struct {
	jetstream.KeyValue
	kv *writingAfterDeleteKeyValue
}

func (j *writingAfterDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	err := j.KeyValue.Delete(ctx, key, opts...)
	if err == nil && key == j.kv.key && j.kv.after != nil {
		j.kv.after()
		j.kv.after = nil
	}
	return err
}

func (kv *lateKeyWrite) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &lateKeyWriteJS{KeyValue: inner, kv: kv}
}

// lateKeyWriteJS is lateKeyWrite's jetstream twin: late runs once, before the first write of the
// wrapper's key through either handle reaches the bucket. A write through the jetstream handle is
// sent under its caller's context (bus.KeyValue.UpdateWithin), so a write its caller gave up on
// before nats.go sent it is never sent: a write that lands late is one already on the wire when its
// caller gave up. So the first write of the key, the one late overtakes, is sent under a context
// its caller's end does not end (context.WithoutCancel), as a write on the wire goes on.
type lateKeyWriteJS struct {
	jetstream.KeyValue
	kv *lateKeyWrite
}

func (j *lateKeyWriteJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return j.KeyValue.Put(j.sent(ctx, key), key, value)
}

func (j *lateKeyWriteJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.KeyValue.Create(j.sent(ctx, key), key, value, opts...)
}

func (j *lateKeyWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.KeyValue.Update(j.sent(ctx, key), key, value, revision)
}

// sent runs the wrapper's hook for a write of key (lateKeyWrite.before) and answers the context to
// send that write under: ctx, but for the first write of the wrapper's key, which is on the wire
// while late runs, and so goes on when its caller's context ends.
func (j *lateKeyWriteJS) sent(ctx context.Context, key string) context.Context {
	overtaken := key == j.kv.key && j.kv.writes == 0
	j.kv.before(key)
	if overtaken {
		return context.WithoutCancel(ctx)
	}
	return ctx
}

func (kv *returnedKeyWrite) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &returnedKeyWriteJS{lateKeyWriteJS: &lateKeyWriteJS{KeyValue: inner, kv: kv.lateKeyWrite}, returned: kv}
}

// returnedKeyWriteJS is returnedKeyWrite's jetstream twin: lateKeyWrite's twin that also closes
// returned once the first write of the wrapper's key through either handle has come back from the
// bucket. Without it, returnedKeyWrite would take lateKeyWrite's watching, which closes nothing.
type returnedKeyWriteJS struct {
	*lateKeyWriteJS
	returned *returnedKeyWrite
}

func (j *returnedKeyWriteJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	defer j.returned.back(key)
	return j.lateKeyWriteJS.Put(ctx, key, value)
}

func (j *returnedKeyWriteJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	defer j.returned.back(key)
	return j.lateKeyWriteJS.Create(ctx, key, value, opts...)
}

func (j *returnedKeyWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	defer j.returned.back(key)
	return j.lateKeyWriteJS.Update(ctx, key, value, revision)
}

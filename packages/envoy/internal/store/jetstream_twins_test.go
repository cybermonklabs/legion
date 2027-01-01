package store

import (
	"context"
	"errors"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func withTwin(kv natsgo.KeyValue, base bus.KeyValue) bus.KeyValue {
	return bus.NewKeyValue(kv, watchHandleFor(kv, base.WatchHandle()), base.Streams())
}

type watchingKV interface {
	watching(inner jetstream.KeyValue) jetstream.KeyValue
}

type watchingTwin interface {
	Watching(inner jetstream.KeyValue) jetstream.KeyValue
}

type twinned struct {
	jetstream.KeyValue
	own jetstream.KeyValue
}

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

func (kv *unansweredRowWrite) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &unansweredRowWriteJS{KeyValue: inner, kv: kv}
}

type unansweredRowWriteJS struct {
	jetstream.KeyValue
	kv *unansweredRowWrite
}

func (j *unansweredRowWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if j.kv.holds(key, value, revision) {
		return 0, j.kv.answer
	}
	return j.KeyValue.Update(ctx, key, value, revision)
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

package session

// A write through a bucket handle given its caller's context (bus.KeyValue.CreateWithin,
// UpdateWithin, PutWithin, DeleteWithin, and so DeleteAt's and DeleteAtRead's deletes) goes through
// the handle's jetstream handle, not its legacy one, and every write a caller can give up on takes
// that route. So a test that injects a fault into a write injects it into both: each legacy
// wrapper below that holds a write fault has a jetstream twin that holds the same fault over the
// wrapper's own state, and each helper that installs the wrapper (wrappedHandle, useKnownKV)
// installs the twin as the handle's jetstream handle (watchHandleFor).

import (
	"context"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus/bustest"
)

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

func (kv *delayingKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &delayingJS{KeyValue: inner, kv: kv}
}

// delayingJS is delayingKV's jetstream twin: a write of a key it was asked to delay passes its
// gate once the write has answered, a Put and the Create and Update an entry write sends alike.
type delayingJS struct {
	jetstream.KeyValue
	kv *delayingKV
}

func (j *delayingJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	revision, err := j.KeyValue.Put(ctx, key, value)
	return j.kv.wrote(key, revision, err)
}

func (j *delayingJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	revision, err := j.KeyValue.Create(ctx, key, value, opts...)
	return j.kv.wrote(key, revision, err)
}

func (j *delayingJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	written, err := j.KeyValue.Update(ctx, key, value, revision)
	return j.kv.wrote(key, written, err)
}

func (kv *interleavingSessionWriteKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &interleavingSessionWriteJS{KeyValue: inner, kv: kv}
}

// interleavingSessionWriteJS is interleavingSessionWriteKeyValue's jetstream twin: the writes that
// land through it count with the wrapper's, and the first runs afterFirstWrite.
type interleavingSessionWriteJS struct {
	jetstream.KeyValue
	kv *interleavingSessionWriteKeyValue
}

func (j *interleavingSessionWriteJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return j.kv.wrote(j.KeyValue.Put(ctx, key, value))
}

func (j *interleavingSessionWriteJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.kv.wrote(j.KeyValue.Create(ctx, key, value, opts...))
}

func (j *interleavingSessionWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.kv.wrote(j.KeyValue.Update(ctx, key, value, revision))
}

func (kv losingUpdateKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return losingUpdateJS{KeyValue: inner, kv: kv}
}

// losingUpdateJS is losingUpdateKV's jetstream twin: every conditional update loses, counted
// with the wrapper's.
type losingUpdateJS struct {
	jetstream.KeyValue
	kv losingUpdateKV
}

func (j losingUpdateJS) Update(_ context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.kv.Update(key, value, revision)
}

func (kv advancingLossKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return advancingLossJS{KeyValue: inner, kv: kv}
}

// advancingLossJS is advancingLossKV's jetstream twin: every conditional update moves the clock on
// and loses, counted with the wrapper's.
type advancingLossJS struct {
	jetstream.KeyValue
	kv advancingLossKV
}

func (j advancingLossJS) Update(_ context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.kv.Update(key, value, revision)
}

func (kv *faultyDeleteKeyValue) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &faultyDeleteJS{KeyValue: inner, kv: kv}
}

// faultyDeleteJS is faultyDeleteKeyValue's jetstream twin: its deletes count with the wrapper's
// and take the fault armed on it.
type faultyDeleteJS struct {
	jetstream.KeyValue
	kv *faultyDeleteKeyValue
}

func (j *faultyDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if err := j.kv.faulted(); err != nil {
		return err
	}
	return j.KeyValue.Delete(ctx, key, opts...)
}

func (kv *deliveringDeleteKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &deliveringDeleteJS{KeyValue: inner, kv: kv}
}

// deliveringDeleteJS is deliveringDeleteKV's jetstream twin: once its delete of the wrapper's key
// has stored the marker, it hands that marker to the registry's copy and sends it on delivered
// (deliveringDeleteKV.deliver), and only then answers.
type deliveringDeleteJS struct {
	jetstream.KeyValue
	kv *deliveringDeleteKV
}

func (j *deliveringDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	if err := j.KeyValue.Delete(ctx, key, opts...); err != nil || key != j.kv.key {
		return err
	}
	j.kv.deliver(key)
	return nil
}

func (kv *raceOnFirstUpdate) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &raceOnFirstUpdateJS{KeyValue: inner, kv: kv}
}

// raceOnFirstUpdateJS is raceOnFirstUpdate's jetstream twin: its updates count with the
// wrapper's, and before runs ahead of the first.
type raceOnFirstUpdateJS struct {
	jetstream.KeyValue
	kv *raceOnFirstUpdate
}

func (j *raceOnFirstUpdateJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.beforeUpdate()
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *touchWriteKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &touchWriteJS{KeyValue: inner, kv: kv}
}

// touchWriteJS is touchWriteKV's jetstream twin: its updates count, run before and are measured
// for overlap with the wrapper's (touchWriteKV.update).
type touchWriteJS struct {
	jetstream.KeyValue
	kv *touchWriteKV
}

func (j *touchWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.kv.update(key, func() (uint64, error) { return j.KeyValue.Update(ctx, key, value, revision) })
}

func (kv *raceOnFirstWrite) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &raceOnFirstWriteJS{KeyValue: inner, kv: kv}
}

// raceOnFirstWriteJS is raceOnFirstWrite's jetstream twin: its puts and updates count with the
// wrapper's, and before runs just before the first.
type raceOnFirstWriteJS struct {
	jetstream.KeyValue
	kv *raceOnFirstWrite
}

func (j *raceOnFirstWriteJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	j.kv.first()
	return j.KeyValue.Put(ctx, key, value)
}

func (j *raceOnFirstWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.first()
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (kv *conflictingSessionKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &conflictingSessionJS{KeyValue: inner, kv: kv}
}

// conflictingSessionJS is conflictingSessionKV's jetstream twin: before each create or update the
// other writer writes the key through the legacy handle, and the write counts with the wrapper's.
type conflictingSessionJS struct {
	jetstream.KeyValue
	kv *conflictingSessionKV
}

func (j *conflictingSessionJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	j.kv.writes++
	j.kv.race(key)
	return j.KeyValue.Create(ctx, key, value, opts...)
}

func (j *conflictingSessionJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	j.kv.writes++
	j.kv.race(key)
	return j.KeyValue.Update(ctx, key, value, revision)
}

func (writesRefused) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return writesRefusedJS{KeyValue: inner}
}

// writesRefusedJS is writesRefused's jetstream twin: it refuses every put, create and update with
// errWriteRefused, and its reads are the bucket's jetstream handle's.
type writesRefusedJS struct{ jetstream.KeyValue }

func (writesRefusedJS) Put(context.Context, string, []byte) (uint64, error) {
	return 0, errWriteRefused
}

func (writesRefusedJS) Create(context.Context, string, []byte, ...jetstream.KVCreateOpt) (uint64, error) {
	return 0, errWriteRefused
}

func (writesRefusedJS) Update(context.Context, string, []byte, uint64) (uint64, error) {
	return 0, errWriteRefused
}

// watching is the twin of the handle leaderSilent embeds (watchHandleFor): a method of that
// handle's type is no method of leaderSilent, which embeds it as a nats.KeyValue, so
// leaderSilent{writesRefused{…}} refuses every write through the jetstream handle too. Its own
// fault, the leader's reads, stays on the legacy handle, where bus.KeyValue reads it
// (bus.LeaderReads).
func (l leaderSilent) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return watchHandleFor(l.KeyValue, inner)
}

func (kv *lateSessionWrite) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &lateSessionWriteJS{KeyValue: inner, kv: kv}
}

// lateSessionWriteJS is lateSessionWrite's jetstream twin: late runs before the first write of key
// through it reaches the bucket, and answers carries what the bucket answered each write of key,
// counted with the wrapper's. A write through the jetstream handle is sent under its caller's
// context (bus.KeyValue.UpdateWithin), so a write its caller abandoned before nats.go sent it is
// never sent: the write that lands late is one already on the wire when its caller gave up. So the
// first write of key, the one late overtakes, is sent under a context its caller's end does not
// end (context.WithoutCancel), and each answer is named as the legacy handle names it
// (bustest.LegacyNamed), as bus.KeyValue reads it for its callers.
type lateSessionWriteJS struct {
	jetstream.KeyValue
	kv *lateSessionWrite
}

func (j *lateSessionWriteJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	sent := j.sent(ctx, key)
	return j.kv.wrote(key, func() (uint64, error) { return bustest.LegacyNamed(j.KeyValue.Put(sent, key, value)) })
}

func (j *lateSessionWriteJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	sent := j.sent(ctx, key)
	return j.kv.wrote(key, func() (uint64, error) { return bustest.LegacyNamed(j.KeyValue.Create(sent, key, value, opts...)) })
}

func (j *lateSessionWriteJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	sent := j.sent(ctx, key)
	return j.kv.wrote(key, func() (uint64, error) { return bustest.LegacyNamed(j.KeyValue.Update(sent, key, value, revision)) })
}

// sent is the context a write of key is sent under: ctx, but for the first write of the wrapper's
// key, which is already on the wire when late runs, and so goes on when its caller's context ends.
func (j *lateSessionWriteJS) sent(ctx context.Context, key string) context.Context {
	if key == j.kv.key && j.kv.writes.Load() == 0 {
		return context.WithoutCancel(ctx)
	}
	return ctx
}

func (p *reapKnownWrites) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &reapKnownWritesJS{KeyValue: inner, p: p}
}

// reapKnownWritesJS is reapKnownWrites's jetstream twin: each put, create, update and delete is
// counted with the wrapper's, and the head's is refused or has its answer lost as the wrapper's is
// (reapKnownWrites.write).
type reapKnownWritesJS struct {
	jetstream.KeyValue
	p *reapKnownWrites
}

func (j *reapKnownWritesJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return j.p.write(key, func() (uint64, error) { return j.KeyValue.Put(ctx, key, value) })
}

func (j *reapKnownWritesJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.p.write(key, func() (uint64, error) { return j.KeyValue.Create(ctx, key, value, opts...) })
}

func (j *reapKnownWritesJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.p.write(key, func() (uint64, error) { return j.KeyValue.Update(ctx, key, value, revision) })
}

func (j *reapKnownWritesJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	_, err := j.p.write(key, func() (uint64, error) { return 0, j.KeyValue.Delete(ctx, key, opts...) })
	return err
}

func (p *reapEntryDelete) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &reapEntryDeleteJS{KeyValue: inner, p: p}
}

// reapEntryDeleteJS is reapEntryDelete's jetstream twin: its deletes count with the wrapper's and
// run its before ahead of the delete (reapEntryDelete.reached).
type reapEntryDeleteJS struct {
	jetstream.KeyValue
	p *reapEntryDelete
}

func (j *reapEntryDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.p.reached()
	return j.KeyValue.Delete(ctx, key, opts...)
}

package session

// A write through a bucket handle given its caller's context (bus.KeyValue.CreateWithin,
// UpdateWithin, PutWithin, DeleteWithin, and so DeleteAt's and DeleteAtRead's deletes) goes through
// the handle's jetstream handle, not its legacy one, and every write a caller can give up on takes
// that route. So a test that injects a fault into a write injects it into both: each legacy
// wrapper below that holds a write fault has a jetstream twin that holds the same fault over the
// wrapper's own state, and each helper that installs the wrapper (SessionRegistry.callThrough,
// useKnownKV) installs the twin as the handle's jetstream handle (watchHandleFor).
import (
	"context"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus/bustest"
)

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

func (kv *delayingKV) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &delayingJS{KeyValue: inner, kv: kv}
}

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

func (l leaderSilent) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return watchHandleFor(l.KeyValue, inner)
}

func (kv *lateSessionWrite) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &lateSessionWriteJS{KeyValue: inner, kv: kv}
}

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

func (j *lateSessionWriteJS) sent(ctx context.Context, key string) context.Context {
	if key == j.kv.key && j.kv.writes.Load() == 0 {
		return context.WithoutCancel(ctx)
	}
	return ctx
}

func (p *reapKnownWrites) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &reapKnownWritesJS{KeyValue: inner, p: p}
}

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

type reapEntryDeleteJS struct {
	jetstream.KeyValue
	p *reapEntryDelete
}

func (j *reapEntryDeleteJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	j.p.reached()
	return j.KeyValue.Delete(ctx, key, opts...)
}

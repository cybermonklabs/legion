//go:build testhooks

package session

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"
)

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

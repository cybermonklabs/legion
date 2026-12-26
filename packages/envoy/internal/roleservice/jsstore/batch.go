package jsstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/rolelease"
)

// Apply executes one native atomic publish batch. A refused create is read again through the
// leader guard before it can be treated as another writer's win.
func (b *Bucket) Apply(ctx context.Context, batch rolelease.Batch) (rolelease.Applied, error) {
	if batch.Bucket != b.bucket || len(batch.Ops) == 0 {
		return rolelease.Applied{}, fmt.Errorf("jsstore: nonempty batch for %q required, got %q with %d operations", b.bucket, batch.Bucket, len(batch.Ops))
	}
	seen := make(map[string]struct{}, len(batch.Ops))
	hasCreate := false
	for _, op := range batch.Ops {
		if err := literal(op.Key); err != nil {
			return rolelease.Applied{}, err
		}
		if _, ok := seen[op.Key]; ok {
			return rolelease.Applied{}, fmt.Errorf("jsstore: batch names key %q twice", op.Key)
		}
		seen[op.Key] = struct{}{}
		switch op.Op {
		case rolelease.OpCreate:
			hasCreate = true
		case rolelease.OpPut:
		case rolelease.OpUpdate, rolelease.OpDelete:
			if op.Revision == 0 {
				return rolelease.Applied{}, fmt.Errorf("jsstore: %s of %s has no revision", op.Op, op.Key)
			}
		default:
			return rolelease.Applied{}, fmt.Errorf("jsstore: %q is no key operation", op.Op)
		}
	}
	ctx, done, err := b.begin(ctx)
	if err != nil {
		return rolelease.Applied{}, err
	}
	defer done()
	backoff := time.Second
	for {
		expected, err := b.conditions(ctx, batch.Ops, false)
		if err != nil {
			return rolelease.Applied{}, err
		}
		applied, err := b.atomic(ctx, batch.Ops, expected)
		if !hasCreate || !errors.Is(err, rolelease.ErrConditionFailed) {
			return applied, err
		}
		if _, readErr := b.conditions(ctx, batch.Ops, true); readErr != nil {
			return rolelease.Applied{}, readErr
		}
		if pauseErr := pause(ctx, backoff); pauseErr != nil {
			return rolelease.Applied{}, fmt.Errorf("jsstore: guarded create conflict remains unknown: %v: %w", err, pauseErr)
		}
		backoff = min(2*backoff, 10*time.Second)
	}
}

func (b *Bucket) conditions(ctx context.Context, ops []rolelease.KeyOp, recheck bool) ([]uint64, error) {
	expected := make([]uint64, len(ops))
	for i, op := range ops {
		expected[i] = op.Revision
		if op.Op != rolelease.OpCreate && (!recheck || op.Op == rolelease.OpPut) {
			continue
		}
		read, _, err := b.connection.readSubject(ctx, b.stream, b.subject(op.Key), 0)
		if err != nil {
			return nil, err
		}
		if op.Op == rolelease.OpCreate {
			if read.Listed && !read.Marker {
				return nil, fmt.Errorf("%w: %s holds a value at revision %d", rolelease.ErrConditionFailed, op.Key, read.Seq)
			}
			expected[i] = read.Seq
		} else if !read.Listed || read.Seq != op.Revision {
			return nil, fmt.Errorf("%w: %s is no longer at revision %d", rolelease.ErrConditionFailed, op.Key, op.Revision)
		}
	}
	return expected, nil
}

func (b *Bucket) atomic(ctx context.Context, ops []rolelease.KeyOp, expected []uint64) (rolelease.Applied, error) {
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return rolelease.Applied{}, err
	}
	id := hex.EncodeToString(idBytes[:])
	for i, op := range ops {
		header := make(nats.Header)
		header.Set("Nats-Batch-Id", id)
		header.Set("Nats-Batch-Sequence", strconv.Itoa(i+1))
		commit := i == len(ops)-1
		if commit {
			header.Set("Nats-Batch-Commit", "1")
		}
		if op.Op != rolelease.OpPut {
			header.Set("Nats-Expected-Last-Subject-Sequence", strconv.FormatUint(expected[i], 10))
		}
		value := op.Value
		if op.Op == rolelease.OpDelete {
			header.Set("KV-Operation", "DEL")
			value = nil
		}
		answer, err := b.connection.request(ctx, &nats.Msg{Subject: b.subject(op.Key), Header: header, Data: value})
		if err != nil {
			if commit && !errors.Is(err, bus.ErrWindowEndedBeforePublish) {
				return rolelease.Applied{}, fmt.Errorf("%w: atomic commit answer: %w", rolelease.ErrAnswerLost, err)
			}
			return rolelease.Applied{}, err
		}
		if !commit && len(answer.Data) == 0 {
			continue
		}
		ack, err := decodeAck(answer.Data)
		if err != nil {
			return rolelease.Applied{}, err
		}
		if !commit || ack.Duplicate || ack.Stream != b.stream || ack.Batch != id || ack.Count != uint64(len(ops)) || ack.Sequence < ack.Count {
			return rolelease.Applied{}, fmt.Errorf("%w: inconsistent atomic batch acknowledgement", rolelease.ErrAnswerLost)
		}
		applied := rolelease.Applied{Revisions: make([]uint64, len(ops))}
		for j := range applied.Revisions {
			applied.Revisions[j] = ack.Sequence - ack.Count + 1 + uint64(j)
		}
		return applied, nil
	}
	return rolelease.Applied{}, errors.New("jsstore: atomic batch has no operation")
}

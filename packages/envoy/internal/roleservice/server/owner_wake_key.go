package server

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func roleWakeKey(ctx context.Context, bucket *jsstore.Bucket) ([]byte, error) {
	history, err := bucket.Info(ctx)
	if err != nil {
		return nil, err
	}
	key, err := readRoleWakeKey(ctx, bucket, history)
	if !errors.Is(err, rolelease.ErrNotFound) {
		return key, err
	}
	absent, err := bucket.Absent(ctx, rolelease.WakeKey)
	if err != nil {
		return nil, err
	}
	if !absent {
		return nil, errors.New("role wake-key: the leader did not confirm its absence")
	}
	created := make([]byte, native.WakeKeyBytes)
	if _, err := rand.Read(created); err != nil {
		return nil, err
	}
	_, err = bucket.Apply(ctx, rolelease.NewBatch(rolelease.LeaseBucket, nil, rolelease.CreateOp(rolelease.WakeKey, created)))
	if err != nil && !errors.Is(err, rolelease.ErrConditionFailed) {
		return nil, err
	}
	return readRoleWakeKey(ctx, bucket, history)
}

func readRoleWakeKey(ctx context.Context, bucket *jsstore.Bucket, history jsstore.BucketInfo) ([]byte, error) {
	entry, err := bucket.GetFromLeader(ctx, rolelease.WakeKey)
	if err != nil {
		return nil, err
	}
	current, err := bucket.Info(ctx)
	if err != nil {
		return nil, err
	}
	if current.StreamID != history.StreamID || !current.Created.Equal(history.Created) ||
		current.FirstSequence < history.FirstSequence || current.LastSequence < history.LastSequence {
		return nil, errors.New("role wake-key: the store's history changed during the read")
	}
	if entry.Key != rolelease.WakeKey || entry.Revision == 0 || entry.Revision > current.LastSequence {
		return nil, errors.New("role wake-key: the leader's answer is not a revision of the key")
	}
	if entry.Deleted {
		return nil, fmt.Errorf("%w: role wake-key: its last revision is a delete marker", rolelease.ErrNotFound)
	}
	if len(entry.Value) != native.WakeKeyBytes {
		return nil, fmt.Errorf("role wake-key: %d bytes, not %d", len(entry.Value), native.WakeKeyBytes)
	}
	return entry.Value, nil
}

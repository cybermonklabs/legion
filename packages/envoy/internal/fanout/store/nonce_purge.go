package store

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

func (o *Owner) waitNoncePurge(ctx context.Context) error {
	o.mu.Lock()
	read, last := o.noncePurgeRead, o.lastNoncePurge
	o.mu.Unlock()
	if !read {
		var err error
		last, err = o.readLastNoncePurge(ctx)
		if err != nil {
			return err
		}
		o.mu.Lock()
		o.lastNoncePurge, o.noncePurgeRead = last, true
		o.mu.Unlock()
	}
	if last.IsZero() {
		return nil
	}
	for {
		status, err := o.h.status(ctx, stateStream, "")
		if err != nil || status.ServerTime.IsZero() {
			return fmt.Errorf("%w: read the nonce purge clock: %v", ErrUndecided, err)
		}
		wait := last.Add(nonceMarkerTTL).Sub(status.ServerTime)
		if wait <= 0 {
			return nil
		}
		if err := o.clock.Sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// Expiry can remove a marker between inventory and fetch. Matching both inventories and all
// subject counts makes an absent marker evidence of expiry rather than a short read.
func (o *Owner) readLastNoncePurge(ctx context.Context) (time.Time, error) {
	filter := stateSubject(noncePrefix(o.cfg.Partition)) + ">"
	status, err := o.h.status(ctx, stateStream, filter)
	if err != nil {
		return time.Time{}, err
	}
	if status.LastSequence < o.revision {
		return time.Time{}, fmt.Errorf("%w: nonce purge inventory is behind owner revision %d", ErrUndecided, o.revision)
	}
	inventory, err := o.h.client.StreamSubjectsAt(ctx, stateStream, filter, status.ID, o.revision)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w: list nonce purge markers: %w", ErrUndecided, err)
	}
	counts := make(map[string]uint64, len(inventory))
	var last time.Time
	for next := uint64(0); ; {
		msg, err := o.h.client.NextBySubject(ctx, stateStream, filter, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return time.Time{}, fmt.Errorf("%w: read nonce purge markers: %w", ErrUndecided, err)
		}
		counts[msg.Subject]++
		header := nats.Header(msg.Header)
		if header.Get(kvOperationHeader) == kvOperationPurge {
			if header.Get("Nats-TTL") != nonceMarkerTTL.String() || msg.Time.IsZero() {
				return time.Time{}, fmt.Errorf("%w: nonce purge marker at %d has no proved expiry time", ErrUndecided, msg.Sequence)
			}
			if msg.Time.After(last) {
				last = msg.Time
			}
		}
		next = msg.Sequence + 1
	}
	after, err := o.h.client.StreamSubjectsAt(ctx, stateStream, filter, status.ID, o.revision)
	if err != nil || !maps.Equal(inventory, after) || !maps.Equal(inventory, counts) {
		return time.Time{}, fmt.Errorf("%w: nonce purge inventory changed or its read was incomplete: %v", ErrUndecided, err)
	}
	return last, nil
}

func (o *Owner) noteNoncePurge(ctx context.Context, key string) {
	msg, err := o.h.client.LastBySubject(ctx, stateStream, stateSubject(key))
	o.mu.Lock()
	defer o.mu.Unlock()
	if err != nil || nats.Header(msg.Header).Get(kvOperationHeader) != kvOperationPurge || msg.Time.IsZero() {
		o.noncePurgeRead = false
		return
	}
	o.lastNoncePurge, o.noncePurgeRead = msg.Time, true
}

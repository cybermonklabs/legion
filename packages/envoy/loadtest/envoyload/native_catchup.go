package envoyload

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// catchUpBound is the longest a native step waits, once its sessions have started and before its
// clock, for fan-out to take every registration they wrote (catchUp). The starts can write their
// registrations faster than fan-out takes them, and a schedule whose clock started over that
// backlog would measure it, so a step still behind at the bound fails, measured from nothing.
const catchUpBound = 15 * time.Minute

// CatchUpRecord is a native step's wait for fan-out before its clock, its record's
// session_start.catch_up (README "The native driver"): its bound, when it began and ended and how
// long it took, ENVOY_NOTIFICATIONS' last sequence once the starts ended (last_source), each
// partition's committed checkpoint and on the read-once arm the router's as it ended, on the
// read-once arm each partition's last source the router routed to it at or below last_source, none
// for a partition it routed none (routed_through), and whether the wait's rule held (catchUp).
type CatchUpRecord struct {
	BoundS        float64           `json:"bound_s"`
	BeganAt       time.Time         `json:"began_at"`
	EndedAt       time.Time         `json:"ended_at"`
	WaitS         float64           `json:"wait_s"`
	LastSource    uint64            `json:"last_source"`
	Checkpoints   map[uint32]uint64 `json:"checkpoints"`
	Router        *uint64           `json:"router"`
	RoutedThrough map[uint32]uint64 `json:"routed_through"`
	Reached       bool              `json:"reached"`
}

// catchUp waits until fan-out has taken every registration a step's starts wrote, past the
// sequence that last reads as the wait begins, polling every fullStoreDrainPoll, each poll a step
// of progress; it answers its record, and where bound passes first, the error "catch-up not
// reached". On the scanning arm, where routed is nil, each partition's committed checkpoint that
// checkpoints reads is at or past that sequence. On the read-once arm the router's is, and each
// partition's is at or past the last source the router routed to it at or below that sequence,
// which routed reads once the router's has passed it, since a partition sees only the sources
// routed to it, and one the router routed none is caught up.
func catchUp(ctx context.Context, bound time.Duration, last func(context.Context) (uint64, error),
	checkpoints func(context.Context) (map[uint32]uint64, *uint64, error),
	routed func(ctx context.Context, last uint64) (map[uint32]uint64, error), progress *stepProgress) (CatchUpRecord, error) {
	r := CatchUpRecord{BoundS: bound.Seconds(), BeganAt: time.Now().UTC()}
	end := func() {
		r.EndedAt = time.Now().UTC()
		r.WaitS = r.EndedAt.Sub(r.BeganAt).Seconds()
	}
	seq, err := last(ctx)
	if err != nil {
		end()
		return r, fmt.Errorf("catch-up: read %s's last sequence: %w", bus.Stream, err)
	}
	r.LastSource = seq
	deadline := r.BeganAt.Add(bound)
	for {
		read, router, err := checkpoints(ctx)
		if err != nil {
			end()
			return r, fmt.Errorf("catch-up: read fan-out's checkpoints: %w", err)
		}
		r.Checkpoints, r.Router = read, router
		behind := ""
		switch {
		case routed == nil:
			if low := lowestCheckpoint(read, nil); low < seq {
				behind = fmt.Sprintf("fan-out's lowest checkpoint was %d", low)
			}
		case router == nil || *router < seq:
			behind = "the router's checkpoint was below it"
		default:
			if r.RoutedThrough, err = routed(ctx, seq); err != nil {
				end()
				return r, fmt.Errorf("catch-up: read the router's routes: %w", err)
			}
			for _, p := range slices.Sorted(maps.Keys(r.RoutedThrough)) {
				if read[p] < r.RoutedThrough[p] {
					behind = fmt.Sprintf("partition %d's checkpoint was %d, below %d, the last source the router routed to it", p, read[p], r.RoutedThrough[p])
					break
				}
			}
		}
		end()
		progress.caughtUp(seq, lowestCheckpoint(read, router))
		if behind == "" {
			r.Reached = true
			return r, nil
		}
		if !r.EndedAt.Before(deadline) {
			return r, fmt.Errorf("catch-up not reached: %s after the step's sessions started, %s, and %d was the last sequence %s held then", bound, behind, seq, bus.Stream)
		}
		if err := workloadSleep(ctx, min(fullStoreDrainPoll, deadline.Sub(r.EndedAt))); err != nil {
			return r, err
		}
	}
}

// waitCatchUp is catchUp on a native run's own streams: ENVOY_NOTIFICATIONS' last sequence at its
// leader, each slot's committed checkpoint in envoy_fanout (readCheckpoints), and on the read-once
// arm the router's routes, from the replicas' requests taken into the run's trace
// (requestTrace.routedThrough).
func (w *loadWorkload) waitCatchUp(ctx context.Context) (CatchUpRecord, error) {
	conn, setup := w.native.storeConnection, w.native.run.Setup
	var routed func(context.Context, uint64) (map[uint32]uint64, error)
	if setup.Layout == NativeLayoutRouter {
		routed = func(ctx context.Context, last uint64) (map[uint32]uint64, error) {
			if err := w.drainRequests(ctx, w.startedReplicas(), false); err != nil {
				return nil, err
			}
			return w.native.trace.routedThrough(last), nil
		}
	}
	w.progress.to(stageCatchingUp)
	return catchUp(ctx, catchUpBound, func(ctx context.Context) (uint64, error) {
		var info struct {
			State struct {
				LastSeq uint64 `json:"last_seq"`
			} `json:"state"`
		}
		err := nativeAPI(ctx, conn(bus.Stream), "$JS.API.STREAM.INFO."+bus.Stream, nil, &info)
		return info.State.LastSeq, err
	}, func(ctx context.Context) (map[uint32]uint64, *uint64, error) {
		return readCheckpoints(ctx, conn, setup.Partitions, setup.Layout == NativeLayoutRouter)
	}, routed, &w.progress)
}

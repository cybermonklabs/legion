package envoyload

import (
	"context"
	"fmt"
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
// partition's committed checkpoint and on the read-once arm the router's as it ended, and whether
// each had reached last_source.
type CatchUpRecord struct {
	BoundS      float64           `json:"bound_s"`
	BeganAt     time.Time         `json:"began_at"`
	EndedAt     time.Time         `json:"ended_at"`
	WaitS       float64           `json:"wait_s"`
	LastSource  uint64            `json:"last_source"`
	Checkpoints map[uint32]uint64 `json:"checkpoints"`
	Router      *uint64           `json:"router"`
	Reached     bool              `json:"reached"`
}

// catchUp waits until fan-out has taken every registration a step's starts wrote: until each
// checkpoint that checkpoints reads is at or past the sequence that last reads as the wait begins,
// polling every fullStoreDrainPoll, each poll a step of progress. It answers its record, and where
// bound passes first, the error "catch-up not reached".
func catchUp(ctx context.Context, bound time.Duration, last func(context.Context) (uint64, error),
	checkpoints func(context.Context) (map[uint32]uint64, *uint64, error), progress *stepProgress) (CatchUpRecord, error) {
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
		end()
		if err != nil {
			return r, fmt.Errorf("catch-up: read fan-out's checkpoints: %w", err)
		}
		r.Checkpoints, r.Router = read, router
		low := lowestCheckpoint(read, router)
		progress.caughtUp(seq, low)
		if low >= seq {
			r.Reached = true
			return r, nil
		}
		if !r.EndedAt.Before(deadline) {
			return r, fmt.Errorf("catch-up not reached: %s after the step's sessions started, fan-out's lowest checkpoint was %d, below %d, the last sequence %s held then", bound, low, seq, bus.Stream)
		}
		if err := workloadSleep(ctx, min(fullStoreDrainPoll, deadline.Sub(r.EndedAt))); err != nil {
			return r, err
		}
	}
}

// waitCatchUp is catchUp on a native run's own streams: ENVOY_NOTIFICATIONS' last sequence at its
// leader, and each slot's committed checkpoint in envoy_fanout (readCheckpoints).
func (w *loadWorkload) waitCatchUp(ctx context.Context) (CatchUpRecord, error) {
	conn, setup := w.native.storeConnection, w.native.run.Setup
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
	}, &w.progress)
}

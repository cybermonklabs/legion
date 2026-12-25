package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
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
// for a partition it routed none (routed_through), and each replica's route steps as it counted
// them and as the trace read them (route_counts), and whether the wait's rule held (catchUp).
type CatchUpRecord struct {
	BoundS        float64           `json:"bound_s"`
	BeganAt       time.Time         `json:"began_at"`
	EndedAt       time.Time         `json:"ended_at"`
	WaitS         float64           `json:"wait_s"`
	LastSource    uint64            `json:"last_source"`
	Checkpoints   map[uint32]uint64 `json:"checkpoints"`
	Router        *uint64           `json:"router"`
	RoutedThrough map[uint32]uint64 `json:"routed_through"`
	RouteCounts   []RouteCount      `json:"route_counts"`
	Reached       bool              `json:"reached"`
}

// RouteCount is one replica's route steps, copy and commit, as a counts line of its log counted
// them from its program's start (logged, at logged_at), and how many of them the run's trace read
// by then (traced).
type RouteCount struct {
	Replica  string    `json:"replica"`
	LoggedAt time.Time `json:"logged_at"`
	Logged   uint64    `json:"logged"`
	Traced   int       `json:"traced"`
}

// routerRoutes are the router's routes as the run read them: each partition's last source the
// router routed to it at or below a sequence (Through), each replica's route steps it compared
// (Counts), and, where the trace may have missed a route step, why (Missed).
type routerRoutes struct {
	Through map[uint32]uint64
	Counts  []RouteCount
	Missed  string
}

// catchUp waits until fan-out has taken every registration a step's starts wrote, past the
// sequence that last reads as the wait begins, polling every fullStoreDrainPoll, each poll a step
// of progress; it answers its record, and where bound passes first, the error "catch-up not
// reached". On the scanning arm, where routed is nil, each partition's committed checkpoint that
// checkpoints reads is at or past that sequence. On the read-once arm the router's is, and each
// partition's is at or past the last source the router routed to it at or below that sequence,
// which routed reads once the router's has passed it, since a partition sees only the sources
// routed to it, and one the router routed none is caught up; where the routes read may lack one,
// no partition is caught up.
func catchUp(ctx context.Context, bound time.Duration, last func(context.Context) (uint64, error),
	checkpoints func(context.Context) (map[uint32]uint64, *uint64, error),
	routed func(ctx context.Context, last uint64) (routerRoutes, error), progress *stepProgress) (CatchUpRecord, error) {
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
			routes, err := routed(ctx, seq)
			if err != nil {
				end()
				return r, fmt.Errorf("catch-up: read the router's routes: %w", err)
			}
			r.RoutedThrough, r.RouteCounts, behind = routes.Through, routes.Counts, routes.Missed
			if behind != "" {
				break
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

// waitCatchUp is catchUp, within bound, on a native run's own streams: ENVOY_NOTIFICATIONS' last
// sequence at its leader, each slot's committed checkpoint in envoy_fanout (readCheckpoints), and
// on the read-once arm the router's routes, from the replicas' requests taken into the run's trace
// (requestTrace.routedThrough), held against the route steps each replica's log counts
// (routesComplete) from the moment the router's checkpoint passed the sequence.
func (w *loadWorkload) waitCatchUp(ctx context.Context, bound time.Duration) (CatchUpRecord, error) {
	conn, setup := w.native.storeConnection, w.native.run.Setup
	var routed func(context.Context, uint64) (routerRoutes, error)
	if setup.Layout == NativeLayoutRouter {
		var since time.Time
		routed = func(ctx context.Context, last uint64) (routerRoutes, error) {
			if since.IsZero() {
				since = time.Now()
			}
			replicas := w.startedReplicas()
			if err := w.drainRequests(ctx, replicas, false); err != nil {
				return routerRoutes{}, err
			}
			logs, ended := map[string][]byte{}, map[string]bool{}
			w.native.mu.Lock()
			for _, id := range replicas {
				_, ended[id] = w.native.ended[id]
			}
			w.native.mu.Unlock()
			for _, id := range replicas {
				data, err := os.ReadFile(w.replicaLog(id))
				if err != nil {
					return routerRoutes{}, fmt.Errorf("%s's log: %w", id, err)
				}
				logs[id] = data
			}
			counts, missed := routesComplete(logs, ended, since, w.native.trace.routesTraced)
			return routerRoutes{Through: w.native.trace.routedThrough(last), Counts: counts, Missed: missed}, nil
		}
	}
	w.progress.to(stageCatchingUp)
	return catchUp(ctx, bound, func(ctx context.Context) (uint64, error) {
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

// routesComplete holds the trace's route steps against each replica's own count of them: for each
// of logs' replicas, its newest counts line that names its routes, logged at or after since unless
// its program has ended, at a moment no route step of it was read within routeQuiet of (traced),
// must count no more route steps than the trace read by then. A replica with no such line yet, or
// whose line counts more than the trace read, a route step the trace missed, answers why: the
// trace may lack a route, so the caller takes no routed source as read. It answers each line it
// compared.
func routesComplete(logs map[string][]byte, ended map[string]bool, since time.Time, traced func(replica string, at time.Time) (int, bool)) ([]RouteCount, string) {
	var counts []RouteCount
	for _, replica := range slices.Sorted(maps.Keys(logs)) {
		lines := routeCountLines(logs[replica])
		compared := false
		for i := len(lines) - 1; i >= 0 && !compared; i-- {
			line := lines[i]
			if !ended[replica] && line.LoggedAt.Before(since) {
				break
			}
			n, quiet := traced(replica, line.LoggedAt)
			if !quiet {
				continue
			}
			line.Replica, line.Traced, compared = replica, n, true
			counts = append(counts, line)
			if uint64(n) < line.Logged {
				return counts, fmt.Sprintf("the trace read %d of the %d route steps %s counted by %s, so it may lack a route", n, line.Logged, replica, line.LoggedAt.Format(time.RFC3339Nano))
			}
		}
		if !compared {
			return counts, fmt.Sprintf("%s logged no count of its route steps at a quiet moment since the router's checkpoint passed the sequence", replica)
		}
	}
	return counts, ""
}

// routeCountLines are the counts lines (fanoutCountsLine) of a replica's log that name its routes,
// in the log's order, each with when it was logged and its routes.
func routeCountLines(log []byte) []RouteCount {
	var lines []RouteCount
	for line := range bytes.Lines(log) {
		var counts struct {
			Time   time.Time `json:"time"`
			Msg    string    `json:"msg"`
			Routes *uint64   `json:"routes"`
		}
		if json.Unmarshal(line, &counts) != nil || counts.Msg != fanoutCountsLine || counts.Routes == nil {
			continue
		}
		lines = append(lines, RouteCount{LoggedAt: counts.Time, Logged: *counts.Routes})
	}
	return lines
}

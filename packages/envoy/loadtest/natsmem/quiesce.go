package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"
)

// defaults also applies to programmatic callers. Negative settings are never defaulted away.
func (c *Config) defaults() {
	if c.QuiesceTimeout == 0 {
		c.QuiesceTimeout = 5 * time.Minute
	}
	if c.ForcedSampleEvery == 0 {
		c.ForcedSampleEvery = 10 * time.Second
	}
	if c.NullFor == 0 {
		c.NullFor = max(c.Settle, 2*c.SampleEvery, c.ForcedSampleEvery)
	}
	if c.EpsilonBytes == 0 {
		c.EpsilonBytes = 1 << 20
	}
	if c.ResidualBytes == 0 {
		c.ResidualBytes = 8 << 20
	}
	if c.RaftToleranceBytes == 0 {
		c.RaftToleranceBytes = 1 << 20
	}
}

func (r *rig) controls() Controls {
	return Controls{
		Settle: r.cfg.Settle.String(), QuiesceTimeout: r.cfg.QuiesceTimeout.String(),
		EpsilonBytes: r.cfg.EpsilonBytes, ResidualBytes: r.cfg.ResidualBytes,
		RaftToleranceBytes: r.cfg.RaftToleranceBytes, SampleEvery: r.cfg.SampleEvery.String(),
		ForcedSampleEvery: r.cfg.ForcedSampleEvery.String(), NullFor: r.cfg.NullFor.String(),
		FreshServers: r.cfg.ResetFile != "",
	}
}

// quiesce requires an exact stream census with no consumers and two forced-GC readings separated
// by at least Settle. A new empty stream may hold its own group, measured on the idle buckets;
// every deleted store must return to idle, not merely stop draining at an elevated plateau.
// target is an optional stricter baseline (for example an idle negative control).
func (r *rig) quiesce(ctx context.Context, expected []string, target []Reading) ([]Reading, error) {
	return r.waitQuiet(ctx, expected, target, true)
}

// settled is quiesce's census and stability gate without its comparison to idle: it waits until
// no stream or consumer is left and two forced-GC readings agree, and returns the second, however
// far above idle the servers still hold. A fresh-server run records that reading as the delete's
// retention before it replaces the servers.
func (r *rig) settled(ctx context.Context) ([]Reading, error) {
	return r.waitQuiet(ctx, nil, nil, false)
}

// waitQuiet is quiesce's loop; toIdle adds the comparisons of the Raft frames and the residual to
// the idle reading.
func (r *rig) waitQuiet(ctx context.Context, expected []string, target []Reading, toIdle bool) ([]Reading, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.QuiesceTimeout)
	defer cancel()
	expected = slices.Sorted(slices.Values(expected))
	var previous, last []Reading
	var lastCensus census
	var reason string
	for {
		c, err := r.readCensus(ctx)
		if err != nil {
			return nil, fmt.Errorf("quiescence: %w; last census %+v; previous %+v; last %+v; %s", err, lastCensus, previous, last, reason)
		}
		lastCensus = c
		current, err := r.read(ctx, true)
		if err != nil {
			return nil, fmt.Errorf("quiescence: %w; last census %+v; previous %+v; last %+v; %s", err, lastCensus, previous, last, reason)
		}
		last = current
		reason = r.quietReason(c, expected, target, previous, current, toIdle)
		if reason == "" {
			return current, nil
		}
		// An intervening census failure must not count as one of the consecutive quiet reads.
		if !slices.Equal(c.names, expected) || c.consumerGroups != 0 || c.consumers != 0 {
			previous = nil
		} else {
			previous = current
		}
		if err := wait(ctx, max(r.cfg.Settle, time.Millisecond)); err != nil {
			return nil, fmt.Errorf("quiescence: %w; %s; last census %+v; previous %+v; last %+v", err, reason, lastCensus, previous, last)
		}
	}
}

func (r *rig) quietReason(c census, expected []string, target, previous, current []Reading, toIdle bool) string {
	if !slices.Equal(c.names, expected) || c.streams > len(expected) || c.consumerGroups != 0 || c.consumers != 0 {
		return fmt.Sprintf("want exactly %v and zero consumers/groups, got %+v", expected, c)
	}
	if r.idleRead != nil {
		groups := r.idleGroups
		if r.cfg.Replicas > 1 {
			groups += len(expected)
		}
		if c.groups != groups {
			return fmt.Sprintf("want %d Raft groups, got %d", groups, c.groups)
		}
	}
	if len(previous) != len(current) {
		return "need two consecutive quiet readings"
	}
	for i, reading := range current {
		if abs(r.rise(previous[i], reading)) > r.cfg.EpsilonBytes || abs(reading.Raft-previous[i].Raft) > r.cfg.EpsilonBytes {
			return fmt.Sprintf("server %s is still changing", r.names[i])
		}
		if !toIdle {
			continue
		}
		if len(r.idleRead) == len(current) {
			allowance := int64(0)
			if len(r.groupBytes) == len(current) {
				allowance = int64(len(expected)) * r.groupBytes[i]
			}
			if abs(reading.Raft-r.idleRead[i].Raft) > allowance+r.cfg.RaftToleranceBytes {
				return fmt.Sprintf("server %s Raft heap %d has not returned to idle %d plus %d expected group bytes", r.names[i], reading.Raft, r.idleRead[i].Raft, allowance)
			}
		}
		baseline := target
		if baseline == nil && len(expected) == 0 {
			baseline = r.idleRead
		}
		if len(baseline) == len(current) && abs(r.rise(baseline[i], reading)) > r.cfg.ResidualBytes {
			return fmt.Sprintf("server %s residual %d exceeds %d bytes", r.names[i], r.rise(baseline[i], reading), r.cfg.ResidualBytes)
		}
	}
	return ""
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

func (r *rig) madeStreams() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Sorted(maps.Keys(r.made))
}

func (r *rig) residual(readings []Reading) []ServerResidual {
	residuals := make([]ServerResidual, len(readings))
	for i, reading := range readings {
		residuals[i] = ServerResidual{Server: r.names[i], Reading: reading}
		if len(r.idleRead) == len(readings) {
			residuals[i].Bytes = r.rise(r.idleRead[i], reading)
			residuals[i].RaftBytes = reading.Raft - r.idleRead[i].Raft
		}
	}
	return residuals
}

// deleteAndQuiesce deletes streams and runs the post-delete negative control. Without a reset
// file the servers must return to idle within ResidualBytes and RaftToleranceBytes. With one,
// whatever the delete leaves once the servers stop changing is recorded as the delete's retention
// (Baseline.AfterDelete), and fresh servers then replace it (resetServers) and must read idle
// before the next experiment starts (Baseline.AfterReset).
func (r *rig) deleteAndQuiesce(ctx context.Context, streams []string, cost *Cost) error {
	if err := r.deleteStreams(ctx, streams); err != nil {
		return err
	}
	if r.cfg.ResetFile == "" {
		after, err := r.quiesce(ctx, nil, r.idleRead)
		if err != nil {
			return fmt.Errorf("post-delete negative control: %w", err)
		}
		if cost != nil {
			cost.Baseline.AfterDelete = r.residual(after)
		}
		return nil
	}
	after, err := r.settled(ctx)
	if err != nil {
		return fmt.Errorf("post-delete retention: %w", err)
	}
	fresh, err := r.resetServers(ctx)
	if err != nil {
		return fmt.Errorf("fresh-server reset: %w", err)
	}
	if cost != nil {
		cost.Baseline.AfterDelete, cost.Baseline.AfterReset = r.residual(after), r.residual(fresh)
	}
	return nil
}

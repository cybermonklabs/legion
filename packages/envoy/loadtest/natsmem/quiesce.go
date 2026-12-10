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
	}
}

// quiesce requires an exact stream census with no consumers and two forced-GC readings separated
// by at least Settle. A new empty stream may hold its own group, measured on the idle buckets;
// every deleted store must return to idle, not merely stop draining at an elevated plateau.
// target is an optional stricter baseline (for example an idle negative control).
func (r *rig) quiesce(ctx context.Context, expected []string, target []Reading) ([]Reading, error) {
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
		reason = r.quietReason(c, expected, target, previous, current)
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

func (r *rig) quietReason(c census, expected []string, target, previous, current []Reading) string {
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

func (r *rig) deleteAndQuiesce(ctx context.Context, streams []string, cost *Cost) error {
	if err := r.deleteStreams(ctx, streams); err != nil {
		return err
	}
	after, err := r.quiesce(ctx, nil, r.idleRead)
	if err != nil {
		return fmt.Errorf("post-delete negative control: %w", err)
	}
	if cost != nil {
		cost.Baseline.AfterDelete = r.residual(after)
	}
	return nil
}

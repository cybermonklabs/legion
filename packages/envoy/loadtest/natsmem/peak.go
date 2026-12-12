package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// peakDuring keeps the unforced run even when its live-heap profile was stale. In that case a
// second operation uses forced-GC samples and a fresh forced-GC baseline; RSS remains Run 1's.
func (r *rig) peakDuring(ctx context.Context, stream, phase string, step func(*jetstream.StreamInfo) error) (Peak, error) {
	unforced, info, err := r.peakRun(ctx, stream, phase+"-unforced", false, step)
	if err != nil {
		return Peak{}, err
	}
	leader := r.names[0]
	if info.Cluster != nil {
		leader = info.Cluster.Leader
	}
	if leader == "" {
		return Peak{}, fmt.Errorf("the measured stream has no leader")
	}
	leaderIndex := -1
	for i, server := range unforced.Servers {
		if server.Server == leader {
			leaderIndex = i
		}
	}
	if leaderIndex < 0 {
		return Peak{}, fmt.Errorf("the stream's leader %q is not one of the measured servers %v", leader, r.names)
	}
	stale := r.heap && (unforced.ProfileStale || unforced.Servers[leaderIndex].After.NumGC == unforced.Servers[leaderIndex].Before.NumGC)
	unforced.ProfileStale = stale
	p := Peak{
		Stream: stream, Messages: info.State.Msgs, StreamBytes: info.State.Bytes, Leader: leader,
		Frames: holderFrames[msgBlockHolder], ProfileStale: stale, Runs: []PeakRun{unforced},
		PrimaryBasis: basisVarzMem,
	}
	primary := unforced
	if r.heap {
		p.PrimaryBasis = "unforced_heap"
	}
	if stale {
		forced, forcedInfo, err := r.peakRun(ctx, stream, phase+"-gc", true, step)
		if err != nil {
			return Peak{}, err
		}
		if forcedInfo.Cluster != nil && forcedInfo.Cluster.Leader != leader {
			return Peak{}, fmt.Errorf("the stream's leader changed between peak runs")
		}
		p.Runs = append(p.Runs, forced)
		primary, p.ForcedGCUsed, p.PrimaryBasis = forced, true, "forced_gc_heap"
	}
	p.Servers, p.Samples = primary.Servers, primary.Samples
	if phase == "backup" {
		p.PrimaryBasis = "leader_" + p.PrimaryBasis
	}
	for i, server := range primary.Servers {
		if phase != "backup" || i == leaderIndex {
			p.Bytes = max(p.Bytes, r.rise(server.Before, server.Peak))
			p.FrameBytes = max(p.FrameBytes, server.Peak.MsgBlock-server.Before.MsgBlock)
		}
	}
	for _, server := range unforced.Servers {
		p.VarzMemBytes = max(p.VarzMemBytes, server.Peak.VarzMem-server.Before.VarzMem)
		p.HeapAllocBytes = max(p.HeapAllocBytes, int64(server.Peak.HeapAlloc)-int64(server.Before.HeapAlloc))
	}
	for _, run := range p.Runs {
		p.Seconds += run.EndedAt.Sub(run.StartedAt).Seconds()
	}
	return p, nil
}

func (r *rig) peakRun(ctx context.Context, stream, phase string, gc bool, step func(*jetstream.StreamInfo) error) (PeakRun, *jetstream.StreamInfo, error) {
	before, err := r.quiesce(ctx, r.madeStreams(), nil)
	if err != nil {
		return PeakRun{}, nil, err
	}
	info, err := r.streamInfo(ctx, stream)
	if err != nil {
		return PeakRun{}, nil, err
	}
	run, err := r.sampleRun(ctx, phase, gc, before, func() error { return step(info) })
	if err != nil {
		return PeakRun{}, nil, err
	}
	after, err := r.streamInfo(ctx, stream)
	if err != nil {
		return PeakRun{}, nil, err
	}
	if info.Cluster != nil && (after.Cluster == nil || after.Cluster.Leader != info.Cluster.Leader) {
		return PeakRun{}, nil, fmt.Errorf("the stream's leader changed during peak sampling")
	}
	run.StateBefore, run.StateAfter = streamState(info), streamState(after)
	if run.StateBefore != run.StateAfter {
		return PeakRun{}, nil, fmt.Errorf("the measured operation changed stream state")
	}
	return run, info, nil
}

func streamState(info *jetstream.StreamInfo) StreamState {
	return StreamState{Streams: 1, Messages: info.State.Msgs, LastSeq: info.State.LastSeq, Bytes: info.State.Bytes, Subjects: info.State.NumSubjects, Consumers: info.State.Consumers}
}

func (r *rig) sampleRun(ctx context.Context, phase string, gc bool, before []Reading, step func() error) (PeakRun, error) {
	if err := r.phase(phase + "-start"); err != nil {
		return PeakRun{}, err
	}
	run := PeakRun{Phase: phase, StartedAt: time.Now().UTC(), ForcedGC: gc, SampleEvery: r.cfg.SampleEvery.String()}
	if gc {
		run.SampleEvery = r.cfg.ForcedSampleEvery.String()
	}
	s, err := r.startSampler(ctx, before, gc)
	if err != nil {
		return PeakRun{}, err
	}
	stepErr := step()
	peaks, samples, sampleErr := s.end()
	run.EndedAt = time.Now().UTC()
	phaseErr := r.phase(phase + "-end")
	if err := errors.Join(stepErr, sampleErr, phaseErr); err != nil {
		return PeakRun{}, err
	}
	run.Samples, run.ProfileStale = samples, !gc && s.stale
	run.MaxSampleGapSeconds = s.maxSampleGap.Seconds()
	run.Servers = make([]PeakServer, len(before))
	for i := range before {
		run.Servers[i] = PeakServer{Server: r.names[i], Before: before[i], Peak: peaks[i], After: s.last[i]}
	}
	return run, nil
}

// nullWindow runs the same sampler with no operation. Its high-water must stay inside the
// published epsilon on every server; a noisy rig produces no sizing result.
func (r *rig) nullWindow(ctx context.Context, result *Result) error {
	before, err := r.quiesce(ctx, nil, nil)
	if err != nil {
		return err
	}
	run, err := r.sampleRun(ctx, "null-window", r.heap, before, func() error { return wait(ctx, r.cfg.NullFor) })
	if err != nil {
		return err
	}
	p := Peak{PrimaryBasis: basisVarzMem, Frames: holderFrames[raftHolder], ForcedGCUsed: r.heap, Runs: []PeakRun{run}, Servers: run.Servers, Samples: run.Samples, Seconds: run.EndedAt.Sub(run.StartedAt).Seconds()}
	if r.heap {
		p.PrimaryBasis = "forced_gc_heap"
	}
	for _, server := range run.Servers {
		rise := r.rise(server.Before, server.Peak)
		if abs(rise) > r.cfg.EpsilonBytes || abs(r.rise(server.Before, server.After)) > r.cfg.EpsilonBytes || abs(server.Peak.Raft-server.Before.Raft) > r.cfg.EpsilonBytes {
			return fmt.Errorf("idle sampler noise exceeds %d bytes on server %s: before %+v; peak %+v; after %+v", r.cfg.EpsilonBytes, server.Server, server.Before, server.Peak, server.After)
		}
		p.Bytes = max(p.Bytes, rise)
		p.FrameBytes = max(p.FrameBytes, server.Peak.Raft-server.Before.Raft)
		p.VarzMemBytes = max(p.VarzMemBytes, server.Peak.VarzMem-server.Before.VarzMem)
	}
	result.NullWindow = p
	return nil
}

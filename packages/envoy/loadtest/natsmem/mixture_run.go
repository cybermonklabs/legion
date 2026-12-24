package main

import (
	"context"
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const mixtureSchedule = "proposal, executable only for the caller's exact-input reviewed digest: window 1 carries every class at its longest eligible form; window 2 carries the per-subject-width mixture; each is paced evenly from start+settle to end-settle; one uninterrupted sampler spans both windows, with no quiescence/reset at the boundary; checkpoint 1 follows all first-window ACKs before their earliest expiry; checkpoint 2 follows complete first-window expiry while all second-window messages remain; the inter-window gap is below W so the duplicate map never empties"

func (c Config) validateMixtureConfig(problems []string) error {
	if !hexOfLength(c.MixtureReviewSHA256, 64) {
		problems = append(problems, "-mixture requires the exact-input gap review's -mixture-review-sha256")
	}
	if !hexOfLength(rigRevision(c.RigRevision), 40) {
		problems = append(problems, "mixture execution requires a full rig revision stamped into the build or supplied with -rig-revision")
	}
	if c.PerID.Window <= 0 || c.PerID.Window > 72*time.Hour || c.Settle <= 0 || c.Settle >= c.PerID.Window/4 {
		problems = append(problems, fmt.Sprintf("window %s must be positive and at most 72h, with positive settle %s below W/4", c.PerID.Window, c.Settle))
	}
	if c.ForcedSampleEvery <= 0 || c.SampleEvery <= 0 || c.QuiesceTimeout <= 0 || c.NullFor <= 0 || c.PublishWindow < 1 || c.Concurrency < 1 {
		problems = append(problems, "sampling, quiet/null windows, publish window and concurrency must be positive")
	}
	if c.EpsilonBytes < 0 || c.ResidualBytes < 0 || c.RaftToleranceBytes < 0 {
		problems = append(problems, "quiescence tolerances must not be negative")
	}
	if len(problems) != 0 {
		return fmt.Errorf("the mixture cannot run with %s", strings.Join(problems, "; "))
	}
	return nil
}

func (r *rig) packetBuilder() PacketBuilder {
	if r.cfg.PacketBuilder != nil {
		return r.cfg.PacketBuilder
	}
	return SourcePacketBuilder{}
}

// mixture uses the existing publisher, sampler and post-delete controls. It is separate from the
// uniform holder run: a shortened MaxAge cannot support that run's later quiet backup/read steps.
func (r *rig) mixture(ctx context.Context, result *Result) (err error) {
	input, digest, err := readMixture(r.cfg.MixtureFile)
	if err != nil {
		return err
	}
	out := &MixtureResult{
		InputSHA256: digest, ReviewSHA256: r.cfg.MixtureReviewSHA256, Input: input,
		Window: r.cfg.PerID.Window.String(), OriginalWindow: (72 * time.Hour).String(),
		WindowShortened: r.cfg.PerID.Window < 72*time.Hour, Schedule: mixtureSchedule,
		SettleMargin: r.cfg.Settle.String(), TodayIDs: input.Capture.Initial,
		TenTimesIDs:            int64(input.Capture.Initial) * 10,
		TenTimesInterpretation: "extrapolation from the largest reported ID-bearing fill, not a ten-times capacity test; no additional expired-reference count factor",
	}
	result.Mixture = out
	defer func() {
		out.Completed = err == nil
		if err != nil {
			out.Failure = err.Error()
		}
	}()
	if !strings.EqualFold(digest, r.cfg.MixtureReviewSHA256) {
		return fmt.Errorf("mixture SHA-256 %s differs from reviewed input %s", digest, r.cfg.MixtureReviewSHA256)
	}
	builder := r.packetBuilder()
	// Build every complete selected form before creating a stream. A stopped class, invalid
	// width, raw CAS boundary or changed source packet cannot be hidden by a partial fill.
	var total, idsLongest, idsMixture int
	for _, member := range input.Members {
		msg, err := builder.Build(member, uint64(total+1), false, input.PayloadBytes)
		if err != nil {
			return err
		}
		if err := checkPacketWidths(member, msg, false); err != nil {
			return err
		}
		last, err := builder.Build(member, uint64(total+member.Count), false, input.PayloadBytes)
		if err != nil {
			return err
		}
		if err := checkPacketWidths(member, last, false); err != nil {
			return err
		}
		out.Members = append(out.Members, MixtureMemberResult{Member: member, Packet: packetAccounting(msg)})
		if member.IDBytes > 0 {
			if member.Window == "longest" {
				idsLongest += member.Count
			} else {
				idsMixture += member.Count
			}
		}
		total += member.Count
	}
	// Both windows carry the same complete message count (MixtureInput.validate) and the ID-less
	// records at the same captured weights, so their ID-bearing counts are equal too; a table in
	// which they are not is refused here rather than given a denominator of either window's.
	if idsLongest == 0 || idsLongest != idsMixture {
		return fmt.Errorf("the windows' ID-bearing counts differ, longest=%d mixture=%d, though both carry the same message count", idsLongest, idsMixture)
	}
	out.CoefficientDenominator = "the ID-bearing messages the rig wrote and had acknowledged in one window, equal in both; the ID-less CAS records, cumulative publishes and the conservative initial count are not in it, and no count factor is added for expired references"
	if err := r.idle(ctx, result); err != nil {
		return err
	}
	if err := r.nullWindow(ctx, result); err != nil {
		return err
	}
	// Admission controls use an otherwise empty, identical three-replica stream. Delete and
	// quiesce after them so the measured baseline includes none of their duplicate-map entries.
	if err := r.mixtureStream(ctx, out); err != nil {
		return err
	}
	declared, err := notificationConfig(r.cfg)
	if err != nil {
		return err
	}
	name := declared.Name
	ordinal := uint64(total + 1)
	for _, member := range input.Members {
		if !member.HeaderBound {
			continue
		}
		bound, err := builder.Build(member, ordinal, false, input.PayloadBytes)
		if err != nil {
			return err
		}
		longer, err := builder.Build(member, ordinal, true, input.PayloadBytes)
		if err != nil {
			return err
		}
		info, err := r.streamInfo(ctx, name)
		if err != nil {
			return err
		}
		maxPayload := result.Gates.Servers[0].MaxPayload
		for _, server := range result.Gates.Servers {
			maxPayload = min(maxPayload, server.MaxPayload)
		}
		control, controlErr := boundaryControl(ctx, member, bound, longer, maxPayload, info.Config.MaxMsgSize,
			func(ctx context.Context, msg *nats.Msg) (*jetstream.PubAck, error) { return r.js.PublishMsg(ctx, msg) },
			func(ctx context.Context) (StreamState, error) {
				info, err := r.streamInfo(ctx, name)
				if err != nil {
					return StreamState{}, err
				}
				return streamState(info), nil
			})
		out.BoundaryControls = append(out.BoundaryControls, control)
		if controlErr != nil {
			return controlErr
		}
		ordinal += 2
	}
	if err := r.deleteAndQuiesce(ctx, []string{name}, nil); err != nil {
		return err
	}
	if err := r.mixtureStream(ctx, out); err != nil {
		return err
	}
	first, err := r.quiesce(ctx, []string{name}, nil)
	if err != nil {
		return err
	}
	if err := wait(ctx, r.cfg.Settle); err != nil {
		return err
	}
	before, err := r.read(ctx, true)
	if err != nil {
		return err
	}
	for i := range before {
		if abs(before[i].Heap-first[i].Heap) > r.cfg.EpsilonBytes || abs(before[i].Raft-first[i].Raft) > r.cfg.EpsilonBytes {
			return fmt.Errorf("server %s two forced-GC baselines disagree: first=%+v second=%+v", r.names[i], first[i], before[i])
		}
		out.BaselineFirst = append(out.BaselineFirst, ServerReading{Server: r.names[i], Reading: first[i]})
		out.BaselineSecond = append(out.BaselineSecond, ServerReading{Server: r.names[i], Reading: before[i]})
	}
	if err := r.measureMixture(ctx, name, input, before, out); err != nil {
		return err
	}
	return r.deleteAndQuiesce(ctx, []string{name}, nil)
}

func (r *rig) mixtureStream(ctx context.Context, out *MixtureResult) error {
	declared, err := notificationConfig(r.cfg)
	if err != nil {
		return err
	}
	if err := r.createDeclared(ctx, declared); err != nil {
		return err
	}
	info, err := r.streamInfo(ctx, declared.Name)
	if err != nil {
		return err
	}
	out.StreamGate, err = r.gateStream(info)
	return err
}

func (r *rig) measureMixture(ctx context.Context, stream string, input MixtureInput, before []Reading, out *MixtureResult) (err error) {
	var records *recordWriter
	if slices.ContainsFunc(input.Members, func(member MixtureMember) bool { return casRecordOf(member) != noCASRecord }) {
		if records, err = r.newRecordWriter(); err != nil {
			return err
		}
		defer records.close()
	}
	if err := r.phase("mixture-whole-run-start"); err != nil {
		return err
	}
	info, err := r.streamInfo(ctx, stream)
	if err != nil {
		return err
	}
	if info.State.Msgs != 0 || info.State.LastSeq != 0 {
		return fmt.Errorf("two-window experiment requires a fresh stream, found count=%d last_seq=%d", info.State.Msgs, info.State.LastSeq)
	}
	// Forced-GC samples are the existing stale-profile fallback made explicit for this one
	// continuous experiment: no unobserved stale profile and no replay with a different history.
	s, err := r.startSampler(ctx, before, true)
	if err != nil {
		return err
	}
	start := time.Now()
	out.WholeRun = PeakRun{Phase: "mixture-whole-run", StartedAt: start.UTC(), ForcedGC: true, SampleEvery: r.cfg.ForcedSampleEvery.String()}
	out.WholeRun.StateBefore = streamState(info)
	defer func() {
		peaks, samples, sampleErr := s.end()
		out.WholeRun.EndedAt, out.WholeRun.Samples = time.Now().UTC(), samples
		out.WholeRun.MaxSampleGapSeconds = s.maxSampleGap.Seconds()
		for i := range before {
			for _, window := range out.Windows {
				peaks[i] = peaks[i].highest(window.Servers[i].Peak)
			}
			out.WholeRun.Servers = append(out.WholeRun.Servers, PeakServer{Server: r.names[i], Before: before[i], Peak: peaks[i], After: s.last[i]})
			out.WholeRunRiseBytes = largest(i, out.WholeRunRiseBytes, peaks[i].Heap-before[i].Heap)
		}
		out.BytesPerLiveID = perUnit(out.WholeRunRiseBytes, out.LiveIDs)
		out.TodayNotificationBytes = out.BytesPerLiveID * float64(out.TodayIDs)
		out.TenTimesNotificationBytes = out.BytesPerLiveID * float64(out.TenTimesIDs)
		if info, stateErr := r.streamInfo(ctx, stream); stateErr != nil {
			err = errors.Join(err, stateErr)
		} else {
			out.WholeRun.StateAfter = streamState(info)
		}
		err = errors.Join(err, sampleErr, r.phase("mixture-whole-run-end"))
	}()
	ordinal, published := uint64(1), 0
	var previous MixtureWindowResult
	for i, window := range []string{"longest", "mixture"} {
		from := start.Add(time.Duration(i)*r.cfg.PerID.Window + r.cfg.Settle)
		to := start.Add(time.Duration(i+1)*r.cfg.PerID.Window - r.cfg.Settle)
		entry, next, err := r.publishMixtureWindow(ctx, input, window, ordinal, from, to, records)
		if err != nil {
			return err
		}
		ordinal = next
		published += entry.Published
		if i == 0 {
			if !time.Now().Before(entry.FirstPublish.Add(r.cfg.PerID.Window)) {
				return fmt.Errorf("first window finished after its earliest possible expiry; increase W, never lower a member/count")
			}
		} else {
			if entry.FirstPublish.Sub(previous.LastPublish) >= r.cfg.PerID.Window {
				return fmt.Errorf("inter-window publish gap reached W; the duplicate map may have emptied")
			}
			// Wait only within the expiry guard, never quiesce/reset. The sampler continues while
			// every first-window message expires and every second-window message remains live.
			if err := wait(ctx, time.Until(previous.AllAcknowledged.Add(r.cfg.PerID.Window))); err != nil {
				return err
			}
		}
		deadline := entry.FirstPublish.Add(r.cfg.PerID.Window)
		if err := r.mixtureCheckpoint(ctx, stream, entry.Published, published, deadline, &entry); err != nil {
			return err
		}
		if i == 1 && entry.FirstSequence != uint64(previous.Published+1) {
			return fmt.Errorf("second-window turnover first_seq=%d, require %d", entry.FirstSequence, previous.Published+1)
		}
		after, err := r.read(ctx, true)
		if err != nil {
			return err
		}
		peaks := s.windowPeak()
		for j := range before {
			peak := peaks[j].highest(after[j])
			entry.Servers = append(entry.Servers, PeakServer{Server: r.names[j], Before: before[j], Peak: peak, After: after[j]})
			entry.EndRiseBytes = largest(j, entry.EndRiseBytes, after[j].Heap-before[j].Heap)
			entry.PeakRiseBytes = largest(j, entry.PeakRiseBytes, peak.Heap-before[j].Heap)
		}
		entry.PeakBytesPerLiveID = perUnit(entry.PeakRiseBytes, entry.IDAcknowledged)
		out.Windows = append(out.Windows, entry)
		out.LargestStoredFill = max(out.LargestStoredFill, entry.Published)
		out.LargestIDFill = max(out.LargestIDFill, entry.IDAcknowledged)
		previous = entry
	}
	if out.Windows[0].IDAcknowledged != out.Windows[1].IDAcknowledged {
		return fmt.Errorf("the windows had %d and %d ID-bearing messages acknowledged, not one live-ID count", out.Windows[0].IDAcknowledged, out.Windows[1].IDAcknowledged)
	}
	out.LiveIDs = out.Windows[1].IDAcknowledged
	// Include the whole two-window interval, not merely the time needed to send the last packet.
	return wait(ctx, time.Until(start.Add(2*r.cfg.PerID.Window)))
}

// publishMixtureWindow paces every message, not one burst followed by an expiry wait. Input
// order is preserved within each window; the two windows share no quiet/read/delete boundary.
// An ID-bearing or keyed message goes through the rig's asynchronous publisher; a CAS record goes
// through records, synchronously, since each write names the sequence its predecessor took.
// IDAcknowledged counts the ID-bearing messages actually written, once every one is acknowledged.
func (r *rig) publishMixtureWindow(ctx context.Context, input MixtureInput, window string, ordinal uint64, from, to time.Time, records *recordWriter) (entry MixtureWindowResult, next uint64, err error) {
	entry = MixtureWindowResult{Name: window, ScheduledStart: from.UTC(), ScheduledEnd: to.UTC()}
	for _, member := range input.Members {
		if member.Window == window {
			entry.Published += member.Count
		}
	}
	span := to.Sub(from)
	entry.PacingPerSecond = float64(entry.Published) / span.Seconds()
	p, err := r.newPublisher(ctx)
	if err != nil {
		return entry, ordinal, err
	}
	ids := 0
	defer func() {
		err = errors.Join(err, p.close())
		entry.AllAcknowledged = time.Now().UTC()
		if err == nil {
			entry.IDAcknowledged = ids
		}
	}()
	builder, sent := r.packetBuilder(), 0
	for _, member := range input.Members {
		if member.Window != window {
			continue
		}
		for range member.Count {
			// Quotient and remainder avoid duration*count overflow without rounding to a new rate.
			count := time.Duration(entry.Published)
			hi, lo := bits.Mul64(uint64(span%count), uint64(sent))
			fraction, _ := bits.Div64(hi, lo, uint64(count))
			offset := span/count*time.Duration(sent) + time.Duration(fraction)
			if err := wait(ctx, time.Until(from.Add(offset))); err != nil {
				return entry, ordinal, err
			}
			msg, err := builder.Build(member, ordinal, false, input.PayloadBytes)
			if err != nil {
				return entry, ordinal, err
			}
			if err := checkPacketWidths(member, msg, false); err != nil {
				return entry, ordinal, err
			}
			now := time.Now().UTC()
			if entry.FirstPublish.IsZero() {
				entry.FirstPublish = now
			}
			entry.LastPublish = now
			if casRecordOf(member) != noCASRecord {
				if records == nil {
					return entry, ordinal, fmt.Errorf("member %s is a CAS record and the run has no record writer", member.ID)
				}
				if _, err := records.write(ctx, member, msg.Subject); err != nil {
					return entry, ordinal, err
				}
				entry.NoIDRecords++
			} else {
				if err := p.publish(ctx, msg); err != nil {
					return entry, ordinal, err
				}
				if member.IDBytes > 0 {
					ids++
				}
			}
			ordinal++
			sent++
		}
	}
	return entry, ordinal, nil
}

func (r *rig) mixtureCheckpoint(ctx context.Context, stream string, count, lastSeq int, beforeExpiry time.Time, entry *MixtureWindowResult) error {
	ctx, cancel := context.WithDeadline(ctx, beforeExpiry)
	defer cancel()
	for {
		info, err := r.streamInfo(ctx, stream)
		if err != nil {
			return err
		}
		entry.CheckpointAt, entry.State, entry.FirstSequence = time.Now().UTC(), streamState(info), info.State.FirstSeq
		if info.State.LastSeq != uint64(lastSeq) {
			return fmt.Errorf("window %s last_seq=%d, require every ACKed publish's %d", entry.Name, info.State.LastSeq, lastSeq)
		}
		if info.State.Msgs == uint64(count) {
			return nil
		}
		if info.State.Msgs < uint64(count) || entry.Name == "longest" {
			return fmt.Errorf("window %s stored count=%d, require %d; state=%+v", entry.Name, info.State.Msgs, count, entry.State)
		}
		if err := wait(ctx, min(resetPoll, r.cfg.Settle)); err != nil {
			return fmt.Errorf("window %s turnover before expiry: %w; last state=%+v", entry.Name, err, entry.State)
		}
	}
}

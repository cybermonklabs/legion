//go:build natslive

package markcheck

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type sixthEarlyFrame struct {
	At         time.Time
	Step       time.Duration
	Ordinary   Sample
	Ends       Sample
	Configured Sample
}

type sixthEarlyEvidence struct {
	AcquisitionObserved time.Time
	Owner               listenerwire.FanoutOwner
	OwnerAtEvaluation   listenerwire.FanoutOwner
	StreamID            string
	OwedRead            scan.OwedRead
	Pending             marks.PendingWrittenBack
	Started             time.Time
	FirstSample         time.Time
	FirstZero           time.Time
	GridAt              time.Time
	EvaluationStep      time.Duration
	TimestampSubqueryAt time.Duration
	SubqueryReport      sixthEarlyFrame
	EvaluationReport    sixthEarlyFrame
	Coverage            []sixthEarlyFrame
	Samples             []Sample
}

func sixthEarlyFrames(t *testing.T, samples []Sample, first, acquired time.Time) []sixthEarlyFrame {
	t.Helper()
	var frames []sixthEarlyFrame
	for i := 0; i < len(samples); {
		end := i + 1
		for end < len(samples) && samples[end].At.Equal(samples[i].At) {
			end++
		}
		at := samples[i].At
		if at.Before(acquired) {
			i = end
			continue
		}
		frame := sixthEarlyFrame{At: at, Step: at.Sub(first).Round(judgeStep)}
		var ordinary, ends, configured int
		for _, sample := range samples[i:end] {
			name, labels := seriesLabels(t, sample.Series)
			switch name {
			case service.PartitionsConfiguredSeries:
				if len(labels) != 0 || sample.Value != 1 {
					t.Fatalf("sixth early coverage: configured-partition sample is %+v, want the unlabelled configured count 1", sample)
				}
				configured++
				frame.Configured = sample
			case turnon.PartitionLagSeries, service.EndsLagSeries:
				if len(labels) != 1 || labels["partition"] != "0" {
					t.Fatalf("sixth early coverage: %s carries %v, want only partition=0 on both lag series", sample.Series, labels)
				}
				if name == turnon.PartitionLagSeries {
					ordinary++
					frame.Ordinary = sample
				} else {
					ends++
					frame.Ends = sample
				}
			}
		}
		if ordinary != 1 || ends != 1 || configured != 1 || frame.Ordinary.Value != 0 {
			frames = nil
			i = end
			continue
		}
		if len(frames) != 0 && at.Sub(frames[len(frames)-1].At) > LagScrapeEvery+judgeStep {
			frames = nil
		}
		frames = append(frames, frame)
		i = end
	}
	return frames
}

func (h *heldRun) awaitSixthEarlyEvidence(t *testing.T) sixthEarlyEvidence {
	t.Helper()
	f := h.f
	owner := f.Owner(0)
	if owner == nil || !slices.Equal(f.Owned(), []uint32{0}) {
		t.Fatal("sixth early coverage requires the restarted replica to own partition 0 alone")
	}
	key := fanouttest.OwnerKey(t, h.r.Ops, 0)
	if key.Holder != f.Holder || key.Term != owner.Term() || key.Phase != listenerwire.FanoutPhaseActive {
		t.Fatalf("sixth early acquisition: owner key is %+v, want active %s at term %d", key, f.Holder, owner.Term())
	}
	evidence := sixthEarlyEvidence{
		AcquisitionObserved: time.Now(), Owner: key, StreamID: owner.Identity(), Started: h.started,
	}
	defer func() {
		data, err := json.Marshal(evidence)
		if err != nil {
			t.Fatalf("encode sixth early input evidence: %v", err)
		}
		t.Logf("sixth early input evidence: %s", data)
	}()
	tick := time.NewTicker(LagScrapeEvery)
	defer tick.Stop()
	testwait.Until(t, "the restarted owner's zero reports to cover a timestamp-subquery handoff on the held evaluation grid", func() (string, bool) {
		<-tick.C
		if h.f != f || f.Owner(0) != owner || !slices.Equal(f.Owned(), []uint32{0}) || owner.Err() != nil {
			t.Fatalf("sixth early acquisition changed while selecting the grid: holder=%s term=%d owned=%v error=%v", f.Holder, owner.Term(), f.Owned(), owner.Err())
		}
		h.scraper.mu.Lock()
		target, scrapeErr := h.scraper.target, h.scraper.failed
		h.scraper.mu.Unlock()
		if target == nil || target.f != f || scrapeErr != nil {
			t.Fatalf("sixth early scrape: target=%p, want %s; error=%v", target, f.Holder, scrapeErr)
		}
		pending, ok := owner.MarkPending(heldSession).(marks.PendingWrittenBack)
		if !ok {
			t.Fatalf("sixth early coverage: A's pending view is %T, want PendingWrittenBack", owner.MarkPending(heldSession))
		}
		evidence.Pending = pending
		samples := h.scraper.Samples()
		evidence.Samples = samples
		if len(samples) == 0 {
			return "no actual scrape", false
		}
		first := samples[0].At
		for _, sample := range samples {
			if sample.At.Before(first) {
				first = sample.At
			}
		}
		evidence.FirstSample = first
		frames := sixthEarlyFrames(t, samples, first, evidence.AcquisitionObserved)
		evidence.Coverage = frames
		if len(frames) < 2 {
			return fmt.Sprintf("%d complete current-owner zero scrapes", len(frames)), false
		}
		read, answered := owner.LastOwedRead()
		evidence.OwedRead = read
		if !answered || read.Outcome != scan.OwedNothing || read.Answered != scan.OwedNothing || read.NothingOwedStreamID != evidence.StreamID {
			return fmt.Sprintf("current owner's owed read %+v (answered %t)", read, answered), false
		}
		last := frames[len(frames)-1]
		for at := h.started.Truncate(judgeStep).Add(judgeStep); at.Before(last.At); at = at.Add(judgeStep) {
			step := at.Sub(first).Round(judgeStep)
			boundary := step.Truncate(time.Minute)
			var subqueryReport, evaluationReport sixthEarlyFrame
			for _, frame := range frames {
				if frame.Step <= boundary {
					subqueryReport = frame
				}
				if frame.Step <= step {
					evaluationReport = frame
				}
			}
			if subqueryReport.At.IsZero() || subqueryReport.Step <= frames[0].Step || evaluationReport.Step <= subqueryReport.Step {
				continue
			}
			if boundary-subqueryReport.Step > LagScrapeEvery+judgeStep || step-evaluationReport.Step > LagScrapeEvery+judgeStep || step-subqueryReport.Step >= h.l.threshold {
				continue
			}
			keyNow := fanouttest.OwnerKey(t, h.r.Ops, 0)
			if keyNow.Holder != key.Holder || keyNow.Term != key.Term || keyNow.CopyFenceSeq != key.CopyFenceSeq || keyNow.Phase != listenerwire.FanoutPhaseActive {
				t.Fatalf("sixth early acquisition changed from %+v to %+v", key, keyNow)
			}
			evidence.OwnerAtEvaluation, evidence.OwedRead = keyNow, read
			evidence.FirstSample, evidence.FirstZero = first, frames[0].At
			evidence.GridAt, evidence.EvaluationStep, evidence.TimestampSubqueryAt = at, step, boundary
			evidence.SubqueryReport, evidence.EvaluationReport = subqueryReport, evaluationReport
			evidence.Coverage, evidence.Samples = frames, samples
			return fmt.Sprintf("grid %s: first-relative step %s, subquery %s, zero reports at %s and %s", at.Format(time.RFC3339Nano), step, boundary, subqueryReport.Step, evaluationReport.Step), true
		}
		return fmt.Sprintf("zero coverage from first-relative %s through %s; no covered grid handoff yet", frames[0].Step, last.Step), false
	})
	return evidence
}

func (h *heldRun) requireSixthEarlyFiring(t *testing.T) {
	t.Helper()
	evidence := h.awaitSixthEarlyEvidence(t)
	if evidence.GridAt.IsZero() {
		t.Fatal("sixth early coverage selected no grid point")
	}
	requireLagLabels(t, evidence.Samples, 1)
	if t.Failed() {
		t.FailNow()
	}
	fired := h.l.firing(t, evidence.Samples, evidence.GridAt)
	t.Logf("sixth early actual alert: %s at %s (first-relative %s) fired %t", LagRule, evidence.GridAt.Format(time.RFC3339Nano), evidence.EvaluationStep, fired[0])
	if !fired[0] {
		t.Fatalf("sixth early actual alert: %s is quiet at %s while A remains pending; want firing before the frontier wait", LagRule, evidence.GridAt.Format(time.RFC3339Nano))
	}
}

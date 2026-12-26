//go:build natslive

package markcheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type lagScrapeObservation struct {
	At          time.Time                 `json:"scraped_at"`
	GaugeAt     time.Time                 `json:"gauge_computed_at"`
	CompletedAt time.Time                 `json:"scrape_completed_at"`
	Holder      string                    `json:"holder"`
	Status      int                       `json:"http_status"`
	Partitions  []partitionLagObservation `json:"partitions"`
	Error       string                    `json:"error"`
}

func (o lagScrapeObservation) ninthInterval(from, cutoff time.Time) string {
	switch {
	case o.CompletedAt.IsZero() || o.CompletedAt.Before(o.At):
		return "incomplete"
	case !o.At.Before(cutoff):
		return "after"
	case o.At.Before(from):
		if o.CompletedAt.Before(from) {
			return "before"
		}
		return "straddles-start"
	case !o.CompletedAt.Before(cutoff):
		return "straddles-cutoff"
	default:
		return "inside"
	}
}

func startNinthLagScraper(t *testing.T, partitions uint32) *lagScraper {
	t.Helper()
	s := startLagScraper(t)
	s.operation.Lock()
	s.lagPartitions = partitions
	s.observed = make(chan struct{})
	s.operation.Unlock()
	return s
}

func startNinthHeldRun(t *testing.T) *heldRun {
	t.Helper()
	r := StartRig(t, RigOptions{})
	h := &heldRun{r: r, l: longStopOf(r.Settings), scraper: startNinthLagScraper(t, r.partitions)}
	h.f = h.start(t, r.FanoutOptions(h.holder()))
	r.AwaitMarksOn(t, h.f)
	allowMarkerTTLs(t, r)
	r.StartCatchup(t, h.l.catchupArgs()...)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	_, p := r.MarkApplied(t, heldSession, 1, 1)
	r.AwaitCheckpointPast(t, 0, p)
	return h
}

func (s *lagScraper) ninthObservations() ([]lagScrapeObservation, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.observations), s.observed
}

func (s *lagScraper) logNinthObservations(t *testing.T, started, cutoff time.Time) {
	t.Helper()
	s.operation.Lock()
	s.mu.Lock()
	s.target = nil
	observations := slices.Clone(s.observations)
	failed := s.failed
	s.mu.Unlock()
	s.operation.Unlock()
	if failed != nil {
		t.Errorf("the ninth's ordinary scrape failed: %v", failed)
	}
	for _, observation := range observations {
		interval := "cutoff-unavailable"
		if !cutoff.IsZero() {
			interval = observation.ninthInterval(started, cutoff)
		}
		logLongStopNinthReceipt(t, struct {
			Origin   string               `json:"origin"`
			Started  time.Time            `json:"first_started"`
			Cutoff   time.Time            `json:"cutoff"`
			Interval string               `json:"interval"`
			Scrape   lagScrapeObservation `json:"scrape"`
		}{"ordinary-lag-scrape", started, cutoff, interval, observation})
	}
}

func (s *lagScraper) stopNinthObservation() error {
	s.operation.Lock()
	defer s.operation.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.target = nil
	return s.failed
}

func noteNinthAcquisitionBounds(t *testing.T, h *heldRun, receipts *longStopNinthReceipts, planned time.Time) {
	t.Helper()
	index := len(receipts.acquisitions) - 1
	if index < 0 || receipts.acquisitions[index] == nil {
		logLongStopNinthReceipt(t, map[string]any{"origin": "acquisition-start-bounds", "replica": index, "proved": false})
		return
	}
	evidence := receipts.acquisitions[index]
	reply, err := fanouttest.PairedReply(evidence.Active)
	if err != nil {
		t.Fatalf("the ninth's actual active-owner reply is unproved: %v", err)
	}
	logLongStopNinthReceipt(t, map[string]any{
		"origin": "acquisition-start-bounds", "replica": index, "proved": true,
		"holder": evidence.Owner.Holder, "term": evidence.Owner.Term,
		"planned_first_start": planned, "first_started": h.started,
		"active_sent": evidence.Active.WroteAt, "active_answered": reply.ReadAt,
		"latest": h.stopped.Add(h.l.keep), "time_limit": "relay observations, not server acceptance times",
	})
	if evidence.Active.WroteAt.Before(planned) || !reply.ReadAt.Before(h.stopped.Add(h.l.keep)) {
		t.Errorf("the ninth's acquisition %d active exchange [%s, %s] is outside [%s, %s)", index, evidence.Active.WroteAt, reply.ReadAt, planned, h.stopped.Add(h.l.keep))
	}
}

func (s *lagScraper) requireNinthOwedZero(t *testing.T, from, to time.Time) {
	t.Helper()
	observations, _ := s.ninthObservations()
	var zero time.Time
	for _, observation := range observations {
		interval := observation.ninthInterval(from, to)
		if interval != "inside" {
			continue
		}
		for _, p := range observation.Partitions {
			if p.Partition != 0 {
				continue
			}
			if p.ScrapedSeconds == nil {
				if !zero.IsZero() {
					t.Errorf("partition 0's lag series is absent at %s after zero at %s: %+v", observation.At, zero, observation)
				}
				continue
			}
			if !p.Owned || !p.OwnerPresent || !p.Exported || *p.ScrapedSeconds != p.LagSeconds {
				t.Fatalf("partition 0's actual sample does not match its gauge computation: %+v", observation)
			}
			if *p.ScrapedSeconds != 0 {
				continue
			}
			if !p.Answered || p.Read.Outcome != scan.OwedNothing || p.Read.Answered != scan.OwedNothing || p.Read.NothingOwedAt.IsZero() || p.Read.NothingOwedStreamID == "" {
				t.Fatalf("partition 0's zero at %s has no actual answered nothing-owed read: %+v", observation.At, observation)
			}
			if zero.IsZero() {
				zero = observation.At
				logLongStopNinthReceipt(t, map[string]any{"origin": "answered-nothing-owed-zero-before-cutoff", "from": from, "cutoff": to, "scrape": observation})
			}
		}
	}
	if zero.IsZero() {
		t.Fatalf("no actual answered nothing-owed zero scrape between %s and %s", from, to)
	}
}

func TestMarksVLongStop9ObservationCutoffClassification(t *testing.T) {
	t.Parallel()
	from := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cutoff := from.Add(10 * time.Second)
	for _, row := range []struct {
		name       string
		start      time.Time
		completed  time.Time
		want       string
		wantInside bool
	}{
		{"inside", cutoff.Add(-time.Second), cutoff.Add(-time.Millisecond), "inside", true},
		{"cutoff-straddler", cutoff.Add(-time.Second), cutoff.Add(time.Millisecond), "straddles-cutoff", false},
		{"completes-at-cutoff", cutoff.Add(-time.Second), cutoff, "straddles-cutoff", false},
		{"starts-at-cutoff", cutoff, cutoff.Add(time.Second), "after", false},
		{"start-straddler", from.Add(-time.Second), from.Add(time.Second), "straddles-start", false},
		{"before", from.Add(-2 * time.Second), from.Add(-time.Second), "before", false},
		{"missing-completion", from.Add(time.Second), time.Time{}, "incomplete", false},
		{"reversed-completion", from.Add(time.Second), from, "incomplete", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			observation := lagScrapeObservation{
				At: row.start, GaugeAt: row.start.Add(time.Millisecond), CompletedAt: row.completed,
				Holder: "fanout-cutoff", Status: 200,
				Partitions: []partitionLagObservation{{
					Partition: 0, Owned: true, OwnerPresent: true, Term: 1,
					Read: scan.OwedRead{
						Outcome: scan.OwedNothing, Answered: scan.OwedNothing,
						NothingOwedAt: from, NothingOwedStreamID: "notifications-cutoff",
					},
					Answered: true, Exported: true, ScrapedSeconds: new(float64),
				}},
			}
			got := observation.ninthInterval(from, cutoff)
			if got != row.want || (got == "inside") != row.wantInside {
				t.Fatalf("answered-zero observation interval = %q, qualifies %t; want %q, qualifies %t", got, got == "inside", row.want, row.wantInside)
			}
		})
	}
}

const ninthPeriodicControl = "ENVOY_LONGSTOP9_PERIODIC_READ_CONTROL"

type ninthPeriodicCutoff struct {
	Origin          string    `json:"origin"`
	Mode            string    `json:"mode"`
	From            time.Time `json:"from"`
	Cutoff          time.Time `json:"cutoff"`
	PeriodicBegan   time.Time `json:"periodic_began"`
	PeriodicEnded   time.Time `json:"periodic_ended"`
	AfterScrapes    int       `json:"post_read_ordinary_scrapes"`
	Samples         int       `json:"partition_lag_samples"`
	ExpectedFailure string    `json:"expected_judge_failure"`
	AlreadyFailed   bool      `json:"already_failed"`
}

func TestMarksVLongStop9PeriodicReadDiscriminator(t *testing.T) {
	mode := os.Getenv(ninthPeriodicControl)
	if mode != "" {
		if mode != "healthy" && mode != "withheld" {
			t.Fatalf("%s=%q, want healthy or withheld", ninthPeriodicControl, mode)
		}
		ninthPeriodicReadControl(t, mode)
		return
	}
	for _, mode := range []string{"healthy", "withheld"} {
		t.Run(mode, func(t *testing.T) {
			stdout, stderr, err := testwait.RunChild(t, os.Args[0], 3*time.Minute,
				"^TestMarksVLongStop9PeriodicReadDiscriminator$", ninthPeriodicControl+"="+mode, "GO_TEST_WRAP=0")
			t.Logf("%s stdout:\n%s\nstderr:\n%s", mode, stdout, stderr)
			var receipt ninthPeriodicCutoff
			found := false
			for line := range strings.Lines(stdout) {
				_, body, ok := strings.Cut(line, "longstop9-passive ")
				if !ok {
					continue
				}
				var candidate ninthPeriodicCutoff
				if json.Unmarshal([]byte(body), &candidate) == nil && candidate.Origin == "periodic-read-control-cutoff" {
					if found {
						t.Fatal("the child reported more than one observation cutoff")
					}
					receipt, found = candidate, true
				}
			}
			if !found || receipt.Mode != mode || receipt.AlreadyFailed || receipt.AfterScrapes < 2 || receipt.Samples == 0 || !receipt.PeriodicEnded.After(receipt.PeriodicBegan) || !receipt.Cutoff.After(receipt.PeriodicEnded) {
				t.Fatalf("the child did not complete the declared periodic-read/scrape ordering: %+v, exit %v", receipt, err)
			}
			if mode == "healthy" {
				if err != nil || receipt.ExpectedFailure != "" {
					t.Fatalf("the healthy real periodic read and ordinary zero scrape failed: %v", err)
				}
				return
			}
			want := fmt.Sprintf("%s never read 0 between %s and %s", turnon.PartitionLagSeries, receipt.From.Format(time.RFC3339Nano), receipt.Cutoff.Format(time.RFC3339Nano))
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || receipt.ExpectedFailure != want || !strings.Contains(stdout, ": "+want+"\n") {
				t.Fatalf("withholding the periodic read did not expose the unchanged judge's exact missing-zero failure %q: %v", want, err)
			}
		})
	}
}

func ninthPeriodicReadControl(t *testing.T, mode string) {
	t.Helper()
	r := StartRig(t, RigOptions{})
	scraper := startNinthLagScraper(t, r.partitions)
	var from, cutoff time.Time
	defer func() { scraper.logNinthObservations(t, from, cutoff) }()
	_, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_mail", []byte(`{"test":"periodic read"}`))
	if err != nil {
		t.Fatalf("store the isolated control's source: %v", err)
	}
	h := &heldRun{r: r}
	opts := h.quietOptions()
	opts.Marks, opts.Settings.Marks = nil, false
	periodic := make(chan time.Time, 1)
	completed := make(chan time.Time, 1)
	permit := make(chan struct{})
	var release sync.Once
	unhold := func() { release.Do(func() { close(permit) }) }
	defer unhold()
	calls := 0
	var completion sync.Once
	opts.LagReadHooks.BeforeOwedInfo = func(ctx context.Context, partition uint32) (*bus.StreamStatus, error) {
		if partition != 0 {
			return nil, fmt.Errorf("isolated owed read names partition %d, want 0", partition)
		}
		calls++
		if calls == 1 {
			return nil, nil
		}
		if calls != 2 {
			return nil, errors.New("the isolated control reached another periodic read after its declared observation window")
		}
		periodic <- time.Now()
		select {
		case <-permit:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if mode == "withheld" {
			return nil, errors.New("the isolated control withholds the naturally due periodic owed read")
		}
		return nil, nil
	}
	opts.HoldHooks.Turn = func(_ context.Context, _ uint32, _ *scan.Partition) {
		if calls >= 2 {
			completion.Do(func() { completed <- time.Now() })
		}
	}
	from = time.Now()
	f := r.StartFanout(t, 0, opts)
	testwait.Until(t, f.Holder+" to own partition 0 with its owner pointer recorded", func() ([]uint32, bool) {
		owned := f.Owned()
		return owned, slices.Contains(owned, uint32(0)) && f.Owner(0) != nil
	})
	scraper.Watch(t, f)
	began := testwait.Receive(t, "the isolated owner's naturally due periodic owed read", periodic)
	observations, _ := scraper.ninthObservations()
	var hadSource bool
	for _, observation := range observations {
		for _, p := range observation.Partitions {
			if p.Partition == 0 && p.Answered && p.Read.Outcome == scan.OwedSource && p.Read.Answered == scan.OwedSource && p.ScrapedSeconds != nil && *p.ScrapedSeconds > 0 {
				hadSource = true
			}
		}
	}
	if !hadSource {
		t.Fatal("the isolated control retained no actual positive source-owed scrape before the periodic read")
	}
	status, err := r.Ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read the isolated stream's actual tail: %v", err)
	}
	checkpoint, found := checkpointRecord(t, r, 0)
	if !found || checkpoint.SourceStreamID != status.ID || checkpoint.SourceSeq < status.LastSequence || checkpoint.LowestHeldSeq != nil {
		t.Fatalf("the naturally due read did not reach a fully checkpointed no-producer stream: checkpoint=%+v found=%t status=%+v", checkpoint, found, status)
	}
	logLongStopNinthReceipt(t, map[string]any{
		"origin": "periodic-read-control-ordering", "mode": mode, "periodic_began": began,
		"checkpoint": checkpoint, "stream_status": status,
		"cutoff_rule": "after two ordinary scrape timestamps later than the next partition turn after the real periodic read returns",
		"limit":       "isolated observation necessity only; no before-collection or original ninth scheduler guarantee",
	})
	unhold()
	finished := testwait.Receive(t, "the partition turn after the periodic owed read publishes", completed)
	afterScrapes := testwait.UntilChanged(t, "two ordinary scrapes after the real periodic read returned", func() (int, bool, <-chan struct{}) {
		observations, changed := scraper.ninthObservations()
		count := 0
		for _, observation := range observations {
			if observation.At.After(finished) {
				count++
			}
		}
		return count, count >= 2, changed
	})
	cutoff = time.Now()
	if err := scraper.stopNinthObservation(); err != nil {
		t.Fatalf("the isolated control's ordinary scraper failed before its judge: %v", err)
	}
	samples := scraper.Samples()
	count := 0
	for _, sample := range samples {
		if name, _, _ := strings.Cut(sample.Series, "{"); name == turnon.PartitionLagSeries && !sample.At.Before(from) && sample.At.Before(cutoff) {
			count++
		}
	}
	statusAfter, err := r.Ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatalf("read the isolated stream at its observation cutoff: %v", err)
	}
	if statusAfter.ID != status.ID || statusAfter.LastSequence != status.LastSequence {
		t.Fatalf("the isolated stream produced a source during the read/scrape interval: before=%+v after=%+v", status, statusAfter)
	}
	logLongStopNinthReceipt(t, map[string]any{
		"origin": "periodic-read-control-stable-stream", "mode": mode,
		"before": status, "after": statusAfter, "cutoff": cutoff,
	})
	receipt := ninthPeriodicCutoff{
		Origin: "periodic-read-control-cutoff", Mode: mode, From: from, Cutoff: cutoff,
		PeriodicBegan: began, PeriodicEnded: finished, AfterScrapes: afterScrapes, Samples: count, AlreadyFailed: t.Failed(),
	}
	if mode == "withheld" {
		receipt.ExpectedFailure = fmt.Sprintf("%s never read 0 between %s and %s", turnon.PartitionLagSeries, from.Format(time.RFC3339Nano), cutoff.Format(time.RFC3339Nano))
	}
	logLongStopNinthReceipt(t, receipt)
	requireGaugeZero(t, samples, from, cutoff)
	scraper.requireNinthOwedZero(t, from, cutoff)
}

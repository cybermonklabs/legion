//go:build natslive

package markcheck

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type longStop struct{ keep, threshold time.Duration }

func longStopOf(s fanouttest.MarkSettings) longStop {
	return longStop{keep: s.NotificationsAge, threshold: s.NotificationsAge * 5 / 11}
}

func (l longStop) catchupArgs() []string {
	pass := (l.keep / 10).String()
	return []string{
		"-collection-refresh=" + (l.keep / 2).String(),
		"-collection-delete=" + l.keep.String(),
		"-collection-every=" + pass,
		"-collection-skip-window=" + pass,
		"-collection-pass-hour=" + pass,
		"-collection-marker-ttl=" + l.keep.String(),
	}
}

func (l longStop) firing(t *testing.T, samples []Sample, at ...time.Time) []bool {
	t.Helper()
	fired, err := FiringAt(LagRuleAt(vcopyRule(t, LagRule), l.threshold), samples, at)
	if err != nil {
		t.Fatalf("judge %s at %s over %d samples: %v", LagRule, l.threshold, len(samples), err)
	}
	return fired
}

func (l longStop) requireFiring(t *testing.T, what string, samples []Sample, want map[time.Time]bool) {
	t.Helper()
	at := slices.SortedFunc(maps.Keys(want), time.Time.Compare)
	fired := l.firing(t, samples, at...)
	for i, when := range at {
		if fired[i] != want[when] {
			t.Errorf("%s: %s at %s fired %t, want %t", what, LagRule, when.Format(time.RFC3339Nano), fired[i], want[when])
		}
	}
}

// allowMarkerTTLs gives envoy_context_records production's per-message TTLs, which the rig's bucket
// lacks, so catch-up's collection can store its delete markers with their Nats-TTL.
func allowMarkerTTLs(t *testing.T, r *Rig) {
	t.Helper()
	js := r.Ops.JetStream(store.ContextRecordsStream)
	s, err := js.Stream(testnats.Context(t), store.ContextRecordsStream)
	if err != nil {
		t.Fatalf("read %s's settings: %v", store.ContextRecordsStream, err)
	}
	cfg := s.CachedInfo().Config
	cfg.AllowMsgTTL = true
	if _, err := js.UpdateStream(testnats.Context(t), cfg); err != nil {
		t.Fatalf("allow per-message TTLs in %s: %v", store.ContextRecordsStream, err)
	}
}

func headCollected(t *testing.T, r *Rig, c *fanouttest.HeadContext) bool {
	t.Helper()
	key, err := native.ContextHeadKey(c.SID, c.Ctx)
	if err != nil {
		t.Fatalf("the head key of %s/%s: %v", c.SID, c.Ctx, err)
	}
	msg, err := r.Ops.Leader(store.ContextRecordsStream).LastBySubject(testnats.Context(t), store.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		return true
	}
	if err != nil {
		t.Fatalf("read %s's head key at its leader: %v", c.SID, err)
	}
	op := natsgo.Header(msg.Header).Get("KV-Operation")
	return op == "DEL" || op == "PURGE"
}

func awaitCollected(t *testing.T, r *Rig, what string, contexts []*fanouttest.HeadContext) {
	t.Helper()
	testwait.Until(t, what, func() ([]string, bool) {
		var kept []string
		for _, c := range contexts {
			if !headCollected(t, r, c) {
				kept = append(kept, c.SID+"/"+c.Ctx)
			}
		}
		return kept, len(kept) == 0
	})
}

func retireOwn(t *testing.T, r *Rig, contexts []*fanouttest.HeadContext) time.Time {
	t.Helper()
	var latest time.Time
	for _, c := range contexts {
		latest = laterOf(latest, sourceStoredAt(t, r, c.Retire()))
	}
	return latest
}

func requireStandsThrough(t *testing.T, r *Rig, what, sid string, n uint64, d time.Duration) {
	t.Helper()
	crcRequireNever(t, d, what, func() (string, bool) {
		rec, ok := r.Record(t, sid)
		return fmt.Sprintf("%s's record reads %+v (present %t), want its mark standing at N %d", sid, rec, ok, n), !ok || rec.Ended != nil || rec.N != n
	})
}

const standsFor = 10 * time.Second

var lagSeries = []string{turnon.PartitionLagSeries, service.EndsLagSeries, service.PartitionsConfiguredSeries, service.CopyUnhandledAgeSeries, listenerwire.FanoutStandingMarksSeries}

type lagScraper struct {
	operation     sync.Mutex
	mu            sync.Mutex
	target        *FanoutTarget
	samples       []Sample
	failed        error
	lagPartitions uint32
	observations  []lagScrapeObservation
	observed      chan struct{}
}

func startLagScraper(t *testing.T) *lagScraper {
	t.Helper()
	s := &lagScraper{}
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(LagScrapeEvery)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				s.scrape()
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-done
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.failed != nil {
			t.Errorf("the scraper of %v: %v", lagSeries, s.failed)
		}
	})
	return s
}

func (s *lagScraper) Watch(t *testing.T, f *Fanout) {
	s.operation.Lock()
	defer s.operation.Unlock()
	var target *FanoutTarget
	if f != nil {
		target = NewFanoutTarget(t, f)
		target.lagPartitions = s.lagPartitions
	}
	s.mu.Lock()
	s.target = target
	s.mu.Unlock()
	if target != nil {
		s.scrapeUnderOperation()
	}
}

func (s *lagScraper) scrape() {
	s.operation.Lock()
	defer s.operation.Unlock()
	s.scrapeUnderOperation()
}

func (s *lagScraper) scrapeUnderOperation() {
	s.mu.Lock()
	target := s.target
	s.mu.Unlock()
	if target == nil {
		return
	}
	at := time.Now()
	recorder := httptest.NewRecorder()
	if s.lagPartitions != 0 {
		target.lagAt, target.lagReads = time.Time{}, nil
	}
	target.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	var completed time.Time
	if s.lagPartitions != 0 {
		completed = time.Now()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var observation *lagScrapeObservation
	if s.lagPartitions != 0 {
		s.observations = append(s.observations, lagScrapeObservation{
			At: at, GaugeAt: target.lagAt, CompletedAt: completed, Holder: target.f.Holder,
			Status: recorder.Code, Partitions: target.lagReads,
		})
		observation = &s.observations[len(s.observations)-1]
		if s.observed != nil {
			close(s.observed)
			s.observed = make(chan struct{})
		}
	}
	if recorder.Code != http.StatusOK {
		s.failed = fmt.Errorf("the scrape target answered %d: %s", recorder.Code, recorder.Body.String())
		if observation != nil {
			observation.Error = s.failed.Error()
		}
		return
	}
	for line := range strings.Lines(recorder.Body.String()) {
		fields := strings.Fields(line)
		if len(fields) < 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if name, _, _ := strings.Cut(fields[0], "{"); !slices.Contains(lagSeries, name) {
			continue
		}
		value, err := strconv.ParseFloat(fields[1], 64)
		if err != nil {
			s.failed = fmt.Errorf("the line %q holds no value: %w", line, err)
			if observation != nil {
				observation.Error = s.failed.Error()
			}
			return
		}
		s.samples = append(s.samples, Sample{Series: fields[0], At: at, Value: value})
		if observation != nil {
			for i := range observation.Partitions {
				p := &observation.Partitions[i]
				if fields[0] == turnon.PartitionLagSeries+`{partition="`+listenerwire.PartitionToken(p.Partition)+`"}` {
					p.ScrapedSeconds = new(value)
				}
			}
		}
	}
}

func (s *lagScraper) Samples() []Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.samples)
}

func seriesLabels(t *testing.T, series string) (string, map[string]string) {
	t.Helper()
	name, rest, _ := strings.Cut(series, "{")
	labels := map[string]string{}
	for pair := range strings.SplitSeq(strings.TrimSuffix(rest, "}"), ",") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		unquoted, err := strconv.Unquote(v)
		if err != nil {
			t.Fatalf("%s's label %s=%s is not quoted", name, k, v)
		}
		labels[k] = unquoted
	}
	return name, labels
}

var partitionForm = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

func requireLagLabels(t *testing.T, samples []Sample, partitions uint32) {
	t.Helper()
	seen := map[string]map[string]bool{turnon.PartitionLagSeries: {}, service.EndsLagSeries: {}}
	for _, s := range samples {
		name, labels := seriesLabels(t, s.Series)
		switch name {
		case service.PartitionsConfiguredSeries:
			if s.Value != float64(partitions) {
				t.Errorf("%s reads %g at %s, want the rig's partition count %d", name, s.Value, s.At.Format(time.RFC3339Nano), partitions)
				return
			}
		case turnon.PartitionLagSeries, service.EndsLagSeries:
			p := labels["partition"]
			n, err := strconv.ParseUint(p, 10, 32)
			if !partitionForm.MatchString(p) || err != nil || n >= uint64(partitions) {
				t.Errorf("%s carries the partition label %q, want a partition's number below %d in base 10 with no sign and no leading zero", s.Series, p, partitions)
				return
			}
			seen[name][p] = true
		}
	}
	gauge, ends := seen[turnon.PartitionLagSeries], seen[service.EndsLagSeries]
	if len(gauge) == 0 || len(ends) == 0 || !slices.Equal(slices.Sorted(maps.Keys(gauge)), slices.Sorted(maps.Keys(ends))) {
		t.Errorf("the scrape's partition labels of %s are %v and of %s %v, want the same partitions in the same form", turnon.PartitionLagSeries, slices.Sorted(maps.Keys(gauge)), service.EndsLagSeries, slices.Sorted(maps.Keys(ends)))
	}
}

func lastReport(t *testing.T, samples []Sample, partition uint32, before time.Time) (time.Time, time.Duration) {
	t.Helper()
	token := listenerwire.PartitionToken(partition)
	var at time.Time
	for _, s := range samples {
		if name, labels := seriesLabels(t, s.Series); name == service.EndsLagSeries && labels["partition"] == token && s.At.Before(before) {
			at = laterOf(at, s.At)
		}
	}
	if at.IsZero() {
		t.Fatalf("no scrape before %s reported partition %d's lag on ends", before.Format(time.RFC3339Nano), partition)
	}
	var lag float64
	for _, s := range samples {
		if name, labels := seriesLabels(t, s.Series); s.At.Equal(at) && labels["partition"] == token && (name == service.EndsLagSeries || name == turnon.PartitionLagSeries) {
			lag = max(lag, s.Value)
		}
	}
	return at, time.Duration(lag * float64(time.Second))
}

func requireNoUnhandledHour(t *testing.T, r *Rig, what string, samples []Sample) {
	t.Helper()
	alert := unhandledHour(t, r.Settings)
	for _, s := range samples {
		if name, _ := seriesLabels(t, s.Series); name == service.CopyUnhandledAgeSeries && s.Value > alert {
			t.Errorf("%s: %s reads %g at %s, above envoy_marks_copy_unhandled_hour's %g", what, name, s.Value, s.At.Format(time.RFC3339Nano), alert)
			return
		}
	}
}

func awaitStandingCount(t *testing.T, s *lagScraper, f *Fanout, sid string, n float64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to count %g standing marks, %s's among them", listenerwire.FanoutStandingMarksSeries, n, sid), func() (string, bool) {
		samples := s.Samples()
		var last *Sample
		for i := range samples {
			if samples[i].Series == listenerwire.FanoutStandingMarksSeries {
				last = &samples[i]
			}
		}
		marks, err := f.StandingMarks()
		if err != nil || last == nil {
			return fmt.Sprintf("last sample %v, standing marks %v (%v)", last, marks, err), false
		}
		named := slices.ContainsFunc(marks, func(m service.StandingMark) bool { return m.SID == sid })
		return fmt.Sprintf("the count reads %g, the standing marks %+v", last.Value, marks), last.Value == n && named
	})
}

const longStopRole = "implementer"

func TestMarksVLongStop1(t *testing.T) {
	t.Parallel()
	longStopFirst(t, true)
}

func TestMarksVLongStop1NoRole(t *testing.T) {
	t.Parallel()
	longStopFirst(t, false)
}

func longStopFirst(t *testing.T, role bool) {
	t.Helper()
	const (
		sessionA = "ses_longstop_a"
		sessionB = "ses_longstop_b"
	)
	r := StartRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	ctx := testnats.Context(t)
	scraper := startLagScraper(t)
	a := r.StartFanout(t, 0, r.FanoutOptions("fanout-a"))
	r.AwaitMarksOn(t, a)
	scraper.Watch(t, a)
	allowMarkerTTLs(t, r)
	r.StartCatchup(t, l.catchupArgs()...)
	roles := r.StartRoleServices(t, 1)[0]

	contexts := map[string][]*fanouttest.HeadContext{}
	var marked uint64
	for _, sid := range []string{sessionA, sessionB} {
		contexts[sid] = []*fanouttest.HeadContext{r.Context(sid, 1, 1), r.Context(sid, 2, 1)}
		for _, c := range contexts[sid] {
			c.Register()
			r.AwaitItems(t, "the registration", c, native.MarkerRegistration)
		}
		id, p := r.Mark(t, sid, 1, 1)
		if answer := r.AwaitAnswer(t, sid, id); answer.Applied == nil {
			t.Fatalf("the mark of %s is answered %+v, want applied", sid, answer.MarkAnswer)
		}
		marked = max(marked, p)
	}
	r.AwaitCheckpointPast(t, 0, marked)

	scraper.Watch(t, nil)
	a.Stop(t)
	stopped := time.Now()
	retiredA := retireOwn(t, r, contexts[sessionA])
	awaitCollected(t, r, "catch-up to collect A's heads once the keep passed", contexts[sessionA])
	t.Logf("A retired its contexts at %s; catch-up collected their heads %s later", retiredA.Format(time.RFC3339Nano), time.Since(retiredA))
	retiredB := retireOwn(t, r, contexts[sessionB])
	if role {
		if _, err := roles.StoreRoleMessage(ctx, Project, longStopRole, alpha, SenderSession, native.FanoutMsgIDPrefix+freshID(t), []byte(`{"test":"for A's role"}`)); err != nil {
			t.Fatalf("store the role message for A's role: %v", err)
		}
	}
	if since := time.Since(retiredB); since >= l.keep {
		t.Fatalf("fan-out starts %s after B's retirement, not before it is older than the keep %s", since, l.keep)
	}

	b := r.StartFanout(t, 0, r.FanoutOptions("fanout-b"))
	started := time.Now()
	scraper.Watch(t, b)
	r.AwaitMarksOn(t, b)
	requireEnded(t, "B's own retirement while fan-out was stopped", endAnswered(t, r, "at fan-out's start", sessionB, "", native.MarkEndCaseC, 1), native.MarkEndCaseC, 1)
	endedAt(t, r, "B's own retirement while fan-out was stopped", sessionB, native.MarkEndCaseC, 1)
	requireStandsThrough(t, r, "after fan-out's start, A's heads collected", sessionA, 1, standsFor)

	if !role {
		awaitStandingCount(t, scraper, b, sessionA, 1)
		requireLagLabels(t, scraper.Samples(), 1)
		return
	}
	requireNoUnhandledHour(t, r, "A's retired contexts take no copies", scraper.Samples())
	if _, err := fanouttest.NewOperator(t, r.Rig, 0, r.Ops).End(ctx, nativeaccounts.RigOwner, sessionA, 2, fanouttest.OwnerActor, 1); err != nil {
		t.Fatalf("the operator's end of A's mark: %v", err)
	}
	requireEnded(t, "the operator's end of A's mark by its .op key", endAnswered(t, r, "once the operator ends A's mark", sessionA, endKey(t, sessionA, true), native.MarkEndCaseB, 2), native.MarkEndCaseB, 2)
	endedAt(t, r, "the operator's end of A's mark by its .op key", sessionA, native.MarkEndCaseB, 2)

	samples := scraper.Samples()
	requireLagLabels(t, samples, 1)
	reported, lag := lastReport(t, samples, 0, stopped)
	due := reported.Add(l.threshold - lag)
	keepPasses := retiredA.Add(l.keep)
	before, after, late := due.Add(-LagRuleMargin-judgeStep), due.Add(2*judgeStep), keepPasses.Add(-5*judgeStep)
	if !late.Before(started) || !after.Before(late) {
		t.Fatalf("fan-out started at %s, and the alert is judged at %s and %s; want both while fan-out stood stopped", started.Format(time.RFC3339Nano), after.Format(time.RFC3339Nano), late.Format(time.RFC3339Nano))
	}
	l.requireFiring(t, "while fan-out stood stopped and exported no series", samples, map[time.Time]bool{before: false, after: true, late: true})
}

type heldRun struct {
	r                         *Rig
	l                         longStop
	scraper                   *lagScraper
	contexts                  []*fanouttest.HeadContext
	f                         *Fanout
	holders                   int
	stopped, retired, started time.Time
}

const heldSession = "ses_longstop_held"

func startHeldRun(t *testing.T, o RigOptions) *heldRun {
	t.Helper()
	r := StartRig(t, o)
	h := &heldRun{r: r, l: longStopOf(r.Settings), scraper: startLagScraper(t)}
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

func (h *heldRun) holder() string {
	h.holders++
	return "fanout-" + strconv.Itoa(h.holders)
}

func (h *heldRun) quietOptions() service.Options {
	opts := h.r.FanoutOptions(h.holder())
	opts.AuthorityPassEvery = 10 * time.Minute
	opts.FenceRefreshEvery = 10 * time.Minute
	return opts
}

func (h *heldRun) start(t *testing.T, opts service.Options, prepare ...func(*testnats.Proxy)) *Fanout {
	t.Helper()
	f := h.r.StartFanout(t, 0, opts, prepare...)
	h.scraper.Watch(t, f)
	return f
}

func (h *heldRun) stop(t *testing.T) {
	t.Helper()
	h.scraper.Watch(t, nil)
	h.f.Stop(t)
	h.stopped = time.Now()
	h.retired = retireOwn(t, h.r, h.contexts)
}

func (h *heldRun) startLate(t *testing.T, opts service.Options, prepare ...func(*testnats.Proxy)) {
	t.Helper()
	at := h.stopped.Add(h.l.keep - h.l.threshold + h.l.threshold/5)
	testwait.Span(t, time.Until(at), "fan-out stays stopped until S + K - T and a fifth of T")
	h.f = h.start(t, opts, prepare...)
	h.started = time.Now()
	if h.started.Sub(h.stopped) >= h.l.keep {
		t.Fatalf("fan-out started %s after S, not before S + K, %s", h.started.Sub(h.stopped), h.l.keep)
	}
}

func (h *heldRun) restart(t *testing.T, opts service.Options, prepare ...func(*testnats.Proxy)) {
	t.Helper()
	h.scraper.Watch(t, nil)
	h.f.Stop(t)
	h.f = h.start(t, opts, prepare...)
}

func (h *heldRun) awaitCollected(t *testing.T) {
	t.Helper()
	awaitCollected(t, h.r, "catch-up to collect A's heads once the keep passed", h.contexts)
	if since := time.Since(h.stopped); since < h.l.keep {
		t.Fatalf("catch-up collected A's heads %s after S, before the keep %s passed", since, h.l.keep)
	}
}

func (h *heldRun) awaitGate(t *testing.T, what string, on bool) {
	t.Helper()
	testwait.Until(t, what, func() (scan.GateAnswer, bool) {
		answer := crcGate(t, h.f, 0)
		_, open := answer.(scan.On)
		return answer, answer != nil && open == on
	})
}

func (h *heldRun) requireHeldPass(t *testing.T, ended time.Time) {
	t.Helper()
	if h.started.Sub(h.stopped) <= h.l.threshold {
		t.Fatalf("fan-out started %s after S, not more than T, %s", h.started.Sub(h.stopped), h.l.threshold)
	}
	if !ended.After(h.stopped.Add(h.l.keep)) {
		t.Fatalf("the holds ended %s after S, before S + K: the keep passed under no hold", ended.Sub(h.stopped))
	}
	requireStandsThrough(t, h.r, "after the holds ended", heldSession, 1, standsFor)
	samples := h.scraper.Samples()
	requireLagLabels(t, samples, 1)
	zeroFrom := requireGaugeZero(t, samples, h.started, ended)
	var at []time.Time
	for when := h.started.Truncate(judgeStep).Add(judgeStep); when.Before(ended); when = when.Add(judgeStep) {
		at = append(at, when)
	}
	fired := h.l.firing(t, samples, at...)
	for i, when := range at {
		if !fired[i] {
			t.Errorf("%s is quiet at %s, %s after S and %s after fan-out's start, while a hold on ends stood (the gauge reads 0 from %s)", LagRule, when.Format(time.RFC3339Nano), when.Sub(h.stopped), when.Sub(h.started), zeroFrom.Format(time.RFC3339Nano))
			return
		}
	}
}

func requireGaugeZero(t *testing.T, samples []Sample, from, to time.Time) time.Time {
	t.Helper()
	var zero time.Time
	var count int
	var least, greatest float64
	for _, s := range samples {
		if name, _ := seriesLabels(t, s.Series); name != turnon.PartitionLagSeries || s.At.Before(from) || !s.At.Before(to) {
			continue
		}
		if count == 0 {
			least, greatest = s.Value, s.Value
		} else {
			least, greatest = min(least, s.Value), max(greatest, s.Value)
		}
		count++
		switch {
		case s.Value == 0 && zero.IsZero():
			zero = s.At
		case s.Value != 0 && !zero.IsZero():
			t.Errorf("%s reads %g at %s, after it read 0 from %s while the hold stood", s.Series, s.Value, s.At.Format(time.RFC3339Nano), zero.Format(time.RFC3339Nano))
			return zero
		}
	}
	if zero.IsZero() {
		t.Logf("%s samples between %s and %s: count=%d min=%g max=%g", turnon.PartitionLagSeries, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano), count, least, greatest)
		t.Fatalf("%s never read 0 between %s and %s", turnon.PartitionLagSeries, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano))
	}
	return zero
}

func TestMarksVLongStop2(t *testing.T) {
	t.Parallel()
	h := startHeldRun(t, RigOptions{MarksMaxBytes: 64 << 10})
	h.stop(t)
	filler := h.r.FillMarks(t)
	identity := h.r.StreamIdentity(t, "KV_"+native.MarksBucket) + "-2"
	fanouttest.Reidentify(t, h.r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	h.startLate(t, h.quietOptions())
	h.awaitGate(t, "the start's reconcile gate to hold ends under envoy_session_marks' new identity", false)
	identity += "-3"
	fanouttest.Reidentify(t, h.r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	h.restart(t, h.quietOptions())
	h.awaitGate(t, "the restarted replica's gate to hold ends", false)
	h.awaitCollected(t)
	owner := h.f.Owner(0)
	var read scan.OwedRead
	var answered bool
	if owner != nil {
		read, answered = owner.LastOwedRead()
	}
	checkpoint, found := checkpointRecord(t, h.r, 0)
	status, err := h.r.Ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	t.Logf("before FreeMarks: owner=%p owed=%+v answered=%t checkpoint=%+v found=%t notifications=%+v error=%v", owner, read, answered, checkpoint, found, status, err)
	if found && err == nil {
		for seq, through := checkpoint.SourceSeq, status.LastSequence; seq < through; {
			seq++
			message, err := h.r.Ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, seq)
			if err != nil {
				t.Logf("before FreeMarks source: seq=%d error=%v", seq, err)
				continue
			}
			t.Logf("before FreeMarks source: seq=%d subject=%q stored=%s kv-operation=%q marker=%q", message.Sequence, message.Subject, message.Time.Format(time.RFC3339Nano), message.Header["KV-Operation"], message.Header[native.HeaderMarker])
		}
	}
	h.r.FreeMarks(t, filler)
	h.r.AwaitMarksOn(t, h.f)
	h.requireHeldPass(t, time.Now())
}

func TestMarksVLongStop3(t *testing.T) {
	t.Parallel()
	h := startHeldRun(t, RigOptions{})
	h.stop(t)
	record := h.undecodable(t)
	h.startLate(t, h.quietOptions())
	h.awaitMarkheld(t, true)
	h.restart(t, h.quietOptions())
	h.awaitMarkheld(t, true)
	h.awaitCollected(t)
	owner := h.f.Owner(0)
	var read scan.OwedRead
	var answered bool
	if owner != nil {
		read, answered = owner.LastOwedRead()
	}
	checkpoint, found := checkpointRecord(t, h.r, 0)
	status, err := h.r.Ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	t.Logf("before mark repair: owner=%p owed=%+v answered=%t checkpoint=%+v found=%t notifications=%+v error=%v", owner, read, answered, checkpoint, found, status, err)
	if found && err == nil {
		for seq, through := checkpoint.SourceSeq, status.LastSequence; seq < through; {
			seq++
			message, err := h.r.Ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, seq)
			if err != nil {
				t.Logf("before mark repair source: seq=%d error=%v", seq, err)
				continue
			}
			t.Logf("before mark repair source: seq=%d subject=%q stored=%s kv-operation=%q marker=%q", message.Sequence, message.Subject, message.Time.Format(time.RFC3339Nano), message.Header["KV-Operation"], message.Header[native.HeaderMarker])
		}
	}
	vcopyPut(t, h.r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, record)
	h.awaitMarkheld(t, false)
	h.requireHeldPass(t, time.Now())
}

func (h *heldRun) undecodable(t *testing.T) []byte {
	t.Helper()
	record, ok := vcopyRawKey(t, h.r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession)
	if !ok {
		t.Fatalf("%s has no record to make undecodable", heldSession)
	}
	vcopyPut(t, h.r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, vcopyUndecodable)
	return record
}

func (h *heldRun) awaitMarkheld(t *testing.T, held bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("markheld.%s held %t", heldSession, held), func() (bool, bool) {
		_, ok := vcopyRawKey(t, h.r, native.FanoutBucket, native.MarkHeldKeyPrefix+heldSession)
		return ok, ok == held
	})
}

func checkpointRecord(t *testing.T, r *Rig, partition uint32) (listenerwire.FanoutCheckpoint, bool) {
	t.Helper()
	msg, ok := r.FanoutAt(t, listenerwire.CheckpointKey(partition))
	if !ok {
		return listenerwire.FanoutCheckpoint{}, false
	}
	return decoded(t, "partition "+listenerwire.PartitionToken(partition)+"'s checkpoint", msg, listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint]), true
}

func awaitFrontier(t *testing.T, r *Rig, what string, partition uint32) time.Time {
	t.Helper()
	return testwait.Until(t, what, func() (time.Time, bool) {
		c, ok := checkpointRecord(t, r, partition)
		return c.EndsFrontierAt, ok && !c.EndsFrontierAt.IsZero()
	})
}

func checkpointWrites(t *testing.T, kw *KeyWatch, partition uint32) []struct {
	At         time.Time
	Checkpoint listenerwire.FanoutCheckpoint
} {
	t.Helper()
	var out []struct {
		At         time.Time
		Checkpoint listenerwire.FanoutCheckpoint
	}
	key := native.FanoutBucket + "/" + listenerwire.CheckpointKey(partition)
	for _, w := range kw.Seen() {
		if w.Key != key || w.Header.Get("KV-Operation") != "" {
			continue
		}
		c, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](w.Data)
		if err != nil {
			t.Fatalf("decode the checkpoint written at %s: %v", w.At.Format(time.RFC3339Nano), err)
		}
		out = append(out, struct {
			At         time.Time
			Checkpoint listenerwire.FanoutCheckpoint
		}{w.At, c})
	}
	return out
}

type settleGate struct {
	reached, released, settled chan struct{}
	reach, release, settle     sync.Once
}

func newSettleGate(t *testing.T) *settleGate {
	g := &settleGate{reached: make(chan struct{}), released: make(chan struct{}), settled: make(chan struct{})}
	t.Cleanup(g.Release)
	return g
}

func (g *settleGate) Release() { g.release.Do(func() { close(g.released) }) }

func (g *settleGate) options(opts service.Options) service.Options {
	opts.LagReadHooks.BeforeReconcileSession = func(sid string) {
		if sid == heldSession {
			g.reach.Do(func() { close(g.reached) })
			<-g.released
		}
	}
	opts.LagReadHooks.ReconcileSettled = func(sid string) {
		if sid == heldSession {
			g.settle.Do(func() { close(g.settled) })
		}
	}
	return opts
}

func (h *heldRun) crashRestart(t *testing.T, opts service.Options, release func()) {
	t.Helper()
	h.scraper.Watch(t, nil)
	h.f.Crash(t, release)
	h.f = h.start(t, opts)
}

func TestMarksVLongStop4(t *testing.T) {
	t.Parallel()
	h := startHeldRun(t, RigOptions{})
	h.stop(t)
	first := newSettleGate(t)
	defer first.Release()
	h.startLate(t, first.options(h.quietOptions()))
	testwait.Receive(t, "the start's reconcile to hold A's session before it settles it", first.reached)
	second := newSettleGate(t)
	defer second.Release()
	h.crashRestart(t, second.options(h.quietOptions()), first.Release)
	testwait.Receive(t, "the restarted replica's reconcile to hold A's session before it settles it", second.reached)
	h.awaitCollected(t)
	ended := time.Now()
	second.Release()
	testwait.Receive(t, "the reconcile to settle A's session", second.settled)
	h.requireHeldPass(t, ended)
}

func TestMarksVLongStop5(t *testing.T) {
	t.Parallel()
	h := startHeldRun(t, RigOptions{})
	h.stop(t)
	snap := fanouttest.SnapshotBucket(t, h.r.Ops, native.MarksBucket)
	h.undecodable(t)
	h.startLate(t, h.quietOptions())
	h.awaitMarkheld(t, true)
	shut := h.f.Proxy.DropPublishes("$KV." + native.MarksBucket + "." + native.ReconcileGenKey)
	defer shut.Release()
	identity := h.r.StreamIdentity(t, "KV_"+native.MarksBucket) + "-gate"
	fanouttest.Reidentify(t, h.r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	h.awaitGate(t, "the gate under envoy_session_marks' new identity to hold ends", false)
	fanouttest.RestoreMarks(t, h.r.Ops, snap, fanouttest.RestoreMarksOptions{MarksAlone: true})
	h.awaitMarkheld(t, false)
	h.awaitGate(t, "the gate to hold ends still once A's own hold ended", false)
	h.awaitCollected(t)
	ended := time.Now()
	shut.Release()
	h.r.AwaitMarksOn(t, h.f)
	h.requireHeldPass(t, ended)
}

func TestMarksVLongStop7(t *testing.T) {
	t.Parallel()
	h := startHeldRun(t, RigOptions{MarksMaxBytes: 64 << 10})
	h.stop(t)
	filler := h.r.FillMarks(t)
	identity := h.r.StreamIdentity(t, "KV_"+native.MarksBucket) + "-2"
	fanouttest.Reidentify(t, h.r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	h.startLate(t, h.quietOptions())
	h.awaitGate(t, "the start's reconcile gate to hold ends under envoy_session_marks' new identity", false)
	h.scraper.Watch(t, nil)
	h.f.Stop(t)
	fanoutIdentity := h.r.StreamIdentity(t, "KV_"+native.FanoutBucket) + "-empty"
	fanouttest.RecreateBucket(t, h.r.Ops, native.FanoutBucket, h.r.partitions, fanoutIdentity, "long-stop-empty-"+fanoutIdentity)
	if since := time.Since(h.stopped); since >= h.l.keep {
		t.Fatalf("envoy_fanout's empty start came %s after S, not before S + K", since)
	}
	h.f = h.start(t, h.quietOptions())
	h.awaitGate(t, "the restarted replica's gate to hold ends after the empty start", false)
	h.awaitCollected(t)
	ended := time.Now()
	h.r.FreeMarks(t, filler)
	h.r.AwaitMarksOn(t, h.f)
	h.requireHeldPass(t, ended)
}

func TestMarksVLongStop8(t *testing.T) {
	t.Parallel()
	const sessionC = "ses_longstop_c"
	h := startHeldRun(t, RigOptions{})
	c := h.r.Context(sessionC, 1, 1)
	registerContexts(t, h.r, c)
	_, p := h.r.MarkApplied(t, sessionC, 1, 1)
	h.r.AwaitCheckpointPast(t, 0, p)
	h.stop(t)
	record := h.undecodable(t)
	h.startLate(t, h.quietOptions())
	h.awaitMarkheld(t, true)
	h.restart(t, h.quietOptions())
	h.awaitMarkheld(t, true)
	h.awaitCollected(t)
	ended := time.Now()
	vcopyPut(t, h.r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, record)
	h.awaitMarkheld(t, false)
	released := time.Now()
	h.requireHeldPass(t, ended)
	seq, err := h.r.Senders.Daemon(testnats.Context(t), sessionC, []byte(`{"test":"a source once A's hold ended"}`))
	if err != nil {
		t.Fatalf("store a source of %s: %v", sessionC, err)
	}
	h.r.AwaitCheckpointPast(t, 0, seq)
	testwait.Until(t, "a commit with no hold standing to leave the frontier out", func() (listenerwire.FanoutCheckpoint, bool) {
		cp, ok := checkpointRecord(t, h.r, 0)
		return cp, ok && cp.SourceSeq >= seq && cp.EndsFrontierAt.IsZero()
	})
	vcopyPut(t, h.r, native.MarksBucket, native.MarkRecordKeyPrefix+sessionC, vcopyUndecodable)
	h.r.Mark(t, sessionC, 1, 2)
	testwait.Until(t, "C's hold to begin", func() (bool, bool) {
		_, ok := vcopyRawKey(t, h.r, native.FanoutBucket, native.MarkHeldKeyPrefix+sessionC)
		return ok, ok
	})
	heldFrom := time.Now()
	frontier := awaitFrontier(t, h.r, "the checkpoint record to carry a frontier again from C's hold on", 0)
	if frontier.Before(released) {
		t.Errorf("C's hold set the frontier %s, before A's hold ended at %s", frontier.Format(time.RFC3339Nano), released.Format(time.RFC3339Nano))
	}
	testwait.Span(t, standsFor, "C stays held")
	for _, s := range h.scraper.Samples() {
		name, labels := seriesLabels(t, s.Series)
		if name != service.EndsLagSeries || labels["partition"] != "0" || s.At.Before(heldFrom.Add(2*LagScrapeEvery)) {
			continue
		}
		want := s.At.Sub(frontier).Seconds()
		if s.Value <= 0 || s.Value < want-2 || s.Value > want+2 {
			t.Errorf("while C is held the lag on ends reads %g at %s, want above 0 and counted from the frontier %s, about %.1f", s.Value, s.At.Format(time.RFC3339Nano), frontier.Format(time.RFC3339Nano), want)
			return
		}
	}
}

func longStopNinth(t *testing.T, restarts int) {
	t.Helper()
	h := startNinthHeldRun(t)
	var ended time.Time
	defer func() { h.scraper.logNinthObservations(t, h.started, ended) }()
	h.stop(t)
	record := h.undecodable(t)
	var sources []uint64
	for i := range 3 * 16 {
		seq, err := h.r.Senders.Daemon(testnats.Context(t), "ses_longstop_mail", []byte(`{"test":"many `+strconv.Itoa(i)+`"}`))
		if err != nil {
			t.Fatalf("store message %d: %v", i, err)
		}
		sources = append(sources, seq)
	}
	retirement := lastRetirementSource(t, h)
	stored := sourceStoredAt(t, h.r, retirement)
	receipts := newLongStopNinthReceipts(t, h.r, restarts)
	defer receipts.capture(t)
	listing := newVcopyHold(t)
	defer listing.Release()
	listed := func(opts service.Options) service.Options {
		opts.LagReadHooks.BeforeMarkcopyListing = listing.wait
		return opts
	}
	planned := h.stopped.Add(h.l.threshold + h.l.threshold/5)
	logLongStopNinthReceipt(t, map[string]any{
		"origin": "planned-first-start", "stopped": h.stopped, "planned": planned,
		"threshold": h.l.threshold, "keep": h.l.keep,
	})
	testwait.Span(t, time.Until(planned), "the ninth's fan-out stays stopped until S + T and a fifth of T")
	starting := time.Now()
	h.f = h.start(t, listed(h.quietOptions()), func(*testnats.Proxy) {
		receipts.baseline(t, h.r, 0, "stopped; ordinary storage connected, before KeepPinned and service.Run start the actual first acquisition")
	})
	h.started = time.Now()
	logLongStopNinthReceipt(t, map[string]any{
		"origin": "actual-first-start", "planned": planned, "starting": starting, "started": h.started,
		"earliest": h.stopped.Add(h.l.threshold), "latest": h.stopped.Add(h.l.keep),
	})
	if starting.Before(planned) || h.started.Sub(h.stopped) >= h.l.keep {
		t.Fatalf("the ninth's fan-out start [%s, %s] is outside [%s, %s)", starting, h.started, planned, h.stopped.Add(h.l.keep))
	}
	listing.await(t, "the start's reconcile to be held before its markcopy.* listing returns")
	h.r.AwaitCheckpointPast(t, 0, max(retirement, sources[len(sources)-1]))
	receipts.noteFirstAcquisition(t, h.r, h.f)
	noteNinthAcquisitionBounds(t, h, receipts, planned)
	for restart := range restarts {
		previous := listing
		listing = newVcopyHold(t)
		defer listing.Release()
		receipts.baseline(t, h.r, restart+1, "unknown; this read precedes the crash while the previous replica still runs")
		h.crashRestart(t, listed(h.quietOptions()), previous.Release)
		listing.await(t, "the restarted replica's reconcile to be held before its listing returns")
		h.r.AwaitCheckpointPast(t, 0, retirement)
		receipts.noteAcquisition(t, h.r, h.f)
		noteNinthAcquisitionBounds(t, h, receipts, planned)
	}
	listing.Release()
	h.awaitMarkheld(t, true)
	h.awaitCollected(t)
	ended = time.Now()
	receipts.cutoff(t, ended)
	vcopyPut(t, h.r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, record)
	h.awaitMarkheld(t, false)
	h.requireHeldPass(t, ended)
	h.scraper.requireNinthOwedZero(t, h.started, ended)
	receipts.requireFrontiers(t, receipts.checkpoints(t), stored)
}

func lastRetirementSource(t *testing.T, h *heldRun) uint64 {
	t.Helper()
	var last uint64
	for _, c := range h.contexts {
		last = max(last, c.Landed())
	}
	return last
}

func TestMarksVLongStop9(t *testing.T) {
	t.Parallel()
	longStopNinth(t, 0)
}

func TestMarksVLongStop9Restarts(t *testing.T) {
	t.Parallel()
	longStopNinth(t, 2)
}

func TestMarksVLongStop12(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	scraper := startLagScraper(t)
	writes := fanouttest.NewMarkHooks()
	f := r.StartFanout(t, 0, r.HookedFanoutOptions("fanout-a", CopyHooks{Writes: writes}))
	r.AwaitMarksOn(t, f)
	scraper.Watch(t, f)
	contexts := []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, contexts...)
	r.MarkApplied(t, heldSession, 1, 1)
	hold := writes.HoldRecordWrite(heldSession)
	defer hold.Release()
	_, p := r.Mark(t, heldSession, 1, 2)
	testwait.Receive(t, "the new mark's record write to be held", hold.Held())
	marked := sourceStoredAt(t, r, p)
	var last uint64
	for i := range 16 + 4 {
		seq, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_mail", []byte(`{"test":"past the batch bound `+strconv.Itoa(i)+`"}`))
		if err != nil {
			t.Fatalf("store message %d: %v", i, err)
		}
		last = seq
	}
	r.AwaitCheckpointPast(t, 0, last)
	bound := time.Now()
	retired := retireOwn(t, r, contexts)
	frontier := awaitFrontier(t, r, "the commit past the batch bound to carry the frontier of the held write", 0)
	if frontier.After(marked) {
		t.Errorf("the held write's frontier is %s, after the new mark's source stored at %s", frontier.Format(time.RFC3339Nano), marked.Format(time.RFC3339Nano))
	}
	firesBy := frontier.Add(l.threshold + 2*judgeStep)
	testwait.Span(t, time.Until(firesBy.Add(LagScrapeEvery)), "the lag on ends to pass T while the write is held")
	if since := time.Since(retired); since >= l.keep {
		t.Fatalf("the write is released %s after A's retirement, not before it is older than K", since)
	}
	samples := scraper.Samples()
	l.requireFiring(t, "while the new mark's write is held", samples, map[time.Time]bool{firesBy: true})
	if !firesBy.Before(bound.Add(l.keep)) {
		t.Errorf("the alert is judged firing at %s, not before S + K, %s", firesBy.Format(time.RFC3339Nano), bound.Add(l.keep).Format(time.RFC3339Nano))
	}
	for _, s := range samples {
		name, labels := seriesLabels(t, s.Series)
		if name != service.EndsLagSeries || labels["partition"] != "0" || s.At.Before(bound.Add(2*LagScrapeEvery)) {
			continue
		}
		if from := s.At.Sub(marked).Seconds(); s.Value < from-2 {
			t.Errorf("past the batch bound the lag on ends reads %g at %s, want it counted from at or before the new mark's source, at least %.1f", s.Value, s.At.Format(time.RFC3339Nano), from)
			return
		}
	}
	requireLagLabels(t, samples, 1)
	hold.Release()
	requireEnded(t, "A's own retirement once the write's outcome settles", endAnswered(t, r, "once the write settles", heldSession, "", native.MarkEndCaseC, 2), native.MarkEndCaseC, 2)
	endedAt(t, r, "A's own retirement once the write's outcome settles", heldSession, native.MarkEndCaseC, 2)
}

func TestMarksVLongStop14(t *testing.T) {
	t.Parallel()
	r, f := startOwnerRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	scraper := startLagScraper(t)
	scraper.Watch(t, f)
	c := r.Context(heldSession, 1, 1)
	registerContexts(t, r, c)
	r.MarkApplied(t, heldSession, 1, 1)
	_, release := fanouttest.UndecodedAuthorityHead(t, r.Ops, f.Proxy, heldSession, fanouttest.Unanswered, vrAuthority(2, false, Project, "P6"))
	t.Cleanup(release)
	retireOwn(t, r, []*fanouttest.HeadContext{c})
	frontier := awaitFrontier(t, r, "the wait of A's end (c) on the held read to carry the frontier", 0)
	firesBy := frontier.Add(l.threshold + 2*judgeStep)
	testwait.Span(t, time.Until(firesBy.Add(LagScrapeEvery)), "the lag on ends to pass T while the read is held")
	requireStands(t, r, "while the read is held", heldSession, 1)
	l.requireFiring(t, "while the authority read is held", scraper.Samples(), map[time.Time]bool{firesBy: true})
	release()
	requireEnded(t, "A's own retirement once the read names another binding", endAnswered(t, r, "once the read answers", heldSession, "", native.MarkEndCaseC, 1), native.MarkEndCaseC, 1)
	testwait.Until(t, "the frontier to clear once end (c) applied", func() (listenerwire.FanoutCheckpoint, bool) {
		cp, ok := checkpointRecord(t, r, 0)
		return cp, ok && cp.EndsFrontierAt.IsZero()
	})
	requireLagLabels(t, scraper.Samples(), 1)
}

type longStopTurns struct {
	calls chan func(context.Context, *scan.Partition)
}

func newLongStopTurns() *longStopTurns {
	return &longStopTurns{calls: make(chan func(context.Context, *scan.Partition))}
}

func (c *longStopTurns) turn(ctx context.Context, partition uint32, p *scan.Partition) {
	if partition != 0 {
		return
	}
	for {
		select {
		case call := <-c.calls:
			call(ctx, p)
		default:
			return
		}
	}
}

func (c *longStopTurns) call(t *testing.T, f func(context.Context, *scan.Partition)) {
	t.Helper()
	done := make(chan struct{})
	select {
	case c.calls <- func(ctx context.Context, p *scan.Partition) {
		defer close(done)
		f(ctx, p)
	}:
	case <-testwait.Context(t).Done():
		t.Fatal("no turn of partition 0 took the test call")
	}
	testwait.Receive(t, "partition 0 to finish the test call", done)
}

func restoreNotificationsAt(t *testing.T, r *Rig, snapshot testnats.StreamSnapshot) listenerwire.RecoveryLink {
	t.Helper()
	ctx := testnats.Context(t)
	js := r.Ops.JetStream(bus.Stream)
	if err := js.DeleteStream(ctx, bus.Stream); err != nil {
		t.Fatalf("delete the notification stream before its restore: %v", err)
	}
	if err := testnats.RestoreStream(ctx, r.Ops.Conn(bus.Stream), bus.Stream, snapshot); err != nil {
		t.Fatalf("restore the notification stream: %v", err)
	}
	legacy, err := r.Ops.Conn(bus.Stream).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the restored notification stream: %v", err)
	}
	testnats.AwaitStreamCopies(t, legacy, bus.Stream, 3)
	identity := r.StreamIdentity(t, bus.Stream) + "-restored"
	link := fanouttest.ReidentifyNotifications(t, r.Ops, identity, "long-stop-"+identity)
	for partition := range r.partitions {
		if _, err := js.CreateConsumer(ctx, bus.Stream, scan.ConsumerConfig(partition)); err != nil {
			t.Fatalf("restore partition %d's notification durable: %v", partition, err)
		}
	}
	config := topology.CatchupRetirementsFixedSettings().Config
	if _, err := legacy.AddConsumer(bus.Stream, &config, natsgo.Context(ctx)); err != nil {
		t.Fatalf("restore catch-up's retirement durable: %v", err)
	}
	return link
}

func TestRestoreNotificationsAtReusesTheKeptSequence(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	first, err := r.Senders.Daemon(testnats.Context(t), "ses_restore_first", []byte(`{"before":"snapshot"}`))
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), r.Ops.Conn(bus.Stream), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	discarded, err := r.Senders.Daemon(testnats.Context(t), "ses_restore_second", []byte(`{"after":"snapshot"}`))
	if err != nil {
		t.Fatal(err)
	}
	link := restoreNotificationsAt(t, r, snapshot)
	reused, err := r.Senders.Daemon(testnats.Context(t), "ses_restore_third", []byte(`{"new":"source"}`))
	if err != nil {
		t.Fatal(err)
	}
	if discarded != first+1 || reused != discarded {
		t.Fatalf("snapshot through %d, discarded %d, restored write %d: want the discarded sequence reused", first, discarded, reused)
	}
	got, err := r.Ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, reused)
	if err != nil || string(got.Data) != `{"new":"source"}` {
		t.Fatalf("reused sequence %d holds %q (%v), want the new source", reused, got.Data, err)
	}
	status, err := r.Ops.Leader(bus.Stream).StreamStatus(testnats.Context(t), bus.Stream, "")
	if err != nil {
		t.Fatal(err)
	}
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupRecoveryRecord]([]byte(status.Metadata[listenerwire.CatchupRecoveryMetadataPrefix+link.To]))
	if err != nil || record.StreamID != link.To || record.PreviousStreamID != link.From || record.RestoredThrough != first {
		t.Fatalf("the recovery record is %+v (%v), want the new identity %s from %s through %d", record, err, link.To, link.From, first)
	}
}

func TestMarksVLongStop13(t *testing.T) {
	t.Parallel()
	h := startHeldRun(t, RigOptions{})
	h.f.Stop(t)
	h.scraper.Watch(t, nil)
	turns := newLongStopTurns()
	var inject atomic.Bool
	var faults fanouttest.StoredTimeFaults
	var injected time.Time
	opts := h.r.FanoutOptions(h.holder())
	opts.HoldHooks.Turn = turns.turn
	opts.LagReadHooks.BeforeStoredTime = faults.Hook(opts.Settings.Holder)
	opts.LagReadHooks.BeforeOwedInfo = func(ctx context.Context, _ uint32) (*bus.StreamStatus, error) {
		if !inject.Swap(false) {
			return nil, nil
		}
		status, err := h.r.Ops.Leader(bus.Stream).StreamStatus(ctx, bus.Stream, "")
		if err != nil {
			return nil, err
		}
		injected = status.ServerTime.Add(3 * contracts.ClockSkewBound / 2)
		status.ServerTime = injected
		return &status, nil
	}
	h.f = h.start(t, opts)
	h.r.AwaitMarksOn(t, h.f)
	var stored time.Time
	testwait.Until(t, "a nothing-owed answer before the new source and A's hold", func() (scan.OwedRead, bool) {
		var read scan.OwedRead
		var readErr error
		turns.call(t, func(ctx context.Context, p *scan.Partition) {
			inject.Store(true)
			read, readErr = p.ReadOwedNow(ctx)
			if readErr != nil || read.Outcome != scan.OwedNothing {
				return
			}
			fanouttest.FailStoredTimeReads(t, &faults, opts.Settings.Holder)
			seq, err := h.r.Senders.Daemon(ctx, "ses_longstop_skew", []byte(`{"test":"after the nothing-owed answer"}`))
			if err != nil {
				t.Errorf("publish the source after the nothing-owed answer: %v", err)
				return
			}
			stored = sourceStoredAt(t, h.r, seq)
			h.undecodable(t)
			h.r.Mark(t, heldSession, 1, 1)
		})
		return read, readErr == nil && read.Outcome == scan.OwedNothing
	})
	if ahead := injected.Sub(stored); ahead <= contracts.ClockSkewBound || ahead >= 2*contracts.ClockSkewBound {
		t.Fatalf("the answer's server time leads the source by %s, want more than one bound and less than two", ahead)
	}
	h.awaitMarkheld(t, true)
	frontier := awaitFrontier(t, h.r, "the failed read to use the last nothing-owed answer", 0)
	if frontier.After(stored) {
		t.Errorf("the frontier %s is after the next source's stored time %s", frontier, stored)
	}
	if want := injected.Add(-2 * contracts.ClockSkewBound); !frontier.Equal(want) {
		t.Errorf("the frontier is %s, want the last answer's server time less twice the bound, %s", frontier, want)
	}
	fires := stored.Add(h.l.threshold + 2*judgeStep)
	testwait.Span(t, time.Until(fires.Add(LagScrapeEvery)), "the next source's lag to pass T while the reads fail")
	h.l.requireFiring(t, "once the next source's lag passes T", h.scraper.Samples(), map[time.Time]bool{fires: true})
	requireLagLabels(t, h.scraper.Samples(), 1)
}

func TestMarksVLongStop6(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	h := &heldRun{r: r, l: l, scraper: startLagScraper(t)}
	allowMarkerTTLs(t, r)
	r.StartCatchup(t, l.catchupArgs()...)

	writes := fanouttest.NewMarkHooks()
	var armPause atomic.Bool
	var holdReads atomic.Bool
	reads := newVcopyHold(t)
	defer reads.Release()
	paused, resumeA := make(chan struct{}), make(chan struct{})
	var pauseOnce, resumeOnce sync.Once
	releaseA := func() { resumeOnce.Do(func() { close(resumeA) }) }
	defer releaseA()
	optsA := r.HookedFanoutOptions(h.holder(), CopyHooks{
		Writes: writes,
		Hold: scan.HoldHooks{
			Turn: func(_ context.Context, partition uint32, _ *scan.Partition) {
				if partition == 0 && armPause.Load() {
					pauseOnce.Do(func() { close(paused) })
					<-resumeA
				}
			},
		},
	})
	a := r.StartFanout(t, 0, optsA)
	r.AwaitMarksOn(t, a)
	h.scraper.Watch(t, a)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	holdCreate := writes.HoldRecordWrite(heldSession)
	defer holdCreate.Release()
	_, p := r.Mark(t, heldSession, 1, 1)
	testwait.Receive(t, "the deposed owner's create of A to be held after its copy", holdCreate.Held())
	for i := range vcopyPastBound {
		if _, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_6_filler", []byte(`{"test":"past bound `+strconv.Itoa(i)+`"}`)); err != nil {
			t.Fatalf("store filler %d: %v", i, err)
		}
	}
	r.AwaitCheckpointPast(t, 0, p)

	h.scraper.Watch(t, nil)
	armPause.Store(true)
	testwait.Receive(t, "the deposed owner's partition loop to pause", paused)
	refuseLive := a.Proxy.RefuseRequests("$KV."+topology.FanoutLivenessBucket+"."+store.LivenessKey(0), "")
	defer refuseLive.Release()
	testwait.Until(t, "the deposed owner's liveness key to age out", func() (bool, bool) {
		_, ok := vcopyRawKey(t, r, topology.FanoutLivenessBucket, store.LivenessKey(0))
		return ok, !ok
	})
	h.stopped = time.Now()
	h.retired = retireOwn(t, r, h.contexts)

	awaitPendingWrittenBack := func(what string) {
		t.Helper()
		testwait.Until(t, what, func() (marks.Pending, bool) {
			owner := h.f.Owner(0)
			if owner == nil {
				return nil, false
			}
			pending := owner.MarkPending(heldSession)
			_, ok := pending.(marks.PendingWrittenBack)
			return pending, ok
		})
		if _, ok := vcopyRawKey(t, r, native.FanoutBucket, native.MarkHeldKeyPrefix+heldSession); ok {
			t.Fatalf("%s: markheld.%s stands, want A held pending instead", what, heldSession)
		}
	}

	h.startLate(t, h.quietOptions())
	awaitPendingWrittenBack("the takeover's reconcile to leave A's view pending")
	opts := h.quietOptions()
	opts.Marks.TestHooks = &service.MarksTestHooks{Writes: store.MarkWriteHooks{AfterRecordRead: func(sid string) {
		if sid == heldSession && holdReads.Load() {
			reads.wait()
		}
	}}}
	h.restart(t, opts)
	awaitPendingWrittenBack("the restarted replica to keep A's view pending")
	frontier := awaitFrontier(t, r, "the running owner to carry the ends frontier", 0)

	cpWatch := &KeyWatch{}
	r.WatchKeys(t, cpWatch, native.FanoutBucket, listenerwire.CheckpointKey(0))
	depCommits := a.Proxy.RecordPublishes("$KV." + topology.FanoutStateBucket + "." + listenerwire.CheckpointKey(0))

	holdReads.Store(true)
	holdCreate.Release()
	releaseA()
	testwait.Until(t, "the deposed owner's create of A to land", func() (native.MarkRecord, bool) {
		rec, ok := r.Record(t, heldSession)
		return rec, ok && rec.N == 1
	})
	reads.await(t, "the current owner's pending re-read after A's create landed")
	testwait.Until(t, "the deposed owner to try a checkpoint commit without a frontier", func() (int, bool) {
		n := len(depCommits.Publishes())
		return n, n > 0
	})
	testwait.Until(t, "the owner-key condition to stop the deposed owner", func() ([]uint32, bool) {
		if cp, ok := checkpointRecord(t, r, 0); ok && cp.EndsFrontierAt.IsZero() {
			t.Fatalf("the deposed owner's commit cleared the frontier: checkpoint is %+v", cp)
		}
		owned := a.Owned()
		return owned, len(owned) == 0
	})
	for _, w := range checkpointWrites(t, cpWatch, 0) {
		if w.Checkpoint.EndsFrontierAt.IsZero() {
			t.Fatalf("a checkpoint commit at %s cleared the frontier while A stayed pending: %+v", w.At.Format(time.RFC3339Nano), w.Checkpoint)
		}
	}
	if cp, ok := checkpointRecord(t, r, 0); !ok || !cp.EndsFrontierAt.Equal(frontier) {
		t.Fatalf("after the deposed owner's loop ran, checkpoint is %+v (found %t), want frontier %s kept", cp, ok, frontier.Format(time.RFC3339Nano))
	}

	h.awaitCollected(t)
	awaitPendingWrittenBack("after collection and the deposed owner's loop, A remains pending")
	ended := time.Now()
	reads.Release()
	testwait.Until(t, "A's pending view to settle from the landed create", func() (marks.Pending, bool) {
		owner := h.f.Owner(0)
		if owner == nil {
			return nil, false
		}
		pending := owner.MarkPending(heldSession)
		_, settled := pending.(marks.NotPending)
		return pending, settled
	})
	h.requireHeldPass(t, ended)
}

// The checkpoint write stands in for INFRA-8633's part (8); the session hold itself uses HoldSession.
func plantLowestHeld(t *testing.T, r *Rig, seq uint64) {
	t.Helper()
	cp, ok := checkpointRecord(t, r, 0)
	if !ok {
		t.Fatal("partition 0 has no committed checkpoint to name a held source in")
	}
	cp.LowestHeldStreamID = r.StreamIdentity(t, bus.Stream)
	cp.LowestHeldSeq = &seq
	value, err := listenerwire.EncodeFanout(cp)
	if err != nil {
		t.Fatalf("encode the checkpoint naming the held source %d: %v", seq, err)
	}
	vcopyPut(t, r, native.FanoutBucket, listenerwire.CheckpointKey(0), value)
}

func setupHeldD(t *testing.T, r *Rig, turns *longStopTurns) (*fanouttest.HeadContext, uint64, time.Time) {
	t.Helper()
	const sessionD = "ses_longstop_d"
	dCtx := r.Context(sessionD, 1, 1)
	registerContexts(t, r, dCtx)
	heldSeq, heldAt := holdDSource(t, r, turns, dCtx)
	return dCtx, heldSeq, heldAt
}

func holdDSource(t *testing.T, r *Rig, turns *longStopTurns, dCtx *fanouttest.HeadContext) (uint64, time.Time) {
	t.Helper()
	var heldSeq uint64
	turns.call(t, func(ctx context.Context, p *scan.Partition) {
		var err error
		heldSeq, err = r.Senders.Daemon(ctx, dCtx.SID, []byte(`{"test":"D held source"}`))
		if err != nil {
			t.Errorf("publish D's held source: %v", err)
			return
		}
		p.HoldSession(dCtx.SID, protocol.HoldUnavailable, dCtx.Ctx, protocol.Position{StreamID: p.Identity(), Seq: heldSeq}, time.Now())
	})
	heldAt := sourceStoredAt(t, r, heldSeq)
	afterSeq, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_after_d", []byte(`{"test":"after D held source"}`))
	if err != nil {
		t.Fatalf("publish a source after D's held source: %v", err)
	}
	r.AwaitCheckpointPast(t, 0, afterSeq)
	return heldSeq, heldAt
}

func TestMarksVLongStop10(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	h := &heldRun{r: r, l: l, scraper: startLagScraper(t)}
	turns1 := newLongStopTurns()
	opts1 := r.FanoutOptions(h.holder())
	opts1.HoldHooks.Turn = turns1.turn
	h.f = h.start(t, opts1)
	r.AwaitMarksOn(t, h.f)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	_, p := r.MarkApplied(t, heldSession, 1, 1)
	r.AwaitCheckpointPast(t, 0, p)
	dCtx, heldSeq, heldAt := setupHeldD(t, r, turns1)

	h.stop(t)
	if since := h.stopped.Sub(heldAt); since >= l.threshold/2 {
		t.Fatalf("D's hold began %s before S, want within T/2 (%s)", since, l.threshold/2)
	}
	record := h.undecodable(t)
	plantLowestHeld(t, r, heldSeq)

	turns2 := newLongStopTurns()
	opts2 := r.FanoutOptions(h.holder())
	opts2.HoldHooks.Turn = turns2.turn
	startAt := h.stopped.Add(l.keep - l.threshold)
	testwait.Span(t, time.Until(startAt), "fan-out stays stopped until S + K - T")
	h.f = h.start(t, opts2)
	h.started = time.Now()
	h.awaitMarkheld(t, true)
	frontier := awaitFrontier(t, r, "A's hold to set the ends frontier from D's held source", 0)
	if frontier.After(heldAt) {
		t.Fatalf("the frontier is %s, after D's held source stored at %s", frontier.Format(time.RFC3339Nano), heldAt.Format(time.RFC3339Nano))
	}
	firesBy := laterOf(h.started.Add(2*LagScrapeEvery), heldAt.Add(l.threshold+2*judgeStep))
	testwait.Span(t, time.Until(firesBy.Add(LagScrapeEvery)), "the alert to fire before D's hold ends")
	if since := time.Since(heldAt); since >= l.keep {
		t.Fatalf("D's hold ends %s after D's source, not before K (%s)", since, l.keep)
	}
	turns2.call(t, func(_ context.Context, p *scan.Partition) {
		p.EndHoldCause(dCtx.SID, protocol.HoldUnavailable, dCtx.Ctx)
	})
	afterRelease, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_after_release", []byte(`{"test":"after D released"}`))
	if err != nil {
		t.Fatalf("publish a source after D's release: %v", err)
	}
	r.AwaitCheckpointPast(t, 0, afterRelease)
	releasedAt := time.Now()
	testwait.Span(t, standsFor, "A stays held after D's source is released")
	ended := time.Now()
	if cp, ok := checkpointRecord(t, r, 0); !ok || !cp.EndsFrontierAt.Equal(frontier) {
		t.Fatalf("after D's release, checkpoint is %+v (found %t), want frontier %s kept", cp, ok, frontier.Format(time.RFC3339Nano))
	}
	samples := h.scraper.Samples()
	for _, s := range samples {
		name, labels := seriesLabels(t, s.Series)
		if name != service.EndsLagSeries || labels["partition"] != "0" || s.At.Before(releasedAt) || !s.At.Before(ended) {
			continue
		}
		want := s.At.Sub(frontier).Seconds()
		if s.Value < want-2 || s.Value > want+2 {
			t.Errorf("after D's release the lag on ends reads %g at %s, want it counted from %s (~%.1f)", s.Value, s.At.Format(time.RFC3339Nano), frontier.Format(time.RFC3339Nano), want)
			break
		}
	}
	l.requireFiring(t, "before and after D's source is released while A stays held", samples, map[time.Time]bool{
		firesBy:                    true,
		ended.Add(-LagScrapeEvery): true,
	})
	requireLagLabels(t, samples, 1)
	vcopyPut(t, r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, record)
	h.awaitMarkheld(t, false)
}

func TestMarksVLongStop10ReadsFail(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	h := &heldRun{r: r, l: l, scraper: startLagScraper(t)}
	turns1 := newLongStopTurns()
	opts1 := r.FanoutOptions(h.holder())
	opts1.HoldHooks.Turn = turns1.turn
	h.f = h.start(t, opts1)
	r.AwaitMarksOn(t, h.f)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	_, p := r.MarkApplied(t, heldSession, 1, 1)
	r.AwaitCheckpointPast(t, 0, p)
	_, heldSeq, heldAt := setupHeldD(t, r, turns1)

	h.scraper.Watch(t, nil)
	h.f.Stop(t)
	plantLowestHeld(t, r, heldSeq)

	holder := h.holder()
	var faults fanouttest.StoredTimeFaults
	var reads atomic.Int32
	opts2 := r.FanoutOptions(holder)
	answer := fanouttest.FailStoredTimeReads(t, &faults, holder)
	failHook := faults.Hook(holder)
	opts2.LagReadHooks.BeforeStoredTime = func(ctx context.Context, partition uint32, seq uint64) error {
		if reads.Add(1) == 1 {
			return nil
		}
		return failHook(ctx, partition, seq)
	}
	h.f = h.start(t, opts2)
	r.AwaitMarksOn(t, h.f)
	testwait.Until(t, "the activation's hold to end with no frontier carried", func() (listenerwire.FanoutCheckpoint, bool) {
		cp, ok := checkpointRecord(t, r, 0)
		return cp, ok && cp.EndsFrontierAt.IsZero()
	})
	if read, ok := h.f.Owner(0).LastOwedRead(); !ok || read.Answered != scan.OwedSource || read.Seq != heldSeq {
		t.Fatalf("the new owner's last answered read is %+v (answered %t), want D's held source %d", read, ok, heldSeq)
	}
	record := h.undecodable(t)
	r.Mark(t, heldSession, 1, 1)
	h.awaitMarkheld(t, true)
	frontier := awaitFrontier(t, r, "A's hold under failed reads to take the acquisition read's held source time", 0)
	if !frontier.Equal(heldAt) {
		t.Fatalf("the frontier is %s, want D's held source stored time %s", frontier.Format(time.RFC3339Nano), heldAt.Format(time.RFC3339Nano))
	}
	firesBy := heldAt.Add(l.threshold + 2*judgeStep)
	testwait.Span(t, time.Until(firesBy.Add(LagScrapeEvery)), "the alert to fire while stored-time reads fail")
	samples := h.scraper.Samples()
	l.requireFiring(t, "while stored-time reads fail after the takeover", samples, map[time.Time]bool{firesBy: true})
	requireLagLabels(t, samples, 1)
	answer()
	vcopyPut(t, r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, record)
	h.awaitMarkheld(t, false)
}

func TestMarksVLongStop10ReadsFailFromTakeover(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	h := &heldRun{r: r, l: l, scraper: startLagScraper(t)}
	turns1 := newLongStopTurns()
	opts1 := r.FanoutOptions(h.holder())
	opts1.HoldHooks.Turn = turns1.turn
	h.f = h.start(t, opts1)
	r.AwaitMarksOn(t, h.f)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	_, p := r.MarkApplied(t, heldSession, 1, 1)
	r.AwaitCheckpointPast(t, 0, p)
	dCtx, heldSeq, heldAt := setupHeldD(t, r, turns1)

	h.scraper.Watch(t, nil)
	h.f.Stop(t)
	record := h.undecodable(t)
	plantLowestHeld(t, r, heldSeq)

	holder := h.holder()
	var faults fanouttest.StoredTimeFaults
	answer := fanouttest.FailStoredTimeReads(t, &faults, holder)
	turns2 := newLongStopTurns()
	opts2 := r.FanoutOptions(holder)
	opts2.HoldHooks.Turn = turns2.turn
	opts2.LagReadHooks.BeforeStoredTime = faults.Hook(holder)
	h.f = h.start(t, opts2)
	h.awaitMarkheld(t, true)
	frontier := awaitFrontier(t, r, "A's hold with no answered read to set EarliestFrontierAt", 0)
	if !frontier.Equal(marks.EarliestFrontierAt) {
		t.Fatalf("while reads fail from the takeover on, frontier is %s, want EarliestFrontierAt %s", frontier, marks.EarliestFrontierAt)
	}
	turns2.call(t, func(_ context.Context, p *scan.Partition) {
		p.EndHoldCause(dCtx.SID, protocol.HoldUnavailable, dCtx.Ctx)
	})
	afterRelease, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_10_4_after", []byte(`{"test":"nothing owed"}`))
	if err != nil {
		t.Fatalf("publish a source after D's release: %v", err)
	}
	r.AwaitCheckpointPast(t, 0, afterRelease)
	testwait.Span(t, time.Until(heldAt.Add(l.threshold+2*judgeStep)), "D's source to be older than T before reads answer")
	whileFailing := time.Now()
	if since := whileFailing.Sub(heldAt); since >= l.keep {
		t.Fatalf("reads answer %s after D's source, not before K (%s)", since, l.keep)
	}
	answer()
	moved := testwait.Until(t, "the frontier to move once from EarliestFrontierAt to D's held source time", func() (time.Time, bool) {
		cp, ok := checkpointRecord(t, r, 0)
		return cp.EndsFrontierAt, ok && !cp.EndsFrontierAt.IsZero() && !cp.EndsFrontierAt.Equal(marks.EarliestFrontierAt)
	})
	if !moved.Equal(heldAt) {
		t.Fatalf("once reads answered, the frontier moved to %s, want D's held source stored time %s", moved.Format(time.RFC3339Nano), heldAt.Format(time.RFC3339Nano))
	}
	testwait.Span(t, 5*time.Second, "the alert to stay firing after the move")
	afterMove := time.Now()
	samples := h.scraper.Samples()
	l.requireFiring(t, "while reads failed and after the frontier moved to D's source", samples, map[time.Time]bool{
		whileFailing:                   true,
		afterMove.Add(-LagScrapeEvery): true,
	})
	requireLagLabels(t, samples, 1)
	vcopyPut(t, r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, record)
	h.awaitMarkheld(t, false)
}

func TestMarksVLongStop10NewIdentity(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	h := &heldRun{r: r, l: l, scraper: startLagScraper(t)}
	turns1 := newLongStopTurns()
	opts1 := r.FanoutOptions(h.holder())
	opts1.HoldHooks.Turn = turns1.turn
	h.f = h.start(t, opts1)
	r.AwaitMarksOn(t, h.f)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	_, p := r.MarkApplied(t, heldSession, 1, 1)
	r.AwaitCheckpointPast(t, 0, p)

	h.scraper.Watch(t, nil)
	h.f.Stop(t)

	holder := h.holder()
	var faults fanouttest.StoredTimeFaults
	answer := fanouttest.FailStoredTimeReads(t, &faults, holder)
	var refuseInfo atomic.Bool
	refuseInfo.Store(true)
	var storedReads atomic.Int32
	failStoredTime := faults.Hook(holder)
	turns2 := newLongStopTurns()
	opts2 := r.FanoutOptions(holder)
	opts2.AuthorityPassEvery = 10 * time.Minute
	opts2.FenceRefreshEvery = 10 * time.Minute
	opts2.HoldHooks.Turn = turns2.turn
	opts2.LagReadHooks.BeforeOwedInfo = func(context.Context, uint32) (*bus.StreamStatus, error) {
		if refuseInfo.Load() {
			return nil, errors.New("the test refuses owed info while the partition may owe nothing")
		}
		return nil, nil
	}
	opts2.LagReadHooks.BeforeStoredTime = func(ctx context.Context, partition uint32, seq uint64) error {
		storedReads.Add(1)
		return failStoredTime(ctx, partition, seq)
	}
	h.f = h.start(t, opts2)
	r.AwaitMarksOn(t, h.f)
	testwait.Until(t, "the activation's hold to end with no frontier carried", func() (listenerwire.FanoutCheckpoint, bool) {
		cp, ok := checkpointRecord(t, r, 0)
		return cp, ok && cp.EndsFrontierAt.IsZero()
	})
	var ownerBefore *scan.Partition
	turns2.call(t, func(_ context.Context, p *scan.Partition) {
		ownerBefore = p
	})
	if read, ok := ownerBefore.LastOwedRead(); ok || read.Answered != scan.OwedUnknown {
		t.Fatalf("before D's source, the observer has an answered owed read %+v (answered %t)", read, ok)
	}

	dCtx := r.Context("ses_longstop_d", 1, 1)
	registerContexts(t, r, dCtx)
	oldIdentity := r.StreamIdentity(t, bus.Stream)
	ownerKey := fanouttest.OwnerKey(t, r.Ops, 0)
	fence, err := r.Ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.CopyFenceSubject(0))
	if err != nil {
		t.Fatalf("read the observer's copy fence before the snapshot: %v", err)
	}
	fenceExpires := fence.Time.Add(r.Settings.NotificationsAge)
	requireObserver := func(what string) {
		t.Helper()
		if owner := h.f.Owner(0); owner != ownerBefore {
			t.Fatalf("%s: partition 0 re-activated, replacing the observing owner", what)
		}
		key := fanouttest.OwnerKey(t, r.Ops, 0)
		if key.Term != ownerKey.Term || key.Holder != holder || key.CopyFenceSeq != fence.Sequence {
			t.Fatalf("%s: owner key is %+v, want holder %s at term %d with copy fence %d", what, key, holder, ownerKey.Term, fence.Sequence)
		}
		current, err := r.Ops.Leader(bus.Stream).LastBySubject(testnats.Context(t), bus.Stream, native.CopyFenceSubject(0))
		if err != nil {
			t.Fatalf("%s: read the observer's actual copy fence: %v", what, err)
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutFence](current.Data)
		if err != nil || current.Sequence != fence.Sequence || value.Term != ownerKey.Term || value.Holder != holder {
			t.Fatalf("%s: copy fence is %+v (%v) at %d, want %s at term %d and sequence %d", what, value, err, current.Sequence, holder, ownerKey.Term, fence.Sequence)
		}
		if !time.Now().Before(fenceExpires) {
			t.Fatalf("%s: the snapshotted copy fence expired at %s", what, fenceExpires.Format(time.RFC3339Nano))
		}
	}
	requireObserver("before the snapshot")
	snap, err := testnats.SnapshotStream(testnats.Context(t), r.Ops.Conn(bus.Stream), bus.Stream)
	if err != nil {
		t.Fatalf("snapshot %s after the observer acquired and before D's source: %v", bus.Stream, err)
	}
	heldSeq, heldAt := holdDSource(t, r, turns2, dCtx)
	requireHeldPair := func(what string, withoutFrontier bool) {
		t.Helper()
		cp, ok := checkpointRecord(t, r, 0)
		if !ok || cp.SourceSeq <= heldSeq || cp.LowestHeldStreamID != oldIdentity || cp.LowestHeldSeq == nil || *cp.LowestHeldSeq != heldSeq {
			t.Fatalf("%s: committed checkpoint is %+v (found %t), want D's held source %s/%d below its committed source", what, cp, ok, oldIdentity, heldSeq)
		}
		if withoutFrontier && !cp.EndsFrontierAt.IsZero() {
			t.Fatalf("%s: checkpoint carries frontier %s before A's hold", what, cp.EndsFrontierAt)
		}
	}
	requireHeldPair("after D's source and a later source committed", true)
	refuseInfo.Store(false)
	record := h.undecodable(t)
	r.Mark(t, heldSession, 1, 1)
	h.awaitMarkheld(t, true)
	frontier := awaitFrontier(t, r, "A's hold with no answered read to set EarliestFrontierAt", 0)
	if !frontier.Equal(marks.EarliestFrontierAt) {
		t.Fatalf("while reads fail, frontier is %s, want EarliestFrontierAt", frontier)
	}
	requireHeldPair("when A's hold began", false)
	testwait.Until(t, "a real owed-info read to reach the refused stored-time read while A and D are held", func() (int32, bool) {
		attempts := storedReads.Load()
		return attempts, attempts > 0
	})
	if read, ok := ownerBefore.LastOwedRead(); ok || read.Answered != scan.OwedUnknown || storedReads.Load() == 0 {
		t.Fatalf("when A's hold began, the observer's owed read is %+v (answered %t) after %d stored-time attempts, want a real failed stored-time read and no answered read", read, ok, storedReads.Load())
	}
	refuseInfo.Store(true)
	turns2.call(t, func(_ context.Context, p *scan.Partition) {
		p.EndHoldCause(dCtx.SID, protocol.HoldUnavailable, dCtx.Ctx)
	})
	afterRelease, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_10_5_after", []byte(`{"test":"after D released"}`))
	if err != nil {
		t.Fatalf("publish a source after D's release: %v", err)
	}
	r.AwaitCheckpointPast(t, 0, afterRelease)
	testwait.Span(t, time.Until(heldAt.Add(l.threshold+2*judgeStep)), "D's source to be older than T before the restore and reads answer")
	whileFailing := time.Now()
	if since := whileFailing.Sub(heldAt); since >= l.keep {
		t.Fatalf("the restore begins %s after D's source, not before K (%s)", since, l.keep)
	}
	l.requireFiring(t, "while reads fail before the restore", h.scraper.Samples(), map[time.Time]bool{whileFailing: true})
	requireObserver("before the writer hold")
	renewed := fanouttest.AwaitRenewal(t, r.Ops, 0)
	fanouttest.RequireRenewal(t, r.Ops, 0, holder, ownerKey.Term)
	reconnects := h.f.conn.Stats().Reconnects
	h.f.Proxy.Cut()
	h.f.Proxy.RefuseConnects()
	defer h.f.Proxy.Restore()
	testwait.Until(t, "the observer's storage connection to drop for the restore", func() (natsgo.Status, bool) {
		status := h.f.conn.Status()
		return status, status != natsgo.CONNECTED
	})
	link := restoreNotificationsAt(t, r, snap)
	if link.From != oldIdentity || link.To == oldIdentity || r.StreamIdentity(t, bus.Stream) != link.To {
		t.Fatalf("the real restore produced recovery link %+v, want %s replaced by a new stream identity", link, oldIdentity)
	}
	const replacement = `{"test":"replacement source at kept sequence"}`
	for seq := uint64(0); seq < heldSeq; {
		seq, err = r.Senders.Daemon(testnats.Context(t), "ses_longstop_10_5_new", []byte(replacement))
		if err != nil {
			t.Fatalf("publish replacement source into restored %s: %v", bus.Stream, err)
		}
	}
	reused, err := r.Ops.Leader(bus.Stream).MessageAt(testnats.Context(t), bus.Stream, heldSeq)
	if err != nil || string(reused.Data) != replacement {
		t.Fatalf("restored sequence %d holds %q (%v), want the replacement source %q", heldSeq, reused.Data, err, replacement)
	}
	requireObserver("after the restore and replacement publications under the writer hold")
	fanouttest.RequireRenewal(t, r.Ops, 0, holder, ownerKey.Term)
	if until := renewed.Add(topology.FanoutLivenessFixedSettings().Bucket.TTL); !time.Now().Before(until) {
		t.Fatalf("the restore and replacement publications exceeded the observer's liveness renewal expiry %s", until.Format(time.RFC3339Nano))
	}
	if h.f.conn.IsConnected() || h.f.conn.Stats().Reconnects != reconnects {
		t.Fatalf("the observer reconnected during the sustained writer hold: status %s, reconnects %d, want no connection and %d", h.f.conn.Status(), h.f.conn.Stats().Reconnects, reconnects)
	}
	h.f.Proxy.Restore()
	testwait.Until(t, "the observer's storage connection to reconnect after the restore", func() (uint64, bool) {
		return h.f.conn.Stats().Reconnects, h.f.conn.IsConnected() && h.f.conn.Stats().Reconnects > reconnects
	})
	fanouttest.AwaitRenewal(t, r.Ops, 0)
	fanouttest.RequireRenewal(t, r.Ops, 0, holder, ownerKey.Term)
	requireObserver("after the writer hold")
	if since := time.Since(heldAt); since >= l.keep {
		t.Fatalf("reads answer %s after D's source, not before K (%s)", since, l.keep)
	}
	answer()
	refuseInfo.Store(false)
	testwait.Until(t, "an owed read to answer under ENVOY_NOTIFICATIONS' new identity", func() (scan.OwedRead, bool) {
		owner := h.f.Owner(0)
		if owner == nil {
			return scan.OwedRead{}, false
		}
		if owner != ownerBefore {
			t.Fatalf("partition 0 re-activated across the restore, dropping the kept move before the read answered")
		}
		if since := time.Since(heldAt); since >= l.keep {
			t.Fatalf("no owed read answered under the new identity before D's source reached K (%s); age %s", l.keep, since)
		}
		read, ok := owner.LastOwedRead()
		return read, ok && (read.Answered == scan.OwedSource && read.StreamID == link.To || read.Answered == scan.OwedNothing && read.NothingOwedStreamID == link.To)
	})
	testwait.Span(t, 5*time.Second, "the frontier to stay at EarliestFrontierAt after the new identity's read")
	ended := time.Now()
	requireObserver("after the new identity's read")
	if cp, ok := checkpointRecord(t, r, 0); !ok || !cp.EndsFrontierAt.Equal(marks.EarliestFrontierAt) {
		t.Fatalf("after ENVOY_NOTIFICATIONS changed identity, checkpoint is %+v (found %t), want EarliestFrontierAt kept", cp, ok)
	}
	samples := h.scraper.Samples()
	l.requireFiring(t, "while the frontier stays at EarliestFrontierAt under the new identity", samples, map[time.Time]bool{
		whileFailing:               true,
		ended.Add(-LagScrapeEvery): true,
	})
	requireLagLabels(t, samples, 1)
	vcopyPut(t, r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, record)
	h.awaitMarkheld(t, false)
}

func TestMarksVLongStop10RestartBeforeMove(t *testing.T) {
	t.Parallel()
	r := StartRig(t, RigOptions{})
	l := longStopOf(r.Settings)
	h := &heldRun{r: r, l: l, scraper: startLagScraper(t)}
	turns1 := newLongStopTurns()
	opts1 := r.FanoutOptions(h.holder())
	opts1.HoldHooks.Turn = turns1.turn
	h.f = h.start(t, opts1)
	r.AwaitMarksOn(t, h.f)
	h.contexts = []*fanouttest.HeadContext{r.Context(heldSession, 1, 1), r.Context(heldSession, 2, 1)}
	registerContexts(t, r, h.contexts...)
	_, p := r.MarkApplied(t, heldSession, 1, 1)
	r.AwaitCheckpointPast(t, 0, p)
	_, heldSeq, _ := setupHeldD(t, r, turns1)

	h.scraper.Watch(t, nil)
	h.f.Stop(t)
	record := h.undecodable(t)
	plantLowestHeld(t, r, heldSeq)

	holder := h.holder()
	var faults fanouttest.StoredTimeFaults
	fanouttest.FailStoredTimeReads(t, &faults, holder)
	opts2 := r.FanoutOptions(holder)
	opts2.LagReadHooks.BeforeStoredTime = faults.Hook(holder)
	h.f = h.start(t, opts2)
	h.awaitMarkheld(t, true)
	before := awaitFrontier(t, r, "a checkpoint commit to carry EarliestFrontierAt before the restart", 0)
	if !before.Equal(marks.EarliestFrontierAt) {
		t.Fatalf("before the restart, checkpoint carries %s, want EarliestFrontierAt", before)
	}
	firingFrom := time.Now().Add(2 * LagScrapeEvery)
	testwait.Span(t, time.Until(firingFrom.Add(LagScrapeEvery)), "scrapes before the restart")

	h.restart(t, r.FanoutOptions(h.holder()))
	h.awaitMarkheld(t, true)
	seq, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_10_6_after", []byte(`{"test":"after restart"}`))
	if err != nil {
		t.Fatalf("publish a source after the restart: %v", err)
	}
	r.AwaitCheckpointPast(t, 0, seq)
	testwait.Span(t, standsFor, "A stays held after the restart")
	ended := time.Now()
	if cp, ok := checkpointRecord(t, r, 0); !ok || !cp.EndsFrontierAt.Equal(marks.EarliestFrontierAt) {
		t.Fatalf("after the restart, checkpoint carries %+v (found %t), want EarliestFrontierAt kept", cp, ok)
	}
	samples := h.scraper.Samples()
	var at []time.Time
	for when := firingFrom.Truncate(judgeStep).Add(judgeStep); when.Before(ended); when = when.Add(judgeStep) {
		at = append(at, when)
	}
	fired := l.firing(t, samples, at...)
	for i, when := range at {
		if !fired[i] {
			t.Errorf("%s is quiet at %s across the restart while EarliestFrontierAt stood", LagRule, when.Format(time.RFC3339Nano))
			break
		}
	}
	requireLagLabels(t, samples, 1)
	vcopyPut(t, r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, record)
	h.awaitMarkheld(t, false)
}

func checkpointStoredBytes(t *testing.T, r *Rig, partition uint32) int64 {
	t.Helper()
	stream := "KV_" + topology.FanoutStateBucket
	subject := "$KV." + topology.FanoutStateBucket + "." + listenerwire.CheckpointKey(partition)
	request, err := json.Marshal(map[string]string{"last_by_subj": subject})
	if err != nil {
		t.Fatal(err)
	}
	reply, err := r.Ops.Conn(stream).Request("$JS.API.STREAM.MSG.GET."+stream, request, 5*time.Second)
	if err != nil {
		t.Fatalf("read partition %d's checkpoint message: %v", partition, err)
	}
	var answer struct {
		Message struct {
			Hdrs, Data string
		} `json:"message"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil {
		t.Fatalf("decode partition %d's checkpoint message: %v", partition, err)
	}
	hdrs, err := base64.StdEncoding.DecodeString(answer.Message.Hdrs)
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(answer.Message.Data)
	if err != nil {
		t.Fatal(err)
	}
	return int64(topology.StoredRecordBytes(len(subject), len(hdrs), len(data)))
}

func measureCheckpointSlack(t *testing.T, r *Rig) int64 {
	t.Helper()
	for slack := int64(16); slack <= 512; slack += 8 {
		base := checkpointStoredBytes(t, r, 0)
		raise := fanouttest.FillFanoutTo(t, r.Ops, base+slack)
		seq, err := r.Senders.Daemon(testnats.Context(t), "ses_longstop_11_probe", []byte(`{"test":"room probe"}`))
		if err != nil {
			t.Fatalf("store room probe source: %v", err)
		}
		landed := false
		for deadline := time.Now().Add(2*store.CheckpointEvery + 500*time.Millisecond); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if r.Checkpoint(t, 0) >= seq {
				landed = true
				break
			}
		}
		raise()
		r.AwaitCheckpointPast(t, 0, seq)
		if landed {
			return slack
		}
	}
	t.Fatal("no checkpoint commit without ends_frontier_at landed with up to 512 bytes of slack")
	return 0
}

func TestMarksVLongStop11(t *testing.T) {
	t.Parallel()
	h := startHeldRun(t, RigOptions{MarksMaxBytes: 64 << 10})
	slack := measureCheckpointSlack(t, h.r)
	h.stop(t)
	filler := h.r.FillMarks(t)
	identity := h.r.StreamIdentity(t, "KV_"+native.MarksBucket) + "-2"
	fanouttest.Reidentify(t, h.r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	writes := &KeyWatch{}
	h.r.WatchKeys(t, writes, native.FanoutBucket, listenerwire.CheckpointKey(0))
	h.startLate(t, h.quietOptions())
	h.awaitGate(t, "the start's reconcile gate to hold ends under envoy_session_marks' new identity", false)
	frontier := awaitFrontier(t, h.r, "the start under the gate to commit the ends frontier", 0)
	rawAt, err := json.Marshal(frontier)
	if err != nil {
		t.Fatal(err)
	}
	fieldBytes := int64(len(`,"ends_frontier_at":`) + len(rawAt))
	if fieldBytes <= 24 {
		t.Fatalf("the ends_frontier_at field is only %d bytes, too small to separate commits", fieldBytes)
	}
	withField := checkpointStoredBytes(t, h.r, 0)
	room := withField - fieldBytes + slack + 8
	if room >= withField+slack-8 {
		t.Fatalf("computed room %d does not lie below a commit with ends_frontier_at (%d + %d)", room, withField, slack)
	}
	raiseFanout := fanouttest.FillFanoutTo(t, h.r.Ops, room)
	defer raiseFanout()

	var firstFull, lastFull uint64
	for i := range 3 {
		seq, err := h.r.Senders.Daemon(testnats.Context(t), "ses_longstop_11_unfollowed", []byte(`{"test":"unfollowed `+strconv.Itoa(i)+`"}`))
		if err != nil {
			t.Fatalf("publish unfollowed source %d: %v", i, err)
		}
		if firstFull == 0 {
			firstFull = seq
		}
		lastFull = seq
	}
	testwait.Span(t, 3*store.CheckpointEvery, "checkpoint attempts while envoy_fanout is full")
	if got := h.r.Checkpoint(t, 0); got >= firstFull {
		t.Fatalf("while envoy_fanout was full, partition 0's checkpoint reached %d, passing unfollowed source %d", got, firstFull)
	}
	h.restart(t, h.quietOptions())
	h.awaitGate(t, "the restarted replica's gate to hold ends while envoy_fanout stays full", false)
	testwait.Span(t, 3*store.CheckpointEvery, "checkpoint attempts after restart while envoy_fanout stays full")
	if got := h.r.Checkpoint(t, 0); got >= firstFull {
		t.Fatalf("after restart while envoy_fanout stayed full, partition 0's checkpoint reached %d, passing %d", got, firstFull)
	}
	raiseFanout()
	h.r.AwaitCheckpointPast(t, 0, lastFull)
	if cp, ok := checkpointRecord(t, h.r, 0); !ok || !cp.EndsFrontierAt.Equal(frontier) {
		t.Fatalf("once room was freed, checkpoint is %+v (found %t), want frontier %s kept", cp, ok, frontier.Format(time.RFC3339Nano))
	}
	h.awaitCollected(t)
	ended := time.Now()
	for _, w := range checkpointWrites(t, writes, 0) {
		if !w.At.Before(ended) {
			break
		}
		if !w.Checkpoint.EndsFrontierAt.Equal(frontier) {
			t.Errorf("the checkpoint committed at %s while the hold lasted carries %s, want %s", w.At.Format(time.RFC3339Nano), w.Checkpoint.EndsFrontierAt.Format(time.RFC3339Nano), frontier.Format(time.RFC3339Nano))
			break
		}
	}
	h.r.FreeMarks(t, filler)
	h.r.AwaitMarksOn(t, h.f)
	h.requireHeldPass(t, ended)
}

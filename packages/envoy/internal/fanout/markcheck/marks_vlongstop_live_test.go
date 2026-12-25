//go:build natslive

package markcheck

import (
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
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/fanout/turnon"
	"github.com/sjawhar/envoy/internal/nativeaccounts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// longStop are marks-v-long-stop's settings at the build's scale: keep, K, catch-up's keep of a
// retired context's head, at ENVOY_NOTIFICATIONS' shortened age, as R7's 72 hours equal the
// stream's; and threshold, T, envoy_marks_fanout_lag's shortened threshold, at 5/11 of K, so that
// K > 2T: 5 minutes beside a keep of 11 at the record settings.
type longStop struct{ keep, threshold time.Duration }

func longStopOf(s fanouttest.MarkSettings) longStop {
	return longStop{keep: s.NotificationsAge, threshold: s.NotificationsAge * 5 / 11}
}

// catchupArgs are catchupmain's flags of the collection's ages: Delete at K; Refresh at K/2, below
// it as R7's 48 hours are below its 72, since the collection keeps a context's head while any key
// of it is younger than Refresh; a pass every K/10, within a pass hour and a skip window of K/10,
// so that catch-up collects a head within the run; and the delete markers' Nats-TTL at K, as R7's
// 72 hours equal its Delete.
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

// firing is FiringAt of envoy_marks_fanout_lag at the threshold T, its other parameters as the rules
// file holds them, over samples at each of at, failing the test where promtool cannot judge it.
func (l longStop) firing(t *testing.T, samples []Sample, at ...time.Time) []bool {
	t.Helper()
	fired, err := FiringAt(LagRuleAt(vcopyRule(t, LagRule), l.threshold), samples, at)
	if err != nil {
		t.Fatalf("judge %s at %s over %d samples: %v", LagRule, l.threshold, len(samples), err)
	}
	return fired
}

// requireFiring fails the test unless envoy_marks_fanout_lag, judged over samples, fires at each
// time of want's keys exactly where want says.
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

// headCollected reports whether c's head key in envoy_context_records holds no value, read at the
// leader of the bucket's stream: catch-up's collection has deleted it.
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

// awaitCollected waits until catch-up's collection has deleted the head key of each of contexts.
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

// retireOwn retires each of contexts by the session's own retirement and answers the latest stored
// time of their sourced heads in ENVOY_NOTIFICATIONS.
func retireOwn(t *testing.T, r *Rig, contexts []*fanouttest.HeadContext) time.Time {
	t.Helper()
	var latest time.Time
	for _, c := range contexts {
		latest = laterOf(latest, sourceStoredAt(t, r, c.Retire()))
	}
	return latest
}

// requireStandsThrough fails the test where sid's record reads anything but its mark standing at N
// n at any read within d.
func requireStandsThrough(t *testing.T, r *Rig, what, sid string, n uint64, d time.Duration) {
	t.Helper()
	crcRequireNever(t, d, what, func() (string, bool) {
		rec, ok := r.Record(t, sid)
		return fmt.Sprintf("%s's record reads %+v (present %t), want its mark standing at N %d", sid, rec, ok, n), !ok || rec.Ended != nil || rec.N != n
	})
}

// standsFor is how long a case reads a mark that must stand after fan-out's start: many times what
// fan-out's start takes to derive the ends it owes.
const standsFor = 10 * time.Second

// lagSeries are the series a long-stop case scrapes: the two lag gauges and the partition count
// envoy_marks_fanout_lag reads, the unhandled copy's age that envoy_marks_copy_unhandled_hour reads,
// and the standing marks' count.
var lagSeries = []string{turnon.PartitionLagSeries, service.EndsLagSeries, service.PartitionsConfiguredSeries, service.CopyUnhandledAgeSeries, listenerwire.FanoutStandingMarksSeries}

// lagScraper scrapes the fan-out replica it watches each LagScrapeEvery through its scrape target
// (FanoutTarget), as the deployment's Prometheus scrapes it, keeping each sample of lagSeries; while
// it watches none it keeps none, as a stopped fan-out exports nothing.
type lagScraper struct {
	mu      sync.Mutex
	target  *FanoutTarget
	samples []Sample
	failed  error
}

// startLagScraper scrapes until the test ends, watching no replica yet.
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

// Watch has the scraper read f's scrape target from now on; nil for none.
func (s *lagScraper) Watch(t *testing.T, f *Fanout) {
	var target *FanoutTarget
	if f != nil {
		target = NewFanoutTarget(t, f)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.target = target
}

func (s *lagScraper) scrape() {
	s.mu.Lock()
	target := s.target
	s.mu.Unlock()
	if target == nil {
		return
	}
	at := time.Now()
	recorder := httptest.NewRecorder()
	target.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	s.mu.Lock()
	defer s.mu.Unlock()
	if recorder.Code != http.StatusOK {
		s.failed = fmt.Errorf("the scrape target answered %d: %s", recorder.Code, recorder.Body.String())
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
			return
		}
		s.samples = append(s.samples, Sample{Series: fields[0], At: at, Value: value})
	}
}

// Samples are the samples scraped so far, in the order scraped.
func (s *lagScraper) Samples() []Sample {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.samples)
}

// seriesLabels are a sample's series name and its labels, as the exposition text spells them.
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

// partitionForm is a partition label's one form: the partition's number in base 10, with no sign
// and no leading zero.
var partitionForm = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// requireLagLabels fails the test unless each partition's two lag gauges, as samples hold them,
// carry partition in the same form, its number in base 10 with no sign and no leading zero, each a
// partition of the rig's partitions, and envoy_marks_partitions_configured reads partitions
// throughout.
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

// lastReport is the last scrape before before that reported partition's lag on ends, and the
// higher of its two lag gauges then, in seconds.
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

// requireNoUnhandledHour fails the test where envoy_marks_copy_unhandled_age_seconds, as samples
// hold it, passed envoy_marks_copy_unhandled_hour's shortened hour, above which that rule fires.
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

// awaitStandingCount waits until envoy_fanout_standing_marks, as the scraper reads it from f, counts
// n marks, and f's standing marks name sid.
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

// longStopRole is the role A holds in marks-v-long-stop's first run.
const longStopRole = "implementer"

// marks-v-long-stop, first run: mark two sessions, A and B, each holding a role, and stop fan-out.
// While fan-out is stopped, let A retire its own contexts; let the keep pass and catch-up collect
// A's heads; then let B retire its own contexts, and send a role message for A's role within the
// stream's retention. Start fan-out before B's retirement is older than the keep. Pass:
// envoy_marks_fanout_lag fires after its set time and before the keep passes, also while fan-out is
// stopped and exports no series; at fan-out's start B's end (c) applies and is answered ended on
// its owner's lane; A's mark still stands; envoy_marks_copy_unhandled_hour does not fire for A,
// whose retired contexts take no copies; an operator's end of A's mark by its .op key then takes
// effect and is answered ended. Throughout, each partition's two lag gauges carry partition in the
// same form, and envoy_marks_partitions_configured reads the rig's partition count. Left out: A's
// role claim and the role service's hour alert while A's role message waits (INFRA-8538 with
// INFRA-7055's mark change).
func TestMarksVLongStop1(t *testing.T) {
	t.Parallel()
	longStopFirst(t, true)
}

// marks-v-long-stop, the first run's variant: as the first run, with A holding no role and no role
// message sent. Pass: A's mark stands and envoy_fanout_standing_marks counts it.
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

// heldRun is a run of marks-v-long-stop's second to ninth variants: session A, marked on the rig's
// one partition with two contexts, retires its own contexts while fan-out is stopped from S, and a
// hold on ends stands from fan-out's start, between S + K - T and S + K, past the keep, so catch-up
// collects A's heads while it stands.
type heldRun struct {
	r        *Rig
	l        longStop
	scraper  *lagScraper
	contexts []*fanouttest.HeadContext
	// f is the replica that runs now, of the holders made so far.
	f       *Fanout
	holders int
	// stopped is S, retired the stored time of A's retirement, and started fan-out's first start
	// after S.
	stopped, retired, started time.Time
}

// heldSession is session A of the second to ninth variants.
const heldSession = "ses_longstop_held"

// startHeldRun starts the rig of o with fan-out, the scraper watching it, and catch-up at the
// long-stop ages, and marks A, applied, with the checkpoint past its mark's source.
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

// holder names the next replica the run starts.
func (h *heldRun) holder() string {
	h.holders++
	return "fanout-" + strconv.Itoa(h.holders)
}

// start runs a replica of opts on member 0, the scraper watching it from its start.
func (h *heldRun) start(t *testing.T, opts service.Options, prepare ...func(*testnats.Proxy)) *Fanout {
	t.Helper()
	f := h.r.StartFanout(t, 0, opts, prepare...)
	h.scraper.Watch(t, f)
	return f
}

// stop stops fan-out at S, and A retires its own contexts.
func (h *heldRun) stop(t *testing.T) {
	t.Helper()
	h.scraper.Watch(t, nil)
	h.f.Stop(t)
	h.stopped = time.Now()
	h.retired = retireOwn(t, h.r, h.contexts)
}

// startLate starts fan-out at S + K - T plus a fifth of T, between S + K - T and S + K, as a
// replica of opts.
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

// restart stops the replica that runs and starts one of opts in its place.
func (h *heldRun) restart(t *testing.T, opts service.Options, prepare ...func(*testnats.Proxy)) {
	t.Helper()
	h.scraper.Watch(t, nil)
	h.f.Stop(t)
	h.f = h.start(t, opts, prepare...)
}

// awaitCollected waits until catch-up has collected A's heads.
func (h *heldRun) awaitCollected(t *testing.T) {
	t.Helper()
	awaitCollected(t, h.r, "catch-up to collect A's heads once the keep passed", h.contexts)
	if since := time.Since(h.stopped); since < h.l.keep {
		t.Fatalf("catch-up collected A's heads %s after S, before the keep %s passed", since, h.l.keep)
	}
}

// awaitGate waits until the running replica's marks gate answers as on says: On or held.
func (h *heldRun) awaitGate(t *testing.T, what string, on bool) {
	t.Helper()
	testwait.Until(t, what, func() (scan.GateAnswer, bool) {
		answer := crcGate(t, h.f, 0)
		_, open := answer.(scan.On)
		return answer, answer != nil && open == on
	})
}

// requireHeldPass asserts the pass the second to ninth variants share, judged over the run's
// samples once the holds ended at ended: envoy_marks_fanout_lag is firing at each judge step from
// fan-out's start, which is more than T after S, until the holds end, before S + K among them, while
// INFRA-8633's lag gauge reads 0 from its first report of 0 after the start, with no gap across each
// restart and event between; each partition's two lag gauges carry partition in one form; and A's
// mark stands after the holds end.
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

// requireGaugeZero fails the test unless INFRA-8633's lag gauge, as samples hold it, reads 0 at some
// scrape after from and at each later scrape before to, and answers the first such scrape.
func requireGaugeZero(t *testing.T, samples []Sample, from, to time.Time) time.Time {
	t.Helper()
	var zero time.Time
	for _, s := range samples {
		if name, _ := seriesLabels(t, s.Series); name != turnon.PartitionLagSeries || s.At.Before(from) || !s.At.Before(to) {
			continue
		}
		switch {
		case s.Value == 0 && zero.IsZero():
			zero = s.At
		case s.Value != 0 && !zero.IsZero():
			t.Errorf("%s reads %g at %s, after it read 0 from %s while the hold stood", s.Series, s.Value, s.At.Format(time.RFC3339Nano), zero.Format(time.RFC3339Nano))
			return zero
		}
	}
	if zero.IsZero() {
		t.Fatalf("%s never read 0 between %s and %s", turnon.PartitionLagSeries, from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano))
	}
	return zero
}

// marks-v-long-stop, second variant: stop fan-out at a time S, let A retire its own contexts, fill
// envoy_session_marks and give it a new identity, so that fan-out, started between S + K - T and
// S + K, starts into a reconcile gate that holds ends; while the gate holds, give
// envoy_session_marks a new identity once more, and restart fan-out once, after the alert has fired;
// let catch-up collect A's heads before room is freed. Pass: the second to ninth variants' shared
// pass (requireHeldPass), firing also after the restart and after the second new identity.
func TestMarksVLongStop2(t *testing.T) {
	t.Parallel()
	h := startHeldRun(t, RigOptions{MarksMaxBytes: 64 << 10})
	h.stop(t)
	filler := h.r.FillMarks(t)
	identity := h.r.StreamIdentity(t, "KV_"+native.MarksBucket) + "-2"
	fanouttest.Reidentify(t, h.r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	h.startLate(t, h.r.FanoutOptions(h.holder()))
	h.awaitGate(t, "the start's reconcile gate to hold ends under envoy_session_marks' new identity", false)
	identity += "-3"
	fanouttest.Reidentify(t, h.r.Ops, native.MarksBucket, identity, "long-stop-"+identity)
	h.restart(t, h.r.FanoutOptions(h.holder()))
	h.awaitGate(t, "the restarted replica's gate to hold ends", false)
	h.awaitCollected(t)
	h.r.FreeMarks(t, filler)
	h.r.AwaitMarksOn(t, h.f)
	h.requireHeldPass(t, time.Now())
}

// marks-v-long-stop, third variant: as the second but with no gate: A's mark.<sid> does not decode,
// so fan-out starts holding A's session (markheld.<sid>); its record is repaired once catch-up has
// collected A's heads. Pass: the shared pass, firing also after the restart.
func TestMarksVLongStop3(t *testing.T) {
	t.Parallel()
	h := startHeldRun(t, RigOptions{})
	h.stop(t)
	record := h.undecodable(t)
	h.startLate(t, h.r.FanoutOptions(h.holder()))
	h.awaitMarkheld(t, true)
	h.restart(t, h.r.FanoutOptions(h.holder()))
	h.awaitMarkheld(t, true)
	h.awaitCollected(t)
	vcopyPut(t, h.r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, record)
	h.awaitMarkheld(t, false)
	h.requireHeldPass(t, time.Now())
}

// undecodable puts in place of A's record bytes no reader decodes, as the operator, and answers
// the record it stood at.
func (h *heldRun) undecodable(t *testing.T) []byte {
	t.Helper()
	record, ok := vcopyRawKey(t, h.r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession)
	if !ok {
		t.Fatalf("%s has no record to make undecodable", heldSession)
	}
	vcopyPut(t, h.r, native.MarksBucket, native.MarkRecordKeyPrefix+heldSession, vcopyUndecodable)
	return record
}

// awaitMarkheld waits until envoy_fanout holds markheld.<sid> of A, or with held false holds it no
// more.
func (h *heldRun) awaitMarkheld(t *testing.T, held bool) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("markheld.%s held %t", heldSession, held), func() (bool, bool) {
		_, ok := vcopyRawKey(t, h.r, native.FanoutBucket, native.MarkHeldKeyPrefix+heldSession)
		return ok, ok == held
	})
}

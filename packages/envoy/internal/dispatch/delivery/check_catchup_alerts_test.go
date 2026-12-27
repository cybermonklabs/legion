package delivery

import (
	"log/slog"
	"maps"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	checkCatchUpUnavailableSeries = "envoy_dispatch_delivery_check_catchup_unavailable_total"
	checkCatchUpStalledSeries     = "envoy_dispatch_delivery_check_catchup_stalled_total"
	checkCatchUpOldestGapSeries   = "envoy_dispatch_delivery_check_catchup_oldest_open_gap_seconds"
	checkCatchUpStalled           = "dispatch delivery: check catch-up: enumeration stalled"
	checkCatchUpOldGap            = "dispatch delivery: check catch-up: open gap older than 24h"
)

func (r *checksRig) withCheckCatchupMetrics() *metrics.Registry {
	registry := metrics.New()
	r.reconcile.WithCheckCatchupMetrics(NewCheckCatchupMetrics(registry))
	return registry
}

func seriesValues(t *testing.T, registry *metrics.Registry, name string) map[string]float64 {
	t.Helper()
	values := map[string]float64{}
	for line := range strings.Lines(string(registry.Text(name))) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		series, value, ok := strings.Cut(line, " ")
		labels, named := strings.CutPrefix(series, name)
		number, err := strconv.ParseFloat(value, 64)
		if !ok || !named || err != nil {
			t.Fatalf("the registry wrote %q under %s, want one series and its value", line, name)
		}
		values[labels] = number
	}
	if len(values) == 0 {
		t.Fatalf("the registry writes no series of %s, want its series: the catch-up registered no such metric", name)
	}
	return values
}

func (r *checksRig) stalledPasses(requested time.Time) int {
	r.t.Helper()
	var passes int
	if err := r.pool.QueryRow(r.ctx, `select stalled_passes from delivery_check_catchups where repo = $1 and requested_at = $2`,
		r.settings.DeployRepo, requested).Scan(&passes); err != nil {
		r.t.Fatalf("read the stalled passes of the request at %s: %v", describeMoment(&requested), err)
	}
	return passes
}

// TestDeliveryCheckCatchUpRaisesAnEnumerationThatStalls: GitHub fails every listing of a request's
// window, 16:50 to 17:50, for four passes: none advances listed_through, and none raises a stall. In
// the fifth pass GitHub counts more than 500 runs in the whole window, so the catch-up halves it; it
// lists the first half, which holds no run, and records it, and GitHub fails the second half. That is
// progress: listed_through is 17:20, and the fifth pass raises nothing either, though it is the fifth
// with no enumeration finished. Four more passes fail to list the second half and raise nothing. The
// fifth pass with no progress since, the tenth in all, logs `dispatch delivery: check catch-up:
// enumeration stalled` at ERROR with stalled_passes 5, and counts 1 in
// envoy_dispatch_delivery_check_catchup_stalled_total{stage="enumeration"}; the eleventh logs it
// again with stalled_passes 6 and counts a second. Once GitHub lists the second half, the twelfth pass
// enumerates the request (gaps 0, open 0) and raises nothing.
func TestDeliveryCheckCatchUpRaisesAnEnumerationThatStalls(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	registry := rig.withCheckCatchupMetrics()
	since, requested := checksStart.Add(-70*time.Minute), checksStart.Add(-10*time.Minute)
	mid := since.Add(requested.Sub(since) / 2)
	rig.request(requested)
	at := checksStart
	pass := func(n, stalledPasses int, raised bool, counted float64) {
		t.Helper()
		var records logtest.Recorder
		rig.reconcile.log = slog.New(&records)
		rig.catchUp(at)
		at = at.Add(5 * time.Minute)
		lines := loggedLines(&records, slog.LevelError, checkCatchUpStalled)
		switch {
		case raised && (len(lines) != 1 || lines[0]["stalled_passes"] != strconv.Itoa(stalledPasses) || lines[0]["repo"] != rig.settings.DeployRepo):
			t.Fatalf("pass %d logged the `%s` ERROR lines %v, want one naming repo %s and stalled_passes %d",
				n, checkCatchUpStalled, lines, rig.settings.DeployRepo, stalledPasses)
		case !raised && len(lines) != 0:
			t.Fatalf("pass %d logged the `%s` ERROR lines %v, want none: %d passes in a row made no progress of the listing, fewer than 5",
				n, checkCatchUpStalled, lines, stalledPasses)
		}
		if got := seriesValues(t, registry, checkCatchUpStalledSeries)[`{stage="enumeration"}`]; got != counted {
			t.Fatalf("after pass %d %s{stage=\"enumeration\"} = %g, want %g", n, checkCatchUpStalledSeries, got, counted)
		}
		if got := rig.stalledPasses(requested); got != stalledPasses {
			t.Fatalf("after pass %d the request holds stalled_passes %d, want %d", n, got, stalledPasses)
		}
	}

	rig.github.answerListingsWith(http.StatusInternalServerError)
	for n := 1; n <= 4; n++ {
		pass(n, n, false, 0)
	}
	rig.github.answerListingsWith(0)
	rig.github.answerListingsBy(func(from, to time.Time) (int, int) {
		switch {
		case from.Equal(since) && to.Equal(requested):
			return 0, checkCatchupWindowRuns + 1
		case from.After(since):
			return http.StatusInternalServerError, 0
		}
		return 0, 0
	})
	pass(5, 0, false, 0)
	var listedThrough time.Time
	if err := rig.pool.QueryRow(rig.ctx, `select listed_through from delivery_check_catchups where repo = $1 and requested_at = $2`,
		rig.settings.DeployRepo, requested).Scan(&listedThrough); err != nil || !listedThrough.Equal(mid) {
		t.Fatalf("control: after the fifth pass the request is listed through %s (%v), want %s, the end of the half the pass listed",
			describeMoment(&listedThrough), err, describeMoment(&mid))
	}
	rig.requireUnenumerated("after the fifth pass", requested)
	for n := 6; n <= 9; n++ {
		pass(n, n-5, false, 0)
	}
	pass(10, 5, true, 1)
	pass(11, 6, true, 2)
	rig.github.answerListingsBy(nil)
	enumerated := at
	pass(12, 0, false, 2)
	rig.requireEnumerated("after GitHub listed the second half", requested, enumerated, 0, 0)
}

// TestDeliveryCheckCatchUpRaisesAGapOpenForMoreThanADay: the poll stored two PR-checks runs of its
// window in progress, and GitHub reports both still running, so each read leaves its gap open. The
// request's pass finds both gaps at 18:00, when
// envoy_dispatch_delivery_check_catchup_oldest_open_gap_seconds reads 0. An hour later it reads
// 3,600, and the pass logs no ERROR line: a young gap raises none. At 25 hours it reads 90,000, and the
// pass logs exactly one `dispatch delivery: check catch-up: open gap older than 24h` line at ERROR,
// though both gaps are that old, naming one of them and its age_seconds; the pass an hour later logs
// one again, at 93,600. Once both runs complete, a pass closes both gaps, and the pass after it reads
// 0 and logs no ERROR line.
func TestDeliveryCheckCatchUpRaisesAGapOpenForMoreThanADay(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	registry := rig.withCheckCatchupMetrics()
	const a, b = 50201, 50202
	created := checksStart.Add(-30 * time.Minute)
	for _, id := range []int64{a, b} {
		rig.putChecksRun(id, 1, created, created.Add(time.Minute), nil)
		rig.storeAsThePoll(id)
	}
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	pass := func(at time.Time, age float64, raised bool) {
		t.Helper()
		var records logtest.Recorder
		rig.reconcile.log = slog.New(&records)
		rig.catchUp(at)
		if got := seriesValues(t, registry, checkCatchUpOldestGapSeries)[""]; got != age {
			t.Fatalf("after the pass at %s %s = %g, want %g", describeMoment(&at), checkCatchUpOldestGapSeries, got, age)
		}
		lines := loggedLines(&records, slog.LevelError, checkCatchUpOldGap)
		if !raised {
			if len(lines) != 0 {
				t.Fatalf("the pass at %s logged the `%s` ERROR lines %v, want none: no open gap is older than 24 hours", describeMoment(&at), checkCatchUpOldGap, lines)
			}
			return
		}
		if len(lines) != 1 {
			t.Fatalf("the pass at %s logged %d `%s` ERROR lines (%v), want one for the pass", describeMoment(&at), len(lines), checkCatchUpOldGap, lines)
		}
		logged, err := strconv.ParseFloat(lines[0]["age_seconds"], 64)
		if id, _ := strconv.ParseInt(lines[0]["run_id"], 10, 64); err != nil || logged != age || (id != a && id != b) || lines[0]["repo"] != rig.settings.DeployRepo {
			t.Fatalf("the pass at %s logged the ERROR line %v, want one naming repo %s, run %d or %d and age_seconds %g",
				describeMoment(&at), lines[0], rig.settings.DeployRepo, a, b, age)
		}
	}

	pass(checksStart, 0, false)
	pass(checksStart.Add(time.Hour), 3600, false)
	pass(checksStart.Add(25*time.Hour), 25*3600, true)
	pass(checksStart.Add(26*time.Hour), 26*3600, true)
	done := checksStart.Add(26*time.Hour + 30*time.Minute)
	for _, id := range []int64{a, b} {
		rig.putChecksRun(id, 1, created, created.Add(time.Minute), &done)
	}
	rig.catchUp(checksStart.Add(27 * time.Hour))
	rig.requireEnumerated("after both runs completed", requested, checksStart, 2, 0)
	pass(checksStart.Add(28*time.Hour), 0, false)
}

// TestDeliveryCheckCatchUpCountsEachUnavailableRunOnce: four gaps of one request, each a PR-checks
// run of the poll's window it stored in progress. GitHub deleted run X, so its read answers 404, and
// the read of the repository in the same pass answers 500, so nothing proves the deletion; it
// answers run Y completed with 404 to its attempt's numbered jobs listing, run Z completed with an
// empty jobs listing that names no count, and run W, the control, completed with total_count 0 and
// no job. envoy_dispatch_delivery_check_catchup_unavailable_total writes each reason at 0 before any
// pass. The first pass closes W and records X unavailable: the counter counts 1 under run_not_found,
// and the request holds open 2, closed 1, unavailable 1. Y and Z stay open through the fourth pass,
// and nothing more is counted. The fifth pass records both unavailable: 1 under jobs_not_found and 1
// under jobs_empty_unproved, with open 0, closed 1, unavailable 3. A sixth pass reads nothing and
// counts nothing more.
func TestDeliveryCheckCatchUpCountsEachUnavailableRunOnce(t *testing.T) {
	t.Parallel()
	rig := newChecksRig(t)
	registry := rig.withCheckCatchupMetrics()
	const deleted, jobsMissing, jobsUncounted, noJob = 50301, 50302, 50303, 50304
	repo, path := rig.settings.DeployRepo, rig.settings.PRChecksWorkflowPath
	created, done := checksStart.Add(-30*time.Minute), checksStart.Add(-20*time.Minute)
	for _, id := range []int64{deleted, jobsMissing, jobsUncounted, noJob} {
		rig.putChecksRun(id, 1, created, created.Add(time.Minute), nil)
		rig.storeAsThePoll(id)
	}
	rig.github.remove(deleted)
	rig.github.answerRepositoryWith(http.StatusInternalServerError)
	rig.putChecksRun(jobsMissing, 1, created, created.Add(time.Minute), &done)
	rig.github.answerJobsWith(jobsMissing, "1", http.StatusNotFound)
	for _, id := range []int64{jobsUncounted, noJob} {
		completed, _ := checksRunAnswer(repo, path, id, 1, created, created.Add(time.Minute), &done)
		rig.github.put(id, completed, []map[string]any{})
	}
	rig.github.answerJobsBy(jobsUncounted, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"jobs": []any{}})
	})
	requested := checksStart.Add(-time.Minute)
	rig.request(requested)
	requireCounted := func(when string, runNotFound, jobsNotFound, jobsEmptyUnproved float64) {
		t.Helper()
		want := map[string]float64{
			`{reason="run_not_found"}`: runNotFound, `{reason="jobs_not_found"}`: jobsNotFound,
			`{reason="jobs_empty_unproved"}`: jobsEmptyUnproved, `{reason="jobs_listing_changed"}`: 0, `{reason="other"}`: 0,
		}
		if got := seriesValues(t, registry, checkCatchUpUnavailableSeries); !maps.Equal(got, want) {
			t.Fatalf("%s the series of %s are %v, want %v", when, checkCatchUpUnavailableSeries, got, want)
		}
	}

	requireCounted("before any pass", 0, 0, 0)
	at := checksStart
	rig.catchUp(at)
	requireCounted("after the first pass", 1, 0, 0)
	rig.requireOutcomes("after the first pass", requested, 2, 1, 1)
	for n := 2; n <= 4; n++ {
		at = at.Add(5 * time.Minute)
		rig.catchUp(at)
		requireCounted("after pass "+strconv.Itoa(n), 1, 0, 0)
	}
	at = at.Add(5 * time.Minute)
	rig.catchUp(at)
	requireCounted("after the fifth pass", 1, 1, 1)
	rig.requireOutcomes("after the fifth pass", requested, 0, 1, 3)
	requireAsked(t, "the sixth pass", rig.catchUp(at.Add(5*time.Minute)))
	requireCounted("after the sixth pass", 1, 1, 1)
}

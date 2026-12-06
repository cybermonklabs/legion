package evals

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
)

// pageLines keeps the attributes of each line a page logs (logPage), at any level, and the level
// each was logged at.
type pageLines struct {
	mu     sync.Mutex
	lines  []map[string]slog.Value
	levels []slog.Level
}

func (p *pageLines) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelDebug
}
func (p *pageLines) WithAttrs([]slog.Attr) slog.Handler { return p }
func (p *pageLines) WithGroup(string) slog.Handler      { return p }
func (p *pageLines) Handle(_ context.Context, record slog.Record) error {
	if record.Message != "dispatch: the eval day-row refresher read a page of changes" {
		return nil
	}
	values := map[string]slog.Value{}
	record.Attrs(func(attr slog.Attr) bool {
		values[attr.Key] = attr.Value
		return true
	})
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lines = append(p.lines, values)
	p.levels = append(p.levels, record.Level)
	return nil
}

// TestAPagesLineSplitsItsNamingIntoAttributionAndTheRestOfItsReads (dispatch://INFRA-2918, the
// recompute at ten times the rate): with the debug line on, the page that reads a production job's
// failure states how long its delivery day reads spent attributing their items (attribution_ms),
// the rest of those reads (day_reads_ms), and how many pull requests they attributed
// (attributed_prs): every pull request of the days it read, and some; the two times within the
// span from its read of the changes to its first write of the delivery rows, and every moment the
// line stated before still stated. Not parallel: it sets the process's default logger, which a
// test running beside it would log through.
func TestAPagesLineSplitsItsNamingIntoAttributionAndTheRestOfItsReads(t *testing.T) {
	r := newRefresherRig(t)
	run, jobNames := aSucceededProductionJob(t, r)
	r.exec(t, "fail the deploy's production job", `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and name = any($3)`,
		run.Repo, run.RunID, jobNames)
	lines := &pageLines{}
	previous := slog.Default()
	slog.SetDefault(slog.New(lines))
	r.pass(t)
	slog.SetDefault(previous)
	var page map[string]slog.Value
	for _, line := range lines.lines {
		if line["changes"].Int64() > 0 && line["delivery_began_unix_us"].Int64() > 0 {
			page = line
		}
	}
	if page == nil {
		t.Fatalf("no page that read changes wrote the delivery rows; lines: %v", lines.lines)
	}
	for _, key := range []string{"after", "through", "pass_began_unix_us", "read_unix_us", "delivery_folded_unix_us", "delivery_committed_unix_us", "ended_unix_us"} {
		if _, held := page[key]; !held {
			t.Errorf("the page's line states no %s", key)
		}
	}
	attribution, reads, prs := page["attribution_ms"].Float64(), page["day_reads_ms"].Float64(), page["attributed_prs"].Int64()
	naming := float64(page["delivery_began_unix_us"].Int64()-page["read_unix_us"].Int64()) / 1000
	if prs <= 0 || attribution <= 0 || reads <= 0 || attribution+reads > naming {
		t.Errorf("the page attributed %d pull requests in %.3f ms and read the rest of its days in %.3f ms, of a naming of %.3f ms; want both times above 0 and within it",
			prs, attribution, reads, naming)
	}
	t.Logf("the page of %d changes named its days in %.3f ms: %.3f ms attributing %d pull requests, %.3f ms in the rest of its day reads (%s)",
		page["changes"].Int64(), naming, attribution, prs, reads, run.Repo)
}

// TestAPagesLineSplitsItsDeliveryWriteIntoRowsMembersAndFold (dispatch://INFRA-2918, phase C at ten
// times the rate): with the debug line on, the page that reads a production job's failure states
// when its delivery write ended its rows (delivery_rows_unix_us) and its members
// (delivery_members_unix_us), between its begin and its fold's end in that order; how many members
// it wrote in how many runs (delivery_members, delivery_member_runs); the parts of its fold of the
// stored figures (the reads, the wait for the folds, the range upserts and the writes after
// them), each within the span from the members' end to the fold's end, and together no more than
// it, with how many ranges, days and projects the fold folded; and, within the span from its read
// of the changes to its first write of the delivery rows, the time its naming spent reading the
// days its items left (name_left_ms), every moment the line stated before still stated. Not
// parallel: it sets the process's default logger, which a test running beside it would log
// through.
func TestAPagesLineSplitsItsDeliveryWriteIntoRowsMembersAndFold(t *testing.T) {
	r := newRefresherRig(t)
	run, jobNames := aSucceededProductionJob(t, r)
	r.exec(t, "fail the deploy's production job", `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and name = any($3)`,
		run.Repo, run.RunID, jobNames)
	lines := &pageLines{}
	previous := slog.Default()
	slog.SetDefault(slog.New(lines))
	r.pass(t)
	slog.SetDefault(previous)
	var page map[string]slog.Value
	for _, line := range lines.lines {
		if line["changes"].Int64() > 0 && line["delivery_began_unix_us"].Int64() > 0 {
			page = line
		}
	}
	if page == nil {
		t.Fatalf("no page that read changes wrote the delivery rows; lines: %v", lines.lines)
	}
	stated := []string{"delivery_rows_unix_us", "delivery_members_unix_us", "delivery_fold_reads_ms", "delivery_fold_waited_ms", "delivery_range_upserts_ms",
		"delivery_after_ranges_ms", "delivery_ranges", "delivery_fold_days", "delivery_fold_projects", "delivery_members", "delivery_member_runs", "name_left_ms"}
	for _, key := range stated {
		if _, held := page[key]; !held {
			t.Errorf("the page's line states no %s", key)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	moments := []string{"read_unix_us", "delivery_began_unix_us", "delivery_rows_unix_us", "delivery_members_unix_us", "delivery_folded_unix_us",
		"delivery_committed_unix_us"}
	for i := 1; i < len(moments); i++ {
		earlier, later := page[moments[i-1]].Int64(), page[moments[i]].Int64()
		if earlier <= 0 || later < earlier {
			t.Errorf("the line states %s = %d and %s = %d, want both stated and in that order", moments[i-1], earlier, moments[i], later)
		}
	}
	members, runs := page["delivery_members"].Int64(), page["delivery_member_runs"].Int64()
	if members <= 0 || runs <= 0 || runs > members {
		t.Errorf("the line states %d members written in %d runs, want members and at least one run, none holding no member", members, runs)
	}
	ranges, days, projects := page["delivery_ranges"].Int64(), page["delivery_fold_days"].Int64(), page["delivery_fold_projects"].Int64()
	if ranges <= 0 || days <= 0 || projects <= 0 {
		t.Errorf("the line states a fold of %d ranges and %d days of %d projects, want each above 0", ranges, days, projects)
	}
	// The line states each moment and each span to the microsecond, rounded down.
	const rounding = 0.005
	fold := float64(page["delivery_folded_unix_us"].Int64()-page["delivery_members_unix_us"].Int64()) / 1000
	sum := 0.0
	for _, key := range []string{"delivery_fold_reads_ms", "delivery_fold_waited_ms", "delivery_range_upserts_ms", "delivery_after_ranges_ms"} {
		took := page[key].Float64()
		if took < 0 || took > fold+rounding {
			t.Errorf("the line states %s = %.3f ms, want a part of the fold's %.3f ms", key, took, fold)
		}
		sum += took
	}
	if sum > fold+rounding || page["delivery_fold_reads_ms"].Float64() <= 0 || page["delivery_range_upserts_ms"].Float64() <= 0 || page["delivery_after_ranges_ms"].Float64() <= 0 {
		t.Errorf("the line states fold parts of %.3f ms together (reads %.3f, waited %.3f, range upserts %.3f, after the ranges %.3f) of a fold of %.3f ms, want the reads, the upserts and the writes after them above 0 and no more than the fold together",
			sum, page["delivery_fold_reads_ms"].Float64(), page["delivery_fold_waited_ms"].Float64(), page["delivery_range_upserts_ms"].Float64(),
			page["delivery_after_ranges_ms"].Float64(), fold)
	}
	naming := float64(page["delivery_began_unix_us"].Int64()-page["read_unix_us"].Int64()) / 1000
	if left := page["name_left_ms"].Float64(); left <= 0 || left > naming+rounding {
		t.Errorf("the page read the days its items left in %.3f ms, of a naming of %.3f ms; want above 0 and within it", left, naming)
	}
	t.Logf("the page's delivery write wrote %d members in %d runs, then folded %d ranges and %d days of %d projects in %.3f ms (%.3f ms of reads, %.3f waited, %.3f upserting, %.3f after); its naming read the days its items left in %.3f ms",
		members, runs, ranges, days, projects, fold, page["delivery_fold_reads_ms"].Float64(), page["delivery_fold_waited_ms"].Float64(),
		page["delivery_range_upserts_ms"].Float64(), page["delivery_after_ranges_ms"].Float64(), page["name_left_ms"].Float64())
}

// aSucceededProductionJob seeds five days of deliveries, settles the refresher over them and
// answers the first deploy run whose production job succeeded, with the production job names.
func aSucceededProductionJob(t *testing.T, r *refresherRig) (delivery.DeliveryRun, []string) {
	t.Helper()
	deliveries := deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 5})
	r.settle(t)
	r.pass(t)
	at := slices.IndexFunc(deliveries.Runs, func(run delivery.DeliveryRun) bool {
		return run.Kind == delivery.DeliveryRunKindDeploy && slices.ContainsFunc(deliveries.Jobs[run.RunID], func(job delivery.DeliveryRunJob) bool {
			return slices.Contains(deliveries.Settings.ProductionJobNames, job.Name) && job.Conclusion != nil && *job.Conclusion == delivery.DeliveryJobConclusionSuccess
		})
	})
	if at < 0 {
		t.Fatal("the history holds no deploy whose production job succeeded")
	}
	return deliveries.Runs[at], deliveries.Settings.ProductionJobNames
}

// levelledPageLines is pageLines at the level DISPATCH_LOG_LEVEL names: a record below it is
// dropped, as the server's handler drops it, so slog.Default().Enabled answers what it answers
// there.
type levelledPageLines struct {
	pageLines
	level slog.Level
}

func (p *levelledPageLines) Enabled(_ context.Context, level slog.Level) bool {
	return level >= p.level
}

// TestAPagesLineIsLoggedAtInfoOnceItEndedSlowPageAfterItsPassBegan (dispatch://INFRA-2918): the
// page that reads a production job's flip from success to failure and back, in four passes of one
// refresher, logs its line at info where it ended slowPage or more after its pass began and at
// debug otherwise, so a server at info logs the slow pages' lines and no other, and one at debug
// every page's, and the line states the same fields at either level. A page's moments are the wall
// clock's, which no test moves, so the schedule's slowPage (refresherSchedule) stands for the span:
// an hour, which no page of a test reaches, and a nanosecond, which every page does, and no test
// waits for a page to run slow. Not parallel: it sets the process's default logger, which a test
// running beside it would log through.
func TestAPagesLineIsLoggedAtInfoOnceItEndedSlowPageAfterItsPassBegan(t *testing.T) {
	r := newRefresherRig(t)
	run, jobNames := aSucceededProductionJob(t, r)
	cases := []struct {
		level    slog.Level
		slowPage time.Duration
		want     []slog.Level
	}{
		{slog.LevelInfo, time.Hour, nil},
		{slog.LevelInfo, time.Nanosecond, []slog.Level{slog.LevelInfo}},
		{slog.LevelDebug, time.Hour, []slog.Level{slog.LevelDebug}},
		{slog.LevelDebug, time.Nanosecond, []slog.Level{slog.LevelInfo}},
	}
	var fields []string
	for n, c := range cases {
		t.Run(c.level.String()+" "+c.slowPage.String(), func(t *testing.T) {
			conclusion := []string{"failure", "success"}[n%2]
			r.exec(t, "flip the deploy's production job", `update delivery_run_jobs set conclusion = $4 where repo = $1 and run_id = $2 and name = any($3)`,
				run.Repo, run.RunID, jobNames, conclusion)
			lines := &levelledPageLines{level: c.level}
			previous := slog.Default()
			slog.SetDefault(slog.New(lines))
			defer slog.SetDefault(previous)
			r.slowPage = c.slowPage
			r.pass(t)
			var got []slog.Level
			for i, line := range lines.lines {
				if line["changes"].Int64() == 0 {
					continue
				}
				got = append(got, lines.levels[i])
				if keys := slices.Sorted(maps.Keys(line)); fields == nil {
					fields = keys
				} else if !slices.Equal(keys, fields) {
					t.Errorf("the page's line at %v states %v, want the fields %v every level states", lines.levels[i], keys, fields)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("at %v with slowPage %v the page that read the %s was logged at %v, want %v", c.level, c.slowPage, conclusion, got, c.want)
			}
		})
	}
}

// TestAPagesLineStatesItsRewritesStepsAndItsCheckpointsWrites (dispatch://INFRA-2918, phase D; the
// architect's fourth condition, dispatch://INFRA-2918/comment/7bef537c-74cd-4604-b94e-f1f240abb7cd):
// with the debug line on, the staging gate is renamed, and as the rewrite sends its first read of
// the deploy repository's runs, a production job fails and a Legion issue's close moves. The line
// of the page that ran the rewrite states the rewrite's own steps, each read among them, and its
// checkpoint's writes, beside every field the line stated before: one rewrite; the reads, and no
// read of its own longer than they took together; the parts, which together are the rewrite's
// whole time; and the moments in the order they happened, the page's read, the rewrite's begin,
// the checkpoint's delivery write's begin and commit, its Legion write's begin and commit, the
// publication's begin and commit, and the page's commit. The checkpoint's writes are the page's
// first of each family, so the line's delivery and Legion moments are theirs. Not parallel: it
// sets the process's default logger, which a test running beside it would log through.
func TestAPagesLineStatesItsRewritesStepsAndItsCheckpointsWrites(t *testing.T) {
	r, deliveries, legion := newCheckpointRig(t)
	trace := r.traceCheckpoints(t)
	settings := deliveries.Settings
	settings.StagingE2EJobName = new("staging-e2e / run-v2")
	r.putSettings(t, settings, alice)
	fail, issue := failAProductionJob(t, r), r.closedIssue(t, legion.Project)
	var job, facts int64
	trace.arm(func() { job, facts = fail(r), r.moveClose(t, issue) }, nil)
	lines := &pageLines{}
	previous := slog.Default()
	slog.SetDefault(slog.New(lines))
	r.pass(t)
	slog.SetDefault(previous)
	if job == 0 || facts == 0 {
		t.Fatalf("the pass sent no read of the deploy repository's runs, so no change committed during its rewrite (it sent %v)", trace.take())
	}
	var page map[string]slog.Value
	for _, line := range lines.lines {
		if rewrites, held := line["rewrites"]; held && rewrites.Int64() > 0 {
			page = line
		}
	}
	if page == nil {
		t.Fatalf("no page's line states a rewrite; lines: %v", lines.lines)
	}
	reads := []string{"rewrite_deploys_read_ms", "rewrite_deploy_runs_read_ms", "rewrite_pull_requests_read_ms", "rewrite_attribution_read_ms",
		"rewrite_first_days_read_ms", "rewrite_rows_read_ms", "rewrite_members_read_ms"}
	parts := []string{"rewrite_reads_ms", "checkpoint_ms", "rewrite_containment_ms", "rewrite_days_ms", "rewrite_build_ms", "rewrite_staged_members_ms",
		"rewrite_bookkeeping_ms", "rewrite_published_ms", "rewrite_mark_cuts_ms", "rewrite_first_paint_ms", "rewrite_commit_ms", "rewrite_drain_ms"}
	moments := []string{"read_unix_us", "rewrite_began_unix_us", "checkpoint_delivery_began_unix_us", "checkpoint_delivery_committed_unix_us",
		"checkpoint_legion_began_unix_us", "checkpoint_legion_committed_unix_us", "rewrite_publication_began_unix_us",
		"rewrite_publication_committed_unix_us", "page_committed_unix_us", "ended_unix_us"}
	stated := slices.Concat(reads, parts, moments, []string{
		"after", "through", "changes", "pass_began_unix_us", "delivery_began_unix_us", "delivery_folded_unix_us", "delivery_committed_unix_us",
		"legion_began_unix_us", "legion_folded_unix_us", "legion_committed_unix_us", "spans", "attribution_ms", "day_reads_ms", "attributed_prs",
		"rewrites", "rewrite_staged_rows_ms", "rewrite_publication_ms", "rewrite_total_ms", "checkpoint_changes",
		"delivery_rows_unix_us", "delivery_members_unix_us", "delivery_fold_reads_ms", "delivery_fold_waited_ms", "delivery_range_upserts_ms",
		"delivery_after_ranges_ms", "delivery_ranges", "delivery_fold_days", "delivery_fold_projects", "delivery_members", "delivery_member_runs",
		"name_left_ms"})
	for _, key := range stated {
		if _, held := page[key]; !held {
			t.Errorf("the page's line states no %s", key)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	if rewrites, taken := page["rewrites"].Int64(), page["checkpoint_changes"].Int64(); rewrites != 1 || taken < 2 {
		t.Errorf("the line states %d rewrites whose checkpoints took %d changes, want one rewrite and the job's and the facts' changes", rewrites, taken)
	}
	together := page["rewrite_reads_ms"].Float64()
	if together <= 0 || page["rewrite_deploys_read_ms"].Float64() <= 0 || page["rewrite_rows_read_ms"].Float64() <= 0 {
		t.Errorf("the line states reads of %.3f ms, the deploy runs' of %.3f ms and the stored rows' of %.3f ms, want each above 0",
			together, page["rewrite_deploys_read_ms"].Float64(), page["rewrite_rows_read_ms"].Float64())
	}
	for _, key := range reads {
		if took := page[key].Float64(); took < 0 || took > together {
			t.Errorf("the line states %s = %.3f ms, a read of the %.3f ms the rewrite's reads took side by side", key, took, together)
		}
	}
	// Every moment of the rewrite falls in exactly one part (rewriteTimes), each stated to the
	// microsecond.
	sum := 0.0
	for _, key := range parts {
		sum += page[key].Float64()
	}
	if total := page["rewrite_total_ms"].Float64(); total <= 0 || sum < total-0.1 || sum > total+0.1 {
		t.Errorf("the line states parts of %.3f ms together and a whole rewrite of %.3f ms, want the same", sum, total)
	}
	if open := page["rewrite_publication_ms"].Float64(); open <= 0 || page["rewrite_first_paint_ms"].Float64() > open || page["rewrite_commit_ms"].Float64() > open {
		t.Errorf("the line states a publication open for %.3f ms, its first paints' fold %.3f ms and its commit %.3f ms, want both within it",
			open, page["rewrite_first_paint_ms"].Float64(), page["rewrite_commit_ms"].Float64())
	}
	for i := 1; i < len(moments); i++ {
		earlier, later := page[moments[i-1]].Int64(), page[moments[i]].Int64()
		if earlier <= 0 || later < earlier {
			t.Errorf("the line states %s = %d and %s = %d, want both stated and in that order", moments[i-1], earlier, moments[i], later)
		}
	}
	for _, family := range []string{"delivery", "legion"} {
		for _, moment := range []string{"began", "committed"} {
			first, checkpoint := page[family+"_"+moment+"_unix_us"].Int64(), page["checkpoint_"+family+"_"+moment+"_unix_us"].Int64()
			if first != checkpoint {
				t.Errorf("the line states %s_%s_unix_us = %d and the checkpoint's = %d, want the checkpoint's write, the page's first of its family", family, moment, first, checkpoint)
			}
		}
	}
	t.Logf("the rewrite took %.3f ms: reads %.3f (deploys %.3f, rows %.3f, first days %.3f, members %.3f), checkpoints %.3f, days %.3f, build %.3f, publication %.3f",
		page["rewrite_total_ms"].Float64(), together, page["rewrite_deploys_read_ms"].Float64(), page["rewrite_rows_read_ms"].Float64(),
		page["rewrite_first_days_read_ms"].Float64(), page["rewrite_members_read_ms"].Float64(), page["checkpoint_ms"].Float64(),
		page["rewrite_days_ms"].Float64(), page["rewrite_build_ms"].Float64(), page["rewrite_publication_ms"].Float64())
}

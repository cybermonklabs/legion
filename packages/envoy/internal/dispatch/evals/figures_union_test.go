package evals

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestNoReadAnswersFromTheStoredFiguresOfOneDeployRepository (dispatch://INFRA-2918, T33's
// recompute): the reads of the stored figures (ReadStoredFiguresIn, StoredJobsIn) look up an eval
// keyed by the deploy repository in its project's union cut (`deploy_repo` `*`) alone, so a stored
// figure of one deploy repository apart is read by no answer, which is why no fold stores one.
// Over the settled 28-day delivery history of DELIV, which records one deploy repository, every
// offered read (each of FigureLengths ending on the figures' last end day and on the days 1, 7 and
// 14 before it, each with the range of its length just before it as its compare range) of DELIV's
// evals, with no repository, with the deploy repository named and with another repository named,
// and the stored jobs of pr-ci over each of those windows, answer the same bytes in three states:
// as the refresher left the figures; with every stored row of one deploy repository apart deleted;
// and with each such row standing again beside every union row of the same key, holding figures of
// no series. Each of the first state's reads states every keyed eval from the stored figures, so the
// reads compared are the stored figures' reads. Red where a read looks up a row of one deploy
// repository apart: the deletion or the rows of no series move its answer.
func TestNoReadAnswersFromTheStoredFiguresOfOneDeployRepository(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	deliveries := deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 28})
	r.settle(t)
	r.pass(t)
	project := deliveries.Project
	through, built := r.figuresBuilt(t)[project]
	if !built {
		t.Fatalf("%s's figures stand built through no day, and the check reads them", project)
	}
	page, err := r.registry.Current(ctx, []string{project}, "", 200, 0)
	if err != nil {
		t.Fatal(err)
	}
	var keyed []string
	var prCI *Entry
	for index, entry := range page.Items {
		if KeyedByDeployRepo(entry.Definition) {
			keyed = append(keyed, entry.Definition.EvalID)
		}
		if foldsJobs(entry.Definition) {
			prCI = &page.Items[index]
		}
	}
	if len(keyed) == 0 || prCI == nil {
		t.Fatalf("%s holds %d evals keyed by the deploy repository and pr-ci %t, and the check needs both", project, len(keyed), prCI != nil)
	}
	other := deliveries.Repos[1]
	cuts := [][]string{nil, {deliveries.DeployRepo}, {other}}
	type read struct{ window, compare Range }
	var reads []read
	for _, n := range FigureLengths {
		for _, back := range []int{0, 1, 7, 14} {
			end := through.AddDate(0, 0, -back)
			reads = append(reads, read{window: rangeOf(n, end), compare: rangeOf(n, end.AddDate(0, 0, -n))})
		}
	}
	// answers is every read's answer, by its cut and range, each eval's stated values and the
	// stored jobs of pr-ci; first checks that the stored figures stated every keyed eval.
	answers := func(what string, first bool) map[string]string {
		t.Helper()
		answered := map[string]string{}
		for _, repos := range cuts {
			var ranges []Range
			for _, one := range reads {
				ranges = append(ranges, one.window, one.compare)
			}
			state := r.readListState(t, project, repos, ranges...)
			for _, one := range reads {
				stated, _, fromFigures := state.values(t, one.window, &one.compare)
				name := fmt.Sprintf("%v %s compare %s", repos, daysText(one.window), daysText(one.compare))
				for _, id := range slices.Sorted(maps.Keys(stated)) {
					answered[name+" "+id] = stated[id]
				}
				if first {
					for _, id := range keyed {
						if !fromFigures[id] {
							t.Errorf("%s: %s of %s is stated from its day rows, and the check compares the stored figures' reads", what, id, name)
						}
					}
				}
				jobs, ok, err := StoredJobsIn(ctx, pool, *prCI, repos, one.window)
				if err != nil {
					t.Fatalf("%s: read pr-ci's stored jobs of %s: %v", what, name, err)
				}
				if first && !ok {
					t.Errorf("%s: pr-ci's jobs of %s are read from the day rows, and the check compares the stored figures' reads", what, name)
				}
				// The cells come in no order (jobCellsOf reads a map), which their readers rank.
				slices.SortFunc(jobs.Cells, func(a, b measures.JobCell) int { return strings.Compare(a.Name, b.Name) })
				encoded, err := json.Marshal(jobs)
				if err != nil {
					t.Fatalf("%s: encode pr-ci's stored jobs of %s: %v", what, name, err)
				}
				answered[name+" jobs"] = fmt.Sprintf("%t %s", ok, encoded)
			}
		}
		return answered
	}
	compare := func(what string, want, got map[string]string) {
		t.Helper()
		var moved []string
		for _, key := range slices.Sorted(maps.Keys(want)) {
			if got[key] != want[key] {
				moved = append(moved, key)
			}
		}
		if len(got) != len(want) || len(moved) > 0 {
			t.Errorf("%s: %d of the %d answers moved (%d answered), first ones:\n\t%s", what, len(moved), len(want), len(got),
				strings.Join(moved[:min(len(moved), 8)], "\n\t"))
		}
	}
	settled := answers("as the refresher left the figures", true)
	r.exec(t, "delete every stored range row of one deploy repository apart", `delete from eval_range_figures where deploy_repo not in ('', '*')`)
	r.exec(t, "delete every stored day row of one deploy repository apart", `delete from eval_day_figures where deploy_repo not in ('', '*')`)
	compare("with no stored row of one deploy repository apart", settled, answers("with no stored row of one deploy repository apart", false))
	r.exec(t, "store a range row of no series under the deploy repository beside each union row", `
		insert into eval_range_figures (project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, figures, oldest_updated_at, built_by)
		select project_key, repo, days, end_day, eval_id, $1, fold_key, '\x00', oldest_updated_at, 'test'
		from eval_range_figures where deploy_repo = '*'`, deliveries.DeployRepo)
	r.exec(t, "store a day row of no series under the deploy repository beside each union row", `
		insert into eval_day_figures (project_key, repo, day, eval_id, deploy_repo, fold_key, figures, rows_stamp, built_by)
		select project_key, repo, day, eval_id, $1, fold_key, '\x00', rows_stamp, 'test'
		from eval_day_figures where deploy_repo = '*'`, deliveries.DeployRepo)
	if n := r.count(t, `select count(*) from eval_range_figures where deploy_repo = $1`, deliveries.DeployRepo); n == 0 {
		t.Fatalf("no stored range row of %s stands, and the check needs some", deliveries.DeployRepo)
	}
	compare("with a row of no series under the deploy repository beside each union row", settled,
		answers("with a row of no series under the deploy repository beside each union row", false))
	t.Logf("%d answers of %d reads in each of 3 cuts compared in three states of the stored rows of %s", len(settled), len(reads), deliveries.DeployRepo)
}

// rangeRowsSent is a tracer (storetest.TracedStore) that counts, by deploy repository, the rows
// each statement that upserts stored range figures sends (upsertRangeFigures: its $10).
type rangeRowsSent struct {
	mu   sync.Mutex
	rows map[string]int
}

func (s *rangeRowsSent) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.HasPrefix(strings.TrimSpace(data.SQL), "insert into eval_range_figures") || len(data.Args) < 10 {
		return ctx
	}
	if repos, ok := data.Args[9].([]string); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, repo := range repos {
			s.rows[repo]++
		}
	}
	return ctx
}

func (s *rangeRowsSent) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers the rows counted since the last take, and forgets them.
func (s *rangeRowsSent) take() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.rows
	s.rows = map[string]int{}
	return taken
}

// TestAPageOfProductionJobsUpsertsTheUnionCutsRangesAlone (dispatch://INFRA-2918, T33's
// recompute, phase C): a page of 14 production jobs that fail, each of a deploy run on another day
// of the settled 28-day delivery history, upserts the stored range figures of the evals the jobs
// move in the project's own cut and the deploy repository's, each of no deploy repository or of the
// union cut (`deploy_repo` `*`), and none of one deploy repository apart, which no read looks up.
// The 14 days lie across the history's 28, so each of the 8 lengths of FigureLengths ends on at most
// the 30 days from the first moved day through the figures' last end day (FigureLead days after
// today): 240 ranges of each eval and cut, and the page moves 8 evals (deploy-frequency,
// deploy-run-success, the three lead times to production, production-deploy, staging-deploy and
// staging-e2e, whose rows move with the deploys' projects) in 2 cuts, so at most 3,840 range rows.
// It upserted 7,680, half of them those of the deploy repository apart, which were half the
// statements a pass's day write sent and about half of their 190 ms on a pod's two CPUs. Red where
// a write folds a figure of one deploy repository apart.
func TestAPageOfProductionJobsUpsertsTheUnionCutsRangesAlone(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	pool := r.database.Pool
	deliveries := deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 28})
	r.settle(t)
	r.pass(t)
	type flip struct {
		run delivery.DeliveryRun
		job string
	}
	byDay := map[time.Time]flip{}
	for _, run := range deliveries.Runs {
		if run.Kind != delivery.DeliveryRunKindDeploy {
			continue
		}
		day := run.StartedAt.UTC().Truncate(24 * time.Hour)
		for _, job := range deliveries.Jobs[run.RunID] {
			if _, held := byDay[day]; !held && slices.Contains(deliveries.Settings.ProductionJobNames, job.Name) &&
				job.Conclusion != nil && *job.Conclusion == delivery.DeliveryJobConclusionSuccess {
				byDay[day] = flip{run: run, job: job.Name}
			}
		}
	}
	days := slices.SortedFunc(maps.Keys(byDay), time.Time.Compare)
	var picked []flip
	for index, day := range days {
		if index%2 == 0 && len(picked) < 14 {
			picked = append(picked, byDay[day])
		}
	}
	if len(picked) != 14 {
		t.Fatalf("the history holds a successful production job on %d days, and the check fails one on 14", len(days))
	}
	for _, one := range picked {
		r.exec(t, "fail a production job", `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and name = $3`,
			one.run.Repo, one.run.RunID, one.job)
	}
	sent := &rangeRowsSent{rows: map[string]int{}}
	plain := r.registry
	r.registry = New(storetest.TracedStore(t, r.database, sent), r.documents, plain.events, plain.attributor)
	r.pass(t)
	r.registry = plain
	rows := sent.take()
	total, apart := 0, 0
	for repo, n := range rows {
		total += n
		if repo != "" && repo != unionDeployRepo {
			apart += n
		}
	}
	const bound = 3840
	if apart > 0 || total == 0 || total > bound {
		t.Errorf("the page of %d failed production jobs upserted %d stored range rows, %d of them of one deploy repository apart (%v); want at most %d and none apart",
			len(picked), total, apart, rows, bound)
	}
	t.Logf("the page of %d failed production jobs upserted %d stored range rows by deploy repository: %v", len(picked), total, rows)
}

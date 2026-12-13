package evals

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The attribution of what a repository holds to the projects whose default repository it is: a pull
// request with no issue, a CI job of such a pull request or of none, and a deploy run that ships
// such a pull request or none count for each project whose default repository
// (projects.default_repo) is their repository; a pull request whose issue is held only through its
// project's default repository counts for that project while that default is its repository, a
// selection the published defaults make at read time; a deploy counts once in each project, through
// an issue where any of the pull requests it ships reached that project through one.

// defaultTally is what one eval's series counts for a project over a read: its rows' n and how many
// of them came through a default repository.
type defaultTally struct{ n, via int }

// readTallies reads, through the window read (DayWindowIn, over the deploy
// repository the rows stand recorded under), project's rows of each eval of series (by slug, the
// series to tally) on day, and answers each eval's tally and how many rows the read answered.
func (r *refresherRig) readTallies(t *testing.T, project string, series map[string]string, day time.Time) (map[string]defaultTally, int) {
	t.Helper()
	ctx := t.Context()
	page, err := r.registry.Current(ctx, []string{project}, "", 200, 0)
	if err != nil {
		t.Fatalf("read %s's evals: %v", project, err)
	}
	var entries []Entry
	for _, entry := range page.Items {
		if _, held := series[entry.Definition.Slug]; held {
			entries = append(entries, entry)
		}
	}
	if len(entries) != len(series) {
		t.Fatalf("%s holds %d of the %d evals the read tallies", project, len(entries), len(series))
	}
	deployRepo, err := DeployRepoIn(ctx, r.database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := DayWindowIn(ctx, r.database.Pool, []string{project}, entries, deployRepo, nil, Range{From: day, To: day.AddDate(0, 0, 1)}, nil)
	if err != nil {
		t.Fatalf("read %s's day rows of %s: %v", project, day.Format(time.DateOnly), err)
	}
	tallies, held := map[string]defaultTally{}, 0
	for _, row := range rows {
		slug := slugOf(project, row.EvalID)
		if row.Part.Series != series[slug] {
			continue
		}
		held++
		tallies[slug] = defaultTally{n: tallies[slug].n + row.Part.N, via: tallies[slug].via + row.Part.ViaRepository}
	}
	return tallies, held
}

// One day in acme/alpha, the deploy repository and the default repository of both ALPHA and BETA:
// deploy X ships PR1 (ALPHA-1's) and PR2 (no issue), deploy Y ships PR3 (no issue), and deploy Z
// ships only PR4 (ALPHA-1's). deploy-frequency should count X, Y and Z for ALPHA (X and Z through
// ALPHA-1, Y through the default repository) and X and Y for BETA (each through the default
// repository: X ships PR2, and BETA is no project of X's issues), each deploy once in each, and
// production-deploy each deploy's production job once for each project that counts its deploy.
// The read the test makes tells only how many deploys each project counts and how many of them
// came through a default repository: each of the two evals counts three for ALPHA, one of them
// through the default repository, and two for BETA, both through it. Red under the rule that
// counts a row with no issue for no project: ALPHA counts X and Z and BETA nothing.
func TestADeployCountsOnceInEachProjectWhoseIssueOrDefaultRepositoryItReaches(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	day := refresherToday.AddDate(0, 0, -1)
	at := func(hour, minute int) time.Time {
		return day.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
	}
	actor := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "system", ID: "default-repository-test"}}
	r.exec(t, "the projects", `insert into projects (key, name, default_assignee, next_number, default_repo)
		values ('ALPHA', 'Alpha', 'alice', 2, $1), ('BETA', 'Beta', 'alice', 1, $1)`, alphaRepo)
	r.exec(t, "the issue", `insert into issues (key, project_key, number, title, status, rank, repo, created_by, created_at)
		values ('ALPHA-1', 'ALPHA', 1, 'Alpha work', 'in_progress', '00000001', $1, '{"kind":"system","id":"default-repository-test"}', $2)`,
		alphaRepo, day.AddDate(0, 0, -1))
	production := "production / apply"
	if _, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: alphaRepo, DeployWorkflowPath: ".github/workflows/deploy.yml", ProductionJobNames: []string{production},
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml", PopulationAuthors: []string{"dev-ana"}, ExcludedRepos: []string{},
	}, actor); err != nil {
		t.Fatalf("write the delivery settings: %v", err)
	}
	for _, pr := range []struct {
		number int
		issue  *string
		merged time.Time
	}{
		{1, new("ALPHA-1"), at(9, 0)},
		{2, nil, at(9, 10)},
		{3, nil, at(11, 0)},
		{4, new("ALPHA-1"), at(13, 0)},
	} {
		if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
			Repo: alphaRepo, Number: pr.number, Title: fmt.Sprintf("Change %d", pr.number),
			URL: fmt.Sprintf("https://github.com/%s/pull/%d", alphaRepo, pr.number), Author: "dev-ana",
			CreatedAt: new(pr.merged.Add(-time.Hour)), MergedAt: new(pr.merged), IssueKey: pr.issue, Sessions: []string{},
		}); err != nil {
			t.Fatalf("write %s#%d: %v", alphaRepo, pr.number, err)
		}
	}
	// X is created after PR1 and PR2 merge, Y after PR3, Z after PR4, each reaching production
	// before the next merge, so each ships the pull requests merged since the one before it.
	for _, deploy := range []struct {
		id      int64
		created time.Time
	}{{301, at(10, 0)}, {302, at(12, 0)}, {303, at(14, 0)}} {
		started, completed := deploy.created.Add(time.Minute), deploy.created.Add(20*time.Minute)
		if err := delivery.UpsertRun(ctx, pool, delivery.DeliveryRun{
			Repo: alphaRepo, RunID: deploy.id, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: fmt.Sprintf("%040d", deploy.id),
			HeadCommitAt: deploy.created.Add(-time.Minute), StartedAt: started, CreatedAt: new(deploy.created), CompletedAt: &completed,
			Conclusion: new(delivery.DeliveryRunConclusionSuccess), URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", alphaRepo, deploy.id),
			HeadBranch: new("main"), Event: new("push"),
		}); err != nil {
			t.Fatalf("write deploy run %d: %v", deploy.id, err)
		}
		job := delivery.DeliveryRunJob{Name: production, StartedAt: new(started.Add(time.Minute)), CompletedAt: new(completed.Add(-time.Minute)),
			Conclusion: new(delivery.DeliveryJobConclusionSuccess)}
		if err := delivery.UpsertRunJobs(ctx, pool, alphaRepo, deploy.id, []delivery.DeliveryRunJob{job}, true); err != nil {
			t.Fatalf("write the job of deploy run %d: %v", deploy.id, err)
		}
	}
	settings, err := delivery.GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the delivery settings: %v", err)
	}
	shipEvalHistory(t, r.rig, settings, day.AddDate(0, 0, -1))
	r.settle(t)

	series := map[string]string{SlugDeployFrequency: "deploys", SlugProductionDeploy: "minutes"}
	want := map[string]map[string]defaultTally{
		"ALPHA": {SlugDeployFrequency: {n: 3, via: 1}, SlugProductionDeploy: {n: 3, via: 1}},
		"BETA":  {SlugDeployFrequency: {n: 2, via: 2}, SlugProductionDeploy: {n: 2, via: 2}},
	}
	for _, project := range []string{"ALPHA", "BETA"} {
		got, rows := r.readTallies(t, project, series, day)
		t.Logf("%s reads %d day rows of %s: %v", project, rows, day.Format(time.DateOnly), got)
		for slug, name := range series {
			if got[slug] != want[project][slug] {
				t.Errorf("%s's %s.%s counts %d, %d through a default repository; want %d and %d",
					project, slug, name, got[slug].n, got[slug].via, want[project][slug].n, want[project][slug].via)
			}
		}
	}
}

// pierRepo and quayRepo are the default repositories of PIER and QUAY (seedPierAndQuay).
const pierRepo, quayRepo = "acme/pier", "acme/quay"

// seedPierAndQuay writes the history of a pull request held only through its project's default
// repository, and answers its day, yesterday: acme/quay is QUAY's default repository and the
// deploy repository, and acme/quay#1, merged yesterday, names PIER-1 alone, an issue of PIER that
// owns no repository and has no parent, while PIER's default is acme/pier; a deploy run ships it
// and a PR-checks run checks it, each with one job.
func seedPierAndQuay(t *testing.T, r *refresherRig) time.Time {
	t.Helper()
	ctx, pool := t.Context(), r.database.Pool
	day := refresherToday.AddDate(0, 0, -1)
	at := func(hour int) time.Time { return day.Add(time.Duration(hour) * time.Hour) }
	actor := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "system", ID: "default-repository-test"}}
	r.exec(t, "the projects", `insert into projects (key, name, default_assignee, next_number, default_repo)
		values ('PIER', 'Pier', 'alice', 2, $1), ('QUAY', 'Quay', 'alice', 1, $2)`, pierRepo, quayRepo)
	r.exec(t, "the issue", `insert into issues (key, project_key, number, title, status, rank, created_by, created_at)
		values ('PIER-1', 'PIER', 1, 'Pier work', 'in_progress', '00000001', '{"kind":"system","id":"default-repository-test"}', $1)`,
		day.AddDate(0, 0, -1))
	production := "production / apply"
	settings, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: quayRepo, DeployWorkflowPath: ".github/workflows/deploy.yml", ProductionJobNames: []string{production},
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml", PopulationAuthors: []string{"dev-ana"}, ExcludedRepos: []string{},
	}, actor)
	if err != nil {
		t.Fatalf("write the delivery settings: %v", err)
	}
	// The attribution's inputs, as GitHub gave them: the title names PIER-1, which resolves to
	// acme/pier, so no issue is held and the row names none.
	if err := delivery.UpsertPullRequest(ctx, pool, delivery.DeliveryPullRequest{
		Repo: quayRepo, Number: 1, Title: "PIER-1: change the pier", URL: "https://github.com/" + quayRepo + "/pull/1", Author: "dev-ana",
		CreatedAt: new(at(8)), MergedAt: new(at(9)), Sessions: []string{},
		Attribution: &delivery.AttributionInputs{TitleKeys: []string{"PIER-1"}, CitedIssues: []string{}, BranchKeys: []string{}, CommitKeys: []string{},
			BodyTrailerKeys: []string{}, CommitTrailerKeys: []string{}},
	}); err != nil {
		t.Fatalf("write %s#1: %v", quayRepo, err)
	}
	for _, run := range []struct {
		id      int64
		kind    delivery.DeliveryRunKind
		created time.Time
		job     string
	}{
		{301, delivery.DeliveryRunKindDeploy, at(10), production},
		{401, delivery.DeliveryRunKindPRChecks, at(8).Add(30 * time.Minute), "lint"},
	} {
		started, completed := run.created.Add(time.Minute), run.created.Add(20*time.Minute)
		stored := delivery.DeliveryRun{
			Repo: quayRepo, RunID: run.id, Kind: run.kind, HeadSHA: fmt.Sprintf("%040d", run.id), HeadCommitAt: run.created.Add(-time.Minute),
			StartedAt: started, CreatedAt: new(run.created), CompletedAt: &completed, Conclusion: new(delivery.DeliveryRunConclusionSuccess),
			URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", quayRepo, run.id), HeadBranch: new("main"), Event: new("push"),
		}
		if run.kind == delivery.DeliveryRunKindPRChecks {
			stored.PRNumber, stored.HeadBranch, stored.Event = new(1), new("feature/pier"), new("pull_request")
		}
		if err := delivery.UpsertRun(ctx, pool, stored); err != nil {
			t.Fatalf("write run %d: %v", run.id, err)
		}
		job := delivery.DeliveryRunJob{Name: run.job, StartedAt: new(started.Add(time.Minute)), CompletedAt: new(completed.Add(-time.Minute)),
			Conclusion: new(delivery.DeliveryJobConclusionSuccess)}
		if err := delivery.UpsertRunJobs(ctx, pool, quayRepo, run.id, []delivery.DeliveryRunJob{job}, true); err != nil {
			t.Fatalf("write the job of run %d: %v", run.id, err)
		}
	}
	shipEvalHistory(t, r.rig, settings, day.AddDate(0, 0, -1))
	return day
}

// Over seedPierAndQuay's history, which holds a pull request only through its project's default
// repository, QUAY counts the pull request, the deploy run that ships it and its PR-checks run
// through the repository and PIER counts none of them, until a move of PIER's default to acme/quay
// re-attributes them to PIER through its issue (via 0) at read time, within the page that
// publishes the move (pageAlone) and still once the refresher settles; neither that move nor the
// move back writes a day row or a member, and the move back gives back the first count. Red where
// the day rows follow delivery_pull_requests.issue_key alone, which the move leaves null: PIER
// then reads the repository's rows as QUAY does, through the repository.
func TestADefaultMoveReattributesAPullRequestHeldThroughItWithNoDayRowWritten(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	day := seedPierAndQuay(t, r)
	r.settle(t)

	series := map[string]string{
		SlugPROpenToMerge: measures.SeriesMinutes, SlugReworkShare: measures.SeriesPRs,
		SlugDeployFrequency: measures.SeriesDeploys, SlugPRCI: measures.SeriesMinutes,
	}
	// check reads both projects' tallies of the day: each eval of series counts one for counting,
	// via of them through the repository, and none for the other project.
	check := func(what, counting string, via int) {
		t.Helper()
		for _, project := range []string{"PIER", "QUAY"} {
			got, rows := r.readTallies(t, project, series, day)
			for slug, name := range series {
				want := defaultTally{}
				if project == counting {
					want = defaultTally{n: 1, via: via}
				}
				if got[slug] != want {
					t.Errorf("%s: %s's %s.%s counts %d, %d through a default repository; want %d and %d (%d day rows read)",
						what, project, slug, name, got[slug].n, got[slug].via, want.n, want.via, rows)
				}
			}
		}
	}
	check("before the move", "QUAY", 1)

	show := func(xmin string) string { return "written by " + xmin }
	for _, move := range []struct {
		name, repo, counting string
		via                  int
	}{
		{"after PIER's default moves to " + quayRepo, quayRepo, "PIER", 0},
		{"after PIER's default moves back to " + pierRepo, pierRepo, "QUAY", 1},
	} {
		rows, members := r.xmins(t, dayRowXmins), r.xmins(t, memberXmins)
		r.exec(t, "move PIER's default repository", `update projects set default_repo = $1 where key = 'PIER'`, move.repo)
		r.pageAlone(t)
		if published, err := PublishedDefaultIn(ctx, pool, "PIER"); err != nil || published != move.repo {
			t.Fatalf("%s: PIER publishes %q as its default (%v), want %s", move.name, published, err, move.repo)
		}
		check(move.name+", right after the page that published it", move.counting, move.via)
		r.settle(t)
		if differ := sameValues(r.xmins(t, dayRowXmins), rows, show); len(differ) > 0 {
			t.Errorf("%s: the move wrote day rows, first ones:\n\t%s", move.name, strings.Join(differ, "\n\t"))
		}
		if differ := sameValues(r.xmins(t, memberXmins), members, show); len(differ) > 0 {
			t.Errorf("%s: the move wrote members, first ones:\n\t%s", move.name, strings.Join(differ, "\n\t"))
		}
		check(move.name, move.counting, move.via)
	}
}

// owedPass makes one refresher pass as of the rig's clock with batch (nil for none) while a wake
// of its loop is owed (duty.WakeOwed), as when a change commits during the pass: once the pass has
// made one write of its walks, its rebuild's queue or its cleanup, it stops there for the wake
// (refresh.yields).
func (r *refresherRig) owedPass(t *testing.T, batch *gapBatch) {
	t.Helper()
	owed := make(chan struct{}, 1)
	owed <- struct{}{}
	r.refreshIn(duty.WithWake(t.Context(), owed), t, batch)
}

// Clearing the last default repository a project holds (PUT /api/v1/projects/{key}/default-repository
// with {"repo": null}) is published by one page: the page's commit drops the published default and
// logs one eval_days change of no eval for the project (delivery.EvalDaysWrittenByDefaults), and
// the passes after it find every default published and publish nothing. Red where the commit hands
// the published projects over as a nil slice, which the database reads as null: its delete of the
// defaults no project holds then deletes none, and every page publishes the clear again.
func TestClearingTheLastDefaultRepositoryIsPublishedOnce(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	r.exec(t, "give EVAL a default repository", `update projects set default_repo = 'acme/web' where key = $1`, r.project)
	r.pass(t)
	if published, err := PublishedDefaultIn(ctx, pool, r.project); err != nil || published != "acme/web" {
		t.Fatalf("%s publishes %q as its default (%v), want acme/web", r.project, published, err)
	}
	published := func(after int64) int {
		t.Helper()
		changes, err := delivery.ChangesSince(ctx, pool, after, 100000)
		if err != nil {
			t.Fatalf("read the delivery changes after %d: %v", after, err)
		}
		logged := 0
		for _, change := range changes {
			if change.Kind == delivery.ChangeKindEvalDays && change.RunKind == delivery.EvalDaysWrittenByDefaults {
				if change.Repo != r.project || change.Ref != "" {
					t.Errorf("a page logged the defaults change %+v, want one of %s and of no eval", change, r.project)
				}
				logged++
			}
		}
		return logged
	}

	r.exec(t, "clear EVAL's default repository", `update projects set default_repo = null where key = $1`, r.project)
	seq := r.latestSeq(t)
	r.pass(t)
	if held, err := PublishedDefaultIn(ctx, pool, r.project); err != nil || held != "" {
		t.Errorf("after the pass %s publishes %q as its default (%v), want none", r.project, held, err)
	}
	if logged := published(seq); logged != 1 {
		t.Errorf("the pass after the clear logged %d defaults changes, want one", logged)
	}
	seq = r.latestSeq(t)
	for range 3 {
		r.pass(t)
	}
	if logged := published(seq); logged != 0 {
		t.Errorf("the three passes after the clear was published logged %d defaults changes, want none: the clear is published again", logged)
	}
}

// A commit of a move of the default repositories locks every published default before it writes
// one, in the byte order of their keys (readPublishedDefaults), as the boot's rename pass locks
// those it moves (store's lockRenamedDefaults): the order the eval tables' lock order gives them.
// ALPHA's published default moves and BRAVO's is cleared, and a transaction holds ALPHA's row, as
// a rename pass that reached it would: the commit waits for it holding no lock of BRAVO's, and,
// once let on, publishes ALPHA's move and BRAVO's clear. Red where the commit deletes the defaults
// no project holds before it takes the rest in the order of their keys: it then holds BRAVO's row
// while it waits for ALPHA's, the other way round from the rename pass, and the two deadlock where
// the pass holds ALPHA's and waits for BRAVO's.
func TestAMoveLocksThePublishedDefaultsInTheOrderOfTheirKeys(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	r.exec(t, "the projects", `insert into projects (key, name, default_assignee, default_repo)
		values ('ALPHA', 'Alpha', 'alice', 'acme/next'), ('BRAVO', 'Bravo', 'alice', null)`)
	r.exec(t, "publish the defaults before the move", `insert into eval_days_defaults (project_key, repo) values ('ALPHA', 'acme/alpha'), ('BRAVO', 'acme/bravo')`)
	work := &pageWork{}
	if err := r.registry.newRefresh(r.build, r.now, r.batch).syncDefaults(ctx, work); err != nil || work.defaults == nil {
		t.Fatalf("the page reads no move of the defaults (%v)", err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the hold of ALPHA's published default: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select from eval_days_defaults where project_key = 'ALPHA' for update`); err != nil {
		t.Fatalf("hold ALPHA's published default: %v", err)
	}
	committed := make(chan error, 1)
	go func() {
		committed <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := r.registry.publishDefaults(ctx, tx, r.build, work.defaults)
			return err
		})
	}()
	testwait.Until(t, "the commit of the move to wait for ALPHA's published default", func() (int, bool) {
		select {
		case err := <-committed:
			t.Fatalf("the commit of the move answered (%v) while ALPHA's published default was held, want it to wait for it", err)
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	probe, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the probe of BRAVO's published default: %v", err)
	}
	_, err = probe.Exec(ctx, `select from eval_days_defaults where project_key = 'BRAVO' for update nowait`)
	_ = probe.Rollback(ctx)
	if err != nil {
		t.Errorf("while the commit of the move waited for ALPHA's published default, a lock of BRAVO's answered %v; want it free, the commit holding no row of a later key", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("let the commit of the move on: %v", err)
	}
	if err := testwait.Receive(t, "the commit of the move", committed); err != nil {
		t.Fatalf("the commit of the move: %v", err)
	}
	for project, want := range map[string]string{"ALPHA": "acme/next", "BRAVO": ""} {
		if published, err := PublishedDefaultIn(ctx, pool, project); err != nil || published != want {
			t.Errorf("after the commit of the move %s publishes %q as its default (%v), want %q", project, published, err, want)
		}
	}
}

// The judging project (judgingProject) is the one whose published default is the deploy
// repository the delivery settings name, the one whose evals DeployRepoEvals reads for
// delivery_settings.deploy_repo, whichever deploy
// repository the day rows stand built under (eval_days_settings, which lags the settings until the
// refresher's rewrite of a settings change commits). The settings name acme/next while the rows
// stand built under acme/before, and ALPHA, which publishes no default yet, holds acme/next as its
// own: the page reads ALPHA as the judge the move moves to, and its commit logs one change under
// the deploy repository (delivery.JudgingMoved). Red where the page judges by the repository the
// rows stand built under: it then moves no judge, and logs no such change.
func TestAMoveJudgesByTheDeployRepositoryTheDeliverySettingsName(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	if _, err := delivery.PutSettings(ctx, pool, delivery.DeliverySettings{
		DeployRepo: "acme/next", DeployWorkflowPath: ".github/workflows/deploy.yml", ProductionJobNames: []string{"production / apply"},
		PRChecksWorkflowPath: ".github/workflows/pr-checks.yml", PopulationAuthors: []string{"dev-ana"}, ExcludedRepos: []string{},
	}, model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "system", ID: "default-repository-test"}}); err != nil {
		t.Fatalf("write the delivery settings: %v", err)
	}
	r.exec(t, "stand the rows built under another deploy repository", `
		insert into eval_days_settings (production_job_names, deploy_repo) values ('{production / apply}', 'acme/before')`)
	r.exec(t, "give ALPHA the settings' deploy repository as its default", `
		insert into projects (key, name, default_assignee, default_repo) values ('ALPHA', 'Alpha', 'alice', 'acme/next')`)
	work := &pageWork{}
	if err := r.registry.newRefresh(r.build, r.now, r.batch).syncDefaults(ctx, work); err != nil || work.defaults == nil {
		t.Fatalf("the page reads no move of the defaults (%v)", err)
	}
	if work.defaults.judgingWas != "" || work.defaults.judge != "ALPHA" {
		t.Errorf("the move moves the judge from %q to %q, want from none to ALPHA", work.defaults.judgingWas, work.defaults.judge)
	}
	seq := r.latestSeq(t)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := r.registry.publishDefaults(ctx, tx, r.build, work.defaults)
		return err
	}); err != nil {
		t.Fatalf("commit the move: %v", err)
	}
	if _, err := delivery.DrainPending(ctx, pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	changes, err := delivery.ChangesSince(ctx, pool, seq, 100000)
	if err != nil {
		t.Fatalf("read the delivery changes after %d: %v", seq, err)
	}
	judged := 0
	for _, change := range changes {
		if delivery.JudgingMoved(change) {
			judged++
		}
	}
	if judged != 1 {
		t.Errorf("the commit of the move logged %d changes that the judging project moved (delivery.JudgingMoved), want one", judged)
	}
}

// The readers of an owner key are decided at read time by the published defaults
// (eval_project_owners, eval_owner_readers): a plain key is read by each project whose default is
// its repository, through the repository, less its sharers; a key that carries lists is read by the
// project each list picks (its first condition whose default is the key's repository, else its
// terminal), through its issue, and, where a list picks none, by each project whose default is the
// repository, through the repository, less its sharers; a project reached both ways reads through
// its issue. Once GAMMA's default moves to the repository, each list that names it as a condition
// picks GAMMA, so a key whose every list does is read by GAMMA alone, one with another list by
// that list's pick as well, and the plain keys by GAMMA too, through the repository.
func TestTheReadersOfAnOwnerKeyAreTheProjectsThePublishedDefaultsPick(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	const repo, other = "acme/r", "acme/other"
	r.exec(t, "the projects", `insert into projects (key, name, default_assignee) values
		('ALPHA', 'Alpha', 'alice'), ('BETA', 'Beta', 'alice'), ('GAMMA', 'Gamma', 'alice'), ('DELTA', 'Delta', 'alice')`)
	r.exec(t, "publish the defaults", `insert into eval_days_defaults (project_key, repo) values ('ALPHA', $1), ('BETA', upper($1)), ('GAMMA', $2)`,
		repo, other)
	keys := map[string]string{
		"plain":                 OwnerKey(repo, nil, nil),
		"plain with a sharer":   OwnerKey(repo, []string{"ALPHA"}, nil),
		"a condition picks":     OwnerKey(repo, nil, []attributionList{{conditions: []string{"GAMMA", "ALPHA"}}}),
		"the terminal picks":    OwnerKey(repo, nil, []attributionList{{conditions: []string{"GAMMA"}, terminal: "DELTA"}}),
		"none picks":            OwnerKey(repo, nil, []attributionList{{conditions: []string{"GAMMA"}}}),
		"a sharer and two ways": OwnerKey(repo, []string{"BETA"}, []attributionList{{conditions: []string{"GAMMA"}}, {conditions: []string{"ALPHA"}}}),
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := recordOwners(ctx, tx, slices.Collect(maps.Values(keys))); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	readers := func() map[string]string {
		t.Helper()
		rows, err := pool.Query(ctx, `select owner, project_key, via from eval_project_owners where owner <> project_key order by owner, project_key`)
		if err != nil {
			t.Fatalf("read the readers: %v", err)
		}
		read := map[string][]string{}
		var owner, project string
		var via bool
		if _, err := pgx.ForEachRow(rows, []any{&owner, &project, &via}, func() error {
			read[owner] = append(read[owner], fmt.Sprintf("%s via=%t", project, via))
			return nil
		}); err != nil {
			t.Fatalf("read the readers: %v", err)
		}
		byCase := map[string]string{}
		for name, key := range keys {
			byCase[name] = strings.Join(read[key], ", ")
		}
		return byCase
	}
	check := func(what string, want map[string]string) {
		t.Helper()
		got := readers()
		for _, name := range slices.Sorted(maps.Keys(keys)) {
			if got[name] != want[name] {
				t.Errorf("%s: %s (%s) is read by [%s], want [%s]", what, name, keys[name], got[name], want[name])
			}
		}
	}
	check("GAMMA's default elsewhere", map[string]string{
		"plain":                 "ALPHA via=true, BETA via=true",
		"plain with a sharer":   "BETA via=true",
		"a condition picks":     "ALPHA via=false",
		"the terminal picks":    "DELTA via=false",
		"none picks":            "ALPHA via=true, BETA via=true",
		"a sharer and two ways": "ALPHA via=false",
	})
	r.exec(t, "publish GAMMA's move", `update eval_days_defaults set repo = $1 where project_key = 'GAMMA'`, repo)
	check("GAMMA's default the repository", map[string]string{
		"plain":                 "ALPHA via=true, BETA via=true, GAMMA via=true",
		"plain with a sharer":   "BETA via=true, GAMMA via=true",
		"a condition picks":     "GAMMA via=false",
		"the terminal picks":    "GAMMA via=false",
		"none picks":            "GAMMA via=false",
		"a sharer and two ways": "ALPHA via=false, GAMMA via=false",
	})
}

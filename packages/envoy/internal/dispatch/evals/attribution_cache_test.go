package evals

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// sameCandidates reports whether got and want hold the same pull requests, each with the same
// candidates (a nil and an empty list alike, as attributionListOf reads them).
func sameCandidates(got, want map[delivery.PullRequestKey][]delivery.ResolvedCandidate) bool {
	if len(got) != len(want) {
		return false
	}
	for pull, candidates := range want {
		held, found := got[pull]
		if !found || !slices.Equal(held, candidates) {
			return false
		}
	}
	return true
}

// itoa is n in decimal.
func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// TestTheAttributionCacheAnswersWhatTheWalkAnswers (dispatch://INFRA-2918, the architect's
// conditions, dispatch://INFRA-2918/comment/17575d24-37ac-440d-aede-e2674bb4df52): over the
// delivery history of DELIV, every pull request and one no row holds, the cache answers what the
// walk (delivery.Attributor.ResolvedCandidates) answers: with no row held, storing a row of each
// stored pull request; reusing a row whose stamp stands, so a row made to say otherwise is what it
// answers (the control that the rows are read); and computing again where a row's issue versions,
// its inputs or its statement moved, where a row does not decode, and where the table cannot be
// read at all, each answer the walk's.
func TestTheAttributionCacheAnswersWhatTheWalkAnswers(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	pool := r.database.Pool
	deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 5})
	rows, err := pool.Query(t.Context(), `select repo, number from delivery_pull_requests order by repo, number`)
	if err != nil {
		t.Fatal(err)
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (delivery.PullRequestKey, error) {
		var pull delivery.PullRequestKey
		var number int32
		err := row.Scan(&pull.Repo, &number)
		pull.Number = int(number)
		return pull, err
	})
	if err != nil {
		t.Fatal(err)
	}
	pulls = append(pulls, delivery.PullRequestKey{Repo: "acme/nowhere", Number: 1})
	attributor, ctx := r.registry.attributor, withAttributionCache(t.Context())
	want, err := attributor.ResolvedCandidates(t.Context(), pool, pulls)
	if err != nil {
		t.Fatal(err)
	}
	read := func(what string) map[delivery.PullRequestKey][]delivery.ResolvedCandidate {
		t.Helper()
		got, err := resolvedCandidates(ctx, pool, attributor, pulls)
		if err != nil {
			t.Fatalf("%s: the cached read failed: %v", what, err)
		}
		return got
	}
	if got := read("no row held"); !sameCandidates(got, want) {
		t.Errorf("with no row held the cache answers %d pull requests otherwise than the walk's %d", len(got), len(want))
	}
	if held := r.count(t, `select count(*) from delivery_attribution`); held != len(pulls)-1 {
		t.Errorf("the cache holds %d rows after its first read, want one for each of the %d stored pull requests", held, len(pulls)-1)
	}
	// lie makes the cached answer of every row where holds say otherwise.
	lie := func(where string) {
		r.exec(t, "make the cached answers say otherwise", `update delivery_attribution set candidates = '[{"Key":"CACHED-1"}]'::jsonb where `+where)
	}
	lie("true")
	if got := read("every stamp standing"); sameCandidates(got, want) || !slices.Equal(got[pulls[0]], []delivery.ResolvedCandidate{{Key: "CACHED-1"}}) {
		t.Fatalf("with every stamp standing the cache answers its rows' candidates as stored, want CACHED-1 for %v: it read %v", pulls[0], got[pulls[0]])
	}
	// A row that names no issue is stamped by no issue's version: the first case lies about the
	// rows that name one alone, after a read that undoes the control's lie.
	for _, move := range []struct{ what, lied, statement string }{
		{"an issue version moved", `issues <> '{}'::jsonb`, `update issues set title = title`},
		{"its inputs moved", "true", `update delivery_attribution set inputs = 'moved'`},
		{"its statement moved", "true", `update delivery_attribution set statement = 'another build'`},
		{"a row that does not decode", "true", `update delivery_attribution set candidates = '"no list"'::jsonb`},
	} {
		if move.what == "an issue version moved" {
			r.exec(t, "undo the control's lie", `update delivery_attribution set inputs = 'moved'`)
			read("the control's lie undone")
		}
		lie(move.lied)
		r.exec(t, move.what, move.statement)
		if got := read(move.what); !sameCandidates(got, want) {
			t.Errorf("where %s the cache answers otherwise than the walk", move.what)
		}
	}
	r.exec(t, "take the table away", `alter table delivery_attribution rename to delivery_attribution_gone`)
	if got := read("the table unreadable"); !sameCandidates(got, want) {
		t.Error("with the table unreadable the cache answers otherwise than the walk")
	}
}

// TestALinkMovesTheCachedAttributionOfThePullRequestsItCredits: an external link is read by the two
// link sources of the candidates walk, a link to the pull request's URL and one to a GitHub issue
// it cites, and a pull request's row and the issues its key sources name do not hold it. So over
// DELIV's history, with every answer cached, a link added to one pull request's URL and one to a
// URL another cites move the two answers (the control: the walk's answer moves), and the cache
// answers what the walk does, before and after the links are deleted again; and a move of each
// link's issue reaches the pull request it credits (pullRequestsThrough), whose key sources name
// that issue nowhere.
func TestALinkMovesTheCachedAttributionOfThePullRequestsItCredits(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	pool := r.database.Pool
	deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 5})
	const cited = "https://github.com/acme/deliv-platform/issues/9001"
	var urlRepo, citedRepo, linked, citer string
	var urlNumber, citedNumber int32
	if err := pool.QueryRow(t.Context(), `
		select a.repo, a.number, b.repo, b.number,
			(select key from issues where key <> all(a.attribution_title_keys) and project_key = 'DELIV' order by key collate "C" limit 1),
			(select key from issues where key <> all(b.attribution_title_keys) and project_key = 'DELIV' order by key collate "C" desc limit 1)
		from delivery_pull_requests a, delivery_pull_requests b
		where a.url is not null and (a.repo, a.number) < (b.repo, b.number)
		order by a.repo, a.number, b.repo, b.number limit 1`).Scan(&urlRepo, &urlNumber, &citedRepo, &citedNumber, &linked, &citer); err != nil {
		t.Fatalf("pick two pull requests and two issues: %v", err)
	}
	r.exec(t, "cite a GitHub issue", `update delivery_pull_requests set attribution_cited_issues = array[$1] where repo = $2 and number = $3`,
		cited, citedRepo, citedNumber)
	// A citation names its issue only where that issue resolves to the citing pull request's
	// repository (delivery's attributionCitedHeld), so the issue the cited URL will link lives there.
	r.exec(t, "put the citing issue in the citing pull request's repository", `update issues set repo = $1 where key = $2`, citedRepo, citer)
	byURL, byCited := delivery.PullRequestKey{Repo: urlRepo, Number: int(urlNumber)}, delivery.PullRequestKey{Repo: citedRepo, Number: int(citedNumber)}
	pulls := []delivery.PullRequestKey{byURL, byCited}
	attributor, ctx := r.registry.attributor, withAttributionCache(t.Context())
	check := func(what string) map[delivery.PullRequestKey][]delivery.ResolvedCandidate {
		t.Helper()
		want, err := attributor.ResolvedCandidates(t.Context(), pool, pulls)
		if err != nil {
			t.Fatal(err)
		}
		got, err := resolvedCandidates(ctx, pool, attributor, pulls)
		if err != nil {
			t.Fatalf("%s: the cached read failed: %v", what, err)
		}
		if !sameCandidates(got, want) {
			t.Errorf("%s: the cache answers %v, the walk %v", what, got, want)
		}
		return want
	}
	before := check("no link")
	check("no link, every answer cached")
	r.exec(t, "link an issue to a pull request's URL", `insert into issue_external_links (issue_key, url, kind)
		select $1, url, 'url' from delivery_pull_requests where repo = $2 and number = $3`, linked, urlRepo, urlNumber)
	r.exec(t, "link an issue to the cited URL", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, citer, cited)
	linkedAnswer := check("the two links added")
	for _, pull := range pulls {
		if slices.Equal(linkedAnswer[pull], before[pull]) {
			t.Errorf("the link of %v moved none of its walk's answer %v, and the check would show nothing", pull, before[pull])
		}
	}
	r.exec(t, "delete the links", `delete from issue_external_links where issue_key in ($1, $2)`, linked, citer)
	check("the links deleted")
	r.exec(t, "link the two again", `insert into issue_external_links (issue_key, url, kind)
		select $1, url, 'url' from delivery_pull_requests where repo = $2 and number = $3
		union all select $4, $5, 'github_issue'`, linked, urlRepo, urlNumber, citer, cited)
	for issue, pull := range map[string]delivery.PullRequestKey{linked: byURL, citer: byCited} {
		through, err := r.registry.pullRequestsThrough(t.Context(), []string{issue})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(through, pullRequestRef{repo: pull.Repo, number: pull.Number}) {
			t.Errorf("a move of %s, whose link credits %v, reaches %v without it", issue, pull, through)
		}
	}
}

// TestADefaultMoveMovesTheCachedAttributionOfAPullRequestThatCitesAnIssueOfThatProject: over
// DELIV's history, a pull request that no link credits cites a GitHub issue that an issue of DELIV
// links, an issue with no repository of its own and no parent, so the walk holds the citation to
// DELIV's default repository as it stands now (delivery's attributionCitedHeld). With the answer
// cached, a move of DELIV's default away from the pull request's repository, and back, each move
// the walk's answer (the control), and the cache answers what the walk does after each.
func TestADefaultMoveMovesTheCachedAttributionOfAPullRequestThatCitesAnIssueOfThatProject(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	pool := r.database.Pool
	deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 5})
	const cited = "https://github.com/acme/deliv-platform/issues/9002"
	var repo, citer string
	var number int32
	if err := pool.QueryRow(t.Context(), `
		select pr.repo, pr.number, (
			select key from issues where project_key = 'DELIV' and key <> all(
				coalesce(pr.attribution_title_keys, '{}') || coalesce(pr.attribution_branch_keys, '{}') ||
				coalesce(pr.attribution_commit_keys, '{}') || coalesce(pr.attribution_body_trailer_keys, '{}') ||
				coalesce(pr.attribution_commit_trailer_keys, '{}'))
			order by key collate "C" limit 1)
		from delivery_pull_requests pr
		where pr.attribution_title_keys is not null
			and not exists (select 1 from issue_external_links l where lower(l.url) = lower(pr.url))
		order by pr.repo, pr.number limit 1`).Scan(&repo, &number, &citer); err != nil {
		t.Fatalf("pick a pull request and an issue: %v", err)
	}
	r.exec(t, "cite a GitHub issue", `update delivery_pull_requests set attribution_cited_issues = array[$1] where repo = $2 and number = $3`,
		cited, repo, number)
	r.exec(t, "leave the citing issue no repository and no parent", `update issues set repo = null, parent_key = null where key = $1`, citer)
	r.exec(t, "give DELIV the pull request's repository as its default", `update projects set default_repo = $1 where key = 'DELIV'`, repo)
	r.exec(t, "link the issue to the cited URL", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`, citer, cited)
	pulls := []delivery.PullRequestKey{{Repo: repo, Number: int(number)}}
	attributor, ctx := r.registry.attributor, withAttributionCache(t.Context())
	check := func(what string) map[delivery.PullRequestKey][]delivery.ResolvedCandidate {
		t.Helper()
		want, err := attributor.ResolvedCandidates(t.Context(), pool, pulls)
		if err != nil {
			t.Fatal(err)
		}
		got, err := resolvedCandidates(ctx, pool, attributor, pulls)
		if err != nil {
			t.Fatalf("%s: the cached read failed: %v", what, err)
		}
		if !sameCandidates(got, want) {
			t.Errorf("%s: the cache answers %v, the walk %v", what, got, want)
		}
		return want
	}
	held := check("DELIV's default is the pull request's repository")
	check("the same, the answer cached")
	r.exec(t, "move DELIV's default away", `update projects set default_repo = 'acme/elsewhere' where key = 'DELIV'`)
	if moved := check("DELIV's default moved away"); sameCandidates(moved, held) {
		t.Errorf("the default's move moved none of the walk's answer %v, and the check would show nothing", held)
	}
	r.exec(t, "move DELIV's default back", `update projects set default_repo = $1 where key = 'DELIV'`, repo)
	check("DELIV's default moved back")
}

// walkCounter counts the statements of the candidates walk (delivery's resolvedCandidatesQuery)
// sent on the pool it traces.
type walkCounter struct{ walks atomic.Int64 }

func (c *walkCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "with recursive batch as (") && strings.Contains(data.SQL, "as given(repo, number)") {
		c.walks.Add(1)
	}
	return ctx
}

func (c *walkCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestAPageOfJobFlipsWalksNoCandidatesOnceTheyAreCached: a production job's failure, and then its
// success again, are two pages of the same days; the second sends no statement of the candidates
// walk, every pull request's attribution read from the cache the first page stored. Red where every
// page walks every pull request's candidates, about 2,000 a page at ten times the rate.
func TestAPageOfJobFlipsWalksNoCandidatesOnceTheyAreCached(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	deliveries := deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 5})
	r.settle(t)
	r.pass(t)
	repo, run, job := firstProductionJob(t, r)
	r.exec(t, "fail the production job", `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and name = $3`, repo, run, job)
	r.pass(t)
	counter := &walkCounter{}
	plain := r.registry
	r.registry = New(storetest.TracedStore(t, r.database, counter), r.documents, plain.events, plain.attributor)
	r.exec(t, "pass the production job again", `update delivery_run_jobs set conclusion = 'success' where repo = $1 and run_id = $2 and name = $3`, repo, run, job)
	report, _ := r.pass(t)
	r.registry = plain
	if len(report.days) == 0 {
		t.Fatalf("the page of the job's success wrote no day of %s, and the check would show nothing", deliveries.Project)
	}
	if walks := counter.walks.Load(); walks != 0 {
		t.Errorf("the page of a production job's success, whose days the page before attributed, sent %d statements of the candidates walk, want none", walks)
	}
}

// firstProductionJob is the repository, run and name of the first production job of a deploy
// run that succeeded.
func firstProductionJob(t *testing.T, r *refresherRig) (string, int64, string) {
	t.Helper()
	var repo, job string
	var run int64
	if err := r.database.Pool.QueryRow(t.Context(), `
		select j.repo, j.run_id, j.name from delivery_run_jobs j join delivery_runs r using (repo, run_id)
		where r.kind = 'deploy' and j.conclusion = 'success'
			and j.name = any(coalesce((select production_job_names from project_deploy_sources order by position limit 1), '{}'::text[]))
		order by r.started_at desc, j.run_id limit 1`).Scan(&repo, &run, &job); err != nil {
		t.Fatalf("find a production job that succeeded: %v", err)
	}
	return repo, run, job
}

// storedFigureRows is every stored figure as a line of its key and its figures' md5, sorted.
func (r *refresherRig) storedFigureRows(t *testing.T) []string {
	t.Helper()
	rows, err := r.database.Pool.Query(t.Context(), `
		select concat_ws(' ', 'range', project_key, repo, days, end_day, eval_id, deploy_repo, fold_key, md5(figures)) from eval_range_figures
		union all
		select concat_ws(' ', 'day', project_key, repo, day, eval_id, deploy_repo, fold_key, md5(figures)) from eval_day_figures`)
	if err != nil {
		t.Fatalf("read the stored figures: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the stored figures: %v", err)
	}
	slices.Sort(lines)
	return lines
}

// TestTheAttributionCacheLeavesEveryPageAsTheWalkWould (the design's item 2,
// dispatch://INFRA-2918/comment/ab58405c-4d3a-4adf-843a-d1b813dc027c): two databases of one seed,
// one reading the attribution through its cache and one walking every pull request's candidates
// (attributionCacheOff), are taken through the same pages: a production job's failure and its
// success again; a pull request's candidate sources rewritten to name another issue, then a job's
// failure; an issue's repository moved, then one's parent, each with its event and then a job's
// failure; a pull request rewritten and a job failed in one page; and the project's default
// repository moved, then a job's failure. After every page the two hold the same day rows,
// members and stored figures, row for row.
func TestTheAttributionCacheLeavesEveryPageAsTheWalkWould(t *testing.T) {
	t.Parallel()
	cached, walked := newRefresherRig(t), newRefresherRig(t)
	walked.registry.attributionCacheOff = true
	for _, r := range []*refresherRig{cached, walked} {
		deliverytest.Seed(t, r.database.Pool, deliveryseed.Spec{Days: 10})
		r.exec(t, "give an issue of DELIV acme/deliv-web", `
			update issues set repo = 'acme/deliv-web' where key = (select key from issues where project_key = 'DELIV' order by key limit 1)`)
		r.settle(t)
		r.pass(t)
	}
	repo, run, job := firstProductionJob(t, cached)
	var issue, other string
	var prRepo string
	var prNumber int32
	if err := cached.database.Pool.QueryRow(t.Context(), `
		select pr.issue_key, pr.repo, pr.number from delivery_pull_requests pr
		where pr.merged_at is not null and pr.issue_key is not null and pr.repo = 'acme/deliv-platform'
		order by pr.merged_at desc, pr.number limit 1`).Scan(&issue, &prRepo, &prNumber); err != nil {
		t.Fatal(err)
	}
	if err := cached.database.Pool.QueryRow(t.Context(), `select key from issues where project_key = 'DELIV' and key <> $1 order by key desc limit 1`, issue).Scan(&other); err != nil {
		t.Fatal(err)
	}
	flip := func(conclusion string) string {
		return `update delivery_run_jobs set conclusion = '` + conclusion + `' where repo = '` + repo + `' and run_id = ` + itoa(run) + ` and name = '` + job + `'`
	}
	rewrite := `update delivery_pull_requests set attribution_title_keys = array['` + other + `'], attribution_branch_keys = '{}', attribution_commit_keys = '{}',
		attribution_body_trailer_keys = '{}', attribution_commit_trailer_keys = '{}', attribution_cited_issues = '{}' where repo = '` + prRepo + `' and number = ` + itoa(int64(prNumber))
	moveEvent := func(changed string) func(*refresherRig) {
		return func(r *refresherRig) {
			r.writeIssueEvent(t, issue, "issue.updated", `{"key":"`+issue+`","changed":`+changed+`}`)
		}
	}
	pages := []struct {
		what       string
		statements []string
		then       func(*refresherRig)
	}{
		{"a production job's failure", []string{flip("failure")}, nil},
		{"its success again", []string{flip("success")}, nil},
		{"a pull request's sources rewritten", []string{rewrite}, nil},
		{"a job's failure after the rewrite", []string{flip("failure")}, nil},
		{"an issue's repository moved", []string{`update issues set repo = 'acme/deliv-api' where key = '` + issue + `'`}, moveEvent(`["repo"]`)},
		{"a job's success after the repository move", []string{flip("success")}, nil},
		{"an issue's parent moved", []string{`update issues set repo = null, parent_key = (select key from issues where project_key = 'DELIV' and repo = 'acme/deliv-web' order by key limit 1) where key = '` + issue + `'`}, moveEvent(`["parent","repo"]`)},
		{"a job's failure after the parent move", []string{flip("failure")}, nil},
		{"a rewrite and a job's success in one page", []string{`update delivery_pull_requests set attribution_title_keys = array['` + issue + `'] where repo = '` + prRepo + `' and number = ` + itoa(int64(prNumber)), flip("success")}, nil},
		{"the default repository moved", []string{`update projects set default_repo = 'acme/deliv-api' where key = 'DELIV'`}, nil},
		{"a job's failure after the default move", []string{flip("failure")}, nil},
	}
	for _, page := range pages {
		for _, r := range []*refresherRig{cached, walked} {
			for _, statement := range page.statements {
				r.exec(t, page.what, statement)
			}
			if page.then != nil {
				page.then(r)
			}
			r.pass(t)
		}
		if got, want := cached.storedDayRows(t), walked.storedDayRows(t); !slices.Equal(got, want) {
			t.Fatalf("after %s the day rows read through the cache differ from the walk's: %s", page.what, differing(got, want, "through the cache", "in the walk"))
		}
		if got, want := cached.storedFigureRows(t), walked.storedFigureRows(t); !slices.Equal(got, want) {
			t.Fatalf("after %s the stored figures read through the cache differ from the walk's: %s", page.what, differing(got, want, "through the cache", "in the walk"))
		}
	}
	if held := cached.count(t, `select count(*) from delivery_attribution`); held == 0 {
		t.Error("the cached database holds no attribution row, and the check would show nothing")
	}
}

// attributionLines is the lines of a, sorted, one for each pull request's attribution list and one
// for each owner key's readers, which two reads of one answer share line for line.
func attributionLines(a Attribution) []string {
	var lines []string
	for member, list := range a.rule.lists {
		lines = append(lines, "list "+member+" "+list.String())
	}
	for owner, readers := range a.readers {
		lines = append(lines, fmt.Sprintf("readers %s %v", owner, readers))
	}
	slices.Sort(lines)
	return lines
}

// TestEveryReaderOfTheAttributionReadsTheCacheAndAnswersWhatTheWalkDoes (dispatch://INFRA-2918,
// the architect's cut A, dispatch://INFRA-2918/comment/257da5b2-0e8c-48de-b2d7-38d5f4e8ab8b): the
// three reads of the attribution, each with the arguments its caller gives it, answer with the
// cache warm what they answer with the cache off (attributionCacheOff), line for line, and again
// after one input moves, an issue's repository and then a link added; the stamp stands for every
// input each takes from the walk. The project timeline's read (a window's pull requests, the
// deploys that ship some of them and one that ships none, and the deploy sources) stores what it
// walks; the deploy-run read's (one deploy and what it ships) and the evals freshness's (the
// unfetchable pull requests) are the reads of routes a read-only credential may call, which store
// nothing, so each leaves delivery_attribution as it found it. A control per reader: with every
// stamp standing and every cached answer made to say otherwise, its answer is the cache's, so the
// rows are read; and each move moves the walk's answer, or the check would show nothing. Red where
// the stamp check of readCachedCandidates takes a stale row for a standing one.
func TestEveryReaderOfTheAttributionReadsTheCacheAndAnswersWhatTheWalkDoes(t *testing.T) {
	t.Parallel()
	type input struct {
		fixture        deliveryseed.Fixture
		window, sample []delivery.DeliveryPullRequest
	}
	ships := func(prs []delivery.DeliveryPullRequest) []*delivery.DeliveryPullRequest {
		shipped := make([]*delivery.DeliveryPullRequest, len(prs))
		for i := range prs {
			shipped[i] = &prs[i]
		}
		return shipped
	}
	for _, reader := range []struct {
		name   string
		stores bool
		read   func(ctx context.Context, r *refresherRig, in input) (Attribution, error)
	}{
		{"the project timeline's", true, func(ctx context.Context, r *refresherRig, in input) (Attribution, error) {
			deploys := []AttributedDeploy{
				{Repo: in.fixture.DeployRepo, Shipped: ships(in.sample[:3])},
				{Repo: in.fixture.DeployRepo, Shipped: ships(in.sample[3:])},
				{Repo: in.fixture.DeployRepo},
			}
			return r.registry.ReadAttributionStoring(ctx, in.window, deploys, []delivery.DeliverySettings{in.fixture.Settings})
		}},
		{"the deploy-run read's", false, func(ctx context.Context, r *refresherRig, in input) (Attribution, error) {
			deploys := []AttributedDeploy{{Repo: in.fixture.DeployRepo, Shipped: ships(in.sample)}}
			return r.registry.ReadAttribution(ctx, nil, deploys, []delivery.DeliverySettings{in.fixture.Settings})
		}},
		{"the evals freshness's", false, func(ctx context.Context, r *refresherRig, _ input) (Attribution, error) {
			unfetchable, err := delivery.ListUnfetchablePullRequests(ctx, r.database.Pool)
			if err != nil {
				return Attribution{}, err
			}
			return r.registry.ReadAttribution(ctx, unfetchable, nil, nil)
		}},
	} {
		t.Run(reader.name, func(t *testing.T) {
			r := newRefresherRig(t)
			pool := r.database.Pool
			fixture := deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 5})
			window, err := delivery.ListPullRequestsInWindow(t.Context(), pool, fixture.From, fixture.To)
			if err != nil {
				t.Fatal(err)
			}
			var sample []delivery.DeliveryPullRequest
			for _, pr := range window {
				if pr.Attribution != nil && len(pr.Attribution.TitleKeys) > 0 && pr.URL != "" && len(sample) < 6 {
					sample = append(sample, pr)
				}
			}
			if len(sample) < 6 {
				t.Fatalf("the seed holds %d pull requests that name an issue by title and have a URL, want 6", len(sample))
			}
			// A pull request marked unfetchable while partial keeps the inputs it was read with.
			for _, pr := range sample {
				r.exec(t, "mark a pull request unfetchable", `update delivery_pull_requests set unfetchable_at = now(), unfetchable_reason = 'gone' where repo = $1 and number = $2`, pr.Repo, pr.Number)
			}
			in := input{fixture: fixture, window: window, sample: sample}
			held := func() int { return r.count(t, `select count(*) from delivery_attribution`) }
			// attribute is the reader's read through the cache, or with it off.
			attribute := func(what string, off bool) []string {
				t.Helper()
				before := held()
				r.registry.attributionCacheOff = off
				got, err := reader.read(t.Context(), r, in)
				r.registry.attributionCacheOff = false
				if err != nil {
					t.Fatalf("%s: %v", what, err)
				}
				if after := held(); !off && !reader.stores && after != before {
					t.Errorf("%s: the read of a route a read-only credential may call stored %d rows of the attribution cache, want none", what, after-before)
				}
				return attributionLines(got)
			}
			same := func(what string) {
				t.Helper()
				if got, want := attribute(what, false), attribute(what, true); !slices.Equal(got, want) {
					t.Errorf("%s: the read through the cache differs from the walk's: %s", what, differing(got, want, "through the cache", "in the walk"))
				}
			}
			// warm is the project timeline's read of the whole window, which stores a row of each
			// pull request, as the refresher's naming does.
			warm := func() {
				t.Helper()
				if _, err := r.registry.ReadAttributionStoring(t.Context(), window, nil, nil); err != nil {
					t.Fatalf("warm the cache: %v", err)
				}
				for _, pr := range sample {
					if rows := r.count(t, `select count(*) from delivery_attribution where repo = $1 and number = $2`, pr.Repo, pr.Number); rows != 1 {
						t.Fatalf("the warm cache holds %d rows of %s#%d, want one", rows, pr.Repo, pr.Number)
					}
				}
			}

			same("no row held")
			if rows := held(); reader.stores != (rows > 0) {
				t.Errorf("the read stores %t and the cache holds %d rows after its first read", reader.stores, rows)
			}
			warm()
			same("every row held, every stamp standing")

			r.exec(t, "make the cached answers say otherwise", `update delivery_attribution set candidates = '[{"Key":"CACHED-1"}]'::jsonb`)
			if lied, walked := attribute("every stamp standing, the cached answers made to say otherwise", false), attribute("the same, the cache off", true); slices.Equal(lied, walked) {
				t.Fatal("the read answers the walk's with every cached answer made to say otherwise, so it takes none from the cache, and the check would show nothing")
			}
			// A row whose stamp stands keeps the control's answer, so the rows are stored afresh.
			r.exec(t, "drop the rows the control made say otherwise", `delete from delivery_attribution`)

			target, issue := sample[0], sample[0].Attribution.TitleKeys[0]
			other := fixture.Issues[fixture.SecondProject][0]
			for _, move := range []struct {
				what string
				do   func()
			}{
				{"an issue's repository moved", func() {
					r.exec(t, "move the repository of the issue the pull request's title names", `update issues set repo = 'acme/elsewhere' where key = $1`, issue)
				}},
				{"a link added", func() {
					r.exec(t, "give an issue of the second project the pull request's repository", `update issues set repo = $2, parent_key = null where key = $1`, other, target.Repo)
					r.exec(t, "link it to the pull request's URL", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, other, target.URL)
				}},
			} {
				warm()
				same("before " + move.what)
				was := attribute("before "+move.what+", the cache off", true)
				move.do()
				want := attribute("after "+move.what+", the cache off", true)
				if slices.Equal(was, want) {
					t.Fatalf("%s moved none of the walk's answer, and the check would show nothing", move.what)
				}
				if got := attribute("after "+move.what, false); !slices.Equal(got, want) {
					t.Errorf("after %s the read through the cache differs from the walk's: %s", move.what, differing(got, want, "through the cache", "in the walk"))
				}
			}
		})
	}
}

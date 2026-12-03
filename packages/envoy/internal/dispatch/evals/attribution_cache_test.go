package evals

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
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

// TestTheAttributionCacheSurvivesATitleChangingAndBack: a pull request's title changes between the
// refresher's stamp read and its walk and is set back after the page; the cache then answers what
// the walk answers for the restored row, since a stamp and its candidates come from one snapshot.
func TestTheAttributionCacheSurvivesATitleChangingAndBack(t *testing.T) {
	// Not parallel: afterAttributionStamps is one package variable that every cache writer calls.
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	fixture := deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 5})
	r.settle(t)

	index := slices.IndexFunc(fixture.PullRequests, func(pr delivery.DeliveryPullRequest) bool {
		return pr.Repo == fixture.DeployRepo && pr.MergedAt != nil
	})
	issues := fixture.Issues[fixture.Project]
	if index < 0 || len(issues) < 2 {
		t.Fatal("the fixture needs a merged pull request in the deploy repository and two issues")
	}
	pr := fixture.PullRequests[index]
	pull := delivery.PullRequestKey{Repo: pr.Repo, Number: pr.Number}
	pulls := []delivery.PullRequestKey{pull}
	issueA, issueB := issues[0], issues[1]
	const changeTitle = `update delivery_pull_requests
		set title = $1::text || ': cache snapshot', attribution_title_keys = array[$1::text]
		where repo = $2 and number = $3`
	r.exec(t, "set the original title", changeTitle, issueA, pull.Repo, pull.Number)
	r.exec(t, "remove its cached candidates", `delete from delivery_attribution where repo = $1 and number = $2`, pull.Repo, pull.Number)

	// Reserve a separate connection before the page. Its UPDATE commits before the walk starts.
	writer, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Release()
	var changedTitle string
	var changeErr error
	changeOnce := sync.OnceFunc(func() {
		changeErr = writer.QueryRow(ctx, changeTitle+` returning title`, issueB, pull.Repo, pull.Number).Scan(&changedTitle)
	})
	afterAttributionStamps = func(stamped []delivery.PullRequestKey) {
		if slices.Contains(stamped, pull) {
			changeOnce()
		}
	}
	defer func() { afterAttributionStamps = nil }()
	r.pageAlone(t)
	if changeErr != nil || changedTitle != issueB+": cache snapshot" {
		t.Fatalf("change the title between the stamp and the walk: title %q, error %v", changedTitle, changeErr)
	}

	attributor := r.registry.attributor
	walk := func(issue string) map[delivery.PullRequestKey][]delivery.ResolvedCandidate {
		t.Helper()
		got, err := resolvedCandidates(ctx, pool, attributor, pulls)
		if err != nil {
			t.Fatal(err)
		}
		if candidates := got[pull]; len(candidates) != 1 || candidates[0].Key != issue {
			t.Fatalf("cache off: got %v, want one candidate for %s", candidates, issue)
		}
		return got
	}
	walk(issueB)
	r.exec(t, "restore the original title", changeTitle, issueA, pull.Repo, pull.Number)
	want := walk(issueA)
	got, missed, err := readCachedCandidates(ctx, pool, attributor, pulls)
	if err != nil {
		t.Fatal(err)
	}
	if len(missed) != 0 {
		t.Fatalf("the restored title did not match the stamp written by the page: missed %v", missed)
	}
	if !sameCandidates(got, want) {
		t.Fatalf("restored title: cache on got %+v, cache off got %+v", got[pull], want[pull])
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

// TestTheNarrowedReadUsesTheAttributionCacheReadOnly compares the folded answer of an author
// narrowing with the cache on and off. One pull request counts by its issue's repository. It
// stops counting when that repository moves and counts again when another issue links to it.
// A warm read skips the walk, and a missing, stale or unreadable row falls back without storing.
func TestTheNarrowedReadUsesTheAttributionCacheReadOnly(t *testing.T) {
	t.Parallel()
	r := newRefresherRig(t)
	ctx, pool := t.Context(), r.database.Pool
	fixture := deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 5})
	// The project must not count this pull request by default when its issue stops owning it.
	index := slices.IndexFunc(fixture.PullRequests, func(pr delivery.DeliveryPullRequest) bool {
		return pr.Repo != fixture.DeployRepo
	})
	if index < 0 || len(fixture.Issues[fixture.Project]) < 2 {
		t.Fatal("the fixture needs a pull request outside the deploy repository and two issues")
	}
	pr := fixture.PullRequests[index]
	issue, linked := fixture.Issues[fixture.Project][0], fixture.Issues[fixture.Project][1]
	const author = "cache-test-author"
	r.exec(t, "give both issues the pull request's repository", `update issues set repo = $1, parent_key = null where key in ($2, $3)`, pr.Repo, issue, linked)
	r.exec(t, "give the author one pull request whose title names an issue", `
		update delivery_pull_requests set author = $1, attribution_title_keys = array[$2::text]
		where repo = $3 and number = $4`, author, issue, pr.Repo, pr.Number)
	r.settle(t)

	entries, err := readEntries(ctx, pool, fixture.Project, nil)
	if err != nil {
		t.Fatal(err)
	}
	index = slices.IndexFunc(entries, func(entry Entry) bool { return entry.Definition.Slug == "pr-open-to-merge" })
	if index < 0 {
		t.Fatal("the project has no pull request open-to-merge eval")
	}
	entry := entries[index]
	day := measures.Midnight(*pr.MergedAt)
	counter := &walkCounter{}
	reader := New(storetest.TracedStore(t, r.database, counter), r.documents, r.registry.events, r.registry.attributor)
	read := func(off bool) ([]byte, int, int64) {
		t.Helper()
		tx, err := reader.BeginSnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		repos, err := DeployReposIn(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		args := AtRead{Entries: []Entry{entry}, DeployRepos: repos, Window: Range{From: day, To: day.AddDate(0, 0, 1)},
			Now: r.now, Attributor: reader.attributor, Narrow: func(_ context.Context, _ delivery.Querier, input NarrowInput) ([]bool, error) {
				keep := make([]bool, len(input.PullRequests))
				for i, pull := range input.PullRequests {
					keep[i] = pull.Author == author
				}
				return keep, nil
			}}
		firsts, err := FirstDaysIn(ctx, tx, args.Entries, repos)
		if err != nil {
			t.Fatal(err)
		}
		before := counter.walks.Load()
		var rows []WindowRow
		if off {
			rows, err = computeAtRead(ctx, tx, args, false)
		} else {
			rows, err = ComputeAtRead(ctx, tx, args)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, row := range rows {
			n += row.Part.N
		}
		answer, err := json.Marshal(SeriesValuesOf(entry, rows, firsts[entry.Definition.EvalID], args.Window, nil, ListDays))
		if err != nil {
			t.Fatal(err)
		}
		return answer, n, counter.walks.Load() - before
	}
	cacheVersion := func() string {
		t.Helper()
		var version string
		if err := pool.QueryRow(ctx, `select coalesce((select xmin::text from delivery_attribution where repo = $1 and number = $2), '')`,
			pr.Repo, pr.Number).Scan(&version); err != nil {
			t.Fatal(err)
		}
		return version
	}
	same := func(what string, n int, walks int64) {
		t.Helper()
		got, gotN, gotWalks := read(false)
		want, wantN, offWalks := read(true)
		if wantN != n || offWalks != 1 {
			t.Fatalf("%s: cache off counted %d pull requests and ran %d walks, want %d and 1", what, wantN, offWalks, n)
		}
		if gotN != wantN || !bytes.Equal(got, want) {
			t.Errorf("%s: cache on counted %d pull requests, cache off counted %d\ncache on: %s\ncache off: %s", what, gotN, wantN, got, want)
		}
		if gotWalks != walks {
			t.Errorf("%s: cache on ran %d walks, want %d", what, gotWalks, walks)
		}
	}
	warm := func(wantN int) {
		t.Helper()
		if _, err := resolvedCandidates(withAttributionCache(ctx), pool, r.registry.attributor, []delivery.PullRequestKey{{Repo: pr.Repo, Number: pr.Number}}); err != nil {
			t.Fatal(err)
		}
		if cacheVersion() == "" {
			t.Fatal("the cache writer stored no row for the selected pull request")
		}
		same("warm cache", wantN, 0)
	}
	check := func(what string, n int) {
		t.Helper()
		before := cacheVersion()
		same(what, n, 1)
		if after := cacheVersion(); after != before {
			t.Errorf("%s: cache row version changed from %q to %q", what, before, after)
		}
	}

	r.exec(t, "remove the target's cache row", `delete from delivery_attribution where repo = $1 and number = $2`, pr.Repo, pr.Number)
	check("missing cache row", 1)
	warm(1)
	r.exec(t, "move the title issue's repository", `update issues set repo = 'acme/elsewhere' where key = $1`, issue)
	check("issue repository moved", 0)
	warm(0)
	r.exec(t, "link the second issue to the pull request", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, linked, pr.URL)
	check("external link added", 1)
	r.exec(t, "make the cache table unreadable", `alter table delivery_attribution rename to delivery_attribution_unavailable`)
	same("unreadable cache", 1, 1)
}

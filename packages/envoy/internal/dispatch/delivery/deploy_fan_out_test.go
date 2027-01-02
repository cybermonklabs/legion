package delivery

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deployEventsOf(t *testing.T, ctx context.Context, q store.Queryer) map[string]int {
	t.Helper()
	rows, err := q.Query(ctx, `select issue_key, count(*) from events where type = 'deploy.recorded' group by issue_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var issue string
		var count int
		if err := rows.Scan(&issue, &count); err != nil {
			t.Fatal(err)
		}
		counts[issue] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return counts
}

type statementLog struct {
	mu   sync.Mutex
	sent []string
}

func (l *statementLog) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sent = append(l.sent, data.SQL)
	return ctx
}

func (l *statementLog) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *statementLog) count(parts ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, sql := range l.sent {
		holds := true
		for _, part := range parts {
			holds = holds && strings.Contains(sql, part)
		}
		if holds {
			n++
		}
	}
	return n
}

// If this test fails because it is brittle, delete it.
func TestTheFanOutAppendsEachOpenCheckOneEventInBatchesOf50(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	want := map[string]int{}
	for number := range 2*DeployFanOutBatch + 20 {
		want[seedLiveCheck(t, ctx, pool, 1000+number, "")] = 1
	}
	want[seedLiveCheck(t, ctx, pool, 1200, "renderer")] = 1
	otherProgram := seedLiveCheck(t, ctx, pool, 1201, "worker")
	closed := seedLiveCheck(t, ctx, pool, 1202, "")
	if _, err := pool.Exec(ctx, `update issues set closed_at = now(), status = 'done' where key = $1`, closed); err != nil {
		t.Fatal(err)
	}
	code := seedLiveCheck(t, ctx, pool, 1203, "")
	if _, err := pool.Exec(ctx, `update check_results set check_subject = 'code' where issue_key = $1`, code); err != nil {
		t.Fatal(err)
	}
	otherRepo := seedGadgetsIssue(t, ctx, pool, 1204)
	if _, err := pool.Exec(ctx, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
		check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
		select $1, $1, check_artifact_id, 'live', 1, 'digest', 'tester', commit_sha, 'pass', actor, 'production', ''
		from check_results where issue_key = $2`, otherRepo, code); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}

	log := &statementLog{}
	traced := storetest.Traced(t, pool, log, nil)
	appended, err := FanOutDeploys(ctx, traced, events.NewBroker())
	if err != nil || appended != len(want) {
		t.Fatalf("the fan-out appended %d events, %v: want %d", appended, err, len(want))
	}
	got := deployEventsOf(t, ctx, pool)
	for issue, count := range want {
		if got[issue] != count {
			t.Errorf("%s holds %d deploy.recorded events, want %d", issue, got[issue], count)
		}
	}
	for _, issue := range []string{otherProgram, closed, code, otherRepo} {
		if got[issue] != 0 {
			t.Errorf("%s holds %d deploy.recorded events, want none", issue, got[issue])
		}
	}
	if batches := log.count("update deploys set"); batches != 3 {
		t.Errorf("the fan-out committed %d batches, want 3 for %d issues in batches of %d", batches, len(want), DeployFanOutBatch)
	}
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where fanned_out_at is null or fan_out_cursor is not null`).Scan(&owed); err != nil || owed != 0 {
		t.Fatalf("%d deploys still owe events or hold a cursor, %v", owed, err)
	}
	if again, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil || again != 0 {
		t.Fatalf("a second fan-out appended %d events, %v: want none", again, err)
	}
}

func TestAFanOutThatWaitedLeavesOutTheIssueThatClosedMeanwhile(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	closes, stays := seedLiveCheck(t, ctx, pool, 1001, ""), seedLiveCheck(t, ctx, pool, 1002, "")
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	holder := holdIssueOwnerLock(t, ctx, pool, closes)
	fanned := make(chan error, 1)
	go func() {
		_, err := FanOutDeploys(ctx, pool, events.NewBroker())
		fanned <- err
	}()
	testwait.Eventually(t, "the fan-out to wait for the issue that the test holds", func() bool { return advisoryWaiter(t, ctx, pool) })
	if _, err := holder.Exec(ctx, `update issues set status = 'done', closed_at = now() where key = $1`, closes); err != nil {
		t.Fatalf("close %s: %v", closes, err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the fan-out", fanned); err != nil {
		t.Fatal(err)
	}
	if got := deployEventsOf(t, ctx, pool); got[closes] != 0 || got[stays] != 1 {
		t.Errorf("the deploy's events are %v, want one on %s and none on %s, which closed during the wait", got, stays, closes)
	}
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where fanned_out_at is null`).Scan(&owed); err != nil || owed != 0 {
		t.Errorf("%d deploys still owe their events, %v: want none", owed, err)
	}
}

func TestAFanOutThatStoppedResumesAfterItsCursor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var issues []string
	for number := range 2*DeployFanOutBatch + 20 {
		issues = append(issues, seedLiveCheck(t, ctx, pool, 1000+number, ""))
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	appended, worked, err := fanOutBatch(ctx, pool, events.NewBroker())
	if err != nil || !worked || appended != DeployFanOutBatch {
		t.Fatalf("the first batch appended %d events (worked %v), %v: want %d", appended, worked, err, DeployFanOutBatch)
	}
	var cursor *string
	if err := pool.QueryRow(ctx, `select fan_out_cursor from deploys where fanned_out_at is null`).Scan(&cursor); err != nil || cursor == nil || *cursor != issues[DeployFanOutBatch-1] {
		t.Fatalf("the stopped deploy's cursor is %v, %v: want %s", cursor, err, issues[DeployFanOutBatch-1])
	}

	if rest, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil || rest != len(issues)-DeployFanOutBatch {
		t.Fatalf("the resumed fan-out appended %d events, %v: want %d", rest, err, len(issues)-DeployFanOutBatch)
	}
	got := deployEventsOf(t, ctx, pool)
	for _, issue := range issues {
		if got[issue] != 1 {
			t.Errorf("%s holds %d deploy.recorded events, want 1", issue, got[issue])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheFanOutReadsNoRepositoryOneIssueAtATime(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issues := DeployFanOutBatch + 10
	for number := range issues {
		seedLiveCheck(t, ctx, pool, 1000+number, "")
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	log := &statementLog{}
	traced := storetest.Traced(t, pool, log, nil)
	if appended, err := FanOutDeploys(ctx, traced, events.NewBroker()); err != nil || appended != issues {
		t.Fatalf("the fan-out appended %d events, %v: want %d", appended, err, issues)
	}
	if resolutions := log.count("repo_chain"); resolutions != 2 {
		t.Fatalf("the fan-out resolved repositories in %d statements for %d issues, want 2: one for each batch", resolutions, issues)
	}
}

func TestARecordedDeployIsAnnouncedOnItsNotification(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	issue := seedLiveCheck(t, ctx, pool, 1000, "")
	wake := hubtest.Wakes(t, database, DeployFanOutChannel)[0]
	testwait.Receive(t, "the wake that follows the hub's LISTEN", wake)
	scans := &statementLog{}
	traced := storetest.Traced(t, pool, scans, nil)
	running, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		RunDeployFanOut(running, traced, events.NewBroker(), wake)
	}()
	t.Cleanup(func() {
		stop()
		testwait.Receive(t, "the fan-out's loop to return", stopped)
	})
	testwait.Until(t, "the loop's first scan, which finds no deploy", func() (int, bool) {
		n := scans.count("where fanned_out_at is null")
		return n, n > 0
	})

	recorded := time.Now()
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the loop to announce the deploy to "+issue, func() (int, bool) {
		n := deployEventsOf(t, ctx, pool)[issue]
		return n, n == 1
	})
	if took := time.Since(recorded); took >= DeployFanOutScan {
		t.Fatalf("the deploy was announced after %s, when the loop's own scan is due every %s", took, DeployFanOutScan)
	}
}

const waitsForRenderer = `when="after_merge" subject="production" program="renderer"`

func checkText(attributes string) string {
	return ":::check{#live " + attributes + "}\nThe program answers.\n:::\n"
}

func seedVerification(t *testing.T, ctx context.Context, pool *store.Pool, issue string, texts ...string) {
	t.Helper()
	var artifact string
	if err := pool.QueryRow(ctx, `insert into artifacts (issue_key, project_key, slug, name, kind, role, created_by)
		select key, project_key, 'verification-md', 'verification.md', 'doc', 'verification', '{"kind":"system","id":"test"}'
		from issues where key = $1 returning id`, issue).Scan(&artifact); err != nil {
		t.Fatalf("seed the Verification document of %s: %v", issue, err)
	}
	for index, text := range texts {
		statement, args, err := versions.Insert(versions.InsertParams{
			Columns: "artifact_id, number, authors", Values: "$1, $2, '[]'", Args: []any{artifact, index + 1},
			Markdown: text, SchemaVersion: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed version %d of the Verification document of %s: %v", index+1, issue, err)
		}
	}
}

func mergedAt(commit int) time.Time { return routeDeploy("", commit).DeployedAt.Add(-time.Second) }

func seedMerge(t *testing.T, ctx context.Context, pool *store.Pool, repo string, commit int, merged time.Time, issue *string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, base_ref, state, issue_key, merge_commit_sha, merged_at)
		values ($1, $2, $3, 'main', 'merged', $4, $5, $6)`,
		repo, commit, fmt.Sprintf("%040x", commit), issue, routeDeploy("", commit).Commit, merged); err != nil {
		t.Fatalf("seed the merge of %s#%d: %v", repo, commit, err)
	}
}

func seedWaitingIssue(t *testing.T, ctx context.Context, pool *store.Pool, number, commit int, text string) string {
	t.Helper()
	issue := seedHeadIssue(t, ctx, pool, number)
	seedVerification(t, ctx, pool, issue, text)
	seedMerge(t, ctx, pool, "acme/widgets", commit, mergedAt(commit), &issue)
	return issue
}

func fanOutOf(t *testing.T, ctx context.Context, pool *store.Pool, program string, commit int) map[string]int {
	t.Helper()
	before := deployEventsOf(t, ctx, pool)
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy(program, commit)); err != nil {
		t.Fatalf("record the deploy of %s at commit %d: %v", program, commit, err)
	}
	if _, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil {
		t.Fatalf("fan out the deploy of %s at commit %d: %v", program, commit, err)
	}
	heard := map[string]int{}
	for issue, count := range deployEventsOf(t, ctx, pool) {
		if count != before[issue] {
			heard[issue] = count - before[issue]
		}
	}
	return heard
}

func TestADeployReachesAnOpenIssueThatWaitsForItsFirstLiveResult(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const deployed = 90
	want := map[string]int{}
	names := map[string]string{}
	seed := func(name string, number, events int, text string) string {
		issue := seedWaitingIssue(t, ctx, pool, number, number, text)
		names[issue], want[issue] = name, events
		return issue
	}
	seed("a production check after the merge", 1, 1, checkText(waitsForRenderer))
	seed("a graph check on the default branch", 2, 1, checkText(`when="default_branch" subject="graph" program="renderer"`))
	seed("two checks of the program", 3, 1, checkText(waitsForRenderer)+"\n"+strings.Replace(checkText(waitsForRenderer), "#live", "#second", 1))
	seed("another program", 4, 0, checkText(`when="after_merge" subject="production" program="worker"`))
	seed("no program", 5, 0, checkText(`when="after_merge" subject="production"`))
	seed("a check before the merge", 6, 0, checkText(`when="before_merge" subject="production" program="renderer"`))
	seed("a check of the code", 7, 0, checkText(`when="after_merge" subject="code" program="renderer"`))
	seed("the attribute in prose alone", 8, 0, "Set `program=\"renderer\"` on the check.\n\n"+checkText(`when="after_merge" subject="production" program="worker"`))

	closed := seed("a closed issue", 9, 0, checkText(waitsForRenderer))
	if _, err := pool.Exec(ctx, `update issues set closed_at = now(), status = 'done' where key = $1`, closed); err != nil {
		t.Fatal(err)
	}
	deleted := seed("a deleted document", 10, 0, checkText(waitsForRenderer))
	if _, err := pool.Exec(ctx, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by)
		select id, now(), '{"kind":"system","id":"test"}' from artifacts where issue_key = $1`, deleted); err != nil {
		t.Fatal(err)
	}

	stacked := seed("a merge into another branch alone", 17, 0, checkText(waitsForRenderer))
	if _, err := pool.Exec(ctx, `update pull_request_heads set base_ref = 'stack' where issue_key = $1`, stacked); err != nil {
		t.Fatal(err)
	}

	dropped := seedHeadIssue(t, ctx, pool, 11)
	seedVerification(t, ctx, pool, dropped, checkText(waitsForRenderer), checkText(`when="after_merge" subject="production" program="worker"`))
	seedMerge(t, ctx, pool, "acme/widgets", 11, mergedAt(11), &dropped)
	names[dropped], want[dropped] = "a program that the newest version no longer names", 0

	unmerged := seedHeadIssue(t, ctx, pool, 12)
	seedVerification(t, ctx, pool, unmerged, checkText(waitsForRenderer))
	names[unmerged], want[unmerged] = "no merged pull request", 0

	elsewhere := seedHeadIssue(t, ctx, pool, 13)
	seedVerification(t, ctx, pool, elsewhere, checkText(waitsForRenderer))
	seedMerge(t, ctx, pool, gadgetsRepo, 13, mergedAt(13), &elsewhere)
	names[elsewhere], want[elsewhere] = "a merge in another repository alone", 0

	otherRepo := seedGadgetsIssue(t, ctx, pool, 14)
	seedVerification(t, ctx, pool, otherRepo, checkText(waitsForRenderer))
	seedMerge(t, ctx, pool, "acme/widgets", 14, mergedAt(14), &otherRepo)
	names[otherRepo], want[otherRepo] = "an issue of another repository", 0

	both := seedLiveCheck(t, ctx, pool, 15, "")
	seedVerification(t, ctx, pool, both, checkText(waitsForRenderer))
	seedMerge(t, ctx, pool, "acme/widgets", 15, mergedAt(15), &both)
	names[both], want[both] = "a result that names no program and a waiting check", 1

	otherResult := seedLiveCheck(t, ctx, pool, 16, "worker")
	seedVerification(t, ctx, pool, otherResult, checkText(waitsForRenderer))
	seedMerge(t, ctx, pool, "acme/widgets", 16, mergedAt(16), &otherResult)
	names[otherResult], want[otherResult] = "a result of another program and a waiting check", 1

	seedMerge(t, ctx, pool, "acme/widgets", deployed, mergedAt(deployed), nil)
	got := fanOutOf(t, ctx, pool, "renderer", deployed)
	for issue, count := range want {
		if got[issue] != count {
			t.Errorf("%s (%s) heard the deploy %d times, want %d", issue, names[issue], got[issue], count)
		}
	}
}

func TestAWaitingIssueHearsTheFirstDeployThatHoldsItsNewestMerge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedMerge(t, ctx, pool, "acme/widgets", 1, mergedAt(1), nil)
	issue := seedWaitingIssue(t, ctx, pool, 1, 2, checkText(waitsForRenderer))
	for _, deploy := range []struct {
		name    string
		program string
		commit  int
		want    int
	}{
		{"a deploy from before the merge", "renderer", 1, 0},
		{"another program's deploy of the merge", "worker", 2, 0},
		{"the first deploy of the merge", "renderer", 2, 1},
	} {
		if got := fanOutOf(t, ctx, pool, deploy.program, deploy.commit)[issue]; got != deploy.want {
			t.Fatalf("%s: %s heard it %d times, want %d", deploy.name, issue, got, deploy.want)
		}
	}

	seedMerge(t, ctx, pool, "acme/widgets", 3, mergedAt(3), nil)
	if got := fanOutOf(t, ctx, pool, "renderer", 3)[issue]; got != 0 {
		t.Fatalf("%s heard a second deploy of the same merge %d times, want none", issue, got)
	}

	again := time.Now().Add(time.Minute)
	seedMerge(t, ctx, pool, "acme/widgets", 4, again, &issue)
	seedMerge(t, ctx, pool, "acme/widgets", 5, again.Add(time.Second), nil)
	if got := fanOutOf(t, ctx, pool, "renderer", 5)[issue]; got != 1 {
		t.Fatalf("%s heard the first deploy after its next merge %d times, want 1", issue, got)
	}
}

//nolint:paralleltest // Not parallel: it replaces the process's default logger to read what the fan-out logs.
func TestADeployAtNoStoredMergeTellsNoWaitingIssueAndIsLoggedOnce(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	waiting := seedWaitingIssue(t, ctx, pool, 1, 1, checkText(waitsForRenderer))
	heard := 2*DeployFanOutBatch + 1
	for number := range heard {
		seedLiveCheck(t, ctx, pool, 1000+number, "renderer")
	}
	var logged bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))

	got := fanOutOf(t, ctx, pool, "renderer", 2)
	if got[waiting] != 0 || len(got) != heard {
		t.Fatalf("a deploy at a commit that is no stored merge reached %d issues, %s %d times: want the %d with a result alone", len(got), waiting, got[waiting], heard)
	}
	commit := routeDeploy("renderer", 2).Commit
	if lines := strings.Count(logged.String(), "commit="+commit); lines != 1 {
		t.Fatalf("the fan-out logged the commit %d times over 3 batches, want once:\n%s", lines, logged.String())
	}

	logged.Reset()
	seedMerge(t, ctx, pool, "acme/widgets", 3, mergedAt(3), nil)
	if got := fanOutOf(t, ctx, pool, "renderer", 3)[waiting]; got != 1 {
		t.Fatalf("%s heard the next deploy, which holds its merge, %d times, want 1", waiting, got)
	}
	if strings.Contains(logged.String(), "commit=") {
		t.Fatalf("the fan-out logged a deploy at a stored merge:\n%s", logged.String())
	}
}

func TestTheFanOutPassesABatchWhereNoIssueWaitsForTheProgram(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for number := range DeployFanOutBatch {
		seedWaitingIssue(t, ctx, pool, 1000+number, 1+number, "Set `program=\"renderer\"` on the check.\n")
	}
	last := seedWaitingIssue(t, ctx, pool, 1000+DeployFanOutBatch, 1+DeployFanOutBatch, checkText(waitsForRenderer))
	if got := fanOutOf(t, ctx, pool, "renderer", 1+DeployFanOutBatch); len(got) != 1 || got[last] != 1 {
		t.Fatalf("the deploy reached %v, want %s alone, after a batch of %d documents that hold no such check", got, last, DeployFanOutBatch)
	}
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where fanned_out_at is null or fan_out_cursor is not null`).Scan(&owed); err != nil || owed != 0 {
		t.Fatalf("%d deploys still owe events or hold a cursor, %v", owed, err)
	}
}

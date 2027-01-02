//go:build testhooks

package delivery

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func seedWriterApproval(t *testing.T, ctx context.Context, pool *store.Pool, number int, reviewer, commit string) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if err := writeWindowReview(ctx, tx, PullRequestReview{Repo: "acme/widgets", Number: number, Reviewer: reviewer, ReviewID: int64(number),
		State: "APPROVED", CommitSHA: commit, SubmittedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, true); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// The window reads the checks of an open pull request's head as unread from the end of a gap in the lane that no
// receipt names until the head was compared with GitHub, and is woken when it was. Only while the lane serves:
// the listener's record lost nothing. Controls: the window's query without the clause; the trigger that wakes the
// window dropped; the clause outside the lane's branch; a commit at the head of two pull requests held twice.
func TestTheWindowWaitsForTheComparisonAfterAGap(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	pool, ctx := deliveryTestPool(t)
	window := CIWindow{Repos: []string{repo}}
	compared, waits := sha("c"), sha("d")
	for number, head := range map[int]string{7: compared, 8: waits, 10: waits} {
		seedWindowLanePull(t, ctx, pool, window.Repos, repo, number, head, "lint")
		seedWriterApproval(t, ctx, pool, number, "alice", head)
	}
	pulls := 3
	unread := func(when string, want ...int) {
		t.Helper()
		read, err := ReadWindow(ctx, pool, repo)
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, p := range read.PullRequests {
			if p.Facts == nil || p.Facts.ChecksHead == "" || slices.Contains(p.Facts.Unread, mergewindow.UnreadChecks) {
				got = append(got, p.Head.Number)
			}
		}
		if len(read.PullRequests) != pulls || !slices.Equal(got, want) {
			t.Fatalf("%s: of %d pull requests the window holds the checks of %v unread, want of %d %v", when, len(read.PullRequests), got, pulls, want)
		}
		rows, err := readWindowPullRequests(ctx, pool, windowPullRequests, repo)
		if err != nil || len(rows) != pulls {
			t.Fatalf("%s: the window's query answers %d rows (%v), want one for each of %d pull requests", when, len(rows), err, pulls)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	cieventstest.ServeForTest(t, pool)
	for i, head := range []string{compared, waits} {
		lane := windowLaneRun{repo: repo, sha: head, name: "lint", id: int64(701 + i), app: 15368, status: "completed", conclusion: "success"}
		applyWindowLane(t, ctx, pool, window, repo, head, windowLanePosition(t, ctx, pool), windowLaneEnvelope(t, lane, "delivery-"+head[:4]))
	}
	unread("before the gap")
	exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to, closed_at) values ($1, 1, 1, now() + interval '1 second', now() + interval '1 second', now())`, windowLaneEpoch)
	unread("after the gap", 7, 8, 10)
	exec(`insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks, unread)
		select repo, number, head_sha, '{"kind":"checks","check_runs":[]}', '{}', false from pull_request_heads where repo = $1`, repo)
	exec(`update ci_lane_controls set serving = false`)
	unread("while the listener's record serves")
	exec(`update ci_lane_controls set serving = true where generation = (select max(generation) from ci_lane_controls)`)

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `listen `+mergewindow.MergeWindowChannel); err != nil {
		t.Fatal(err)
	}
	exec(`update ci_head_evidence set proved_at = now() + interval '2 seconds' where head_sha = $1`, compared)
	woken, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := conn.Conn().WaitForNotification(woken); err != nil {
		t.Fatalf("the proof woke no window: %v", err)
	}
	unread("after one comparison", 8, 10)
	pulls = 4
	seedWindowLanePull(t, ctx, pool, window.Repos, repo, 11, sha("f"), "lint")
	seedWriterApproval(t, ctx, pool, 11, "alice", sha("f"))
	unread("beside a head of which Dispatch knows nothing", 8, 10, 11)
}

// The merge window's check says why it waits for a commit after a loss of CI messages, as long as the commit's
// stored view would count without the loss: the check of #9, whose own read failed, keeps that answer. A further
// loss while more can be lost changes no word of a check, and the end of the reads wakes the window. Controls:
// the reason stands at #9 too; the text names the end while more can be lost; the end of the reads wakes nobody.
func TestTheCheckSaysWhyACommitWaitsAfterAGap(t *testing.T) {
	t.Parallel()
	const repo, refused = "acme/widgets", "HTTP 502 from the list of check runs"
	pool, ctx := deliveryTestPool(t)
	window := CIWindow{Repos: []string{repo}}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	heads := map[int]string{7: sha("c"), 8: sha("d"), 9: sha("e")}
	for number, head := range heads {
		seedWindowLanePull(t, ctx, pool, window.Repos, repo, number, head, "lint")
		seedWriterApproval(t, ctx, pool, number, "alice", head)
	}
	cieventstest.ServeForTest(t, pool)
	for number, head := range heads {
		lane := windowLaneRun{repo: repo, sha: head, name: "lint", id: int64(700 + number), app: 15368, status: "completed", conclusion: "success"}
		applyWindowLane(t, ctx, pool, window, repo, head, windowLanePosition(t, ctx, pool), windowLaneEnvelope(t, lane, "delivery-"+head[:4]))
	}
	exec(`update merge_window_repositories set github_readiness_complete_at = now()`)
	for number, head := range heads {
		exec(`update pull_request_window_facts set github_readiness = $2 where number = $1`, number, mergewindow.GitHubReadiness{
			Head: head, BaseRef: "main", Base: "base", Review: "APPROVED", Conflict: "MERGEABLE",
			Rules: &mergewindow.GitHubReadinessRules{Ref: "main", Required: []string{"lint"},
				Checks: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"lint": {15368}}}},
		})
	}
	exec(`update pull_request_event_window_checks set unread = true where number = 9`)
	exec(`update pull_request_window_facts set unread_causes = $1 where number = 9`, map[string]string{windowChecksSourceCauseKey(heads[9], false): refused})
	said := func() map[int]string {
		t.Helper()
		s, err := windowAttributor().LoadWindowSnapshot(ctx, pool, repo, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		lines := map[int]string{}
		for _, head := range mergewindow.Evaluate(s, nil).Heads {
			for _, p := range head.PullRequests {
				lines[p.Number] = p.Line
			}
		}
		return lines
	}
	says := func(when string, want map[int]string) map[int]string {
		t.Helper()
		lines := said()
		for number, cause := range want {
			if !strings.Contains(lines[number], "("+cause+")") {
				t.Errorf("%s: #%d's line reads %q, want (%s) in it", when, number, lines[number], cause)
			}
		}
		return lines
	}
	if line := said()[7]; strings.Contains(line, "CI messages") {
		t.Fatalf("before the loss: #7's line reads %q", line)
	}

	exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
		values ('dispatch-ci-copies', 0, $1, 0, now(), now()) on conflict (durable, worker) do update set stream_epoch = excluded.stream_epoch`, windowLaneEpoch)
	const lost = "CI messages are being lost. Dispatch reads this commit again when that has ended. No push is needed"
	exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to) values ($1, 1, 1, now() + interval '1 second', now() + interval '1 second')`, windowLaneEpoch)
	first := says("while more can be lost", map[int]string{7: lost, 8: lost, 9: refused})
	exec(`update ci_event_gaps set last_seq = 2, gap_to = gap_to + interval '10 seconds'`)
	if again := said(); !maps.Equal(first, again) {
		t.Errorf("a further loss changed the lines from %v to %v", first, again)
	}
	var until time.Time
	if err := pool.QueryRow(ctx, `update ci_event_gaps set closed_at = now() returning gap_to`).Scan(&until); err != nil {
		t.Fatal(err)
	}
	ended := "CI messages were lost until " + until.UTC().Format(time.RFC3339)
	reads := ended + ". Dispatch is reading this commit again from GitHub. No push is needed"
	says("after the loss", map[int]string{7: reads, 8: reads, 9: refused})

	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `listen `+mergewindow.MergeWindowChannel); err != nil {
		t.Fatal(err)
	}
	exec(`update ci_head_evidence set gap_ended_at = $2 where head_sha = $1`, heads[7], until.Add(24*time.Hour))
	woken, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := conn.Conn().WaitForNotification(woken); err != nil {
		t.Errorf("the end of the reads woke no window: %v", err)
	}
	says("24 hours after the first question", map[int]string{
		7: ended + ", and GitHub gave no complete answer about this commit in 24 hours. A new commit or a full backfill of CI ends this", 8: reads, 9: refused,
	})
}

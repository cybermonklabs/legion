//go:build testhooks

package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const queueRepo = "octo-org/octo-repo"

var firstGroup, frontGroup, behindGroup, formedAgainGroup = sha("f"), sha("9"), sha("2"), sha("5")

func queueOfGroups(t *testing.T, stored ...string) *itemProtectionRig {
	t.Helper()
	r := newItemProtectionRig(t)
	seedGadgetsIssue(t, r.ctx, r.pool, 502)
	if _, err := r.pool.Exec(r.ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'before', '{}', now())`, queueRepo); err != nil {
		t.Fatal(err)
	}
	for _, head := range []PullRequestHead{
		crossingHead(queueRepo, 6, "HIDE-1", formerH3, formerHeadsAt(0)),
		crossingHead(queueRepo, 7, r.away, formerH0, formerHeadsAt(0)),
		crossingHead(queueRepo, 8, r.away, formerH1, formerHeadsAt(0)),
	} {
		if err := UpsertPullRequestHead(r.ctx, r.pool, nil, head); err != nil {
			t.Fatal(err)
		}
		storeWholeReadNamingNothing(t, r.ctx, r.pool, queueRepo, head.Number)
	}
	formGroups(t, r, 1, stored...)
	return r
}

func formGroups(t *testing.T, r *itemProtectionRig, seq uint64, formed ...string) {
	t.Helper()
	if _, err := r.pool.Exec(r.ctx, `
		insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, received_at)
		select $1, made.sha, 'gh-readonly-queue/main/pr-' || made.number || '-' || made.base, made.base, now() - made.age
		from (values ($2::text, 6, 'before', interval '2 minutes'), ($3, 7, $2, interval '1 minute'), ($4, 8, $3, interval '1 minute'), ($5, 8, $2, interval '0'))
			made(sha, number, base, age)
		where made.sha = any($6::text[])`, queueRepo, firstGroup, frontGroup, behindGroup, formedAgainGroup, formed); err != nil {
		t.Fatal(err)
	}
	if err := commitChecks(r.ctx, r.pool, seq, "in_progress", "", formed...); err != nil {
		t.Fatal(err)
	}
}

func landGroup(t *testing.T, r *itemProtectionRig) {
	t.Helper()
	if _, err := RecordWindowEnvelope(r.ctx, r.pool, []string{queueRepo},
		fmt.Sprintf(`{"kind":"push","repo":%q,"ref":"refs/heads/main","before":"before","after":%q}`, queueRepo, firstGroup)); err != nil {
		t.Fatalf("land the commit: %v", err)
	}
}

func queueKeys(t *testing.T, r *itemProtectionRig) string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `
		select format('item %s: %s, unread %s', number, target_project_keys, words_unread) from pull_request_items
		union all select format('group %s: %s, unread %s', head_sha, target_project_keys, words_unread) from merge_window_merge_groups
		union all select format('check run %s: %s, unread %s', check_run_id, target_project_keys, words_unread) from ci_check_runs
		order by 1`)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(keys, "\n")
}

// A push to a pull request in front of two branches of the queue, and its delivery, pass its projects on to every group behind
// and to the CI rows of each. A push to a pull request behind, and a batch of the CI rows, take the same groups. A third session
// holds the group that both writes need last, until both wait.
//
// The commit of the first group sorts last. Two writers meet at that group, so a statement that locks the groups by name
// would pass here if it sorted first.
func TestTwoWritesThatChangeTheSameMergeGroupsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	batch := func(commits ...string) crossingWriter {
		return crossingWriter{"the batch", func(ctx context.Context, pool *store.Pool) error {
			return commitChecks(ctx, pool, 11, "completed", "success", commits...)
		}}
	}
	push := func(name string, number, issue int, replaced, commit string) crossingWriter {
		return crossingWriter{name, func(ctx context.Context, pool *store.Pool) error {
			pushed := crossingHead(queueRepo, number, fmt.Sprintf("GDGT-%d", issue), commit, formerHeadsAt(20))
			pushed.Before, pushed.FromEvent = replaced, true
			return UpsertPullRequestHead(ctx, pool, nil, pushed)
		}}
	}
	pushInFront, pushBehind := push("the push in front", 6, 502, formerH3, sha("e")), push("the push behind", 8, 501, formerH1, formerH2)
	deliveryInFront := crossingWriter{"the delivery in front", func(ctx context.Context, pool *store.Pool) error {
		issue := "GDGT-502"
		return UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: queueRepo, Number: 6, Title: "the work", URL: firstSourceURL(6), Author: "octocat",
			IssueKey: &issue, MergedAt: &firstSourceMerged, Attribution: ownHead(queueRepo, AttributionInputs{}),
		})
	}}
	one, two := []string{frontGroup, behindGroup}, []string{frontGroup, behindGroup, formedAgainGroup}
	for _, row := range []struct {
		name       string
		groups     []string
		held       string
		one, other crossingWriter
	}{
		{"a push in front of both branches and one to a pull request with a group in each", append([]string{firstGroup}, two...), formedAgainGroup, pushInFront, pushBehind},
		{"a delivery in front of both groups and a batch of their CI rows", append([]string{firstGroup}, one...), behindGroup, deliveryInFront, batch(frontGroup, behindGroup)},
	} {
		for _, swapped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, swapped %t", row.name, swapped), func(t *testing.T) {
				t.Parallel()
				crossed, sequence := queueOfGroups(t, row.groups...), queueOfGroups(t, row.groups...)
				before := queueKeys(t, crossed)
				first, second := row.one, row.other
				if swapped {
					first, second = second, first
				}
				if !crossBehindALock(t, crossed.pool, fmt.Sprintf(`select 1 from merge_window_merge_groups where head_sha = '%s' for update`, row.held), first, second) {
					t.Fatalf("%s ended before %s, so the two did not cross", second.name, first.name)
				}
				for _, write := range []crossingWriter{first, second} {
					if err := write.run(sequence.ctx, sequence.pool); err != nil {
						t.Fatalf("%s, in sequence: %v", write.name, err)
					}
				}
				got, want := queueKeys(t, crossed), queueKeys(t, sequence)
				if got != want {
					t.Errorf("the keys after both:\n%s\nwant those of the sequence:\n%s", got, want)
				}
				if group := "group " + frontGroup; keyLine(got, group) == keyLine(before, group) {
					t.Errorf("the group in front keeps %q, so no write in front of it passed anything on", keyLine(got, group))
				}
			})
		}
	}
}

// A group that forms on a commit of the default branch holds its own pull request alone, and so do the CI rows of its commit. One
// that formed before its base landed keeps what it took from the group in front of it, and passes it on.
func TestAGroupThatFormsAfterALandingHoldsItsOwnPullRequestAlone(t *testing.T) {
	t.Parallel()
	r := queueOfGroups(t, firstGroup, frontGroup)
	landGroup(t, r)
	formGroups(t, r, 11, formedAgainGroup, behindGroup)
	keys := queueKeys(t, r)
	for commit, want := range map[string]bool{firstGroup: true, frontGroup: true, behindGroup: true, formedAgainGroup: false} {
		for _, row := range []string{"group " + commit + ":", fmt.Sprintf("check run %d:", 7000+int(commit[0]))} {
			if line := keyLine(keys, row); line == "" || strings.Contains(line, "HIDE") != want {
				t.Errorf("a row is %q, want the project of the pull request that landed: %t", line, want)
			}
		}
	}
}

func commitChecks(ctx context.Context, pool *store.Pool, seq uint64, status, conclusion string, commits ...string) error {
	const epoch = 1
	var raws []cievents.Raw
	for index, commit := range commits {
		run := 7000 + int64(commit[0])
		item := ciEnvelope(contracts.GithubCheckRun, fmt.Sprintf("check-of-%s-%s", commit, status), crossingRunBody(run, commit, status, conclusion))
		data, err := json.Marshal(item)
		if err != nil {
			return err
		}
		at := seq + uint64(index)
		raws = append(raws, cievents.Raw{Stream: bus.Stream, Subject: item.Topic, Data: data, StreamEpoch: epoch, StreamSeq: at, PublishedAt: parkedPublished(at)})
	}
	newest := raws[len(raws)-1]
	results, err := crossingCIIntake(pool).commit(ctx, epoch, raws, false, newest.StreamSeq, newest.PublishedAt)
	if err != nil {
		return err
	}
	for _, result := range results {
		if result.Parked != "" || result.Refused != "" {
			return fmt.Errorf("a check was not applied (parked %q, refused %q): %w", result.Parked, result.Refused, result.Err)
		}
	}
	return nil
}

func crossBehindALock(t *testing.T, pool *store.Pool, held string, first, second crossingWriter) bool {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if tag, err := holder.Exec(ctx, held); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold %s between two locks: %d rows, %v", first.name, tag.RowsAffected(), err)
	}
	firstPool, firstPID := crossingPool(t, pool, nil, endsTheCycle)
	secondPool, secondPID := crossingPool(t, pool, nil, leavesTheCycle)
	firstDone, secondDone := make(chan error, 1), make(chan error, 1)
	go func() { firstDone <- first.run(ctx, firstPool) }()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, firstPID, firstDone); ended {
		t.Fatalf("%s ended (%v) while a lock that it needs was held", first.name, err)
	}
	go func() { secondDone <- second.run(ctx, secondPool) }()
	secondErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: pool}, firstPID, secondPID, secondDone)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held lock: %v", err)
	}
	requireNotDeadlocked(t, first.name, testwait.Receive(t, first.name+" to end", firstDone))
	if !ended {
		secondErr = testwait.Receive(t, second.name+" to end", secondDone)
	}
	requireNotDeadlocked(t, second.name, secondErr)
	return !ended
}

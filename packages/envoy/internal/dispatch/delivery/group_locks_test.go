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

// The commit that lands is a merge group itself. The groups that stand on it had its pull request too, and lose it now, as
// do those behind them and the CI rows of all. A push to that pull request, before the landing, changes the same groups. A
// third session holds the group that both writes need last, or the one that they meet at, until both wait.
func TestTwoWritesThatChangeTheSameMergeGroupsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const repo = "octo-org/octo-repo"
	// The commit of the group behind sorts before that of the front, and one read of the queue stored both.
	landed, front, behind, formedAgain := sha("1"), sha("9"), sha("2"), sha("5")
	rig := func(t *testing.T, commits []string) *itemProtectionRig {
		t.Helper()
		r := newItemProtectionRig(t)
		seedGadgetsIssue(t, r.ctx, r.pool, 502)
		if _, err := r.pool.Exec(r.ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ($1, 'main', 'before', '{}', now())`, repo); err != nil {
			t.Fatal(err)
		}
		for _, head := range []PullRequestHead{
			crossingHead(repo, 6, "HIDE-1", formerH3, formerHeadsAt(0)),
			crossingHead(repo, 7, r.away, formerH0, formerHeadsAt(0)),
			crossingHead(repo, 8, r.away, formerH1, formerHeadsAt(0)),
		} {
			if err := UpsertPullRequestHead(r.ctx, r.pool, nil, head); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := r.pool.Exec(r.ctx, `
			insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha, received_at)
			select $1, made.sha, 'gh-readonly-queue/main/pr-' || made.number || '-' || made.base, made.base, now() - made.age
			from (values ($2::text, 6, 'before', interval '2 minutes'), ($3, 7, $2, interval '1 minute'), ($4, 8, $3, interval '1 minute'), ($5, 8, $2, interval '0'))
				made(sha, number, base, age)
			where made.sha = $2 or made.sha = any($6::text[])`, repo, landed, front, behind, formedAgain, commits); err != nil {
			t.Fatal(err)
		}
		if err := commitChecks(r.ctx, r.pool, 1, "in_progress", "", commits...); err != nil {
			t.Fatal(err)
		}
		return r
	}
	keys := func(t *testing.T, r *itemProtectionRig) string {
		t.Helper()
		rows, err := r.pool.Query(r.ctx, `
			select format('item %s: %s', number, target_project_keys) from pull_request_items
			union all select format('group %s: %s', head_sha, target_project_keys) from merge_window_merge_groups
			union all select format('check run %s: %s', check_run_id, target_project_keys) from ci_check_runs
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
	type writer func(*itemProtectionRig) crossingWriter
	lands := func(*itemProtectionRig) crossingWriter {
		return crossingWriter{"the landing", func(ctx context.Context, pool *store.Pool) error {
			_, err := RecordWindowEnvelope(ctx, pool, []string{repo}, fmt.Sprintf(`{"kind":"push","repo":%q,"ref":"refs/heads/main","before":"before","after":%q}`, repo, landed))
			return err
		}}
	}
	batch := func(commits ...string) writer {
		return func(*itemProtectionRig) crossingWriter {
			return crossingWriter{"the batch", func(ctx context.Context, pool *store.Pool) error {
				return commitChecks(ctx, pool, 11, "completed", "success", commits...)
			}}
		}
	}
	// Each push moves its pull request to an issue of its own. Two that name one issue would meet at its lock, before the groups.
	push := func(name string, number, issue int, replaced, commit string) writer {
		return func(r *itemProtectionRig) crossingWriter {
			return crossingWriter{name, func(ctx context.Context, pool *store.Pool) error {
				pushed := crossingHead(repo, number, fmt.Sprintf("GDGT-%d", issue), commit, formerHeadsAt(20))
				pushed.Before, pushed.FromEvent = replaced, true
				return UpsertPullRequestHead(ctx, pool, nil, pushed)
			}}
		}
	}
	pushInFront, pushBehind := push("the push in front", 6, 502, formerH3, sha("e")), push("the push behind", 8, 501, formerH1, formerH2)
	one, two := []string{front, behind}, []string{front, behind, formedAgain}
	for _, row := range []struct {
		name       string
		groups     []string
		held       string
		one, other writer
	}{
		{"a landing and a batch of the CI rows of both groups", one, front, lands, batch(front, behind)},
		{"a landing and a push to the pull request behind", one, behind, lands, pushBehind},
		{"a landing and a batch of the CI rows of two branches of the queue", two, formedAgain, lands, batch(behind, formedAgain)},
		{"a landing and a push to a pull request with a group in both branches", two, formedAgain, lands, pushBehind},
		{"a push in front of both branches and one to a pull request with a group in each", two, formedAgain, pushInFront, pushBehind},
	} {
		for _, swapped := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, swapped %t", row.name, swapped), func(t *testing.T) {
				t.Parallel()
				crossed, sequence := rig(t, row.groups), rig(t, row.groups)
				before := keys(t, crossed)
				inOrder := func(r *itemProtectionRig) (first, second crossingWriter) {
					if swapped {
						return row.other(r), row.one(r)
					}
					return row.one(r), row.other(r)
				}
				first, second := inOrder(crossed)
				if !crossBehindALock(t, crossed.pool, fmt.Sprintf(`select 1 from merge_window_merge_groups where head_sha = '%s' for update`, row.held), first, second) {
					t.Fatalf("%s ended before %s, so the two did not cross", second.name, first.name)
				}
				first, second = inOrder(sequence)
				for _, write := range []crossingWriter{first, second} {
					if err := write.run(sequence.ctx, sequence.pool); err != nil {
						t.Fatalf("%s, in sequence: %v", write.name, err)
					}
				}
				got, want := keys(t, crossed), keys(t, sequence)
				if got != want {
					t.Errorf("the keys after both:\n%s\nwant those of the sequence:\n%s", got, want)
				}
				if got == before {
					t.Errorf("neither write changed a key, so none was passed on:\n%s", got)
				}
			})
		}
	}
}

// commitChecks has the CI intake store the check run of each commit in one batch, whose first message is seq.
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

// crossBehindALock holds the lock that the statement held takes until the first write waits for it, and then until the
// second write waits for the first. It answers whether the second one did.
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

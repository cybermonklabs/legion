package linearhistory_test

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/linearhistory"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

func seededHistory(t *testing.T) (*store.Pool, deliveryseed.Fixture) {
	t.Helper()
	pool := storetest.Open(t).Pool
	return pool, deliverytest.Seed(t, pool, deliveryseed.Spec{Days: 3})
}

func exec(t *testing.T, pool *store.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

func lengthenToSHA256(t *testing.T, pool *store.Pool, repo string) {
	t.Helper()
	exec(t, pool, `update delivery_runs set head_sha = head_sha || substr(md5(head_sha), 1, 24)
		where lower(repo) = lower($1) and length(head_sha) = 40`, repo)
	exec(t, pool, `update delivery_pull_requests set merge_commit_sha = merge_commit_sha || substr(md5(merge_commit_sha), 1, 24)
		where lower(repo) = lower($1) and length(merge_commit_sha) = 40`, repo)
}

func TestAShipOfASHA256RepositoryMakesItsPlaceholdersInThatFormat(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		noRunHead bool
	}{
		{name: "its run heads and merge commits are SHA-256"},
		{name: "its merge commits alone are SHA-256, and no run has a head", noRunHead: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			pool, fixture := seededHistory(t)
			repo, ctx := fixture.DeployRepo, t.Context()
			if len(fixture.Applies) == 0 || len(fixture.Shipped) == 0 {
				t.Fatalf("the seeded history holds %d applies and %d shipped pull requests, want some of each",
					len(fixture.Applies), len(fixture.Shipped))
			}
			if c.noRunHead {
				exec(t, pool, `update delivery_runs set head_sha = '' where lower(repo) = lower($1)`, repo)
			}
			lengthenToSHA256(t, pool, repo)
			run := fixture.Applies[0].RunID
			number := fixture.PullRequests[slices.Sorted(maps.Keys(fixture.Shipped))[0]].Number
			exec(t, pool, `update delivery_runs set head_sha = '' where lower(repo) = lower($1) and run_id = $2`, repo, run)
			exec(t, pool, `update delivery_pull_requests set merge_commit_sha = '' where lower(repo) = lower($1) and number = $2`, repo, number)

			deliverytest.ShipAsALinearHistory(t, pool)

			var commit, merge string
			if err := pool.QueryRow(ctx, `select commit_sha from deploys where source = 'delivery_run' and run_id = $1`, run).Scan(&commit); err != nil {
				t.Fatalf("read the deploy of run %d: %v", run, err)
			}
			if want := fmt.Sprintf("%064x", run); commit != want {
				t.Errorf("the deploy of run %d, which has no head, records commit %q, want the run id in the repository's SHA-256 form %q",
					run, commit, want)
			}
			if err := pool.QueryRow(ctx, `select merge_sha from pull_request_deploys where lower(repo) = lower($1) and number = $2`,
				repo, number).Scan(&merge); err != nil {
				t.Fatalf("read the attribution of #%d: %v", number, err)
			}
			if want := fmt.Sprintf("%064x", number); merge != want {
				t.Errorf("#%d, which has no merge commit, is attributed with merge %q, want its number in the repository's SHA-256 form %q",
					number, merge, want)
			}
			var shorter int
			if err := pool.QueryRow(ctx, `select count(*) from deploys where lower(repo) = lower($1) and length(commit_sha) <> 64`,
				repo).Scan(&shorter); err != nil {
				t.Fatal(err)
			}
			if shorter != 0 {
				t.Errorf("%d deploys of the SHA-256 repository %s record a commit that is not 64 digits", shorter, repo)
			}
		})
	}
}

func TestAShipWhoseCommitsAreOfTwoFormatsIsRefused(t *testing.T) {
	t.Parallel()
	pool, fixture := seededHistory(t)
	repo := fixture.DeployRepo
	if len(fixture.Applies) == 0 {
		t.Fatal("the seeded history holds no apply")
	}
	exec(t, pool, `update delivery_runs set head_sha = head_sha || substr(md5(head_sha), 1, 24)
		where lower(repo) = lower($1) and run_id = $2`, repo, fixture.Applies[0].RunID)
	exec(t, pool, `delete from pull_request_deploys`)
	exec(t, pool, `delete from deploys`)

	_, err := linearhistory.ShipLinearly(t.Context(), pool, fixture.Settings)
	if err == nil || !strings.Contains(err.Error(), "sha1") || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("ShipLinearly over a history whose commits are SHA-1 and SHA-256 = %v, want a refusal naming both formats", err)
	}
	var recorded int
	if err := pool.QueryRow(t.Context(), `select count(*) from deploys`).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 0 {
		t.Errorf("the refused ship recorded %d deploys, want none", recorded)
	}
}

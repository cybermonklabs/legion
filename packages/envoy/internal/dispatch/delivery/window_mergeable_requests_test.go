package delivery

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// TestStaleMergeabilityReadRequestsPerPath counts the requests GitHub receives for one stale
// pull request over ten minutes of mergeability refreshes 2 s apart: an alias GitHub answers, one
// it omits and one it fails throughout, and each of those two answered from the third minute.
// charged counts the GraphQL queries, total every request GitHub received, the installation
// token's included. With REQUEST_CENSUS_OUT set it appends each path's counts to that file
// instead of checking them, so the same test measures any build; REQUEST_CENSUS_PLANT adds one
// query of its own to each path.
func TestStaleMergeabilityReadRequestsPerPath(t *testing.T) {
	t.Parallel()
	omit := func(fake *windowTestGitHub, on bool) {
		fake.omitDirect = map[int]bool{8: on}
	}
	fail := func(fake *windowTestGitHub, on bool) {
		fake.nodeRefused = map[int]string{}
		if on {
			fake.nodeRefused[8] = "."
		}
	}
	never := 11 * time.Minute
	for _, path := range []struct {
		name            string
		refuse          func(*windowTestGitHub, bool)
		answeredFrom    time.Duration
		charged         int
		answeredBy      time.Duration
		answeredByLimit bool
	}{
		{name: "an answered alias", charged: 1},
		{name: "an omitted alias", refuse: omit, answeredFrom: never, charged: 5},
		{name: "a failed alias", refuse: fail, answeredFrom: never, charged: 5},
		{name: "an omitted alias answered from 3 min", refuse: omit, answeredFrom: 3 * time.Minute, charged: 4, answeredBy: 4 * time.Minute, answeredByLimit: true},
		{name: "a failed alias answered from 3 min", refuse: fail, answeredFrom: 3 * time.Minute, charged: 4, answeredBy: 4 * time.Minute, answeredByLimit: true},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			seedWindowHead(t, ctx, r.pool, "acme/widgets", 8, "main")
			if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, mergeable_read_at)
				values ('acme/widgets', 8, 'head-8', clock_timestamp() - interval '1 hour')
				on conflict (repo, number) do update set head_sha = excluded.head_sha, mergeable_read_at = excluded.mergeable_read_at`); err != nil {
				t.Fatal(err)
			}
			var started time.Time
			if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&started); err != nil {
				t.Fatal(err)
			}
			r.WithMergeableReadSince(started, 15*time.Second)
			pull := windowTestPull(8, "main")
			pull["mergeable"] = "MERGEABLE"
			fake.mu.Lock()
			fake.direct[8] = pull
			if path.refuse != nil {
				path.refuse(fake, true)
			}
			charged, total := fake.directReads, fake.requests.Load()
			fake.mu.Unlock()
			answered := time.Duration(-1)
			for at := time.Duration(0); at <= 10*time.Minute; at += 2 * time.Second {
				if path.refuse != nil && at == path.answeredFrom {
					fake.mu.Lock()
					path.refuse(fake, false)
					fake.mu.Unlock()
				}
				_ = r.readStaleMergeability(ctx, &windowPassCost{})
				var stamped bool
				if err := r.pool.QueryRow(ctx, `select mergeable_read_at >= $1 from pull_request_window_facts
					where repo = 'acme/widgets' and number = 8`, started).Scan(&stamped); err != nil {
					t.Fatal(err)
				}
				if answered < 0 && stamped {
					answered = at
				}
				if _, err := r.pool.Exec(ctx, `update merge_window_mergeable_attempts set attempted_at = attempted_at - interval '2 seconds'`); err != nil {
					t.Fatal(err)
				}
			}
			if os.Getenv("REQUEST_CENSUS_PLANT") != "" {
				repo, err := settingRepo("acme/widgets")
				if err != nil {
					t.Fatal(err)
				}
				_ = r.readMergeableTargets(ctx, repo, []windowMergeableTarget{{repo: "acme/widgets", number: 8, head: "head-8", base: "main"}}, &windowPassCost{})
			}
			fake.mu.Lock()
			charged, total = fake.directReads-charged, fake.requests.Load()-total
			fake.mu.Unlock()
			if out := os.Getenv("REQUEST_CENSUS_OUT"); out != "" {
				appendMergeabilityCensus(t, out, path.name, charged, int(total), answered)
				return
			}
			if charged != path.charged || answered < 0 && path.answeredFrom < never || path.answeredByLimit && answered > path.answeredBy {
				t.Fatalf("GitHub received %d mergeability queries (%d requests in all) and the alias was answered at %s; want %d queries, answered by %s",
					charged, total, answered, path.charged, path.answeredBy)
			}
		})
	}
}

func appendMergeabilityCensus(t *testing.T, out, path string, charged, total int, answered time.Duration) {
	t.Helper()
	f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(f, "row=31\tpath=%s\tcharged=%d\ttotal=%d\tanswered_at=%s\n", path, charged, total, answered); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

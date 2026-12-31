package delivery

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestStaleMergeabilityReadRequestsPerPath counts the requests GitHub receives for stale pull
// requests over ten minutes of mergeability refreshes 2 s apart: an alias GitHub answers, one
// it omits and one it fails throughout, and each of those two answered from the third minute.
// One more path refreshes only at 0, 5, 30 and 35 s, as events wake it: a second pull request
// turns stale at 5 s, GitHub omits both aliases until 30 s, and one query a refresh reads both.
// charged counts the GraphQL queries, total every request GitHub received, the installation
// token's included. With REQUEST_CENSUS_OUT set it appends each path's counts to that file
// instead of checking them, so the same test measures any build; REQUEST_CENSUS_PLANT adds one
// query of its own to each path.
func TestStaleMergeabilityReadRequestsPerPath(t *testing.T) {
	t.Parallel()
	omit := func(fake *windowTestGitHub, on bool) {
		fake.omitDirect = map[int]bool{8: on}
	}
	omitBoth := func(fake *windowTestGitHub, on bool) {
		fake.omitDirect = map[int]bool{8: on, 9: on}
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
		second          time.Duration
		refreshes       []time.Duration
	}{
		{name: "an answered alias", charged: 1},
		{name: "an omitted alias", refuse: omit, answeredFrom: never, charged: 5},
		{name: "a failed alias", refuse: fail, answeredFrom: never, charged: 5},
		{name: "an omitted alias answered from 3 min", refuse: omit, answeredFrom: 3 * time.Minute, charged: 4, answeredBy: 4 * time.Minute, answeredByLimit: true},
		{name: "a failed alias answered from 3 min", refuse: fail, answeredFrom: 3 * time.Minute, charged: 4, answeredBy: 4 * time.Minute, answeredByLimit: true},
		{name: "two omitted aliases stale from 0 s and 5 s, answered from 30 s, refreshed at 0, 5, 30 and 35 s", refuse: omitBoth, answeredFrom: 30 * time.Second,
			charged: 3, answeredBy: 35 * time.Second, answeredByLimit: true, second: 5 * time.Second,
			refreshes: []time.Duration{0, 5 * time.Second, 30 * time.Second, 35 * time.Second}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
			ctx := t.Context()
			stale := func(number int) {
				t.Helper()
				seedWindowHead(t, ctx, r.pool, "acme/widgets", number, "main")
				if _, err := r.pool.Exec(ctx, `insert into pull_request_window_facts (repo, number, head_sha, mergeable_read_at)
					values ('acme/widgets', $1, $2, clock_timestamp() - interval '1 hour')
					on conflict (repo, number) do update set head_sha = excluded.head_sha, mergeable_read_at = excluded.mergeable_read_at`,
					number, fmt.Sprintf("head-%d", number)); err != nil {
					t.Fatal(err)
				}
			}
			stale(8)
			var started time.Time
			if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&started); err != nil {
				t.Fatal(err)
			}
			r.WithMergeableReadSince(started, 15*time.Second)
			fake.mu.Lock()
			for _, number := range []int{8, 9} {
				pull := windowTestPull(number, "main")
				pull["mergeable"] = "MERGEABLE"
				fake.direct[number] = pull
			}
			if path.refuse != nil {
				path.refuse(fake, true)
			}
			charged, total := fake.directReads, fake.requests.Load()
			fake.mu.Unlock()
			refreshes, wantRefreshes := path.refreshes, len(path.refreshes)
			if refreshes == nil {
				for at := time.Duration(0); at <= 10*time.Minute; at += 2 * time.Second {
					refreshes = append(refreshes, at)
				}
				wantRefreshes = 301
			}
			made := 0
			numbers := []int{8}
			answered := time.Duration(-1)
			for i, at := range refreshes {
				if path.second > 0 && at == path.second {
					stale(9)
					numbers = append(numbers, 9)
				}
				if path.refuse != nil && at == path.answeredFrom {
					fake.mu.Lock()
					path.refuse(fake, false)
					fake.mu.Unlock()
				}
				_ = r.readStaleMergeability(ctx, &windowPassCost{})
				made++
				var stamped bool
				if err := r.pool.QueryRow(ctx, `select count(*) = cardinality($2::integer[]) from pull_request_window_facts
					where repo = 'acme/widgets' and number = any($2) and mergeable_read_at >= $1`, started, numbers).Scan(&stamped); err != nil {
					t.Fatal(err)
				}
				if answered < 0 && stamped {
					answered = at
				}
				if i+1 < len(refreshes) {
					ageMergeableAttempts(t, r, refreshes[i+1]-at)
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
				appendMergeabilityCensus(t, out, path.name, charged, int(total), answered, made)
				return
			}
			if made != wantRefreshes {
				t.Fatalf("the path made %d refreshes; want %d", made, wantRefreshes)
			}
			if charged != path.charged || answered < 0 && path.answeredFrom < never || path.answeredByLimit && answered > path.answeredBy {
				t.Fatalf("GitHub received %d mergeability queries (%d requests in all) and the aliases were answered at %s; want %d queries, answered by %s",
					charged, total, answered, path.charged, path.answeredBy)
			}
		})
	}
}

func ageMergeableAttempts(t *testing.T, r *WindowReconcile, by time.Duration, numbers ...int) {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select attname from pg_attribute
		where attrelid = 'merge_window_mergeable_attempts'::regclass and atttypid = 'timestamptz'::regtype
			and attnum > 0 and not attisdropped order by attnum`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(columns) == 0 {
		t.Fatalf("read the time columns of merge_window_mergeable_attempts: %v (%d columns)", err, len(columns))
	}
	set := make([]string, len(columns))
	for i, column := range columns {
		set[i] = fmt.Sprintf("%[1]s = %[1]s - make_interval(secs => $1)", pgx.Identifier{column}.Sanitize())
	}
	tag, err := r.pool.Exec(t.Context(), `update merge_window_mergeable_attempts set `+strings.Join(set, ", ")+`
		where repo = 'acme/widgets' and (coalesce(cardinality($2::integer[]), 0) = 0 or number = any($2))`, by.Seconds(), numbers)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("age the mergeability attempts by %s: %v (%d rows)", by, err, tag.RowsAffected())
	}
}

func appendMergeabilityCensus(t *testing.T, out, path string, charged, total int, answered time.Duration, refreshes int) {
	t.Helper()
	f, err := os.OpenFile(out, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(f, "row=31\tpath=%s\tcharged=%d\ttotal=%d\tanswered_at=%s\trefreshes=%d\n", path, charged, total, answered, refreshes); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

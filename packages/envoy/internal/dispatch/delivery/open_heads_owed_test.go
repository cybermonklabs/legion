package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// oneStatementOpenHeadsOwed is markOpenHeadsOwed as one statement over every open head and every
// link, as it stood before its slices: the set the slices must mark.
var oneStatementOpenHeadsOwed = `
	select check_states_owe(owed.issue_key)
	from (
	  select h.issue_key from pull_request_heads h
	  where h.state = 'open' and h.issue_key is not null
	  union
	  select l.issue_key
	  from (
	    select issue_key, regexp_match(url, '` + pullRequestURLPattern + `') as part
	    from issue_external_links
	  ) l
	  join pull_request_heads h
	    on lower(h.repo) = any(check_states_repo_spellings(lower(l.part[1] || '/' || l.part[2])))
	   and h.number = l.part[3]::integer and h.state = 'open'
	  where l.part is not null and l.part[2] not in ('.', '..')
	) owed
	order by owed.issue_key`

// openHeadsExec runs each of statements on pool, failing t on the first that fails.
func openHeadsExec(t *testing.T, ctx context.Context, pool *store.Pool, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// openHeadsIssues writes the project SLCE and its issues SLCE-1 to SLCE-count.
func openHeadsIssues(t *testing.T, ctx context.Context, pool *store.Pool, count int) {
	t.Helper()
	openHeadsExec(t, ctx, pool, `insert into projects (key, name, default_assignee, default_repo) values ('SLCE', 'Slices', 'alice', 'acme/one')`)
	if _, err := pool.Exec(ctx, `insert into issues (key, project_key, number, title, status, created_by, rank)
		select 'SLCE-' || g, 'SLCE', g, 'issue ' || g, 'todo', '{"kind":"system","id":"test"}'::jsonb, 'SLCE-' || g
		from generate_series(1, $1::integer) g`, count); err != nil {
		t.Fatal(err)
	}
}

// owedMarks is every mark check_states_owed holds, counted by issue.
func owedMarks(t *testing.T, ctx context.Context, pool *store.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(ctx, `select issue_key, count(*)::integer from check_states_owed group by issue_key`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	counted := map[string]int{}
	for rows.Next() {
		var issue string
		var count int
		if err := rows.Scan(&issue, &count); err != nil {
			t.Fatal(err)
		}
		counted[issue] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return counted
}

// The walk of markOpenHeadsOwed in slices of 1, 2 and every open head marks exactly what one
// statement over every open head and every link marked, once each: the issues of open heads, and
// the issues whose links name an open head in any letter case of the address and of the
// repository, two spellings of one repository included, and none of a closed or merged head, of a
// link that does not read as a pull request's address, or of a repository named "..".
func TestTheSlicedMarkOfOpenHeadsMarksWhatTheOneStatementMarked(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	openHeadsIssues(t, ctx, pool, 20)
	openHeadsExec(t, ctx, pool,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values
		  ('acme/one', 1, 's1', 'open', 'SLCE-1'),
		  ('acme/one', 2, 's2', 'open', null),
		  ('acme/one', 3, 's3', 'closed', 'SLCE-2'),
		  ('acme/one', 4, 's4', 'merged', 'SLCE-3'),
		  ('Acme/Two', 5, 's5', 'open', 'SLCE-4'),
		  ('acme/two', 5, 's6', 'open', null),
		  ('acme/two', 6, 's7', 'open', 'SLCE-1'),
		  ('acme/..', 9, 's8', 'open', null),
		  ('zeta/z', 7, 's9', 'open', null),
		  ('zeta/z', 8, 's10', 'open', 'SLCE-5')`,
		`insert into issue_external_links (issue_key, url, kind) values
		  ('SLCE-6', 'https://github.com/acme/one/pull/2', 'url'),
		  ('SLCE-7', 'HTTPS://GitHub.COM/ACME/One/pull/2', 'url'),
		  ('SLCE-8', 'https://github.com/acme/one/pull/3', 'url'),
		  ('SLCE-9', 'https://github.com/acme/one/pull/02', 'url'),
		  ('SLCE-10', 'http://github.com/acme/one/pull/1', 'url'),
		  ('SLCE-11', 'https://github.com/acme/one/pull/1/files', 'url'),
		  ('SLCE-12', 'https://github.com/ACME/TWO/pull/5', 'url'),
		  ('SLCE-13', 'https://github.com/acme/../pull/9', 'url'),
		  ('SLCE-14', 'https://github.com/zeta/z/pull/7', 'url'),
		  ('SLCE-14', 'https://github.com/acme/one/pull/1', 'url'),
		  ('SLCE-15', 'https://example.com/acme/one/pull/1', 'url'),
		  ('SLCE-16', 'https://github.com/acme/one/pull/4', 'url')`,
		`delete from check_states_owed`)
	if _, err := pool.Exec(ctx, oneStatementOpenHeadsOwed); err != nil {
		t.Fatal(err)
	}
	want := owedMarks(t, ctx, pool)
	if expected := map[string]int{"SLCE-1": 1, "SLCE-4": 1, "SLCE-5": 1, "SLCE-6": 1, "SLCE-7": 1, "SLCE-12": 1, "SLCE-14": 1}; !maps.Equal(want, expected) {
		t.Fatalf("one statement marked %v, want %v: the fixture no longer tells the matches apart", want, expected)
	}
	for _, slice := range []int{1, 2, 100} {
		openHeadsExec(t, ctx, pool, `delete from check_states_owed`)
		if err := markOpenHeadsOwedBy(ctx, pool, slice); err != nil {
			t.Fatalf("slices of %d: %v", slice, err)
		}
		if got := owedMarks(t, ctx, pool); !maps.Equal(got, want) {
			t.Errorf("slices of %d marked %v, want what one statement marked, %v", slice, got, want)
		}
	}
}

// openHeadsSliceBound is the most one statement of markOpenHeadsOwed may cost, charged as its
// execution and planning time plus every page it touches as a cold read at coldPageCharge: a
// quarter of the 5 s a transaction keeps, which a slice stays well within however many heads are
// open.
const (
	openHeadsSliceBound = 1250 * time.Millisecond
	coldPageCharge      = 687 * time.Microsecond
)

// openHeadsSliceCost is the charge of slice's statement past (afterRepo, afterNumber), marked
// being the issues the slices before it marked, read from its plan in a transaction rolled back.
func openHeadsSliceCost(t *testing.T, ctx context.Context, pool *store.Pool, afterRepo string, afterNumber, slice int, marked []string) (time.Duration, int64) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var plan []byte
	if err := tx.QueryRow(ctx, `explain (analyze, buffers, format json) `+markOpenHeadsSlice, afterRepo, afterNumber, slice, marked).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	var parsed []struct {
		Plan struct {
			Hit  int64 `json:"Shared Hit Blocks"`
			Read int64 `json:"Shared Read Blocks"`
		} `json:"Plan"`
		Planning struct {
			Hit  int64 `json:"Shared Hit Blocks"`
			Read int64 `json:"Shared Read Blocks"`
		} `json:"Planning"`
		PlanningTime  float64 `json:"Planning Time"`
		ExecutionTime float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(plan, &parsed); err != nil || len(parsed) != 1 {
		t.Fatalf("read the slice's plan: %v", err)
	}
	p := parsed[0]
	pages := p.Plan.Hit + p.Plan.Read + p.Planning.Hit + p.Planning.Read
	spent := time.Duration((p.ExecutionTime + p.PlanningTime) * float64(time.Millisecond))
	return spent + time.Duration(pages)*coldPageCharge, pages
}

// Each statement of markOpenHeadsOwed, over 400 open heads and 100 closed ones, each open head
// attributed to an issue and named by one link of another issue beside three links that name
// nothing, costs at most openHeadsSliceBound even where every page it touches is a cold read; and
// the walk takes more than one slice, so the bound is the slice's, not the census's.
func TestEachSliceOfTheOpenHeadsMarkStaysWithinItsBound(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	openHeadsIssues(t, ctx, pool, 400)
	openHeadsExec(t, ctx, pool,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key)
		select 'acme/r' || (g % 7), g, 'sha' || g, case when g % 5 = 0 then 'closed' else 'open' end,
		  case when g % 5 = 0 then null else 'SLCE-' || (1 + (g * 4 / 5) % 400) end
		from generate_series(1, 500) g`,
		`insert into issue_external_links (issue_key, url, kind)
		select 'SLCE-' || (1 + (g * 3) % 400), 'https://github.com/ACME/R' || (g % 7) || '/pull/' || g, 'url'
		from generate_series(1, 500) g`,
		`insert into issue_external_links (issue_key, url, kind)
		select 'SLCE-' || (1 + g % 400), 'https://example.com/nothing/' || g, 'url'
		from generate_series(1, 1500) g`,
		`delete from check_states_owed`,
		`analyze pull_request_heads, issue_external_links`)
	afterRepo, afterNumber := "", 0
	marked := []string{}
	slices := 0
	for {
		cost, pages := openHeadsSliceCost(t, ctx, pool, afterRepo, afterNumber, openHeadsSlice, marked)
		var lastRepo string
		var lastNumber int
		var issues []string
		err := pool.QueryRow(ctx, markOpenHeadsSlice, afterRepo, afterNumber, openHeadsSlice, marked).Scan(&lastRepo, &lastNumber, &issues)
		if errors.Is(err, pgx.ErrNoRows) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		slices++
		t.Logf("slice %d past %s#%d: %d pages, charged %v, %d issues marked", slices, afterRepo, afterNumber, pages, cost, len(issues))
		if cost > openHeadsSliceBound {
			t.Errorf("the slice past %s#%d costs %v (%d pages), want at most %v", afterRepo, afterNumber, cost, pages, openHeadsSliceBound)
		}
		marked = append(marked, issues...)
		afterRepo, afterNumber = lastRepo, lastNumber
	}
	if slices < 2 {
		t.Errorf("the walk took %d slices of %d open heads, want more than one over 400", slices, openHeadsSlice)
	}
	if len(marked) == 0 {
		t.Error("the walk marked no issue")
	}
}

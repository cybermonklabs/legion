package mergebotstore

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/lockwaittest"
)

func TestStagingHoldReadsOnlyThreeRowsOfTheExactUnit(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	for _, statement := range []string{
		`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at) select 'acme/widgets',gen_random_uuid(),gen_random_uuid(),'base-'||n,jsonb_build_array(jsonb_build_object('number',n,'head','other-'||n)),'[]','unknown',now() from generate_series(100,1099) n`,
		`insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at) select 'acme/widgets',gen_random_uuid(),gen_random_uuid(),'base-'||n,'[{"number":1,"head":"head-1"}]','[]','unknown',now()+n*interval '1 second' from generate_series(1,5) n`,
		// Without statistics the planner guesses the row count from the table's pages and its rows'
		// width, so a column added to merge_bot_stagings can change the plan. With them, the plan
		// follows the 1,005 rows above, of which the unit index names 5.
		`analyze merge_bot_stagings`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	s := New(pool)
	h, err := s.StagingHold(t.Context(), "acme/widgets", []mergebot.Member{{Number: 1, Head: "head-1"}})
	if err != nil || h.Count != 3 || h.BaseSHA != "base-5" {
		t.Fatalf("bounded history = %+v %v", h, err)
	}
	h, err = s.StagingHold(t.Context(), "acme/widgets", []mergebot.Member{{Number: 1, Head: "changed-head"}})
	if err != nil || h.Count != 0 {
		t.Fatalf("changed head inherited a hold = %+v %v", h, err)
	}
	explain := func(q stagingQuerier) string {
		rows, err := q.Query(t.Context(), "explain "+stagingHoldQuery, "acme/widgets", []int{1}, []string{"head-1"})
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(lines) == 0 {
			t.Fatalf("no query plan: %v", err)
		}
		return strings.Join(lines, "\n")
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `drop index merge_bot_stagings_unknown_unit`); err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatal(err)
	}
	without := explain(tx)
	if strings.Contains(without, "merge_bot_stagings_unknown_unit") {
		_ = tx.Rollback(t.Context())
		t.Fatalf("missing-index control still saw the index: %s", without)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	plan := explain(pool)
	if !strings.Contains(plan, "merge_bot_stagings_unknown_unit") {
		t.Fatalf("history lookup did not use its unit index: %s", plan)
	}
	t.Logf("actual bounded lookup plan:\n%s", plan)
}

// An unknown ending holds its unit only until a run that held all the unit's heads passes after
// it. A pass before the ending, a discarded pass and a pass of another head keep the hold; a later
// pass of a group with those heads ends it; and an unknown ending after that pass holds the unit
// again, counted from one.
func TestStagingHoldCountsOnlyUnknownEndingsAfterTheLastPass(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := New(pool)
	unit := []mergebot.Member{{Number: 1, Head: "head-1"}}
	ended := 0
	end := func(verdict, members string, discarded bool) {
		t.Helper()
		ended++
		if _, err := pool.Exec(t.Context(), `insert into merge_bot_stagings(repo,id,group_id,base_sha,members,commits,verdict,ended_at,discarded_at)
			values('acme/widgets',gen_random_uuid(),gen_random_uuid(),'base',$1::jsonb,'[]',$2::text,now()+$3::int*interval '1 second',case when $4::boolean then now() end)`,
			members, verdict, ended, discarded); err != nil {
			t.Fatal(err)
		}
	}
	want := func(after string, count int) {
		t.Helper()
		whole, err := s.StagingHold(t.Context(), "acme/widgets", unit)
		if err != nil {
			t.Fatal(err)
		}
		alone, err := s.StagingUnitHold(t.Context(), "acme/widgets", unit)
		if err != nil || whole.Count != count || alone.Count != count {
			t.Fatalf("after %s: hold %+v and unit hold %+v, %v; want %d", after, whole, alone, err, count)
		}
	}
	end("passed", `[{"number":1,"head":"head-1"}]`, false)
	end("unknown", `[{"number":1,"head":"head-1"}]`, false)
	want("a pass before the unknown ending", 1)
	end("passed", `[{"number":1,"head":"head-1"},{"number":2,"head":"head-2","lower":1}]`, true)
	want("a discarded pass", 1)
	end("passed", `[{"number":1,"head":"other-head"}]`, false)
	want("a pass of another head", 1)
	end("passed", `[{"number":3,"head":"head-3"},{"number":1,"head":"head-1"},{"number":2,"head":"head-2","lower":1}]`, false)
	want("a later pass of a group with the unit's head", 0)
	end("unknown", `[{"number":1,"head":"head-1"}]`, false)
	want("an unknown ending after that pass", 1)
}

func TestStartStagingCannotRaceANewUnitHold(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := New(pool)
	first := mergebot.Staging{Repo: "acme/widgets", ID: uuid.Must(uuid.NewV7()), Group: uuid.Must(uuid.NewV7()), BaseSHA: "base", Members: []mergebot.Member{{Number: 1, Head: "head-1"}}}
	if ok, err := s.StartStaging(t.Context(), first, nil); err != nil || !ok {
		t.Fatal(ok, err)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	if _, err := tx.Exec(t.Context(), `update merge_bot_stagings set verdict='unknown',unknown_reason='unexplained',hold_count=1,ended_at=now() where repo=$1 and id=$2`, first.Repo, first.ID); err != nil {
		t.Fatal(err)
	}
	next := first
	next.ID = uuid.Must(uuid.NewV7())
	next.Members = append([]mergebot.Member{{Number: 1, Head: "head-1"}}, mergebot.Member{Number: 2, Head: "head-2"})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	type answer struct {
		ok  bool
		err error
	}
	done := make(chan answer, 1)
	go func() { ok, err := s.StartStaging(ctx, next, nil); done <- answer{ok, err} }()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where datname=current_database() and pid<>pg_backend_pid() and state='active' and `+lockwaittest.Waiting+` and query like '%merge_bot_stagings%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the competing start never reached its database lock")
		case <-tick.C:
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.ok {
			t.Fatalf("a start crossed the newly committed unit hold: %v %v", got.ok, got.err)
		}
	case <-ctx.Done():
		t.Fatal("competing start did not finish")
	}
}

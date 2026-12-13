package store_test

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type pmExecer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

func pmExec(t testing.TB, q pmExecer, sql string, args ...any) pgconn.CommandTag {
	t.Helper()
	tag, err := q.Exec(t.Context(), sql, args...)
	if err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return tag
}

func pmSeed(t *testing.T, db *store.Store) {
	t.Helper()
	pmExec(t, db.Pool, `insert into projects(key,name,default_assignee) values ('ACME','ACME','owner@example.com'),('BETA','BETA','owner@example.com'),('GAMMA','GAMMA','owner@example.com')`)
	pmExec(t, db.Pool, `insert into issues(key,project_key,number,title,parent_key,created_by,rank,status) values
		('ACME-1','ACME',1,'Root',null,'{"kind":"user","id":"reader"}','a0','todo'),
		('BETA-1','BETA',1,'Middle','ACME-1','{"kind":"user","id":"reader"}','a0','todo'),
		('GAMMA-1','GAMMA',1,'Leaf','BETA-1','{"kind":"user","id":"reader"}','a0','in_progress'),
		('GAMMA-2','GAMMA',2,'Other',null,'{"kind":"user","id":"reader"}','a0','todo')`)
	pmAdvance(t, db, "ACME-1", true)
	pmExec(t, db.Pool, `update issues set created_at='2000-01-01T00:00:00Z'; update priority_members set created_at='2000-01-01T00:00:00Z'`)
}

// This package owns a separate template ladder; storetest.Open requires a different TestMain.
func pmOpen(t *testing.T) *store.Store {
	t.Helper()
	db := store.OpenMigratedForTest(t)
	storetest.CopiesActing(t, db)
	pmSeed(t, db)
	pmExec(t, db.Pool, `update priority_member_projects_fill set migration_xid = '0'::xid8`)
	pmDrain(t, db)
	return db
}

func pmAdvance(t *testing.T, db *store.Store, key string, asserted bool) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "reader"}
		if asserted {
			return prioritystore.Advance(t.Context(), tx, key, "chain", by, time.Now())
		}
		return prioritystore.Retract(t.Context(), tx, key, "chain", by, time.Now())
	})
	if err != nil {
		t.Fatal(err)
	}
}

func pmPending(t *testing.T, db *store.Store) int {
	t.Helper()
	var n int
	if err := db.Pool.QueryRow(t.Context(), `select count(*) from priority_member_projects_owed`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func pmDrain(t *testing.T, db *store.Store) int64 {
	t.Helper()
	var total int64
	for pmPending(t, db) > 0 {
		n, err := db.DrainPriorityMemberProjects(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		total += n
	}
	return total
}

func pmCopy(t *testing.T, db *store.Store, key string) []string {
	t.Helper()
	return pmCopyPair(t, db, "chain", key)
}

func pmCopyPair(t *testing.T, db *store.Store, priority, key string) []string {
	t.Helper()
	var projects []string
	if err := db.Pool.QueryRow(t.Context(), `select rule_projects from priority_members where priority_id = $1 and issue_key = $2`, priority, key).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	return projects
}

func pmWant(t *testing.T, db *store.Store, key string, want ...string) {
	t.Helper()
	if got := pmCopy(t, db, key); !slices.Equal(got, want) {
		t.Fatalf("%s copy=%v, want %v", key, got, want)
	}
}

func pmCorrupt(t *testing.T, db *store.Store, key string, projects []string) {
	t.Helper()
	err := pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `alter table priority_members disable trigger priority_members_copy`); err != nil {
			return err
		}
		if _, err := tx.Exec(t.Context(), `update priority_members set rule_projects = $2 where issue_key = $1`, key, projects); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), `alter table priority_members enable trigger priority_members_copy`)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func pmEqual(t *testing.T, db *store.Store) {
	t.Helper()
	report, err := graphcensus.CensusPriorityMembers(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Equal() {
		t.Fatalf("priority census: %+v", report)
	}
}

func pmBatch(t *testing.T, db *store.Store, drain bool) (int, int64, int, error) {
	t.Helper()
	return store.PriorityMemberProjectsBatchForTest(t.Context(), db, drain, &store.PriorityMemberProjectsAttemptForTest{})
}

func pmBegin(t *testing.T, db *store.Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func TestEachPriorityMemberHoldsTheProjectsOfItsChain(t *testing.T) {
	// Not parallel: its subtests swap the process-wide default logger with logtest.SetDefault to read the fill and refusal records.
	priorityMemberWriterInventory(t)
	t.Run("each_source_write_keeps_its_chain", func(t *testing.T) {
		db := pmOpen(t)
		pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
		pmExec(t, db.Pool, `insert into issues(key,project_key,number,title,parent_key,created_by,rank)
			values ('GAMMA-3','GAMMA',3,'New child','GAMMA-1','{"kind":"user","id":"reader"}','a0')`)
		pmEqual(t, db)
		pmExec(t, db.Pool, `update issues set parent_key = 'ACME-1' where key = 'GAMMA-1'`)
		pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
		pmEqual(t, db)
		pmAdvance(t, db, "GAMMA-1", true)
		pmWant(t, db, "GAMMA-1", "GAMMA")
		pmAdvance(t, db, "GAMMA-1", false)
		pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
		pmDrain(t, db)
		pmExec(t, db.Pool, `update issues set project_key = 'BETA', number = 9 where key = 'ACME-1'`)
		pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
		if pmPending(t, db) == 0 {
			t.Fatal("a project move was not owed")
		}
		pmDrain(t, db)
		pmWant(t, db, "GAMMA-1", "BETA", "GAMMA")
		pmEqual(t, db)
	})
	t.Run("an_unasserted_pair_survives_the_copy_paths", func(t *testing.T) {
		db := pmOpen(t)
		pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-2',true,false)`)
		pmWant(t, db, "GAMMA-2")
		if _, err := db.FillPriorityMemberProjects(t.Context()); err != nil {
			t.Fatal(err)
		}
		pmWant(t, db, "GAMMA-2")
		pmExec(t, db.Pool, `update issues set project_key='BETA',number=11 where key='GAMMA-2'`)
		pmDrain(t, db)
		pmWant(t, db, "GAMMA-2")
	})
	t.Run("a_row_that_states_its_priority_holds_its_own_project", func(t *testing.T) {
		db := pmOpen(t)
		pmAdvance(t, db, "GAMMA-1", true)
		pmWant(t, db, "GAMMA-1", "GAMMA")
		var own, inherited bool
		if err := db.Pool.QueryRow(t.Context(), `select own,inherited from priority_members where issue_key='GAMMA-1'`).Scan(&own, &inherited); err != nil {
			t.Fatal(err)
		}
		if !own || !inherited {
			t.Fatal("the base's own/inherited flags changed")
		}
	})
	t.Run("a_direct_write_does_no_upkeep", pmDirectWrites)
	t.Run("a_fast_path_write_keeps_the_copy_of_its_chain", func(t *testing.T) { pmOrdinaryCopy(t, true) })
	t.Run("an_owner_write_keeps_the_copy_of_its_chain", func(t *testing.T) { pmOrdinaryCopy(t, false) })
	t.Run("a_hand_write_never_climbs", pmSignalReset)
	t.Run("only_a_real_insert_owes", func(t *testing.T) {
		db := pmOpen(t)
		for _, suffix := range []string{"do nothing", "do update set own=excluded.own"} {
			pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','ACME-1',true,false) on conflict(priority_id,issue_key) `+suffix)
			if pmPending(t, db) != 0 {
				t.Fatal("a skipped insert or unchanged conflict update owed a key")
			}
		}
		pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-2',true,false)`)
		if pmPending(t, db) != 1 {
			t.Fatal("a real insert did not owe exactly once")
		}
	})
	t.Run("a_hand_issue_change_is_drained", pmIssueChanges)
	t.Run("an_advances_fact_changed_in_place", pmTupleChanges)
	t.Run("a_truncate_of_issues_is_drained", pmTruncateIssues)
	t.Run("a_project_change_with_the_copies_off", func(t *testing.T) {
		db := store.OpenMigratedForTest(t)
		pmSeed(t, db)
		pmDrain(t, db)
		pmExec(t, db.Pool, `update issues set project_key='ACME',number=9 where key='BETA-1'`)
		pmDrain(t, db)
		pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
	})
	t.Run("a_stale_hand_copy_is_rewritten_at_start", pmStaleStart)
	t.Run("an_earlier_fill_batch_is_upkeep", pmEarlierFill)
	t.Run("the_start_pass_reaches_a_member_without_its_issue", func(t *testing.T) {
		db := pmOpen(t)
		pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','MISSING-1',true,false)`)
		pmCorrupt(t, db, "MISSING-1", []string{"ACME"})
		n, err := db.FillPriorityMemberProjects(t.Context())
		if err != nil || n != 1 {
			t.Fatalf("orphan rewritten=%d err=%v", n, err)
		}
		pmWant(t, db, "MISSING-1")
	})
	t.Run("the_copy_within_the_32_links", pmDepth)
	t.Run("a_long_key_is_owed_as_every_key", pmLongKeys)
	t.Run("composite_member_keys_stay_distinct", pmCompositeKeys)
	t.Run("a_long_cursor_key_is_saved", pmLongCursor)
	t.Run("an_out_of_line_key_kept_or_changed", pmToastUpdates)
	t.Run("a_source_trigger_reads_no_stored_value", pmSourceToast)
	t.Run("a_wider_row_keeps_its_delete", pmWiderDelete)
	t.Run("across_the_migrations", pmMigrationBoundaries)
	t.Run("every_chain_write_is_recomputed_or_owed", pmTriggerCoverage)
	t.Run("a_copy_with_no_column_list", pmCopyWithoutColumns)
	t.Run("a_member_row_a_reader_sees_is_not_written_by_it", pmReadOnlyPolicy)
	t.Run("a_hidden_ancestor_stays_hidden", pmHiddenAncestor)
	t.Run("every_refused_try_names_its_table", pmRefusalLogs)
	pmConcurrencyTests(t)
}

func pmOrdinaryCopy(t *testing.T, request bool) {
	db := pmOpen(t)
	q := db
	ctx := t.Context()
	if request {
		q = storetest.Request(t, db)
		ctx = store.WithViewer(ctx, model.Viewer{Open: true})
	}
	if _, err := q.Pool.Exec(ctx, `delete from priority_members where issue_key='GAMMA-1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Pool.Exec(ctx, `insert into priority_members(priority_id,issue_key,own,inherited,rule_projects)
		values ('chain','GAMMA-1',false,true,array['FORGED'])`); err != nil {
		t.Fatal(err)
	}
	pmWant(t, db, "GAMMA-1")
	pmDrain(t, db)
	pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
	for _, sql := range []string{
		`update priority_members set rule_projects=array['FORGED'] where issue_key='GAMMA-1'`,
		`update priority_members set own=true where issue_key='GAMMA-1'`,
		`update priority_members set inherited=true where issue_key='GAMMA-1'`,
	} {
		if _, err := q.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
		pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
		if pmPending(t, db) != 0 {
			t.Fatal("unchanged keys owed debt")
		}
	}
}

func pmDirectWrites(t *testing.T) {
	for _, role := range []string{"owner", "request"} {
		for _, level := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead, pgx.Serializable} {
			t.Run(role+"/"+string(level), func(t *testing.T) {
				db := pmOpen(t)
				base := store.OpenBeforePriorityMemberProjectsForTest(t)
				pmSeed(t, base)
				baseTx, err := base.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer baseTx.Rollback(context.Background())
				if role == "request" {
					pmExec(t, baseTx, `set local role dispatch_app; select set_config('dispatch.viewer_open','true',true); select set_config('dispatch.viewer_private','false',true)`)
				}
				tx, err := db.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: level})
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(context.Background())
				if role == "request" {
					pmExec(t, tx, `set local role dispatch_app; select set_config('dispatch.viewer_open','true',true); select set_config('dispatch.viewer_private','false',true)`)
				}
				for _, statement := range []string{
					`insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','OTHER-1',true,false)`,
					`update priority_members set own=true where issue_key='GAMMA-1'`,
					`update priority_members set issue_key='OTHER-2' where issue_key='GAMMA-1'`,
					`delete from priority_members where issue_key='OTHER-1'`,
				} {
					headTag := pmExec(t, tx, statement)
					baseTag := pmExec(t, baseTx, statement)
					if headTag.String() != baseTag.String() {
						t.Fatalf("head/base outcomes differ: %s / %s", headTag, baseTag)
					}
				}
				var locks int
				if err := tx.QueryRow(t.Context(), `select count(*) from pg_locks where pid=pg_backend_pid() and relation in ('issues'::regclass,'priority_tuples'::regclass)`).Scan(&locks); err != nil {
					t.Fatal(err)
				}
				if locks != 0 {
					t.Fatal("ordinary member writes read a chain")
				}
				truncate := pmBegin(t, db)
				pmExec(t, truncate, `set local lock_timeout='100ms'; truncate priority_tuples`)
				if err := truncate.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := tx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := baseTx.Commit(t.Context()); err != nil {
					t.Fatal(err)
				}
				var headRows, baseRows string
				const rowsQuery = `select jsonb_agg(to_jsonb(m)-'rule_projects' order by priority_id,issue_key)::text from priority_members m`
				if err := db.Pool.QueryRow(t.Context(), rowsQuery).Scan(&headRows); err != nil {
					t.Fatal(err)
				}
				if err := base.Pool.QueryRow(t.Context(), rowsQuery).Scan(&baseRows); err != nil {
					t.Fatal(err)
				}
				if headRows != baseRows {
					t.Fatalf("ordinary writes changed base columns:\nhead=%s\nbase=%s", headRows, baseRows)
				}
				pmWant(t, db, "OTHER-2")
				pmDrain(t, db)
			})
		}
	}
}

func pmSignalReset(t *testing.T) {
	db := pmOpen(t)
	tx := pmBegin(t, db)
	pmExec(t, tx, `set constraints all immediate; update issues set parent_key='ACME-1' where key='GAMMA-1'`)
	var signal string
	if err := tx.QueryRow(t.Context(), `select coalesce(current_setting('dispatch.priority_member_upkeep',true),'')`).Scan(&signal); err != nil {
		t.Fatal(err)
	}
	if signal == "on" {
		t.Fatal("recompute leaked its upkeep signal")
	}
	pmExec(t, tx, `delete from priority_members where issue_key='GAMMA-1'; insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-1',false,true)`)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	pmWant(t, db, "GAMMA-1")
	one := storetest.SingleConnection(t, db)
	pmDrain(t, one)
	pmExec(t, one.Pool, `delete from priority_members where issue_key='GAMMA-1'; insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','GAMMA-1',false,true)`)
	pmWant(t, db, "GAMMA-1")
}

func pmIssueChanges(t *testing.T) {
	for _, change := range []struct{ name, sql string }{
		{"project", `update issues set project_key='ACME',number=10 where key='BETA-1'`},
		{"key", `update issues set key='RENAMED-1' where key='GAMMA-1'`},
		{"delete", `delete from issues where key='GAMMA-1'`},
	} {
		t.Run(change.name, func(t *testing.T) {
			db := pmOpen(t)
			if change.name == "key" {
				pmExec(t, db.Pool, `delete from issue_resolved where issue_key='GAMMA-1'`)
			}
			pmExec(t, db.Pool, change.sql)
			if pmPending(t, db) == 0 {
				t.Fatal("source change was not owed")
			}
			pmDrain(t, db)
			if change.name == "project" {
				pmWant(t, db, "GAMMA-1", "ACME", "GAMMA")
			}
			if change.name == "key" {
				pmWant(t, db, "GAMMA-1")
			}
			if change.name == "delete" {
				var n int
				if err := db.Pool.QueryRow(t.Context(), `select count(*) from priority_members where issue_key='GAMMA-1'`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != 0 {
					t.Fatal("the current base's issue-delete member cleanup was lost")
				}
			}
			pmExec(t, db.Pool, `update issues set project_key=project_key,key=key where key='ACME-1'; update issues set updated_at=now() where key='ACME-1'`)
			if pmPending(t, db) != 0 {
				t.Fatal("unchanged source keys or an event-style update owed debt")
			}
		})
	}
	t.Run("the_base_refuses_a_referenced_issue_key", func(t *testing.T) {
		head := pmOpen(t)
		base := store.OpenBeforePriorityMemberProjectsForTest(t)
		pmSeed(t, base)
		for _, db := range []*store.Store{base, head} {
			_, err := db.Pool.Exec(t.Context(), `update issues set key='RENAMED-1' where key='GAMMA-1'`)
			if !isPGCode(err, "23503") {
				t.Fatalf("the base issue_resolved foreign key changed its refusal: %v", err)
			}
		}
	})
	t.Run("the_sources_isolation_levels", pmSourceIsolationCases)
}

func pmTupleChanges(t *testing.T) {
	for _, sql := range []string{`update priority_tuples set asserted=false where kind='advances'`, `delete from priority_tuples where kind='advances'`, `truncate priority_tuples`} {
		t.Run(sql, func(t *testing.T) {
			db := pmOpen(t)
			pmExec(t, db.Pool, sql)
			pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
			if pmPending(t, db) == 0 {
				t.Fatal("changed assertion was not owed")
			}
			pmDrain(t, db)
			pmWant(t, db, "GAMMA-1")
		})
	}
}

func pmTruncateIssues(t *testing.T) {
	db := pmOpen(t)
	pmExec(t, db.Pool, `truncate issues cascade`)
	pmWant(t, db, "GAMMA-1", "ACME", "BETA", "GAMMA")
	pmDrain(t, db)
	pmWant(t, db, "GAMMA-1")
	pmExec(t, db.Pool, `insert into issues(key,project_key,number,title,created_by,rank) values ('ACME-1','ACME',1,'Reborn','{"kind":"user","id":"reader"}','a0')`)
	pmWant(t, db, "ACME-1")
	pmDrain(t, db)
	pmWant(t, db, "ACME-1", "ACME")
}

func pmDepth(t *testing.T) {
	db := pmOpen(t)
	parent := "ACME-1"
	for i := 2; i <= 34; i++ {
		key := fmt.Sprintf("ACME-%d", i)
		pmExec(t, db.Pool, `insert into issues(key,project_key,number,title,parent_key,created_by,rank) values ($1,'ACME',$2,'Deep',$3,'{"kind":"user","id":"reader"}','a0')`, key, i, parent)
		parent = key
	}
	pmWant(t, db, "ACME-33", "ACME")
	pmExec(t, db.Pool, `insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','ACME-34',false,true)`)
	pmDrain(t, db)
	pmWant(t, db, "ACME-34")
	pmExec(t, db.Pool, `delete from priority_members where issue_key='ACME-33'; insert into priority_members(priority_id,issue_key,own,inherited) values ('chain','ACME-33',false,true)`)
	pmDrain(t, db)
	pmWant(t, db, "ACME-33", "ACME")
	if _, err := db.FillPriorityMemberProjects(t.Context()); err != nil {
		t.Fatal(err)
	}
	pmWant(t, db, "ACME-34")
}

func pmRun(t *testing.T, fn func() error) <-chan error {
	t.Helper()
	answer := make(chan error, 1)
	go func() { answer <- fn() }()
	return answer
}

func pmReceive(t *testing.T, ch <-chan error) {
	t.Helper()
	if err := testwait.Receive(t, "the priority copy operation to end", ch); err != nil {
		t.Fatal(err)
	}
}

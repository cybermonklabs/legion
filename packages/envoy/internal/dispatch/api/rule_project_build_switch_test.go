package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheCopiesActOnlyWhileNoEarlierBuildServes(t *testing.T) {
	t.Parallel()
	base := readRuleProjectBaseline(t)
	t.Run("a_full_pass_repairs_stale_copies_before_reading", func(t *testing.T) {
		database := storetest.Open(t)
		seedCopiedTriggerSources(t, database)
		copiedTriggerFixture(t, database, "comment_blocks")
		copiedProjectExec(t, database.Pool, `update projects set visibility='private'`)
		w := newRuleProjectFillWorld(t, database)
		w.register("00000000-0000-4000-8000-000000000201", 1, 0)
		if got := w.text(`select rule_project from comment_blocks limit 1`); got != "ACME" {
			t.Fatalf("initial copy=%q", got)
		}
		w.register("00000000-0000-4000-8000-000000000202", 0, 0)
		if state := w.state(); state.Writing || state.Reading {
			t.Fatalf("earlier process did not turn copies off: %+v", state)
		}
		copiedProjectExec(t, database.Pool, `update comments set issue_key='BETA-1' where id=$1::uuid`, copiedFixtureComment)
		copiedProjectExec(t, database.Pool, `insert into comment_blocks(comment_id,block_id,position,type,text_sha256,excerpt,node_id,changed_revision,changed_at) values ($1::uuid,'second',1,'paragraph','hash','A second block','comment/'||$1||'#second',1,now())`, copiedFixtureComment)
		copiedProjectExec(t, database.Pool, `update comment_blocks set excerpt=excerpt||' changed' where block_id='second'`)
		copiedProjectExec(t, database.Pool, `delete from comment_blocks where block_id='second'`)
		if got := w.text(`select rule_project from comment_blocks limit 1`); got != "ACME" {
			t.Fatalf("the surviving copy did not stay stale: %q", got)
		}
		statement := `select block_id,excerpt from comment_blocks`
		ruleProjectParityRead(t, database, base, statement, ruleProjectMixedViewers())
		t.Run("reading_early_would_change_an_answer", func(t *testing.T) {
			tx, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			copiedProjectExec(t, tx, `update rule_project_reading set reading=true`)
			copiedProjectExec(t, tx, `select set_config('role','dispatch_app',true),set_config('dispatch.viewer_open','false',true),set_config('dispatch.viewer_private','true',true),set_config('dispatch.viewer_sees','ACME',true),set_config('dispatch.viewer_person','owner@example.com',true)`)
			var wronglyVisible int
			if err := tx.QueryRow(t.Context(), `select count(*) from comment_blocks where not public.dispatch_comment_visible(comment_id)`).Scan(&wronglyVisible); err != nil {
				t.Fatal(err)
			}
			if wronglyVisible == 0 {
				t.Fatal("the early-reading/empty-only-fill negative control did not expose the stale project")
			}
		})
		copiedProjectExec(t, database.Pool, `delete from server_processes where instance='00000000-0000-4000-8000-000000000202'`)
		w.age()
		fill := w.fill(1)
		batches := 0
		fill.Step = func(ctx context.Context, step store.RuleProjectFillStep, table string) error {
			if step == store.RuleProjectFillBatched {
				batches++
				if w.state().Reading {
					return fmt.Errorf("reading turned on during batch %d of %s", batches, table)
				}
			}
			return nil
		}
		w.run(fill)
		w.requireActing("the completed full pass")
		if batches == 0 {
			t.Fatal("the full pass made no batch")
		}
		if got := w.text(`select rule_project from comment_blocks limit 1`); got != "BETA" {
			t.Fatalf("full pass kept stale copy %q", got)
		}
		ruleProjectParityRead(t, database, base, statement, ruleProjectMixedViewers())
		generation := w.state().Generation
		w.register("00000000-0000-4000-8000-000000000203", 1, 0)
		copiedProjectExec(t, database.Pool, `delete from server_processes where instance='00000000-0000-4000-8000-000000000201'`)
		w.requireActing("a roll between two copied-project builds")
		if w.state().Generation != generation {
			t.Fatal("a same-feature roll started another full pass")
		}
	})
	t.Run("each_earlier_refs_statement_keeps_the_bases_locks", func(t *testing.T) {
		if len(ruleProjectEarlierRefsStatements) != 10 {
			t.Fatal("the historical fixture does not hold all ten statements")
		}
		for index, statement := range ruleProjectEarlierRefsStatements {
			for _, earlierFirst := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s_%v", statement.source, earlierFirst), func(t *testing.T) {
					database := storetest.Open(t)
					seedCopiedTriggerSources(t, database)
					w := newRuleProjectFillWorld(t, database)
					w.register("00000000-0000-4000-8000-000000000204", 0, 0)
					copiedProjectExec(t, database.Pool, `insert into document_blocks(artifact_id,block_id,type,text_sha256,excerpt,changed_version,node_id,changed_at) values ($1::uuid,'b','paragraph','hash','Block',1,'ACME-1/fixture#b',now()),($1::uuid,'c','paragraph','hash','Block',1,'ACME-1/fixture#c',now())`, copiedFixtureArtifact)
					copiedProjectExec(t, database.Pool, `insert into artifact_versions(artifact_id,number,markdown,authors) values ($1::uuid,2,'A second version','[]')`, copiedFixtureArtifact)
					from := copiedFixtureArtifact
					if index == 6 {
						from = "00000000-0000-4000-8000-000000000299"
					}
					copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id,excerpt_version,created_at) values ('artifact',$1,'block','ACME-1/fixture#b',1,'2026-01-01T00:00:00Z'),('artifact',$1,'block','ACME-1/fixture#c',1,'2026-01-01T00:00:00Z')`, from)
					earlier, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer earlier.Rollback(t.Context())
					deletion, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer deletion.Rollback(t.Context())
					var args []any
					switch index {
					case 0:
						args = []any{from, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), int64(9)}
					case 1, 4:
						args = []any{from}
					case 2, 3:
						args = []any{from, 2, []string{"block", "block"}, []string{"ACME-1/fixture#b", "ACME-1/fixture#c"}, []string{"b", "c"}, []string{"first", "second"}}
					case 7:
						args = []any{"artifact", from}
					case 8:
						args = []any{"artifact", from, []string{}, []string{}, []string{"block"}}
					case 9:
						args = []any{"artifact", from, int64(9)}
					}
					oldWrite := func() error {
						tag, err := earlier.Exec(t.Context(), statement.sql, args...)
						if err == nil && tag.RowsAffected() == 0 {
							return fmt.Errorf("%s changed no row", statement.source)
						}
						return err
					}
					blockDelete := func() error {
						tag, err := deletion.Exec(t.Context(), `delete from document_blocks where artifact_id=$1::uuid`, copiedFixtureArtifact)
						if err == nil && tag.RowsAffected() == 0 {
							return fmt.Errorf("block delete removed no row")
						}
						return err
					}
					first, second := oldWrite, blockDelete
					if !earlierFirst {
						first, second = second, first
					}
					if err := first(); err != nil {
						t.Fatal(err)
					}
					finished := make(chan error, 1)
					go func() { finished <- second() }()
					if err := testwait.Receive(t, "the other build's write while the first transaction is still open", finished); err != nil {
						t.Fatalf("%s: %v", statement.source, err)
					}
					if err := earlier.Commit(t.Context()); err != nil {
						t.Fatal(err)
					}
					if err := deletion.Commit(t.Context()); err != nil {
						t.Fatal(err)
					}
					if state := w.state(); state.Writing || state.Reading {
						t.Fatal("an earlier build wrote with the copies acting")
					}
				})
			}
		}
	})
	t.Run("leaving_the_cascades_on_exposes_the_earlier_writers_cycle", testRuleProjectActingDeadlockControl)
	t.Run("the_last_graceful_deregistration_turns_both_switches_off", func(t *testing.T) {
		for _, stalePeer := range []bool{false, true} {
			t.Run(fmt.Sprint(stalePeer), func(t *testing.T) {
				database := storetest.Open(t)
				w := newRuleProjectFillWorld(t, database)
				first, second := "00000000-0000-4000-8000-000000000205", "00000000-0000-4000-8000-000000000206"
				w.register(first, 1, 0)
				ago := time.Duration(0)
				if stalePeer {
					ago = processes.LiveWindow + time.Second
				}
				w.register(second, 1, ago)
				generation := w.state().Generation
				if stalePeer {
					copiedProjectExec(t, database.Pool, `delete from server_processes where instance=$1::uuid`, first)
				} else {
					one, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer one.Rollback(t.Context())
					two, err := database.Pool.Begin(t.Context())
					if err != nil {
						t.Fatal(err)
					}
					defer two.Rollback(t.Context())
					copiedProjectExec(t, one, `delete from server_processes where instance=$1::uuid`, first)
					finished := make(chan error, 1)
					go func() {
						_, err := two.Exec(t.Context(), `delete from server_processes where instance=$1::uuid`, second)
						if err == nil {
							err = two.Commit(t.Context())
						}
						finished <- err
					}()
					if err := one.Commit(t.Context()); err != nil {
						t.Fatal(err)
					}
					if err := testwait.Receive(t, "both current builds to deregister", finished); err != nil {
						t.Fatal(err)
					}
				}
				if state := w.state(); state.Writing || state.Reading || state.Generation != generation+1 {
					t.Fatalf("last deregistration: %+v, generation before=%d", state, generation)
				}
			})
		}
	})
}

func testRuleProjectActingDeadlockControl(t *testing.T) {
	database := storetest.Open(t)
	seedCopiedTriggerSources(t, database)
	copiedProjectExec(t, database.Pool, `insert into document_blocks(artifact_id,block_id,type,text_sha256,excerpt,changed_version,node_id,changed_at) values ($1::uuid,'b','paragraph','hash','Block',1,'ACME-1/fixture#b',now()),($1::uuid,'c','paragraph','hash','Block',1,'ACME-1/fixture#c',now())`, copiedFixtureArtifact)
	copiedProjectExec(t, database.Pool, `insert into refs(from_kind,from_id,to_kind,to_id) values ('artifact',$1,'block','ACME-1/fixture#b'),('artifact',$1,'block','ACME-1/fixture#c')`, copiedFixtureArtifact)
	earlier, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer earlier.Rollback(t.Context())
	deletion, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer deletion.Rollback(t.Context())
	copiedProjectExec(t, earlier, `select from refs where from_id=$1 and to_id='ACME-1/fixture#c' for update`, copiedFixtureArtifact)
	copiedProjectExec(t, deletion, `select from refs where from_id=$1 and to_id='ACME-1/fixture#b' for update`, copiedFixtureArtifact)
	oldDone := make(chan error, 1)
	go func() {
		_, err := earlier.Exec(t.Context(), ruleProjectEarlierRefsStatements[8].sql, "artifact", copiedFixtureArtifact, []string{}, []string{}, []string{"block"})
		if err == nil {
			err = earlier.Commit(t.Context())
		}
		oldDone <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, deletion, earlier.Conn().PgConn().PID(), oldDone); early {
		t.Fatalf("the earlier writer did not wait for the first link: %v", err)
	}
	deleteDone := make(chan error, 1)
	go func() {
		_, err := deletion.Exec(t.Context(), `delete from document_blocks where artifact_id=$1::uuid and block_id='c'`, copiedFixtureArtifact)
		if err == nil {
			err = deletion.Commit(t.Context())
		}
		deleteDone <- err
	}()
	first := testwait.Receive(t, "the earlier statement in the acting-path control", oldDone)
	second := testwait.Receive(t, "the block delete in the acting-path control", deleteDone)
	deadlocks := 0
	for _, err := range []error{first, second} {
		if copiedProjectSQLState(err) == "40P01" {
			deadlocks++
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if deadlocks != 1 {
		t.Fatalf("the unsafe coexistence control found %d deadlocks, want exactly one", deadlocks)
	}
}

package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

const copiedWorkflowNodeInsert = `insert into workflow_nodes(kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event)
	values ('step','copied-step','step','project','live','{}','2026-01-01','{}',0)`
const copiedWorkflowPartOf = `insert into workflow_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
	values ('step','copied-step','part_of','issue',$1,$2,'{}',0,true)`

func copiedWorkflowPair(t *testing.T, w *ruleProjectFillWorld, firstSQL, secondSQL string, firstArgs, secondArgs []any) {
	t.Helper()
	first, second := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
	defer first.Rollback(context.Background())
	defer second.Rollback(context.Background())
	copiedProjectExec(t, first, firstSQL, firstArgs...)
	pid := second.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() { done <- copiedStatementThenCommit(t.Context(), second, secondSQL, secondArgs...) }()
	if err, early := storetest.WaitForQueuedBehind(t, first, pid, done); early {
		t.Fatalf("the second workflow write did not wait: %v", err)
	}
	copiedProjectCommit(t, first)
	if err := testwait.Receive(t, "the second workflow write", done); err != nil {
		t.Fatal(err)
	}
}

func testCopiedProjectStepWrites(t *testing.T) {
	t.Parallel()
	for _, fullFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(fullFirst), func(t *testing.T) {
			t.Parallel()
			w := copiedSourceWorld(t)
			id := "00000000-0000-4000-8000-000000000121"
			identity := workflowstore.StepWrite{ID: id, Issue: "ACME-1", Task: new("default"), Kind: new(workflowstore.StepKindStep), Place: new(1), Role: new("implementer"), Generation: new(int64(1))}
			if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
				_, err := workflowstore.PutStep(t.Context(), tx, identity, copiedProjectActor, time.Now().UTC())
				return err
			}); err != nil {
				t.Fatal(err)
			}
			full := identity
			full.StartedAt = new(time.Now().UTC())
			partial := workflowstore.StepWrite{ID: id, Issue: "ACME-1", Result: new(workflowstore.ResultPassed), EndedAt: new(time.Now().UTC()), Model: new("acme/model")}
			firstWrite, secondWrite := partial, full
			if fullFirst {
				firstWrite, secondWrite = full, partial
			}
			first, second := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
			defer first.Rollback(context.Background())
			defer second.Rollback(context.Background())
			if _, err := workflowstore.PutStep(t.Context(), first, firstWrite, copiedProjectActor, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			pid := second.Conn().PgConn().PID()
			done := make(chan error, 1)
			go func() {
				defer second.Rollback(context.Background())
				_, err := workflowstore.PutStep(t.Context(), second, secondWrite, copiedProjectActor, time.Now().UTC())
				if err == nil {
					err = second.Commit(t.Context())
				}
				done <- err
			}()
			if err, early := storetest.WaitForQueuedBehind(t, first, pid, done); early {
				t.Fatalf("the second real step writer did not wait: %v", err)
			}
			copiedProjectCommit(t, first)
			if err := testwait.Receive(t, "the partial/full-identity step pair", done); err != nil {
				t.Fatal(err)
			}
			if got := w.text(`select rule_project from workflow_nodes where kind='step' and id=$1`, id); got != "ACME" {
				t.Fatalf("step copy=%q", got)
			}
			if got := w.text(`select attributes->>'model' from workflow_nodes where kind='step' and id=$1`, id); got != "acme/model" {
				t.Fatalf("the partial write was lost: %q", got)
			}
			if count := w.number(`select count(*) from workflow_tuples where from_kind='step' and from_id=$1 and from_rule_project is distinct from 'ACME'`, id); count != 0 {
				t.Fatalf("%d step facts have another project", count)
			}
		})
	}
}

func testCopiedProjectNodePartOf(t *testing.T) {
	t.Parallel()
	for _, nodeFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(nodeFirst), func(t *testing.T) {
			t.Parallel()
			w := copiedSourceWorld(t)
			w.exec(copiedWorkflowPartOf, "ACME-1", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
			left, right := copiedWorkflowNodeInsert, copiedWorkflowPartOf
			var firstArgs []any
			secondArgs := []any{"BETA-1", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}
			if !nodeFirst {
				left, right, firstArgs, secondArgs = right, left, secondArgs, firstArgs
			}
			copiedWorkflowPair(t, w, left, right, firstArgs, secondArgs)
			if got := w.text(`select rule_project from workflow_nodes where kind='step' and id='copied-step'`); got != "BETA" {
				t.Fatalf("node copy=%q, want the newest part_of's BETA", got)
			}
			if count := w.number(`select count(*) from workflow_tuples where from_kind='step' and from_id='copied-step' and from_rule_project is distinct from 'BETA'`); count != 0 {
				t.Fatalf("%d tuples did not follow their node", count)
			}
		})
	}
	t.Run("repeatable_read_node_is_refused_without_a_row", func(t *testing.T) {
		w := copiedSourceWorld(t)
		tx, err := w.database.Pool.BeginTx(t.Context(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		_, err = tx.Exec(t.Context(), copiedWorkflowNodeInsert)
		if copiedProjectSQLState(err) != "40001" {
			t.Fatalf("snapshot node insert: %v", err)
		}
		if count := w.number(`select count(*) from workflow_nodes where id='copied-step'`); count != 0 {
			t.Fatalf("%d refused nodes survived", count)
		}
	})
}

func testCopiedProjectPartOfWriters(t *testing.T) {
	t.Parallel()
	for _, newestFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(newestFirst), func(t *testing.T) {
			t.Parallel()
			w := copiedSourceWorld(t)
			w.exec(copiedWorkflowNodeInsert)
			old, newest := []any{"ACME-1", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}, []any{"BETA-1", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)}
			if newestFirst {
				old, newest = newest, old
			}
			copiedWorkflowPair(t, w, copiedWorkflowPartOf, copiedWorkflowPartOf, old, newest)
			want := "BETA"
			if newestFirst {
				want = "ACME"
			}
			if got := w.text(`select rule_project from workflow_nodes where id='copied-step'`); got != want {
				t.Fatalf("part_of race left %q, want the newest tuple's %q", got, want)
			}
			if count := w.number(`select count(*) from workflow_tuples where from_id='copied-step' and from_rule_project is distinct from $1`, want); count != 0 {
				t.Fatalf("%d part_of facts have another project", count)
			}
		})
	}
}

func testCopiedProjectHeldNewestPartOf(t *testing.T) {
	t.Parallel()
	w := copiedSourceWorld(t)
	w.exec(copiedWorkflowNodeInsert)
	w.exec(copiedWorkflowPartOf, "ACME-1", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	w.exec(copiedWorkflowPartOf, "BETA-1", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC))
	holder := copiedProjectTx(t, w.database)
	defer holder.Rollback(context.Background())
	copiedProjectExec(t, holder, `select 1 from workflow_tuples where from_kind='step' and from_id='copied-step' and kind='part_of' order by at desc,seq desc limit 1 for update`)
	w.exec(`create function require_empty_held_part_of() returns trigger language plpgsql as $$ begin
		if new.id='copied-step' and new.rule_project is not null then raise exception 'the held newest tuple was replaced by an older issue';end if;return new;end $$`)
	w.exec(`create trigger zz_require_empty_held_part_of before update of rule_project on workflow_nodes for each row execute function require_empty_held_part_of()`)
	writer := copiedProjectTx(t, w.database)
	defer writer.Rollback(context.Background())
	pid := writer.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() {
		done <- copiedStatementThenCommit(t.Context(), writer, `update workflow_nodes set rule_project=null where kind='step' and id='copied-step'`)
	}()
	var complete bool
	var result error
	testwait.Until(t, "the held-newest lookup's update to finish or reach its dependent cascade", func() (bool, bool) {
		select {
		case result = <-done:
			complete = true
			return true, true
		default:
		}
		waiting, err := storetest.QueuedBehind(t.Context(), holder, pid)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	copiedProjectCommit(t, holder)
	if !complete {
		result = testwait.Receive(t, "the copy update after its held tuple", done)
	}
	if result != nil {
		t.Fatal(result)
	}
	if got := w.text(`select rule_project from workflow_nodes where id='copied-step'`); got != "" {
		t.Fatalf("a held newest tuple left the older project %q", got)
	}
	w.exec(`drop trigger zz_require_empty_held_part_of on workflow_nodes`)
	w.run(w.fill(7))
	if got := w.text(`select rule_project from workflow_nodes where id='copied-step'`); got != "BETA" {
		t.Fatalf("the pass filled %q, want newest BETA", got)
	}
}

func testCopiedProjectHeldWorkflowNode(t *testing.T) {
	t.Parallel()
	w := copiedSourceWorld(t)
	w.exec(copiedWorkflowNodeInsert)
	w.exec(copiedWorkflowPartOf, "ACME-1", time.Now().UTC())
	holder := copiedProjectTx(t, w.database)
	defer holder.Rollback(context.Background())
	copiedProjectExec(t, holder, `select 1 from workflow_nodes where kind='step' and id='copied-step' for update`)
	done := make(chan error, 1)
	go func() {
		_, err := w.database.Pool.Exec(t.Context(), `insert into workflow_tuples(from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted) values ('step','copied-step','status','value','live',now(),'{}',0,true)`)
		done <- err
	}()
	if err := testwait.Receive(t, "the tuple to commit while its source is held unchanged", done); err != nil {
		t.Fatal(err)
	}
	if got := w.text(`select from_rule_project from workflow_tuples where from_id='copied-step' and kind='status' order by seq desc limit 1`); got != "" {
		t.Fatalf("tuple did not skip its held node: %q", got)
	}
	copiedProjectCommit(t, holder)
	w.run(w.fill(7))
	if got := w.text(`select from_rule_project from workflow_tuples where from_id='copied-step' and kind='status' order by seq desc limit 1`); got != "ACME" {
		t.Fatalf("the pass left source %q", got)
	}
}

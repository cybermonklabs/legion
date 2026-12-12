package api

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

const copiedReferenceSource = "00000000-0000-4000-8000-000000000092"

func seedCopiedReferenceWriter(t *testing.T, kind string) *ruleProjectFillWorld {
	t.Helper()
	w := seedCopiedBlockWriter(t, storetest.Open(t), copiedBlockUpsert(t))
	w.exec(`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		select 'block', 'ACME-1/notes#' || id, 'block', 'project', 'live', '{}', '2026-01-01', '{}', 0, 'ACME'
		from unnest(array['c','d']) as block(id)`)
	args := copiedBlockArguments()
	args[1], args[2], args[3], args[4], args[5], args[6] = []string{"c", "d"}, []string{"paragraph", "paragraph"}, []string{"sum", "sum"}, []string{"text", "text"}, []int32{1, 1}, []time.Time{time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	w.exec(copiedBlockUpsert(t), args...)
	fromKind := "artifact"
	if kind != "orphan sweep" && kind != "gone source" {
		w.exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			values ($1::uuid, 'ACME-1', 'ACME', 'source', 'Source', 'doc', '{}')`, copiedReferenceSource)
		w.exec(`insert into artifact_versions (artifact_id, number, markdown, authors)
			values ($1::uuid, 1, '', '[]'), ($1::uuid, 2, '', '[]')`, copiedReferenceSource)
	}
	if kind == "gone source" {
		fromKind = "comment"
	}
	w.exec(`insert into refs (from_kind, from_id, to_kind, to_id, excerpt_version, excerpt_block_id, excerpt_text)
		select $1, $2, 'block', 'ACME-1/notes#' || id, 1, 'old', 'old'
		from unnest(array['c','b','d']) as block(id)`, fromKind, copiedReferenceSource)
	return w
}

func copiedReferenceStatement(t *testing.T, kind string) probedStatement {
	t.Helper()
	w := seedCopiedReferenceWriter(t, kind)
	probe := &relationProbe{shadowsFirst: regexp.MustCompile(`(?i)(?:update\s+refs\b|delete\s+from\s+refs\b)`)}
	pool := storetest.Traced(t, w.database.Pool, probe, nil)
	ctx := t.Context()
	excerpts := map[refs.Target]model.GraphExcerpt{}
	for _, id := range []string{"b", "c", "d"} {
		excerpts[refs.Target{Kind: "block", ID: "ACME-1/notes#" + id}] = model.GraphExcerpt{BlockID: "new", Text: "new"}
	}
	var err error
	switch kind {
	case "orphan sweep":
		_, err = refs.RebuildAll(ctx, pool, text.Origins{})
	case "stale excerpts":
		_, err = refs.MarkStaleExcerpts(ctx, pool)
	case "gone source":
		w.exec(`insert into refs_grammar_owed (kind, id) values ('comment', $1::uuid) on conflict do nothing`, copiedReferenceSource)
		var listed []refs.Owed
		listed, err = refs.ListOwed(ctx, pool, refs.RefsGrammarOwed, 100)
		if err == nil {
			found := false
			for _, source := range listed {
				if source.Kind == "comment" && source.ID == copiedReferenceSource {
					found = true
					_, err = refs.ReindexOwed(ctx, pool, source, text.Origins{})
					break
				}
			}
			if !found {
				t.Fatal("the gone source was not owed a re-index")
			}
		}
	default:
		tx, beginErr := pool.Begin(ctx)
		if beginErr != nil {
			t.Fatal(beginErr)
		}
		defer tx.Rollback(context.Background())
		switch kind {
		case "replacement":
			var plan refs.Replacement
			plan, err = refs.PlanReplace(ctx, tx, "artifact", copiedReferenceSource, nil, nil)
			if err == nil {
				err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { plan.Queue(b); return nil })
			}
		case "stamp":
			err = refs.Stamp(ctx, tx, "artifact", copiedReferenceSource, 9201)
		case "record excerpts":
			_, err = refs.RecordExcerpts(ctx, tx, copiedReferenceSource, 2, excerpts)
		case "queued excerpts":
			err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				refs.QueueRecordExcerpts(b, copiedReferenceSource, 2, excerpts)
				return nil
			})
		case "clear excerpts":
			err = store.RunWrite(ctx, tx, func(b *store.WriteBatch) error { refs.ClearExcerpts(b, copiedReferenceSource); return nil })
		case "removed document":
			err = refs.ForgetDocument(ctx, tx, copiedReferenceSource)
		default:
			t.Fatalf("unhandled writer %q", kind)
		}
	}
	if err != nil {
		t.Fatalf("capture %s: %v", kind, err)
	}
	var found []probedStatement
	for _, sent := range probe.recorded() {
		if sent.err != nil {
			continue
		}
		if kind == "orphan sweep" && !strings.Contains(sent.sql, "from messages") {
			continue
		}
		found = append(found, sent)
	}
	if len(found) != 1 {
		t.Fatalf("%s sent %d refs mutations, want the one statement being raced", kind, len(found))
	}
	return found[0]
}

func testCopiedProjectOrderedReferences(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"replacement", "stamp", "record excerpts", "queued excerpts", "clear excerpts", "stale excerpts", "removed document", "orphan sweep", "gone source"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			statement := copiedReferenceStatement(t, kind)
			for _, writerFirst := range []bool{true, false} {
				t.Run(fmt.Sprint(writerFirst), func(t *testing.T) {
					t.Parallel()
					copiedReferenceOrderRace(t, kind, statement, writerFirst, false)
				})
			}
			if kind == "record excerpts" {
				t.Run("a_heap_order_lock_really_deadlocks", func(t *testing.T) {
					mutant := statement
					order := regexp.MustCompile(`(?i)order by r\.from_kind, r\.from_id, r\.to_kind, r\.to_id`)
					mutant.sql = order.ReplaceAllString(mutant.sql, "")
					if mutant.sql == statement.sql {
						t.Fatal("the control removed no ordered lock")
					}
					copiedReferenceOrderRace(t, kind, mutant, true, true)
				})
			}
		})
	}
}

func copiedReferenceOrderRace(t *testing.T, kind string, statement probedStatement, writerFirst, mutant bool) {
	t.Helper()
	w := seedCopiedReferenceWriter(t, kind)
	w.exec(`create function hold_reference_row() returns trigger language plpgsql as $$ begin
		if current_setting('application_name') = 'ordered-writer' and old.to_id = 'ACME-1/notes#c' then perform pg_advisory_xact_lock(7303, 1); end if;
		if tg_op = 'DELETE' then return old; end if; return new; end $$`)
	w.exec(`create trigger zz_hold_reference_row before update or delete on refs for each row execute function hold_reference_row()`)
	writer, deletion := copiedProjectTx(t, w.database), copiedProjectTx(t, w.database)
	defer writer.Rollback(context.Background())
	defer deletion.Rollback(context.Background())
	copiedProjectExec(t, writer, `set local application_name = 'ordered-writer'`)
	copiedProjectExec(t, writer, `set local enable_indexscan = off`)
	copiedProjectExec(t, writer, `set local enable_bitmapscan = off`)
	const drop = `delete from document_blocks where artifact_id = $1::uuid and block_id = any(array['b','c','d'])`
	written, deleted := make(chan error, 1), make(chan error, 1)
	if writerFirst {
		barrier := copiedProjectTx(t, w.database)
		defer barrier.Rollback(context.Background())
		copiedProjectExec(t, barrier, `select pg_advisory_xact_lock(7303, 1)`)
		go func() { written <- copiedStatementThenCommit(t.Context(), writer, statement.sql, statement.args...) }()
		if err, early := storetest.WaitForQueuedBehind(t, barrier, writer.Conn().PgConn().PID(), written); early {
			t.Fatalf("writer did not reach row c: %v", err)
		}
		go func() { deleted <- copiedStatementThenCommit(t.Context(), deletion, drop, copiedWriterDocument) }()
		if err, early := storetest.WaitForQueuedBehind(t, barrier, deletion.Conn().PgConn().PID(), deleted); early {
			t.Fatalf("block delete did not queue behind the writer: %v", err)
		}
		copiedProjectCommit(t, barrier)
	} else {
		copiedProjectExec(t, deletion, drop, copiedWriterDocument)
		go func() { written <- copiedStatementThenCommit(t.Context(), writer, statement.sql, statement.args...) }()
		if err, early := storetest.WaitForQueuedBehind(t, deletion, writer.Conn().PgConn().PID(), written); early {
			t.Fatalf("writer did not wait for the block cascade: %v", err)
		}
		deleted <- deletion.Commit(t.Context())
	}
	left, right := testwait.Receive(t, "the reference writer", written), testwait.Receive(t, "the block delete", deleted)
	if mutant {
		lstate, rstate := copiedProjectSQLFailure(left), copiedProjectSQLFailure(right)
		if (lstate == "40P01/") == (rstate == "40P01/") || (lstate != "" && lstate != "40P01/") || (rstate != "" && rstate != "40P01/") {
			t.Fatalf("heap-order control = %q / %q, want one deadlock victim and one completion", lstate, rstate)
		}
		return
	}
	if left != nil || right != nil {
		t.Fatalf("%s vs block delete: %v / %v", kind, left, right)
	}
	if count := w.number(`select count(*) from refs where from_id = $1 and to_kind = 'block' and to_rule_project is not null`, copiedReferenceSource); count != 0 {
		t.Fatalf("%s left %d nonempty copies of deleted blocks", kind, count)
	}
}

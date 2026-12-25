// refs_one_source_converge_test.go holds the convergence test of the one source rule (INFRA-7366
// R2) that builds and runs on both sides of its release. It reads and writes only what the release
// before has too: the edge tables, the forms queues that release drains, the texts' own tables,
// rebuild-refs (refs.RebuildAll), the block-index reconciliation, and the forms duty as
// cmd/dispatch's main starts it (Service.RunRefsFormsReconciliation). So the same file runs
// against the release before, where it fails on the edges it reads, and against this one, where
// it passes. The tests of this release's own queues - its seed, its relay and its drain, each with
// a control that takes it away - are in refs_one_source_drain_test.go.
package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const oneSourceMarkdown = "Context for the decision.\n\n" +
	":::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
	"Which way for CORE-2?\n" +
	":::\n\n" +
	"Run `CORE-3` first.\n\n" +
	"```text\ndispatch://CORE-4\n```\n"

type oneSourceTexts struct{ notes, ask, comment, plain, message string }

func citingRows(t *testing.T, database *store.Store, key string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'refs ' || from_kind || ' ' || from_id from refs where to_kind = 'issue' and to_id = $1
		union all
		select 'block_refs ' || artifact_id::text from block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'comment_block_refs ' || comment_id::text from comment_block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'ask_block_refs ' || ask_id::text from ask_block_refs where to_kind = 'issue' and to_id = $1
		union all
		select 'message_block_refs ' || message_id::text from message_block_refs where to_kind = 'issue' and to_id = $1
		order by 1
	`, key)
	if err != nil {
		t.Fatalf("read the rows citing %s: %v", key, err)
	}
	defer rows.Close()
	var citing []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatalf("scan a row citing %s: %v", key, err)
		}
		citing = append(citing, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows citing %s: %v", key, err)
	}
	return citing
}

func citingEdges(t *testing.T, database *store.Store) []string {
	t.Helper()
	var edges []string
	for _, key := range []string{"CORE-2", "CORE-3", "CORE-4"} {
		for _, row := range citingRows(t, database, key) {
			edges = append(edges, key+" "+row)
		}
	}
	slices.Sort(edges)
	return edges
}

type oneSourceEdges struct{ head, ask, code, message []string }

func edgesByRule(texts oneSourceTexts) oneSourceEdges {
	return oneSourceEdges{
		head: []string{
			"CORE-2 block_refs " + texts.notes, "CORE-2 refs artifact " + texts.notes,
			"CORE-4 block_refs " + texts.notes, "CORE-4 refs artifact " + texts.notes,
			"CORE-4 comment_block_refs " + texts.comment, "CORE-4 refs comment " + texts.comment,
			"CORE-4 comment_block_refs " + texts.plain, "CORE-4 refs comment " + texts.plain,
		},
		ask: []string{"CORE-2 ask_block_refs " + texts.ask, "CORE-2 refs ask " + texts.ask},
		code: []string{
			"CORE-3 block_refs " + texts.notes, "CORE-3 refs artifact " + texts.notes,
			"CORE-3 comment_block_refs " + texts.comment, "CORE-3 refs comment " + texts.comment,
		},
		message: []string{"CORE-3 message_block_refs " + texts.message, "CORE-3 refs message " + texts.message},
	}
}

func edgeSet(lists ...[]string) []string {
	var all []string
	for _, list := range lists {
		all = append(all, list...)
	}
	slices.Sort(all)
	return all
}

func edgeLines(edges []string) string {
	return "\n  " + strings.Join(edges, "\n  ")
}

func rebuildRefs(t *testing.T, database *store.Store, service *Service) {
	t.Helper()
	report, err := refs.RebuildAll(context.Background(), database.Pool, service.origins)
	if err != nil {
		t.Fatalf("rebuild-refs: %v", err)
	}
	if report.BlocksOwed == 0 || report.ItemsOwed == 0 {
		t.Fatalf("rebuild-refs owed %d documents and %d items a block index, want both", report.BlocksOwed, report.ItemsOwed)
	}
	for ticks := 1; ; ticks++ {
		tick := reconcileBlockIndex(t, service, "")
		if tick.Documents+tick.Items+tick.ItemBlocks+tick.OwedDocuments+tick.OwedItems+tick.OwedItemBlocks == 0 {
			return
		}
		if ticks == 16 {
			t.Fatalf("the block index still owes after %d ticks: %#v", ticks, tick)
		}
	}
}

func requireQueuesOfTheReleaseBeforeEmpty(t *testing.T, database *store.Store, when string) {
	t.Helper()
	for _, queue := range []string{
		"refs_forms_owed", "refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed",
		"refs_decisions_forms_seed_owed",
	} {
		if owed := owedRowsOf(t, database, queue); len(owed) != 0 {
			t.Fatalf("%s holds %v %s, want it empty", queue, owed, when)
		}
	}
}

func storeTextsWithEdgesOfTheRuleBefore(t *testing.T) (*store.Store, *Service, oneSourceTexts) {
	t.Helper()
	database, service := blockIndexService(t)
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	firstBlock := func(what, statement, id string) (block, node string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, statement, id).Scan(&block, &node); err != nil {
			t.Fatalf("read the %s: %v", what, err)
		}
		return block, node
	}
	exec("create the issues the texts cite", `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-3', 'CORE', 3, 'Three', '{"kind":"user","id":"alice"}', 'W'),
			('CORE-4', 'CORE', 4, 'Four', '{"kind":"user","id":"alice"}', 'X')`)
	texts := oneSourceTexts{notes: createIndexedNotes(t, database, service, oneSourceMarkdown)}
	texts.ask = settleQuestion(t, database, texts.notes, "q1", "Which way for CORE-2?")
	texts.comment = createRawComment(t, database, "Run `CORE-3` first.\n\n```\ndispatch://CORE-4\n```\n")
	texts.plain = createRawComment(t, database, "Blocked on CORE-4.")
	texts.message = createRawMessage(t, database, "Run `CORE-3` now.")
	rebuildRefs(t, database, service)
	for _, statement := range []string{
		`delete from refs_forms_owed`,
		`delete from refs_decisions_forms_seed_owed`,
		`delete from refs_decisions_forms_owed`,
		`delete from refs_store_forms_owed`,
		`delete from refs_result_forms_owed`,
	} {
		exec("settle the queues as the release before does ("+statement+")", statement)
	}

	questionPart, questionNode := firstBlock("question part of the ask", `
		select block_id, node_id from ask_blocks where ask_id = $1::uuid and position is not null order by position limit 1
	`, texts.ask)
	commentBlock, commentNode := firstBlock("first block of the comment", `
		select block_id, node_id from comment_blocks where comment_id = $1::uuid and position is not null order by position limit 1
	`, texts.comment)
	messageBlock, messageNode := firstBlock("first block of the message", `
		select block_id, node_id from message_blocks where message_id = $1::uuid and position is not null order by position limit 1
	`, texts.message)
	codeParagraph := holderOf(t, service, texts.notes, "`CORE-3`")
	exec("write the sources' edges the rule before writes", `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at) values
			('ask', $1, 'issue', 'CORE-2', $5), ('artifact', $2, 'issue', 'CORE-3', $5),
			('comment', $3, 'issue', 'CORE-3', $5), ('message', $4, 'issue', 'CORE-3', $5)
		on conflict do nothing
	`, texts.ask, texts.notes, texts.comment, texts.message, refsGrammarWritten)
	exec("write the question part's edge the rule before writes", `
		insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id)
		select $1::uuid, $2::text, $3::text, 'issue', 'CORE-2'
		where not exists (select 1 from ask_block_refs where ask_id = $1::uuid and to_kind = 'issue' and to_id = 'CORE-2')
	`, texts.ask, questionPart, questionNode)
	exec("write the paragraph's edge the rule before writes", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		select $1::uuid, $2::text, 'CORE-1/notes#' || $2::text, 'issue', 'CORE-3', 1
		where not exists (select 1 from block_refs where artifact_id = $1::uuid and to_kind = 'issue' and to_id = 'CORE-3')
	`, texts.notes, codeParagraph)
	exec("write the comment block's edge the rule before writes", `
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id)
		select $1::uuid, $2::text, $3::text, 'issue', 'CORE-3'
		where not exists (select 1 from comment_block_refs where comment_id = $1::uuid and to_kind = 'issue' and to_id = 'CORE-3')
	`, texts.comment, commentBlock, commentNode)
	exec("write the message block's edge the rule before writes", `
		insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id)
		select $1::uuid, $2::text, $3::text, 'issue', 'CORE-3'
		where not exists (select 1 from message_block_refs where message_id = $1::uuid and to_kind = 'issue' and to_id = 'CORE-3')
	`, texts.message, messageBlock, messageNode)

	requireQueuesOfTheReleaseBeforeEmpty(t, database, "after the edges of the rule before were written")
	byRule := edgesByRule(texts)
	if got, want := citingEdges(t, database), edgeSet(byRule.head, byRule.ask, byRule.code, byRule.message); !slices.Equal(got, want) {
		t.Fatalf("the stored texts are cited by%s\nwant the sixteen edges of the rule before%s", edgeLines(got), edgeLines(want))
	}
	return database, service, texts
}

func formsDutyIntervalPass(t *testing.T, database *store.Store) (time.Time, bool) {
	t.Helper()
	var boundary time.Time
	err := database.Pool.QueryRow(context.Background(), `
		select boundary from duty_passes where lease = $1 and period_ns = $2
	`, RefsFormsLease, BlockIndexReconcileInterval.Nanoseconds()).Scan(&boundary)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false
	}
	if err != nil {
		t.Fatalf("read the forms duty's record of its passes: %v", err)
	}
	return boundary, true
}

func awaitFormsDutyCaughtUp(t *testing.T, database *store.Store) {
	t.Helper()
	first := testwait.Until(t, "the forms duty's first pass (the boundary its lease's row of duty_passes records)", func() (time.Time, bool) {
		return formsDutyIntervalPass(t, database)
	})
	testwait.Until(t, "the forms duty to pass again a full interval after a pass that left no queue full (the boundary its lease's row of duty_passes records)", func() (time.Time, bool) {
		boundary, _ := formsDutyIntervalPass(t, database)
		return boundary, boundary.After(first)
	})
}

// Edges stored by the rule before converge to the one source rule (INFRA-7366 R2), whichever way
// the release reaches them: the texts are stored with the sixteen edges the release before writes
// for them (storeTextsWithEdgesOfTheRuleBefore), and each row lets one way of converging run and
// then reads every edge that cites the keys. Each must be what the one source rule writes for the
// same texts, the eight edges of oneSourceEdges.head: the key a block ask's question names is cited
// by the document and its ask block alone, not by the ask or its question part; the key written
// bare in a code span is cited by no source and no block, in the document, the comment or the
// message; and the address in a fenced block and the key the plain comment writes in prose keep
// their edges.
//
// rebuild-refs: the command's rebuild and the block-index reconciliation it owes (rebuildRefs).
// The forms duty alone: no command runs, and the forms duty runs as cmd/dispatch's main starts it,
// on a lease pool of its own (RunRefsFormsReconciliation), until it has caught up
// (awaitFormsDutyCaughtUp).
//
// The test reads and writes only what the release before has too, so it runs unchanged against
// that release, whose rebuild re-reads the texts by the rule before and whose forms duty owes them
// nothing: the sixteen edges stay, and each row fails naming them.
func TestStoredEdgesOfTheRuleBeforeConvergeToOneSource(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		converge func(t *testing.T, database *store.Store, service *Service)
	}{
		{"rebuild-refs", rebuildRefs},
		{"the forms duty alone", func(t *testing.T, database *store.Store, service *Service) {
			leases := storetest.Leases(t, database.Pool)
			runExcerpts(t, func(ctx context.Context) { service.RunRefsFormsReconciliation(ctx, leases) })
			awaitFormsDutyCaughtUp(t, database)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service, texts := storeTextsWithEdgesOfTheRuleBefore(t)
			row.converge(t, database, service)
			if got, want := citingEdges(t, database), edgeSet(edgesByRule(texts).head); !slices.Equal(got, want) {
				t.Fatalf("after %s the stored texts are cited by%s\nwant the eight edges the one source rule writes for them%s",
					row.name, edgeLines(got), edgeLines(want))
			}
		})
	}
}

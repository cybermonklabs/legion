//go:build testhooks

// refs_one_source_converge_test.go holds the convergence test of the one source rule (INFRA-7366
// R2): edges stored by the rule before converge to the one source rule's through rebuild-refs
// (refs.RebuildAll) with the block-index reconciliation, and through the forms duty as
// cmd/dispatch's main starts it (Service.RunRefsFormsReconciliation), with its idle wait shortened
// (formsDutyIdleInTest). It reads and writes the edge tables, the forms queues the release before
// drains and the texts' own tables. The tests of this release's own queues - its seed, its
// relay and its drain, each with a control that takes it away - are in
// refs_one_source_drain_test.go.
package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// oneSourceMarkdown is a document holding an ask block whose question names CORE-2, a paragraph
// that writes the key CORE-3 bare in a code span, and a fenced block that writes the address of
// CORE-4.
const oneSourceMarkdown = "Context for the decision.\n\n" +
	":::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
	"Which way for CORE-2?\n" +
	":::\n\n" +
	"Run `CORE-3` first.\n\n" +
	"```text\ndispatch://CORE-4\n```\n"

// oneSourceTexts are the ids of the texts the one source rule's convergence tests store: the
// document of oneSourceMarkdown (notes), the ask its block holds, a comment that writes CORE-3 bare
// in a code span and the address of CORE-4 in a fenced block, a comment that writes CORE-4 bare in
// prose and no code at all (plain), and an issue message that writes CORE-3 bare in a code span.
type oneSourceTexts struct{ notes, ask, comment, plain, message string }

// citingRows is each row, as "<table> <source>", that cites the issue key: the refs rows of every
// source, and the block edges of a document, a comment, an ask and a message.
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

// citingEdges is citingRows of each key the stored texts and the message cite, every row as
// "<key> <table> <source>", sorted: CORE-2, which the block ask's question names; CORE-3, which
// every text writes bare in a code span; and CORE-4, whose address a fence holds and which the
// plain comment writes in prose.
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

// oneSourceEdges is every edge of oneSourceTexts, by the rule that writes it, each as citingEdges
// writes it. head is what the one source rule writes: the document's edge to CORE-2 and its ask
// block's, the document's edge to CORE-4 and its fence's, the comment's edge to CORE-4 and its
// fence's, and the plain comment's edge to CORE-4 and its paragraph's. The others are what the rule
// before writes beside them: the block ask's own edge to CORE-2 and its question part's (ask), the
// edge of the key written bare in a code span in the document's paragraph and in the comment, with
// each one's block edge (code), and the same of the message (message). Sixteen edges in all, of
// which the one source rule keeps eight.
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

// edgeSet is the sorted union of lists.
func edgeSet(lists ...[]string) []string {
	var all []string
	for _, list := range lists {
		all = append(all, list...)
	}
	slices.Sort(all)
	return all
}

// edgeLines is edges one to a line, for a failure to print.
func edgeLines(edges []string) string {
	return "\n  " + strings.Join(edges, "\n  ")
}

// rebuildRefs runs rebuild-refs as the command does (refs.RebuildAll), which re-reads every
// source's own edges by this build's rule and owes every document, comment, message and ask a
// block index, and then the block-index reconciliation until it indexes and owes nothing, as the
// server's block-index duty runs it after the command.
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

// requireQueuesOfTheReleaseBeforeEmpty fails unless each queue the release before's forms duty
// drains is empty.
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

// storeTextsWithEdgesOfTheRuleBefore stores oneSourceTexts, on a database of its own, as they stand
// once the release before has indexed them and settled every queue it drains, through what both
// releases have. It writes the texts as that release writes them, indexes them with this build's
// own rule through rebuild-refs and the block-index reconciliation it owes (rebuildRefs), and
// settles each forms queue that release drains as that release's settle does: a delete from
// refs_forms_owed, then from each queue that delete relays into. A build of the one source rule
// also relays that first delete into a queue of its own, which this file does not name, since the
// release before has no such queue; that release leaves the relayed row there. It then writes by
// SQL each edge of the rule before that this build's rule did not: the ask's own edge to CORE-2
// and its question part's, and the edge to CORE-3, which every text writes bare in a code span,
// of the document and its paragraph, of the comment and its block, and of the message and its
// block. Those inserts owe no queue, as nothing owes a text an index for its edges alone. The
// texts start from the sixteen edges of the rule before (oneSourceEdges), which it checks.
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

// formsDutyIdleInTest is the forms duty's idle wait (Service.formsDutyIdle) in the convergence
// test's forms duty row. It must differ from blockIndexStep, the wait after a pass that left a
// batch full, so that a pass of the idle period still comes only after a pass that left nothing
// full (awaitFormsDutyCaughtUp).
const formsDutyIdleInTest = 3 * time.Second

// formsDutyIntervalPass is the boundary of the period the forms duty's last pass of period served,
// read from its lease's own row of duty_passes (duty.Exclusive's record, migration 0115), and false
// before its first pass.
func formsDutyIntervalPass(t *testing.T, database *store.Store, period time.Duration) (time.Time, bool) {
	t.Helper()
	var boundary time.Time
	err := database.Pool.QueryRow(context.Background(), `
		select boundary from duty_passes where lease = $1 and period_ns = $2
	`, RefsFormsLease, period.Nanoseconds()).Scan(&boundary)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false
	}
	if err != nil {
		t.Fatalf("read the forms duty's record of its passes: %v", err)
	}
	return boundary, true
}

// awaitFormsDutyCaughtUp waits until the forms duty has caught up: until it has made a pass a full
// idle wait after a pass that left no batch of any queue full. The duty waits that long after a
// pass only then, and blockIndexStep after one that left a batch full (RunLeasedAfterEachPassTo);
// its first pass serves a period of the idle wait. The lease's own row of duty_passes takes the
// period of that first pass, and a later boundary only from a pass of the same period (duty's
// recordPass), so it moves past the first pass's boundary only once a pass of the idle period
// follows a pass that left nothing full, or an attempt that could not run and left the period as
// it stood. That holds only while the idle wait differs from blockIndexStep, which the wait checks
// first. The period is the caller's own and is not read back from the service, so a duty that
// waited the production interval in place of the wait the row set records no pass of this period
// and the wait fails. The wait's one bound is the test binary's deadline (testwait.Until).
func awaitFormsDutyCaughtUp(t *testing.T, database *store.Store, idle time.Duration) {
	t.Helper()
	if idle == blockIndexStep {
		t.Fatalf("the forms duty's idle wait is %v, the wait after a full batch: a later pass of it no longer shows that a pass left nothing full", idle)
	}
	first := testwait.Until(t, "the forms duty's first pass (the boundary its lease's row of duty_passes records)", func() (time.Time, bool) {
		return formsDutyIntervalPass(t, database, idle)
	})
	testwait.Until(t, "the forms duty to pass again a full idle wait after a pass that left no queue full (the boundary its lease's row of duty_passes records)", func() (time.Time, bool) {
		boundary, _ := formsDutyIntervalPass(t, database, idle)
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
// on a lease pool of its own (RunRefsFormsReconciliation with a zero interval), until it has caught
// up (awaitFormsDutyCaughtUp). The row first checks that a service which leaves formsDutyIdle unset,
// as production does, waits BlockIndexReconcileInterval; it then sets formsDutyIdleInTest and checks
// that the duty's wait is what it set, so the duty's pass of the idle period comes in seconds rather
// than a 30 s interval. A duty that drains nothing leaves the sixteen edges, and the row fails
// naming them.
func TestStoredEdgesOfTheRuleBeforeConvergeToOneSource(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		converge func(t *testing.T, database *store.Store, service *Service)
	}{
		{"rebuild-refs", rebuildRefs},
		{"the forms duty alone", func(t *testing.T, database *store.Store, service *Service) {
			if idle := service.formsDutyIdleWait(); idle != BlockIndexReconcileInterval {
				t.Fatalf("a service that leaves the forms duty's idle wait unset waits %v, want the production interval %v", idle, BlockIndexReconcileInterval)
			}
			service.formsDutyIdle = formsDutyIdleInTest
			if idle := service.formsDutyIdleWait(); idle != formsDutyIdleInTest {
				t.Fatalf("the forms duty waits %v after the row set %v: the duty would keep the production interval and the row would wait it out", idle, formsDutyIdleInTest)
			}
			leases := storetest.Leases(t, database.Pool)
			runExcerpts(t, func(ctx context.Context) { service.RunRefsFormsReconciliation(ctx, leases, 0) })
			awaitFormsDutyCaughtUp(t, database, formsDutyIdleInTest)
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

package docs

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// storedBeforeTheRelease puts the one source seed's cursor back at the start of every kind, as the
// migration leaves it on a database whose texts were stored before the release: a tick of this
// build's duty, which the fixture runs to index its texts, has seeded and finished it.
const storedBeforeTheRelease = `update refs_one_source_seed_cursor set after_id = null, done_at = null`

// oneSourceOwedRows is every row of the one source rule's live queue as "kind id", with its
// enqueued_at.
func oneSourceOwedRows(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	return owedRowsOf(t, database, "refs_one_source_owed")
}

// oneSourceSeedOwedRows is oneSourceOwedRows of the rule's bootstrap queue.
func oneSourceSeedOwedRows(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	return owedRowsOf(t, database, "refs_one_source_seed_owed")
}

// oneSourceMarkdown is a document holding an ask block whose question names CORE-2, a paragraph
// that writes the key CORE-3 bare in a code span, and a fenced block that writes the address of
// CORE-4.
const oneSourceMarkdown = "Context for the decision.\n\n" +
	":::ask{#q1 urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
	"Which way for CORE-2?\n" +
	":::\n\n" +
	"Run `CORE-3` first.\n\n" +
	"```text\ndispatch://CORE-4\n```\n"

// oneSourceStored is text stored before the one source rule, holding the edges the rule before
// wrote for it: the document of oneSourceMarkdown, the ask its block holds, a comment that writes
// CORE-3 bare in a code span and the address of CORE-4 in a fenced block, and a comment that writes
// CORE-4 bare in prose and no code at all.
type oneSourceStored struct {
	database                   *store.Store
	service                    *Service
	notes, ask, comment, plain string
}

// storeTextByTheRuleBefore writes oneSourceStored's texts and their edges as they stand once the
// release before has indexed them and settled every queue: this build's own edges, which its
// tick over the rows the writes owe writes, and beside them each row the rule before writes and
// this rule does not. The ask's own edge to CORE-2 and its question part's, the document's edge
// to CORE-3 and its paragraph's, and the comment's edge to CORE-3 and its block's. Those inserts
// owe no queue, as nothing owes a text an index for its edges alone.
func storeTextByTheRuleBefore(t *testing.T) oneSourceStored {
	t.Helper()
	database, service := blockIndexService(t)
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("create the issues the texts cite", `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-3', 'CORE', 3, 'Three', '{"kind":"user","id":"alice"}', 'W'),
			('CORE-4', 'CORE', 4, 'Four', '{"kind":"user","id":"alice"}', 'X')`)
	stored := oneSourceStored{database: database, service: service}
	stored.notes = createIndexedNotes(t, database, service, oneSourceMarkdown)
	stored.ask = settleQuestion(t, database, stored.notes, "q1", "Which way for CORE-2?")
	stored.comment = createRawComment(t, database, "Run `CORE-3` first.\n\n```\ndispatch://CORE-4\n```\n")
	stored.plain = createRawComment(t, database, "Blocked on CORE-4.")

	service.refsFormsTick(ctx, newFormsDuty())
	requireFormsQueuesEmpty(t, database, "after this build indexed the texts")
	if refs := refsFrom(t, database, "ask", stored.ask); len(refs) != 0 {
		t.Fatalf("this build's index of the block's ask wrote the edges %#v, want none: the document is its question's one source", refs)
	}
	for _, edge := range []struct{ kind, id, key string }{
		{"artifact", stored.notes, "CORE-2"}, {"artifact", stored.notes, "CORE-4"},
		{"comment", stored.comment, "CORE-4"}, {"comment", stored.plain, "CORE-4"},
	} {
		if !citesIssue(t, database, edge.kind, edge.id, edge.key) {
			t.Fatalf("this build's index of %s %s wrote the edges %#v, want one to %s", edge.kind, edge.id, refsFrom(t, database, edge.kind, edge.id), edge.key)
		}
	}

	var questionPart, questionNode, commentBlock, commentNode string
	if err := database.Pool.QueryRow(ctx, `
		select block_id, node_id from ask_blocks where ask_id = $1::uuid and position is not null order by position limit 1
	`, stored.ask).Scan(&questionPart, &questionNode); err != nil {
		t.Fatalf("read the question part of the ask: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `
		select block_id, node_id from comment_blocks where comment_id = $1::uuid and position is not null order by position limit 1
	`, stored.comment).Scan(&commentBlock, &commentNode); err != nil {
		t.Fatalf("read the first block of the comment: %v", err)
	}
	codeParagraph := holderOf(t, service, stored.notes, "`CORE-3`")
	exec("write the edges the rule before writes", `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at) values
			('ask', $1, 'issue', 'CORE-2', $4), ('artifact', $2, 'issue', 'CORE-3', $4), ('comment', $3, 'issue', 'CORE-3', $4)
	`, stored.ask, stored.notes, stored.comment, refsGrammarWritten)
	exec("write the question part's edge the rule before writes", `
		insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id) values ($1::uuid, $2, $3, 'issue', 'CORE-2')
	`, stored.ask, questionPart, questionNode)
	exec("write the paragraph's edge the rule before writes", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		values ($1::uuid, $2, 'CORE-1/notes#' || $2, 'issue', 'CORE-3', 1)
	`, stored.notes, codeParagraph)
	exec("write the comment block's edge the rule before writes", `
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id) values ($1::uuid, $2, $3, 'issue', 'CORE-3')
	`, stored.comment, commentBlock, commentNode)
	requireFormsQueuesEmpty(t, database, "after the rule before's edges were written")
	if counts := issueBacklinks(t, database, "CORE-2", "CORE-3"); counts["CORE-2"] != 2 || counts["CORE-3"] != 2 {
		t.Fatalf("the backlinks before the release are %v, want CORE-2 cited twice (the document's block and the ask's part) and CORE-3 twice (the paragraph and the comment's block)", counts)
	}
	exec("put the seed's cursor back at the start", storedBeforeTheRelease)
	return stored
}

// requireFormsQueuesEmpty fails unless each queue the forms duty drains is empty. The queues are
// named here rather than read from newFormsDuty, so a queue the duty stops draining stays checked.
func requireFormsQueuesEmpty(t *testing.T, database *store.Store, when string) {
	t.Helper()
	for _, queue := range []string{
		"refs_forms_owed", "refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed",
		"refs_one_source_owed", "refs_decisions_forms_seed_owed", "refs_one_source_seed_owed",
	} {
		if owed := owedRowsOf(t, database, queue); len(owed) != 0 {
			t.Fatalf("%s holds %v %s, want it empty", queue, owed, when)
		}
	}
}

// issueBacklinks is how many backlinks a reader counts on each of keys (refs.BacklinkCounts), as
// the issue read counts them.
func issueBacklinks(t *testing.T, database *store.Store, keys ...string) map[string]int {
	t.Helper()
	counts, err := refs.BacklinkCounts(context.Background(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, "issue", keys, nil)
	if err != nil {
		t.Fatalf("count the backlinks of %v: %v", keys, err)
	}
	return counts
}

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

// oneSourceEdges is every edge of the stored texts and the message, by the rule that writes it,
// each as citingEdges writes it. head is what the one source rule writes: the document's edge to
// CORE-2 and its ask block's, the document's edge to CORE-4 and its fence's, the comment's edge to
// CORE-4 and its fence's, and the plain comment's edge to CORE-4 and its paragraph's. The others
// are what the rule before writes beside them: the block ask's own edge to CORE-2 and its question
// part's (ask), the edge of the key written bare in a code span in the document's paragraph and in
// the comment, with each one's block edge (code), and the same of the message (message).
type oneSourceEdges struct{ head, ask, code, message []string }

func edgesByRule(stored oneSourceStored, message string) oneSourceEdges {
	return oneSourceEdges{
		head: []string{
			"CORE-2 block_refs " + stored.notes, "CORE-2 refs artifact " + stored.notes,
			"CORE-4 block_refs " + stored.notes, "CORE-4 refs artifact " + stored.notes,
			"CORE-4 comment_block_refs " + stored.comment, "CORE-4 refs comment " + stored.comment,
			"CORE-4 comment_block_refs " + stored.plain, "CORE-4 refs comment " + stored.plain,
		},
		ask: []string{"CORE-2 ask_block_refs " + stored.ask, "CORE-2 refs ask " + stored.ask},
		code: []string{
			"CORE-3 block_refs " + stored.notes, "CORE-3 refs artifact " + stored.notes,
			"CORE-3 comment_block_refs " + stored.comment, "CORE-3 refs comment " + stored.comment,
		},
		message: []string{"CORE-3 message_block_refs " + message, "CORE-3 refs message " + message},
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

// writeMessageByTheRuleBefore writes a message as the release before writes it during the roll and
// answers its id: its insert owes the forms queue; its index writes the edge of the key it writes
// bare in a code span and its block's edge, as that release's index reads the whole grammar with
// no code rule (refs.IndexItem over mentions.Mentions, which refs.Reader.Mentions reads less
// text.Indexed); and its settle clears every queue that release knows, which the relay of the
// forms queue's delete owes the one source queue.
func writeMessageByTheRuleBefore(t *testing.T, stored oneSourceStored) string {
	t.Helper()
	database, ctx := stored.database, context.Background()
	const body = "Run `CORE-3` now."
	message := createRawMessage(t, database, body)
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, created_at) values ('message', $1, 'issue', 'CORE-3', $2)
	`, message, refsGrammarWritten); err != nil {
		t.Fatalf("write the message's edge as the rule before indexes it: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the message's block index: %v", err)
	}
	defer tx.Rollback(ctx)
	origins := stored.service.origins
	located, err := mentions.Mentions(body, origins, refs.NewReader(ctx, tx, model.Actor{Kind: "session", ID: "s1"}, "message", message, origins))
	if err != nil {
		t.Fatalf("read the message's mentions as the rule before does: %v", err)
	}
	if _, err := refs.IndexItem(ctx, tx, refs.ItemMessage, message, body, origins, refsGrammarWritten, located, nil); err != nil {
		t.Fatalf("index the message's blocks as the rule before does: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the message's block index: %v", err)
	}
	for _, statement := range []string{
		`with grammar as (delete from refs_grammar_owed where kind = 'message' and id = $1::uuid)
		 delete from refs_forms_owed where kind = 'message' and id = $1::uuid`,
		`with seed as (delete from refs_decisions_forms_seed_owed where kind = 'message' and id = $1::uuid),
		      decisions as (delete from refs_decisions_forms_owed where kind = 'message' and id = $1::uuid),
		      stored as (delete from refs_store_forms_owed where kind = 'message' and id = $1::uuid)
		 delete from refs_result_forms_owed where kind = 'message' and id = $1::uuid`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, message); err != nil {
			t.Fatalf("settle the message as the release before does (%s): %v", statement, err)
		}
	}
	if citing := citingRows(t, database, "CORE-3"); !slices.Contains(citing, "refs message "+message) || !slices.Contains(citing, "message_block_refs "+message) {
		t.Fatalf("the rule before's index of the message left %v citing CORE-3, want the message's edge and its block's", citing)
	}
	return message
}

// Edges stored by the rule before converge to the one source rule with no command run (INFRA-7366
// R2): the forms duty's seed owes the bootstrap queue the text stored before the release, in
// batches by primary key (seedOneSource), the relay owes the live queue a message the release
// before writes and settles during the roll, and one tick of the forms duty indexes each again.
// After it every source holds the one source rule's edges and no other (oneSourceEdges.head): the
// key a block ask's question cites has one edge and one backlink, from the document; the key
// written bare in a code span has no edge, and no block edge, in the document, the comment or the
// message; the address written in a fenced block keeps its edges; the comment with no code marker
// was owed nothing and keeps its edge; and every queue is empty. In the first row the seed runs to
// its end before the message is written, so the message is owed by the relay alone; in the last
// the tick seeds by itself, the message among the texts it reads.
//
// The controls take one way of converging away. Without the seed, its cursor marked finished, the
// text stored before the release is owed nothing and keeps every edge of the rule before, while the
// relayed message converges. Without the relay, as a database that never ran its migration, the
// message keeps its code key's edge and its block's, while the seeded text converges. Without the
// one source drain - the tick's other drains run, and the one source step does not - the seed and
// the relay have owed every text, and every edge of the rule before stays.
func TestTheFormsDutyConvergesStoredEdgesToOneSourceWithNoCommandRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                          string
		seed, seedFirst, relay, drain bool
	}{
		{"the seed and the relay", true, true, true, true},
		{"control without the seed", false, false, true, true},
		{"control without the relay", true, true, false, true},
		{"control without the one source drain", true, true, true, false},
		{"the tick seeds", true, false, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stored := storeTextByTheRuleBefore(t)
			database, service := stored.database, stored.service
			ctx := context.Background()
			if !row.relay {
				if _, err := database.Pool.Exec(ctx, `drop trigger refs_forms_owed_one_source_relay on refs_forms_owed`); err != nil {
					t.Fatalf("take the relay away: %v", err)
				}
			}
			if !row.seed {
				if _, err := database.Pool.Exec(ctx, `update refs_one_source_seed_cursor set done_at = now()`); err != nil {
					t.Fatalf("take the seed away: %v", err)
				}
			}
			if row.seedFirst {
				seeder := newOneSourceSeeder()
				if _, err := service.seedOneSource(ctx, seeder, 0); err != nil || !seeder.done {
					t.Fatalf("run the seed to its end: done %t, %v", seeder.done, err)
				}
				seeded := oneSourceSeedOwedRows(t, database)
				want := []string{"artifact " + stored.notes, "ask " + stored.ask, "comment " + stored.comment}
				slices.Sort(want)
				if got := slices.Sorted(maps.Keys(seeded)); !slices.Equal(got, want) {
					t.Fatalf("the seed owes %v, want the document, the block's ask and the comment that writes code (%v), and not the comment with no code marker", got, want)
				}
			}

			// A message the release before writes during the roll, after the seed.
			message := writeMessageByTheRuleBefore(t, stored)
			relayed := oneSourceOwedRows(t, database)
			if _, owed := relayed["message "+message]; owed != row.relay || len(relayed) > 1 {
				t.Fatalf("the one source queue holds %v after the release before settled its message, want the message owed = %t", relayed, row.relay)
			}

			if row.drain {
				if wait := service.refsFormsTick(ctx, newFormsDuty()); wait != BlockIndexReconcileInterval {
					t.Fatalf("the tick asks to wait %v, want the interval %v: no queue was full", wait, BlockIndexReconcileInterval)
				}
			} else {
				for _, drain := range newFormsDuty().drains {
					service.formsDrainPass(ctx, drain, 0, clock.Real())
				}
			}

			byRule := edgesByRule(stored, message)
			want := [][]string{byRule.head}
			if !row.seed || !row.drain {
				want = append(want, byRule.ask, byRule.code)
			}
			if !row.relay || !row.drain {
				want = append(want, byRule.message)
			}
			if got, wantEdges := citingEdges(t, database), edgeSet(want...); !slices.Equal(got, wantEdges) {
				t.Fatalf("after the drain the keys are cited by\n%v\nwant\n%v", got, wantEdges)
			}
			counts := issueBacklinks(t, database, "CORE-2", "CORE-3", "CORE-4")
			// The document's block alone once the ask converged; the ask's part beside it before.
			wantCORE2 := 2
			if row.seed && row.drain {
				wantCORE2 = 1
			}
			if counts["CORE-2"] != wantCORE2 {
				t.Fatalf("after the drain CORE-2 counts %d backlinks, want %d", counts["CORE-2"], wantCORE2)
			}
			if row.seed && row.relay && row.drain && counts["CORE-3"] != 0 {
				t.Fatalf("after the tick CORE-3 counts %d backlinks, want none: every source writes it bare in code", counts["CORE-3"])
			}
			fence := holderOf(t, service, stored.notes, "dispatch://CORE-4")
			if !slices.ContainsFunc(blockPairsOf(t, database, stored.notes), func(pair blockPair) bool {
				return pair.BlockID == fence && pair.ToKind == "issue" && pair.ToID == "CORE-4"
			}) {
				t.Fatalf("the document's blocks hold %#v, want the fenced block %s citing CORE-4: an address in code is a reference", blockPairsOf(t, database, stored.notes), fence)
			}
			if row.drain {
				requireFormsQueuesEmpty(t, database, "after the tick")
			}
		})
	}
}

// Edges stored by the rule before converge to the one source rule through rebuild-refs too, with
// no drain of this change's queues: refs.RebuildAll re-reads every source's own edges by this
// build's rule and owes every document, comment, message and ask a block index, and the block-index
// reconciliation (ReconcileBlockIndex) rewrites each one's block edges. After both every source
// holds the one source rule's edges and no other (oneSourceEdges.head), the message written by
// the release before during the roll among them. The control runs the block-index drain without
// the rebuild: nothing is owed, and every edge of the rule before stays.
func TestRebuildRefsConvergesStoredEdgesToOneSource(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		rebuild bool
	}{
		{"rebuild-refs", true},
		{"control without the rebuild", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stored := storeTextByTheRuleBefore(t)
			database, service := stored.database, stored.service
			ctx := context.Background()
			message := writeMessageByTheRuleBefore(t, stored)
			if row.rebuild {
				report, err := refs.RebuildAll(ctx, database.Pool, service.origins)
				if err != nil {
					t.Fatalf("rebuild-refs: %v", err)
				}
				if report.BlocksOwed == 0 || report.ItemsOwed == 0 {
					t.Fatalf("rebuild-refs owed %d documents and %d items a block index, want both", report.BlocksOwed, report.ItemsOwed)
				}
			}
			for ticks := 1; ; ticks++ {
				tick := reconcileBlockIndex(t, service, "")
				if tick.Documents+tick.Items+tick.ItemBlocks+tick.OwedDocuments+tick.OwedItems+tick.OwedItemBlocks == 0 {
					break
				}
				if ticks == 16 {
					t.Fatalf("the block index still owes after %d ticks: %#v", ticks, tick)
				}
			}
			byRule := edgesByRule(stored, message)
			want := edgeSet(byRule.head)
			if !row.rebuild {
				want = edgeSet(byRule.head, byRule.ask, byRule.code, byRule.message)
			}
			if got := citingEdges(t, database); !slices.Equal(got, want) {
				t.Fatalf("after the block-index drain the keys are cited by\n%v\nwant\n%v", got, want)
			}
		})
	}
}

// Nothing writes the one source rule's bootstrap queue after its seed, so the duty stops reading it
// once a pass finds it empty, as it does the Decisions page's (TestTheFormsDutyStopsReadingTheBootstrapQueueOnceItIsEmpty).
func TestTheFormsDutyStopsReadingTheOneSourceBootstrapQueueOnceItIsEmpty(t *testing.T) {
	t.Parallel()
	requireTheDutyStopsReadingABootstrapQueueOnceItIsEmpty(t, refs.RefsOneSourceSeedOwed)
}

package docs

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

	service.refsFormsTick(ctx, newFormsDrains())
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
// named here rather than read from newFormsDrains, so a queue the duty stops draining stays checked.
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
// source, and the block edges of a document, a comment and an ask.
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

// Edges stored by the rule before converge to the one source rule with no command run (INFRA-7366
// R2): the forms duty's seed owes the bootstrap queue the text stored before the release, in
// batches by primary key (seedOneSource), the relay owes the live queue a message the release
// before writes and settles during the roll, and one tick of the forms duty indexes each again.
// After it the key a block ask's question cites has one edge and one backlink, from the document;
// the key written bare in a code span has no edge in the document, the comment or the message; the
// address written in a fenced block keeps its edges; the comment with no code marker was owed
// nothing and keeps its edge; and every queue is empty. In the first row the seed runs to its end
// before the message is written, so the message is owed by the relay alone; in the last the tick
// seeds by itself, the message among the texts it reads.
//
// The controls take one way of owing away. Without the seed, its cursor marked finished, the text
// stored before the release is owed nothing and keeps every edge of the rule before, while the
// relayed message converges. Without the relay, as a database that never ran its migration, the
// message keeps its code key's edge, while the seeded text converges.
func TestTheFormsDutyConvergesStoredEdgesToOneSourceWithNoCommandRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                   string
		seed, seedFirst, relay bool
	}{
		{"the seed and the relay", true, true, true},
		{"control without the seed", false, false, true},
		{"control without the relay", true, true, false},
		{"the tick seeds", true, false, true},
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

			// A message the release before writes during the roll, after the seed: its insert owes
			// the forms queue, its index writes the code key's edge, and its settle clears every
			// queue it knows.
			message := createRawMessage(t, database, "Run `CORE-3` now.")
			for _, statement := range []string{
				`insert into refs (from_kind, from_id, to_kind, to_id, created_at) values ('message', $1, 'issue', 'CORE-3', '2026-01-02T03:04:05Z')`,
				`with grammar as (delete from refs_grammar_owed where kind = 'message' and id = $1::uuid)
				 delete from refs_forms_owed where kind = 'message' and id = $1::uuid`,
				`with seed as (delete from refs_decisions_forms_seed_owed where kind = 'message' and id = $1::uuid),
				      decisions as (delete from refs_decisions_forms_owed where kind = 'message' and id = $1::uuid),
				      stored as (delete from refs_store_forms_owed where kind = 'message' and id = $1::uuid)
				 delete from refs_result_forms_owed where kind = 'message' and id = $1::uuid`,
			} {
				if _, err := database.Pool.Exec(ctx, statement, message); err != nil {
					t.Fatalf("write and settle the message as the release before does (%s): %v", statement, err)
				}
			}
			relayed := oneSourceOwedRows(t, database)
			if _, owed := relayed["message "+message]; owed != row.relay || len(relayed) > 1 {
				t.Fatalf("the one source queue holds %v after the release before settled its message, want the message owed = %t", relayed, row.relay)
			}

			wait := service.refsFormsTick(ctx, newFormsDrains())

			if wait != BlockIndexReconcileInterval {
				t.Fatalf("the tick asks to wait %v, want the interval %v: no queue was full", wait, BlockIndexReconcileInterval)
			}
			counts := issueBacklinks(t, database, "CORE-2", "CORE-3", "CORE-4")
			if row.seed {
				if citing := citingRows(t, database, "CORE-2"); !slices.Equal(citing, []string{"block_refs " + stored.notes, "refs artifact " + stored.notes}) {
					t.Fatalf("after the tick CORE-2 is cited by %v, want the document's edge and its block's alone", citing)
				}
				if counts["CORE-2"] != 1 {
					t.Fatalf("after the tick CORE-2 counts %d backlinks, want 1, the document's", counts["CORE-2"])
				}
				for _, source := range []struct{ kind, id string }{{"artifact", stored.notes}, {"comment", stored.comment}} {
					if citesIssue(t, database, source.kind, source.id, "CORE-3") {
						t.Fatalf("after the tick %s %s keeps its edge to CORE-3, written bare in a code span", source.kind, source.id)
					}
				}
			} else {
				if !citesIssue(t, database, "ask", stored.ask, "CORE-2") || counts["CORE-2"] != 2 {
					t.Fatalf("without the seed the ask's edges are %#v and CORE-2 counts %d backlinks, want the rule before's edge kept and 2", refsFrom(t, database, "ask", stored.ask), counts["CORE-2"])
				}
				if !citesIssue(t, database, "artifact", stored.notes, "CORE-3") || !citesIssue(t, database, "comment", stored.comment, "CORE-3") {
					t.Fatal("without the seed the document or the comment lost its edge to CORE-3, which nothing owed")
				}
			}
			if cites := citesIssue(t, database, "message", message, "CORE-3"); cites == row.relay {
				t.Fatalf("after the tick the message cites CORE-3 = %t, want %t: only the relay owes the release before's write", cites, !row.relay)
			}
			if row.seed && row.relay {
				if citing := citingRows(t, database, "CORE-3"); len(citing) != 0 || counts["CORE-3"] != 0 {
					t.Fatalf("after the tick CORE-3 is cited by %v and counts %d backlinks, want none: every source writes it bare in code", citing, counts["CORE-3"])
				}
			}
			fence := holderOf(t, service, stored.notes, "dispatch://CORE-4")
			if !slices.ContainsFunc(blockPairsOf(t, database, stored.notes), func(pair blockPair) bool {
				return pair.BlockID == fence && pair.ToKind == "issue" && pair.ToID == "CORE-4"
			}) {
				t.Fatalf("the document's blocks hold %#v, want the fenced block %s citing CORE-4: an address in code is a reference", blockPairsOf(t, database, stored.notes), fence)
			}
			for _, source := range []struct{ kind, id string }{{"artifact", stored.notes}, {"comment", stored.comment}, {"comment", stored.plain}} {
				if !citesIssue(t, database, source.kind, source.id, "CORE-4") {
					t.Fatalf("after the tick %s %s lost its edge to CORE-4", source.kind, source.id)
				}
			}
			requireFormsQueuesEmpty(t, database, "after the tick")
		})
	}
}

// Nothing writes the one source rule's bootstrap queue after its seed, so the duty stops reading it
// once a pass finds it empty, as it does the Decisions page's (TestTheFormsDutyStopsReadingTheBootstrapQueueOnceItIsEmpty).
func TestTheFormsDutyStopsReadingTheOneSourceBootstrapQueueOnceItIsEmpty(t *testing.T) {
	t.Parallel()
	requireTheDutyStopsReadingABootstrapQueueOnceItIsEmpty(t, refs.RefsOneSourceSeedOwed)
}

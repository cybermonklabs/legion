package docs

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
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

// oneSourceStored is text stored before the one source rule, holding the edges the rule before
// wrote for it: the document of oneSourceMarkdown, the ask its block holds, a comment that writes
// CORE-3 bare in a code span and the address of CORE-4 in a fenced block, and a comment that writes
// CORE-4 bare in prose and no code at all.
type oneSourceStored struct {
	database                   *store.Store
	service                    *Service
	notes, ask, comment, plain string
}

// texts is the stored texts' ids, with message, a message the release before writes during the
// roll.
func (stored oneSourceStored) texts(message string) oneSourceTexts {
	return oneSourceTexts{notes: stored.notes, ask: stored.ask, comment: stored.comment, plain: stored.plain, message: message}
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

			byRule := edgesByRule(stored.texts(message))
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
			byRule := edgesByRule(stored.texts(message))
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

func TestTheFormsDutyCatchesAnEscapedFootnoteAnswerAfterTheSeedFinished(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	exec := func(what, statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	exec("create the answer's prose and address targets", `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-3', 'CORE', 3, 'Three', '{"kind":"user","id":"alice"}', 'W'),
			('CORE-4', 'CORE', 4, 'Four', '{"kind":"user","id":"alice"}', 'X'),
			('CORE-5', 'CORE', 5, 'Five', '{"kind":"user","id":"alice"}', 'Y')`)
	body := `[^a\"b]:     CORE-2` + "\n\nProse CORE-3.\n\n" +
		`[^a""b]:     dispatch://CORE-4` + "\n\n" +
		`[^a"b]:     https://dispatch.example/issues/CORE-5` + "\n"
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, options, answer, state, created_at)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which way for CORE-3?', '[]'::jsonb,
		        jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'text', $1::text, 'at', '2026-12-26T00:00:00Z'),
		        'answered', $2)
		returning id::text
	`, body, refsGrammarWritten).Scan(&ask); err != nil {
		t.Fatalf("store the standalone free-text answer: %v", err)
	}
	if _, err := service.ReconcileRefsForms(ctx, refs.RefsFormsOwed, refs.Owed{}, newFormsLiveAhead()); err != nil {
		t.Fatalf("index the fresh ask: %v", err)
	}
	parts := func() []string {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `
			select b.type || ' ' || r.to_kind || ' ' || r.to_id
			from ask_block_refs r join ask_blocks b using (ask_id, block_id)
			where r.ask_id = $1::uuid order by 1
		`, ask)
		if err != nil {
			t.Fatalf("read the ask's part links: %v", err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var part string
			if err := rows.Scan(&part); err != nil {
				t.Fatalf("scan an ask part's link: %v", err)
			}
			got = append(got, part)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the ask's part links: %v", err)
		}
		return got
	}
	want := []string{"answer issue CORE-3", "answer issue CORE-4", "answer issue CORE-5", "question issue CORE-3"}
	if got := parts(); !slices.Equal(got, want) {
		t.Fatalf("the fresh ask's part links are %v, want %v", got, want)
	}
	requireFormsQueuesEmpty(t, database, "after the fresh write")
	exec("record the preceding seed as finished", `
		update refs_one_source_seed_cursor
		set after_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff', done_at = '2026-12-25T00:00:00Z'`)
	cursor := func() string {
		t.Helper()
		var value string
		if err := database.Pool.QueryRow(ctx, `
			select jsonb_agg(to_jsonb(c) order by position)::text from refs_one_source_seed_cursor c
		`).Scan(&value); err != nil {
			t.Fatalf("read the preceding seed's cursor: %v", err)
		}
		return value
	}
	before := cursor()
	exec("restore the historical bare code edge in the answer part", `
		insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id)
		select ask_id, block_id, node_id, 'issue', 'CORE-2' from ask_blocks
		where ask_id = $1::uuid and type = 'answer' and position is not null
	`, ask)
	if got := issueBacklinks(t, database, "CORE-2"); got["CORE-2"] != 1 {
		t.Fatalf("the historical answer counts %v backlinks, want one for the bare code key", got)
	}
	requireFormsQueuesEmpty(t, database, "after restoring the historical edge")
	duties := newFormsDuty()
	duties.one.seeder.done = true
	duties.one.bootstrap.done = true
	for tick := 0; ; tick++ {
		wait := service.refsFormsTick(ctx, duties)
		if wait == BlockIndexReconcileInterval {
			break
		}
		if tick == 15 {
			t.Fatal("the forms duty still has work after sixteen ticks")
		}
	}
	if got := parts(); !slices.Equal(got, want) {
		t.Fatalf("the normal forms duty left the historical ask's part links %v, want %v after the preceding seed and bootstrap finished", got, want)
	}
	if got := cursor(); got != before {
		t.Fatalf("the catch-up changed the preceding seed's cursor to %s, want %s", got, before)
	}
	if got := issueBacklinks(t, database, "CORE-2", "CORE-3", "CORE-4", "CORE-5"); got["CORE-2"] != 0 || got["CORE-3"] != 2 || got["CORE-4"] != 1 || got["CORE-5"] != 1 {
		t.Fatalf("after the forms duty the backlinks are %v, want CORE-2=0, CORE-3=2, CORE-4=1, CORE-5=1", got)
	}
	if !citesIssue(t, database, "ask", ask, "CORE-3") || citesIssue(t, database, "ask", ask, "CORE-2") {
		t.Fatalf("the ask's own question links are %v, want only CORE-3", refsFrom(t, database, "ask", ask))
	}
	requireFormsQueuesEmpty(t, database, "after the catch-up and drain")
	if _, err := refs.RebuildAll(ctx, database.Pool, service.origins); err != nil {
		t.Fatalf("rebuild the same ask: %v", err)
	}
	for tick := 0; ; tick++ {
		reconciled := reconcileBlockIndex(t, service, "")
		if reconciled.Documents+reconciled.Items+reconciled.ItemBlocks+reconciled.OwedDocuments+reconciled.OwedItems+reconciled.OwedItemBlocks == 0 {
			break
		}
		if tick == 15 {
			t.Fatalf("the rebuilt ask still owes blocks after sixteen ticks: %+v", reconciled)
		}
	}
	if got := parts(); !slices.Equal(got, want) {
		t.Fatalf("the rebuilt ask's part links are %v, want the same links as the fresh write and normal duty, %v", got, want)
	}
}

func TestTheAskCatchUpConvergesOptionsAndAnswersAcrossSeedStatesAndBuilds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T, ctx context.Context, database *store.Store, service *Service, optionAsk, answerAsk string)
		want []string
	}{
		{
			name: "old seed passed asks while incomplete and old seeder coexists",
			run: func(t *testing.T, ctx context.Context, database *store.Store, service *Service, optionAsk, answerAsk string) {
				if _, err := database.Pool.Exec(ctx, `
					update refs_one_source_seed_cursor set after_id = null, done_at = null;
					update refs_one_source_seed_cursor
					   set after_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff', done_at = '2026-12-25T00:00:00Z'
					 where kind = 'ask'`); err != nil {
					t.Fatalf("set passed ask seed cursor: %v", err)
				}
				oldSeeder := newOneSourceSeeder()
				if _, err := service.seedOneSource(ctx, oldSeeder, 0); err != nil || !oldSeeder.done {
					t.Fatalf("finish old seeder: done=%t err=%v", oldSeeder.done, err)
				}
				var catchUpAfter *string
				var catchUpDone bool
				if err := database.Pool.QueryRow(ctx, `select after_id::text, done_at is not null from refs_one_source_ask_catchup_cursor`).Scan(&catchUpAfter, &catchUpDone); err != nil {
					t.Fatalf("read catch-up cursor after old seeder: %v", err)
				}
				if catchUpAfter != nil || catchUpDone {
					t.Fatalf("old seeder altered catch-up cursor to (%v, done=%t), want (nil, false)", catchUpAfter, catchUpDone)
				}
				duties := newFormsDuty()
				for tick := 0; ; tick++ {
					if service.refsFormsTick(ctx, duties) == BlockIndexReconcileInterval {
						break
					}
					if tick == 15 {
						t.Fatal("forms duty still had work after sixteen ticks")
					}
				}
				requireFormsQueuesEmpty(t, database, "after coexistence catch-up")
			},
			want: nil,
		},
		{
			name: "restarted worker resumes mid-catch-up with finished bootstrap",
			run: func(t *testing.T, ctx context.Context, database *store.Store, service *Service, optionAsk, answerAsk string) {
				if _, err := database.Pool.Exec(ctx, `
					update refs_one_source_seed_cursor
					   set after_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff', done_at = '2026-12-25T00:00:00Z'`); err != nil {
					t.Fatalf("mark old seed done: %v", err)
				}
				first, err := refs.CatchUpOneSourceAsksBatch(ctx, database.Pool, 1, service.origins, clock.Real())
				if err != nil || first.Done || first.Read != 1 {
					t.Fatalf("first catch-up page returned %+v (%v), want 1 read and open", first, err)
				}
				fresh := newFormsDuty()
				fresh.one.seeder.done = true
				fresh.one.bootstrap.done = true
				for tick := 0; ; tick++ {
					if service.refsFormsTick(ctx, fresh) == BlockIndexReconcileInterval {
						break
					}
					if tick == 15 {
						t.Fatal("restarted forms duty still had work after sixteen ticks")
					}
				}
				requireFormsQueuesEmpty(t, database, "after restart catch-up")
			},
			want: nil,
		},
		{
			name: "preceding one-source build drains catch-up debt from live queue",
			run: func(t *testing.T, ctx context.Context, database *store.Store, service *Service, optionAsk, answerAsk string) {
				if _, err := database.Pool.Exec(ctx, `
					update refs_one_source_seed_cursor
					   set after_id = 'ffffffff-ffff-4fff-bfff-ffffffffffff', done_at = '2026-12-25T00:00:00Z'`); err != nil {
					t.Fatalf("mark old seed done: %v", err)
				}
				catchUp := newOneSourceAskCatchUp()
				if _, err := service.seedOneSource(ctx, catchUp, 0); err != nil || !catchUp.done {
					t.Fatalf("run catch-up: done=%t err=%v", catchUp.done, err)
				}
				if owed := oneSourceOwedRows(t, database); len(owed) != 2 {
					t.Fatalf("live queue holds %v after catch-up, want both asks", owed)
				}
				liveOnly := newFormsDrain(refs.RefsOneSourceOwed)
				if more, _ := service.formsDrainPass(ctx, liveOnly, 0, clock.Real()); more {
					t.Fatal("live-only drain reported more work on two asks")
				}
				requireFormsQueuesEmpty(t, database, "after live-only drain")
			},
			want: nil,
		},
		{
			name: "control without catch-up leaves historical edges",
			run: func(t *testing.T, ctx context.Context, database *store.Store, service *Service, optionAsk, answerAsk string) {
				if _, err := database.Pool.Exec(ctx, `
					update refs_one_source_seed_cursor set done_at = now();
					update refs_one_source_ask_catchup_cursor set done_at = now()`); err != nil {
					t.Fatalf("disable seed and catch-up: %v", err)
				}
				duties := newFormsDuty()
				duties.one.seeder.done = true
				duties.one.bootstrap.done = true
				service.refsFormsTick(ctx, duties)
			},
			want: []string{"option_core2", "answer_core2"},
		},
		{
			name: "control without live drain leaves debt and historical edges",
			run: func(t *testing.T, ctx context.Context, database *store.Store, service *Service, optionAsk, answerAsk string) {
				if _, err := database.Pool.Exec(ctx, `update refs_one_source_seed_cursor set done_at = now()`); err != nil {
					t.Fatalf("mark old seed done: %v", err)
				}
				catchUp := newOneSourceAskCatchUp()
				if _, err := service.seedOneSource(ctx, catchUp, 0); err != nil || !catchUp.done {
					t.Fatalf("run catch-up: done=%t err=%v", catchUp.done, err)
				}
				owed := oneSourceOwedRows(t, database)
				if _, ok := owed["ask "+optionAsk]; !ok {
					t.Fatalf("live queue holds %v, want option ask %s owed", owed, optionAsk)
				}
				if _, ok := owed["ask "+answerAsk]; !ok {
					t.Fatalf("live queue holds %v, want answer ask %s owed", owed, answerAsk)
				}
			},
			want: []string{"option_core2", "answer_core2"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, service := blockIndexService(t)
			ctx := context.Background()
			exec := func(what, statement string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}
			exec("create targets", `
				insert into issues (key, project_key, number, title, created_by, rank) values
					('CORE-3', 'CORE', 3, 'Three', '{"kind":"user","id":"alice"}', 'W'),
					('CORE-4', 'CORE', 4, 'Four', '{"kind":"user","id":"alice"}', 'X'),
					('CORE-5', 'CORE', 5, 'Five', '{"kind":"user","id":"alice"}', 'Y'),
					('CORE-6', 'CORE', 6, 'Six', '{"kind":"user","id":"alice"}', 'Z')`)
			var optionAsk, answerAsk string
			if err := database.Pool.QueryRow(ctx, `
				insert into asks (issue_key, author, question, options, created_at)
				values ('CORE-1', '{"kind":"user","id":"alice"}', 'Option prose CORE-3?',
				        jsonb_build_array(
				            jsonb_build_object('label', $1::text),
				            jsonb_build_object('label', $2::text),
				            jsonb_build_object('label', $3::text)
				        ), $4)
				returning id::text
			`, `[^a\"b]:     CORE-2`, `[^a"b]:    CORE-6`, `[^a""b]:     dispatch://CORE-4`, refsGrammarWritten).Scan(&optionAsk); err != nil {
				t.Fatalf("insert option ask: %v", err)
			}
			answerText := `[^a\\\"b]:     CORE-2` + "\n\n" + `[^a"b]:     https://dispatch.example/issues/CORE-5` + "\n"
			if err := database.Pool.QueryRow(ctx, `
				insert into asks (issue_key, author, question, options, answer, state, created_at)
				values ('CORE-1', '{"kind":"user","id":"alice"}', 'Answer prose CORE-3?', '[]'::jsonb,
				        jsonb_build_object('user', 'alice', 'selected', '[]'::jsonb, 'text', $1::text, 'at', '2026-12-26T00:00:00Z'),
				        'answered', $2)
				returning id::text
			`, answerText, refsGrammarWritten).Scan(&answerAsk); err != nil {
				t.Fatalf("insert answer ask: %v", err)
			}
			if _, err := service.ReconcileRefsForms(ctx, refs.RefsFormsOwed, refs.Owed{}, newFormsLiveAhead()); err != nil {
				t.Fatalf("index fresh asks: %v", err)
			}
			partLinks := func(askID string) []string {
				t.Helper()
				rows, err := database.Pool.Query(ctx, `
					select b.type || ' ' || r.to_kind || ' ' || r.to_id
					from ask_block_refs r join ask_blocks b using (ask_id, block_id)
					where r.ask_id = $1::uuid order by 1
				`, askID)
				if err != nil {
					t.Fatalf("read part links of %s: %v", askID, err)
				}
				defer rows.Close()
				var got []string
				for rows.Next() {
					var link string
					if err := rows.Scan(&link); err != nil {
						t.Fatalf("scan part link: %v", err)
					}
					got = append(got, link)
				}
				if err := rows.Err(); err != nil {
					t.Fatalf("read part links of %s: %v", askID, err)
				}
				return got
			}
			wantOption := []string{"option issue CORE-4", "option issue CORE-6", "question issue CORE-3"}
			wantAnswer := []string{"answer issue CORE-5", "question issue CORE-3"}
			if got := partLinks(optionAsk); !slices.Equal(got, wantOption) {
				t.Fatalf("fresh option ask links = %v, want %v", got, wantOption)
			}
			if got := partLinks(answerAsk); !slices.Equal(got, wantAnswer) {
				t.Fatalf("fresh answer ask links = %v, want %v", got, wantAnswer)
			}
			requireFormsQueuesEmpty(t, database, "after fresh indexing")
			exec("restore the option's historical bare code edge", `
				insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id)
				select ask_id, block_id, node_id, 'issue', 'CORE-2'
				from ask_blocks
				where ask_id = $1::uuid and type = 'option' and position = 1`, optionAsk)
			exec("restore the answer's historical bare code edge", `
				insert into ask_block_refs (ask_id, block_id, from_node, to_kind, to_id)
				select ask_id, block_id, node_id, 'issue', 'CORE-2'
				from ask_blocks
				where ask_id = $1::uuid and type = 'answer' and position is not null`, answerAsk)
			if got := issueBacklinks(t, database, "CORE-2"); got["CORE-2"] != 2 {
				t.Fatalf("historical backlinks = %v, want CORE-2=2", got)
			}
			row.run(t, ctx, database, service, optionAsk, answerAsk)

			expectedOption := slices.Clone(wantOption)
			expectedAnswer := slices.Clone(wantAnswer)
			wantCORE2 := 0
			if slices.Contains(row.want, "option_core2") {
				expectedOption = append(expectedOption, "option issue CORE-2")
				slices.Sort(expectedOption)
				wantCORE2++
			}
			if slices.Contains(row.want, "answer_core2") {
				expectedAnswer = append(expectedAnswer, "answer issue CORE-2")
				slices.Sort(expectedAnswer)
				wantCORE2++
			}
			if got := partLinks(optionAsk); !slices.Equal(got, expectedOption) {
				t.Fatalf("option ask part links = %v, want %v", got, expectedOption)
			}
			if got := partLinks(answerAsk); !slices.Equal(got, expectedAnswer) {
				t.Fatalf("answer ask part links = %v, want %v", got, expectedAnswer)
			}
			counts := issueBacklinks(t, database, "CORE-2", "CORE-3", "CORE-4", "CORE-5", "CORE-6")
			if counts["CORE-2"] != wantCORE2 || counts["CORE-3"] != 2 || counts["CORE-4"] != 1 || counts["CORE-5"] != 1 || counts["CORE-6"] != 1 {
				t.Fatalf("backlinks = %v, want CORE-2=%d CORE-3=2 CORE-4=1 CORE-5=1 CORE-6=1", counts, wantCORE2)
			}
			if !citesIssue(t, database, "ask", optionAsk, "CORE-3") || !citesIssue(t, database, "ask", answerAsk, "CORE-3") {
				t.Fatalf("question refs missing CORE-3: option=%v answer=%v", refsFrom(t, database, "ask", optionAsk), refsFrom(t, database, "ask", answerAsk))
			}
			var catchUpDone bool
			if err := database.Pool.QueryRow(ctx, `select done_at is not null from refs_one_source_ask_catchup_cursor`).Scan(&catchUpDone); err != nil {
				t.Fatalf("read catch-up completion: %v", err)
			}
			if !catchUpDone {
				t.Fatal("catch-up cursor did not record completion")
			}
		})
	}
}

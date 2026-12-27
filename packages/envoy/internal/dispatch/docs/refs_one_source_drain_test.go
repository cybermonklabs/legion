package docs

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

// requireFormsQueuesEmpty fails unless each queue the forms duty drains holds no row but a message's,
// which the duty leaves to the release before. The queues are named here rather than read from
// newFormsDuty, so a queue the duty stops draining stays checked.
func requireFormsQueuesEmpty(t *testing.T, database *store.Store, when string) {
	t.Helper()
	for _, queue := range []string{
		"refs_forms_owed", "refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed",
		"refs_one_source_owed", "refs_decisions_forms_seed_owed", "refs_one_source_seed_owed",
	} {
		owed := owedRowsOf(t, database, queue)
		maps.DeleteFunc(owed, func(row string, _ time.Time) bool { return strings.HasPrefix(row, "message ") })
		if len(owed) != 0 {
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

// writeMessageByTheRuleBefore writes and indexes a message as the release before does while the
// bridge does not stand yet, then makes its comment as the copy does, with the message's edges and
// what it still owes, and answers its id. A comment the bridge made at the insert would owe the forms
// queue a row of its own, which no comment of the copy owes once the message is indexed.
func writeMessageByTheRuleBefore(t *testing.T, database *store.Store, service *Service) string {
	t.Helper()
	ctx := context.Background()
	const body = "Run `CORE-3` now."
	bridge := func(state string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `alter table messages `+state+` trigger write_comment_of_message`); err != nil {
			t.Fatalf("%s the bridge's trigger on messages: %v", state, err)
		}
	}
	bridge("disable")
	message := createRawMessage(t, database, body)
	bridge("enable")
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
	if err := storetest.IndexBaseMessage(ctx, tx, message, refsGrammarWritten, service.origins,
		storetest.BaseMessageMention{BlockID: "b1", Kind: "mentions", ToKind: "issue", ToID: "CORE-3"},
	); err != nil {
		t.Fatalf("index the message's blocks as the rule before does: %v", err)
	}
	if _, err := tx.Exec(ctx, `select message_comments_make(array[$1::uuid])`, message); err != nil {
		t.Fatalf("make the message's comment as the copy does: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the message's block index: %v", err)
	}
	citing := citingRows(t, database, "CORE-3")
	for _, want := range []string{
		"refs message " + message, "message_block_refs " + message,
		"refs comment " + message, "comment_block_refs " + message,
	} {
		if !slices.Contains(citing, want) {
			t.Fatalf("the rule before's index of the message left %v citing CORE-3, want %q", citing, want)
		}
	}
	return message
}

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

			message := writeMessageByTheRuleBefore(t, database, service)
			relayed := oneSourceOwedRows(t, database)
			wantRelayed := []string{}
			if row.relay {
				wantRelayed = []string{"comment " + message, "message " + message}
			}
			if got := slices.Sorted(maps.Keys(relayed)); !slices.Equal(got, wantRelayed) {
				t.Fatalf("the one source queue holds %v after the release before settled its message, want %v", got, wantRelayed)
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
			want := [][]string{byRule.head, byRule.message}
			if !row.seed || !row.drain {
				want = append(want, byRule.ask, byRule.code)
			}
			if !row.relay || !row.drain {
				want = append(want, byRule.moved)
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
			message := writeMessageByTheRuleBefore(t, database, service)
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
			want := edgeSet(byRule.head, byRule.message)
			if !row.rebuild {
				want = edgeSet(byRule.head, byRule.ask, byRule.code, byRule.moved, byRule.message)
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

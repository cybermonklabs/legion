//go:build testhooks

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
	"github.com/sjawhar/envoy/internal/testwait"
)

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
// wrote for it.
type oneSourceStored struct {
	database *store.Store
	service  *Service
	oneSourceTexts
}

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

	runFormsDutyToItsEnd(ctx, t, service)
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

	writeEdgesOfTheRuleBefore(t, database, service, stored.oneSourceTexts)
	requireFormsQueuesEmpty(t, database, "after the rule before's edges were written")
	if counts := issueBacklinks(t, database, "CORE-2", "CORE-3"); counts["CORE-2"] != 2 || counts["CORE-3"] != 2 {
		t.Fatalf("the backlinks before the release are %v, want CORE-2 cited twice (the document's block and the ask's part) and CORE-3 twice (the paragraph and the comment's block)", counts)
	}
	exec("put the seed's cursor back at the start", storedBeforeTheRelease)
	return stored
}

// runFormsDutyToItsEnd ticks the forms duty until a tick asks for its idle wait. The parts of the one source step share
// 500 ms of real time, so on a busy machine a tick can leave texts owed and asks for the next one at once.
func runFormsDutyToItsEnd(ctx context.Context, t *testing.T, service *Service) {
	t.Helper()
	duty := newFormsDuty()
	testwait.Until(t, "the forms duty to index every text that it owes", func() (time.Duration, bool) {
		wait := service.refsFormsTick(ctx, duty)
		return wait, wait == BlockIndexReconcileInterval
	})
}

// requireFormsQueuesEmpty fails unless each queue the forms duty drains is empty. The queues are
// named here rather than read from newFormsDuty, so a queue the duty stops draining stays checked.
func requireFormsQueuesEmpty(t *testing.T, database *store.Store, when string) {
	t.Helper()
	owed := map[string]map[string]time.Time{}
	for _, queue := range []string{
		"refs_forms_owed", "refs_decisions_forms_owed", "refs_store_forms_owed", "refs_result_forms_owed",
		"refs_one_source_owed", "refs_decisions_forms_seed_owed", "refs_one_source_seed_owed",
	} {
		if rows := owedRowsOf(t, database, queue); len(rows) != 0 {
			owed[queue] = rows
		}
	}
	if len(owed) != 0 {
		t.Fatalf("the forms queues hold %v %s, want each empty", owed, when)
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

// writeCommentByTheRuleBefore writes a comment as the release before writes it during the roll and
// answers its id: its insert owes the forms queue; its index writes its block's edge to the key it
// writes bare in a code span, as that release's index reads the whole grammar with no code rule
// (refs.IndexItem over mentions.Mentions, which refs.Reader.Mentions reads less text.Indexed); and
// its settle clears every queue that release knows, which the relay of the forms queue's delete
// owes the one source queue.
func writeCommentByTheRuleBefore(t *testing.T, stored oneSourceStored) string {
	t.Helper()
	database, ctx := stored.database, context.Background()
	const body = "Run `CORE-3` now."
	comment := createRawComment(t, database, body)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the comment's block index: %v", err)
	}
	defer tx.Rollback(ctx)
	origins := stored.service.origins
	located, err := mentions.Mentions(body, origins, refs.NewReader(ctx, tx, model.Actor{Kind: "user", ID: "alice"}, "comment", comment, origins))
	if err != nil {
		t.Fatalf("read the comment's mentions as the rule before does: %v", err)
	}
	if _, err := refs.IndexItem(ctx, tx, refs.ItemComment, comment, body, origins, refsGrammarWritten, located, nil); err != nil {
		t.Fatalf("index the comment's blocks as the rule before does: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the comment's block index: %v", err)
	}
	for _, statement := range []string{
		`with grammar as (delete from refs_grammar_owed where kind = 'comment' and id = $1::uuid)
		 delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`,
		`with seed as (delete from refs_decisions_forms_seed_owed where kind = 'comment' and id = $1::uuid),
		      decisions as (delete from refs_decisions_forms_owed where kind = 'comment' and id = $1::uuid),
		      stored as (delete from refs_store_forms_owed where kind = 'comment' and id = $1::uuid)
		 delete from refs_result_forms_owed where kind = 'comment' and id = $1::uuid`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, comment); err != nil {
			t.Fatalf("settle the comment as the release before does (%s): %v", statement, err)
		}
	}
	if citing := citingRows(t, database, "CORE-3"); !slices.Contains(citing, "block comment "+comment) {
		t.Fatalf("the rule before's index of the comment left %v citing CORE-3, want the comment's block among them", citing)
	}
	return comment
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

			// A comment the release before writes during the roll, after the seed.
			during := writeCommentByTheRuleBefore(t, stored)
			relayed := oneSourceOwedRows(t, database)
			if _, owed := relayed["comment "+during]; owed != row.relay || len(relayed) > 1 {
				t.Fatalf("the one source queue holds %v after the release before settled its comment, want the comment owed = %t", relayed, row.relay)
			}

			if row.drain {
				runFormsDutyToItsEnd(ctx, t, service)
			} else {
				for _, drain := range newFormsDuty().drains {
					service.formsDrainPass(ctx, drain, 0, clock.Real())
				}
			}

			byRule := edgesByRule(stored.oneSourceTexts)
			want := [][]string{byRule.head}
			if !row.seed || !row.drain {
				want = append(want, byRule.ask, byRule.code)
			}
			if !row.relay || !row.drain {
				want = append(want, []string{"CORE-3 block comment " + during})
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
				t.Fatalf("after the ticks CORE-3 counts %d backlinks, want none: every source writes it bare in code", counts["CORE-3"])
			}
			fence := holderOf(t, service, stored.notes, "dispatch://CORE-4")
			if !slices.ContainsFunc(blockPairsOf(t, database, stored.notes), func(pair blockPair) bool {
				return pair.BlockID == fence && pair.ToKind == "issue" && pair.ToID == "CORE-4"
			}) {
				t.Fatalf("the document's blocks hold %#v, want the fenced block %s citing CORE-4: an address in code is a reference", blockPairsOf(t, database, stored.notes), fence)
			}
			if row.drain {
				requireFormsQueuesEmpty(t, database, "after the ticks")
				return
			}
			live := slices.Sorted(maps.Keys(oneSourceOwedRows(t, database)))
			bootstrap := slices.Sorted(maps.Keys(oneSourceSeedOwedRows(t, database)))
			wantBootstrap := []string{"artifact " + stored.notes, "ask " + stored.ask, "comment " + stored.comment}
			slices.Sort(wantBootstrap)
			if !slices.Equal(live, []string{"comment " + during}) || !slices.Equal(bootstrap, wantBootstrap) {
				t.Fatalf("without the one source drain the live queue owes %v and the bootstrap queue %v, want the relayed comment (%s) and the seeded texts (%v) still owed",
					live, bootstrap, during, wantBootstrap)
			}
		})
	}
}

// Edges stored by the rule before converge to the one source rule through rebuild-refs too, with
// no drain of this change's queues: refs.RebuildAll re-reads every source's own edges by this
// build's rule and owes every document, comment, message and ask a block index, and the block-index
// reconciliation (ReconcileBlockIndex) rewrites each one's block edges. After both every source
// holds the one source rule's edges and no other (oneSourceEdges.head), the comment written by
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
			during := writeCommentByTheRuleBefore(t, stored)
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
			byRule := edgesByRule(stored.oneSourceTexts)
			want := edgeSet(byRule.head)
			if !row.rebuild {
				want = edgeSet(byRule.head, byRule.ask, byRule.code, []string{"CORE-3 block comment " + during})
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

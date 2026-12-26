package refs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errBacklinkStopped = errors.New("the check stopped the worker here")

var (
	backlinkAlice  = model.Actor{Kind: "user", ID: "alice"}
	backlinkBob    = model.Actor{Kind: "user", ID: "bob"}
	backlinkCarol  = model.Actor{Kind: "user", ID: "carol"}
	backlinkNobody = model.Actor{}
)

var backlinkReaders = []model.Actor{backlinkAlice, backlinkBob, backlinkCarol, backlinkNobody}

const (
	backlinkAliceMadeBy = `{"kind":"user","id":"alice"}`
	backlinkBobMadeBy   = `{"kind":"user","id":"bob"}`
	backlinkCarolMadeBy = `{"kind":"user","id":"carol"}`
)

func newBacklinkSeed(t *testing.T, database *store.Store) markSeed {
	t.Helper()
	seed := newMarkSeed(t, database)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('comment_block', $1, 'paragraph', 'author', 'live', now(), $2, 0),
		       ('issue', 'ACME-3', 'issue', 'author', 'live', now(), $3, 0)
	`, itemBlockNodeID(ItemComment, seed.items[ItemComment][0], "b1"), backlinkAliceMadeBy, backlinkBobMadeBy); err != nil {
		t.Fatalf("reserve the seed's nodes for their authors: %v", err)
	}
	return seed
}

func backlinkTestBuild(name string) *backlinkBuild {
	build := *thisBacklinkBuild()
	build.statement += " /* " + name + " */"
	return &build
}

func registerBacklinkTestDefinition(t *testing.T, database *store.Store, build *backlinkBuild) BacklinkDefinition {
	t.Helper()
	definition, differ, err := registerBacklinkDefinition(context.Background(), database.Pool, build)
	if err != nil || len(differ) > 0 {
		t.Fatalf("register a backlink count definition: %v (unverifiable: %q)", err, differ)
	}
	return definition
}

func newBacklinkWorker(t *testing.T, database *store.Store, name string) *BacklinkWorker {
	t.Helper()
	definition := registerBacklinkTestDefinition(t, database, backlinkTestBuild(name))
	return &BacklinkWorker{Pool: database.Pool, Definition: definition.ID, Process: "backlink-test",
		Logger: slog.New(slog.DiscardHandler), build: definition.build}
}

func markIDsAbove(t *testing.T, q store.Queryer, after int64) []int64 {
	t.Helper()
	rows, err := q.Query(context.Background(), `select id from issue_backlink_marks where id > $1 order by id`, after)
	if err != nil {
		t.Fatalf("read the raw marks above %d: %v", after, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the raw marks above %d: %v", after, err)
	}
	return ids
}

func backlinkOwed(t *testing.T, q store.Queryer, definition string) (untaken, issueMarks int64) {
	t.Helper()
	return refstest.BacklinkOwed(t, q, definition)
}

func settleBacklinks(t *testing.T, database *store.Store, workers ...*BacklinkWorker) BacklinkPass {
	t.Helper()
	var total BacklinkPass
	definitions := make([]string, 0, len(workers))
	for _, worker := range workers {
		definitions = append(definitions, worker.Definition)
	}
	refstest.SettleBacklinks(t, database.Pool, func(ctx context.Context) error {
		for _, worker := range workers {
			pass, err := worker.Pass(ctx)
			if err != nil {
				return fmt.Errorf("definition %s: %w", worker.Definition, err)
			}
			total.Taken, total.Counted, total.Skipped = total.Taken+pass.Taken, total.Counted+pass.Counted, total.Skipped+pass.Skipped
		}
		return nil
	}, definitions...)
	return total
}

var errBacklinkTaken = errors.New("the check stopped the pass after its take")

func takeBacklinks(t *testing.T, worker *BacklinkWorker) {
	t.Helper()
	ctx := context.Background()
	hook := worker.at
	defer func() { worker.at = hook }()
	worker.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
		if hook != nil {
			if err := hook(ctx, point, tx, issue); err != nil {
				return err
			}
		}
		if point == backlinkTakeAfterCommit {
			return errBacklinkTaken
		}
		return nil
	}
	for {
		if untaken, _ := backlinkOwed(t, worker.Pool, worker.Definition); untaken == 0 {
			return
		}
		if _, err := worker.Pass(ctx); !errors.Is(err, errBacklinkTaken) {
			t.Fatalf("take the marks of definition %s: its pass answered %v, want it stopped after its take", worker.Definition, err)
		}
	}
}

func baseBacklinkCount(t *testing.T, q store.Queryer, key string, credential any) int {
	t.Helper()
	return refstest.BacklinkCount(t, q, key, credential)
}

func storedBacklinkParts(t *testing.T, q store.Queryer, key, definition string) map[string]int {
	t.Helper()
	return refstest.StoredBacklinkParts(t, q, key, definition)
}

func backlinkPartOf(t *testing.T, q store.Queryer, who model.Actor) string {
	t.Helper()
	author, _ := refstest.BacklinkReaderParts(t, q, VisibilityArg(who))
	return author.Key
}

func backlinkReads(q store.Queryer) refstest.BacklinkReads[model.Actor] {
	return refstest.BacklinkReads[model.Actor]{
		Credential: VisibilityArg,
		Stored: func(ctx context.Context, issue, definition string, who model.Actor) (int, bool, error) {
			read, err := ReadStoredBacklinkCount(ctx, q, issue, BacklinkDefinition{ID: definition}, who)
			return read.Count, read.Stored, err
		},
	}
}

func requireBacklinkCountsAreQ(t *testing.T, database *store.Store, definition string, readers []model.Actor, issues ...string) {
	t.Helper()
	refstest.RequireBacklinkCountsAreQ(t, database.Pool, backlinkReads(database.Pool), definition, readers, issues...)
}

func requireBacklinkQChanged(t *testing.T, database *store.Store, issue string, credential any, before int) {
	t.Helper()
	if after := baseBacklinkCount(t, database.Pool, issue, credential); after == before {
		t.Fatalf("the write left %s's Q(%v) at %d: the check would hold nothing that moved", issue, credential, before)
	}
}

func commitBacklinkWrite(t *testing.T, database *store.Store, write func(tx pgx.Tx)) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	write(tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
}

func requireTheWriteMovesQ(t *testing.T, tx pgx.Tx, issue string, by int, write func()) {
	t.Helper()
	before := baseBacklinkCount(t, tx, issue, nil)
	write()
	if after := baseBacklinkCount(t, tx, issue, nil); after != before+by {
		t.Fatalf("the write moves %s's Q(NULL) from %d to %d, want it moved by %+d", issue, before, after, by)
	}
}

func requireTheWorkerKeepsQ(t *testing.T, prepare func(t *testing.T, database *store.Store, seed markSeed), write func(t *testing.T, tx pgx.Tx, seed markSeed)) {
	t.Helper()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	if prepare != nil {
		prepare(t, database, seed)
	}
	worker := newBacklinkWorker(t, database, "definition")
	settleBacklinks(t, database, worker)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) { write(t, tx, seed) })
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

func theWorkerKeepsQOf(t *testing.T, relation string) {
	t.Helper()
	for index, c := range markCases(markSeed{items: map[ItemKind][2]string{}})[relation] {
		if c.name == "update of an uncounted column" {
			continue
		}
		t.Run(c.name, func(t *testing.T) {
			requireTheWorkerKeepsQ(t, nil, func(t *testing.T, tx pgx.Tx, seed markSeed) {
				before := baseBacklinkCount(t, tx, "ACME-4", nil)
				markCases(seed)[relation][index].write(t, tx)
				if relation == "refs" && c.name == "insert" {
					if after := baseBacklinkCount(t, tx, "ACME-4", nil); after != before+1 {
						t.Fatalf("the insert moves ACME-4's Q(NULL) from %d to %d, want one more", before, after)
					}
				}
			})
		})
	}
	t.Run("truncate", func(t *testing.T) {
		requireTheWorkerKeepsQ(t, nil, func(t *testing.T, tx pgx.Tx, _ markSeed) {
			statement := `truncate ` + relation + ` cascade`
			if relation == "refs" {
				statement = `truncate refs`
			}
			execFixture(t, tx, statement, statement)
		})
	})
}

func TestTheWorkerKeepsQOfArtifacts(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "artifacts")
}

func TestTheWorkerKeepsQOfAskBlockRefs(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "ask_block_refs")
}

func TestTheWorkerKeepsQOfAskBlocks(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "ask_blocks")
}

func TestTheWorkerKeepsQOfBlockRefs(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "block_refs")
}

func TestTheWorkerKeepsQOfCommentBlockRefs(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "comment_block_refs")
}

func TestTheWorkerKeepsQOfCommentBlocks(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "comment_blocks")
}

func TestTheWorkerKeepsQOfDocumentBlocks(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "document_blocks")
}

func TestTheWorkerKeepsQOfGraphNodes(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "graph_nodes")
}

func TestTheWorkerKeepsQOfGraphTuples(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "graph_tuples")
}

func TestTheWorkerKeepsQOfIssueLinks(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "issue_links")
}

func TestTheWorkerKeepsQOfIssues(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "issues")
}

func TestTheWorkerKeepsQOfMessageBlockRefs(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "message_block_refs")
}

func TestTheWorkerKeepsQOfMessageBlocks(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "message_blocks")
}

func TestTheWorkerKeepsQOfRefs(t *testing.T) {
	t.Parallel()
	theWorkerKeepsQOf(t, "refs")
}

func TestTheWorkerKeepsQOfOtherWrites(t *testing.T) {
	t.Parallel()
	t.Run("partitioned-copy", func(t *testing.T) {
		requireTheWorkerKeepsQ(t, func(t *testing.T, database *store.Store, _ markSeed) {
			partitionedRefs(t, database, "refs_partitioned_issues", "refs_partitioned_others")
		}, func(t *testing.T, tx pgx.Tx, seed markSeed) {
			before := lastMark(t, tx)
			execFixture(t, tx, "cite ACME-4 through the parent", `
				insert into refs_partitioned (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')
			`, seed.comment)
			execFixture(t, tx, "cite ACME-2 straight into the leaf", `
				insert into refs_partitioned_issues (from_kind, from_id, to_kind, to_id, kind) values ('ask', 'asked', 'issue', 'ACME-2', 'mentions')
			`)
			if marks := readMarks(t, tx, before); len(marks) != 2 {
				t.Fatalf("the writes into the partitioned copy left\n%s\nwant a mark of each", marksText(marks))
			}
		})
	})
	t.Run("artifacts-cascade", func(t *testing.T) {
		requireTheWorkerKeepsQ(t, nil, func(t *testing.T, tx pgx.Tx, seed markSeed) {
			execFixture(t, tx, "delete the spec, with its blocks and their links", `delete from artifacts where id = $1::uuid`, seed.specID)
		})
	})
	t.Run("copy", func(t *testing.T) {
		requireTheWorkerKeepsQ(t, nil, func(t *testing.T, tx pgx.Tx, seed markSeed) {
			ctx := context.Background()
			for _, copied := range []struct {
				table   string
				columns []string
				rows    [][]any
			}{
				{"refs", []string{"from_kind", "from_id", "to_kind", "to_id", "kind"}, [][]any{{"comment", seed.comment, "issue", "ACME-4", "mentions"}}},
				{"issues", []string{"key", "project_key", "number", "title", "parent_key", "created_by", "rank"},
					[][]any{{"ACME-8", "ACME", 8, "Copied", "ACME-2", backlinkAliceMadeBy, "U"}}},
				{"issue_links", []string{"issue_key", "kind", "target_key"}, [][]any{{"ACME-4", "blocked_by", "ACME-5"}}},
			} {
				if _, err := tx.CopyFrom(ctx, pgx.Identifier{copied.table}, copied.columns, pgx.CopyFromRows(copied.rows)); err != nil {
					t.Fatalf("copy into %s: %v", copied.table, err)
				}
			}
		})
	})
	t.Run("citing-node-state", func(t *testing.T) {
		const constraint = "c0157a1e-0000-4000-8000-000000000001"
		requireTheWorkerKeepsQ(t, func(t *testing.T, database *store.Store, _ markSeed) {
			commitBacklinkWrite(t, database, func(tx pgx.Tx) {
				execFixture(t, tx, "store a constraint", `
					insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ('constraint', $1, 'constraint', 'project', 'live', now(), $2, 0)
				`, constraint, backlinkAliceMadeBy)
				execFixture(t, tx, "place the constraint under ACME-4", `
					insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
					values ('constraint', $1, 'part_of', 'issue', 'ACME-4', now(), $2, 0)
				`, constraint, backlinkAliceMadeBy)
			})
		}, func(t *testing.T, tx pgx.Tx, _ markSeed) {
			requireTheWriteMovesQ(t, tx, "ACME-4", -1, func() {
				execFixture(t, tx, "state the constraint gone", `update graph_nodes set state = 'gone' where kind = 'constraint' and id = $1`, constraint)
			})
		})
	})
	t.Run("citing-node-visibility", func(t *testing.T) {
		requireTheWorkerKeepsQ(t, nil, func(t *testing.T, tx pgx.Tx, seed markSeed) {
			execFixture(t, tx, "reserve the spec's citing block for carol", `
				update graph_nodes set visibility = 'author', made_by = $2 where kind = 'block' and id = $1
			`, seed.specBlock, backlinkCarolMadeBy)
		})
	})
}

// A node every reader sees is reserved for carol, its new author, by one write of its graph_nodes
// row alone, and the stored count of the issue it links into follows: one less to every reader but
// carol, and her own part stored, so her count stays. The nodes, each a kind of source the write
// reaches its issue from by a path of its own: a document that cites the issue in its own row of
// refs, a document the issue holds, and a block of a message and of an ask that cites it. One
// database holds the four, each on a write of its own.
func TestTheWorkerFollowsANodeReservedForItsAuthor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	cases := []struct{ name, issue, kind, id, supertag string }{
		{"citing-document", "ACME-4", "artifact", seed.notesRef, "doc"},
		{"held-document", "ACME-1", "artifact", seed.specRef, "doc"},
		{"citing-message-block", "ACME-2", ItemMessage.BlockKind(), itemBlockNodeID(ItemMessage, seed.items[ItemMessage][0], "b1"), "paragraph"},
		{"citing-ask-block", "ACME-2", ItemAsk.BlockKind(), itemBlockNodeID(ItemAsk, seed.items[ItemAsk][0], "b1"), "paragraph"},
	}
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "cite ACME-4 from the notes", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('artifact', $1, 'issue', 'ACME-4', 'mentions')
		`, seed.notesID)
		for _, c := range cases {
			execFixture(t, tx, "store the node of the "+c.name, `
				insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
				values ($1, $2, $3, 'project', 'live', now(), $4, 0)
			`, c.kind, c.id, c.supertag, backlinkAliceMadeBy)
		}
	})
	worker := newBacklinkWorker(t, database, "definition")
	settleBacklinks(t, database, worker)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			commitBacklinkWrite(t, database, func(tx pgx.Tx) {
				requireTheWriteMovesQ(t, tx, c.issue, -1, func() {
					execFixture(t, tx, "reserve the node for carol", `
						update graph_nodes set visibility = 'author', made_by = $3 where kind = $1 and id = $2
					`, c.kind, c.id, backlinkCarolMadeBy)
				})
			})
			settleBacklinks(t, database, worker)
			requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, c.issue)
		})
	}
}

func backlinkSettledSeed(t *testing.T, definition string) (*store.Store, markSeed, *BacklinkWorker) {
	t.Helper()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	worker := newBacklinkWorker(t, database, definition)
	settleBacklinks(t, database, worker)
	return database, seed, worker
}

func citeFromTheComment(t *testing.T, database *store.Store, seed markSeed, issue string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', $2, 'mentions')
	`, seed.comment, issue); err != nil {
		t.Fatalf("cite %s from the seed's comment: %v", issue, err)
	}
}

//nolint:paralleltest // HoldBacklinkIssues changes the hold every worker in this process reads.
func TestHeldMarksDoNotConsumeTheWorkersBatch(t *testing.T) {
	ctx := context.Background()
	database, worker := filledFillSeed(t)
	worker.countBatch = 2
	HoldBacklinkIssues([]string{"ACME-3", "ACME-1"})
	t.Cleanup(func() { ReleaseBacklinkIssues() })
	for _, issue := range []string{"ACME-3", "ACME-1", "ACME-5"} {
		markBacklinkIssue(t, database, issue)
	}
	takeBacklinks(t, worker)
	if tag, err := database.Pool.Exec(ctx, `
		update issue_backlink_issue_marks set at = '2026-12-01 00:00:00+00'::timestamptz
			+ case issue_key when 'ACME-3' then interval '0 seconds' when 'ACME-1' then interval '1 second' else interval '2 seconds' end
		where definition_id = $1
	`, worker.Definition); err != nil || tag.RowsAffected() != 3 {
		t.Fatalf("order the three issue marks: %v (%d rows)", err, tag.RowsAffected())
	}
	var committed []string
	worker.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point == backlinkCountAfterCommit {
			committed = append(committed, issue)
		}
		return nil
	}
	check := func(want []string, skipped int, owed []string) {
		t.Helper()
		committed = nil
		pass, err := worker.Pass(ctx)
		if err != nil {
			t.Fatalf("count the unheld debt: %v", err)
		}
		if !slices.Equal(committed, want) || pass.Counted != len(want) || pass.Skipped != skipped {
			t.Errorf("pass committed %v, counted %d and skipped %d; want %v and %d skipped", committed, pass.Counted, pass.Skipped, want, skipped)
		}
		if got := issuesMarked(t, database, worker.Definition); !slices.Equal(got, owed) {
			t.Errorf("remaining issue marks = %v, want %v", got, owed)
		}
	}
	check([]string{"ACME-5"}, 2, []string{"ACME-1", "ACME-3"})
	if !ReleaseBacklinkIssues("ACME-3") {
		t.Fatal("ACME-3 was not held")
	}
	check([]string{"ACME-3"}, 1, []string{"ACME-1"})
	if !ReleaseBacklinkIssues() {
		t.Fatal("ACME-1 was not held")
	}
	check([]string{"ACME-1"}, 0, nil)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// A change of a node's visibility and a new link from that node commit one after the other,
// in either order, with a take of the marks between them,
// and the stored counts are Q after the worker settles. Taken first, the visibility's node mark
// reaches no issue, since the node links into none yet, and the link's own mark names its issue.
func TestVisibilityAndLinkInEitherOrder(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"visibility-first", "link-first"} {
		// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
		t.Run(order, func(t *testing.T) {
			database := storetest.Open(t)
			seed := newBacklinkSeed(t, database)
			item := seed.items[ItemComment][1]
			node := itemBlockNodeID(ItemComment, item, "b1")
			commitBacklinkWrite(t, database, func(tx pgx.Tx) {
				insertItemBlock(t, tx, ItemComment, item, "b1", 0)
				execFixture(t, tx, "store the block's node", `
					insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
					values ('comment_block', $1, 'paragraph', 'project', 'live', now(), $2, 0)
				`, node, backlinkCarolMadeBy)
			})
			worker := newBacklinkWorker(t, database, "definition")
			settleBacklinks(t, database, worker)
			visibility := func() {
				commitBacklinkWrite(t, database, func(tx pgx.Tx) {
					execFixture(t, tx, "reserve the block for carol", `update graph_nodes set visibility = 'author' where kind = 'comment_block' and id = $1`, node)
				})
			}
			link := func() {
				commitBacklinkWrite(t, database, func(tx pgx.Tx) { insertItemBlockRef(t, tx, ItemComment, item, "b1", "issue", "ACME-4") })
			}
			public, carol := baseBacklinkCount(t, database.Pool, "ACME-4", nil), baseBacklinkCount(t, database.Pool, "ACME-4", VisibilityArg(backlinkCarol))
			first, second := visibility, link
			if order == "link-first" {
				first, second = link, visibility
			}
			first()
			takeBacklinks(t, worker)
			second()
			settleBacklinks(t, database, worker)
			requireBacklinkQChanged(t, database, "ACME-4", VisibilityArg(backlinkCarol), carol)
			if now := baseBacklinkCount(t, database.Pool, "ACME-4", nil); now != public {
				t.Fatalf("the link and the reservation move ACME-4's Q(NULL) from %d to %d: a link only carol sees adds to no one else's", public, now)
			}
			requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
		})
	}
}

func TestNodeMarkLeavesALockedIssueItsMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "cite ACME-4 from the spec's block too", `
			insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
			values ($1::uuid, 'b1', $2, 'issue', 'ACME-4', 'mentions', 1)
		`, seed.specID, seed.specBlock)
	})
	worker := newBacklinkWorker(t, database, "definition")
	settleBacklinks(t, database, worker)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the claim's holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if tag, err := holder.Exec(ctx, `select 1 from issue_backlink_count_claims where issue_key = 'ACME-2' for update`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold ACME-2's claim: %v (%d rows)", err, tag.RowsAffected())
	}
	public := baseBacklinkCount(t, database.Pool, "ACME-2", nil)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "reserve the spec's block for carol", `
			update graph_nodes set visibility = 'author', made_by = $2 where kind = 'block' and id = $1
		`, seed.specBlock, backlinkCarolMadeBy)
	})
	requireBacklinkQChanged(t, database, "ACME-2", nil, public)
	pass, err := worker.Pass(ctx)
	if err != nil {
		t.Fatalf("the pass with ACME-2's claim held: %v", err)
	}
	if pass.Counted != 1 || pass.Skipped != 1 {
		t.Errorf("the pass with ACME-2's claim held counted %d and skipped %d, want ACME-4 counted and ACME-2 skipped", pass.Counted, pass.Skipped)
	}
	var owed []string
	rows, err := database.Pool.Query(ctx, `select distinct issue_key from issue_backlink_issue_marks where definition_id = $1 order by 1`, worker.Definition)
	if err == nil {
		owed, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if err != nil {
		t.Fatalf("read the issue marks left: %v", err)
	}
	if !slices.Equal(owed, []string{"ACME-2"}) {
		t.Errorf("with ACME-2's claim held the definition owes %q, want ACME-2 alone", owed)
	}
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-4")
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let ACME-2's claim go: %v", err)
	}
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// A write into ACME-2 commits while the worker counts ACME-2, stopped after its count, and does
// not wait for it. The count stores what its snapshot held and leaves the write's mark, which the next
// pass takes and counts, so the stored count is Q once the worker settles.
func TestWriteDuringCountStaysOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, seed, worker := backlinkSettledSeed(t, "definition")
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "mark ACME-2", `select issue_backlink_mark_issues(array['ACME-2'], 'check')`)
	})
	before := storedBacklinkParts(t, database.Pool, "ACME-2", worker.Definition)
	public := baseBacklinkCount(t, database.Pool, "ACME-2", nil)
	wrote := false
	worker.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point != backlinkCountAfterCount || issue != "ACME-2" || wrote {
			return nil
		}
		wrote = true
		done := make(chan error, 1)
		go func() {
			_, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-2', 'mentions')`, seed.comment)
			done <- err
		}()
		return testwait.Receive(t, "the write into ACME-2 to commit while the worker counts it", done)
	}
	if _, err := worker.Pass(ctx); err != nil {
		t.Fatalf("the pass during which the write commits: %v", err)
	}
	if !wrote {
		t.Fatal("the pass never counted ACME-2")
	}
	requireBacklinkQChanged(t, database, "ACME-2", nil, public)
	if after := storedBacklinkParts(t, database.Pool, "ACME-2", worker.Definition); !maps.Equal(after, before) {
		t.Errorf("the count whose snapshot came before the write stored %v, want the parts that snapshot holds, %v", after, before)
	}
	if untaken, _ := backlinkOwed(t, database.Pool, worker.Definition); untaken != 1 {
		t.Errorf("after the count the definition has %d raw marks it has not taken, want the write's one", untaken)
	}
	worker.at = nil
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// TestWriteBegunBeforeTheMarkReadCommittedAfter holds the take's snapshot to the marks committed
// before it: a write whose transaction began, and wrote its row and its mark, before the worker
// read the marks, and committed after a later write and after that read, leaves its mark untaken
// by that pass, though its id is below the one the pass took; the next pass takes it, and the
// stored count is Q once the worker settles.
func TestWriteBegunBeforeTheMarkReadCommittedAfter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, seed, worker := backlinkSettledSeed(t, "definition")
	early, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the early write: %v", err)
	}
	defer func() { _ = early.Rollback(ctx) }()
	execFixture(t, early, "cite ACME-4 in the early write", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')`, seed.comment)
	earlyMark := lastMark(t, early)
	citeFromTheComment(t, database, seed, "ACME-5")
	laterMark := lastMark(t, database.Pool)
	pass, err := worker.Pass(ctx)
	if err != nil {
		t.Fatalf("the pass while the early write is open: %v", err)
	}
	if pass.Taken != 1 {
		t.Errorf("the pass while the early write is open took %d raw marks, want the later write's one", pass.Taken)
	}
	if err := early.Commit(ctx); err != nil {
		t.Fatalf("commit the early write: %v", err)
	}
	if earlyMark >= laterMark {
		t.Fatalf("the early write's mark %d is not below the later write's %d", earlyMark, laterMark)
	}
	if untaken, _ := backlinkOwed(t, database.Pool, worker.Definition); untaken != 1 {
		t.Errorf("after the early write's commit the definition has %d raw marks it has not taken, want the early write's one", untaken)
	}
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

type backlinkHold struct {
	standing    chan struct{}
	freed       chan struct{}
	once        sync.Once
	releaseOnce sync.Once
}

func newBacklinkHold() *backlinkHold {
	return &backlinkHold{standing: make(chan struct{}), freed: make(chan struct{})}
}

func (h *backlinkHold) stand() {
	h.once.Do(func() { close(h.standing) })
	<-h.freed
}

func (h *backlinkHold) release() { h.releaseOnce.Do(func() { close(h.freed) }) }

// TestTwoWorkersNeverCountOneIssueAtOnce holds the claim: two workers over one database never
// count one issue at once. One worker of a definition stands just after its claim of ACME-2; a
// second worker of the same definition passes meanwhile and skips ACME-2, reaching no count of
// it, and once the first is let go both settle to Q. two-definitions holds the same of workers of
// two definitions: B skips ACME-2 while A holds it, B's issue mark of it stays and B stores no
// part of it, and after A's release B counts it, each definition's stored count Q(NULL).
// n-fill-passes-in-one-process holds it of one process's fill with N = 4 passes and its mark loop:
// over a new definition with 8 issues to fill and writes marking 2 of them, the 4 fill passes
// stand at the gate after their claims while the mark loop passes, skipping the marked issue a
// fill pass holds; no two passes, of the fill or the mark loop, are ever inside one issue's claim
// at once, and once the worker settles each issue's stored count is Q(NULL).
func TestTwoWorkersNeverCountOneIssueAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var inside atomic.Int32
	overlapped := atomic.Bool{}
	counting := func(worker *BacklinkWorker, hold *backlinkHold) {
		worker.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if issue != "ACME-2" {
				return nil
			}
			switch point {
			case backlinkCountAfterClaim:
				if inside.Add(1) > 1 {
					overlapped.Store(true)
				}
				if hold != nil {
					hold.stand()
				}
			case backlinkCountAfterCommit:
				inside.Add(-1)
			}
			return nil
		}
	}
	hold := newBacklinkHold()
	database, seed, first := backlinkSettledSeed(t, "definition")
	second := &BacklinkWorker{Pool: database.Pool, Definition: first.Definition, Process: "backlink-test-second", Logger: first.Logger}
	counting(first, hold)
	counting(second, nil)
	citeFromTheComment(t, database, seed, "ACME-2")
	done := make(chan error, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		hold.release()
		testwait.Receive(t, "the first worker's pass to finish during cleanup", finished)
	})
	go func() {
		defer close(finished)
		_, err := first.Pass(ctx)
		done <- err
	}()
	testwait.Receive(t, "the first worker to claim ACME-2", hold.standing)
	pass, err := second.Pass(ctx)
	if err != nil {
		t.Fatalf("the second worker's pass: %v", err)
	}
	if pass.Skipped != 1 || pass.Counted != 0 {
		t.Errorf("the second worker's pass counted %d and skipped %d while the first holds ACME-2, want ACME-2 skipped", pass.Counted, pass.Skipped)
	}
	hold.release()
	if err := testwait.Receive(t, "the first worker's pass to end", done); err != nil {
		t.Fatalf("the first worker's pass: %v", err)
	}
	settleBacklinks(t, database, first, second)
	if overlapped.Load() {
		t.Error("two workers counted ACME-2 at once")
	}
	requireBacklinkCountsAreQ(t, database, first.Definition, backlinkReaders)

	// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
	t.Run("two-definitions", func(t *testing.T) {
		hold := newBacklinkHold()
		database, seed, a := backlinkSettledSeed(t, "definition-a")
		b := newBacklinkWorker(t, database, "definition-b")
		a.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if point == backlinkCountAfterClaim && issue == "ACME-2" {
				hold.stand()
			}
			return nil
		}
		citeFromTheComment(t, database, seed, "ACME-2")
		done := make(chan error, 1)
		finished := make(chan struct{})
		t.Cleanup(func() {
			hold.release()
			testwait.Receive(t, "definition A's pass to finish during cleanup", finished)
		})
		go func() {
			defer close(finished)
			_, err := a.Pass(ctx)
			done <- err
		}()
		testwait.Receive(t, "definition A's worker to claim ACME-2", hold.standing)
		pass, err := b.Pass(ctx)
		if err != nil {
			t.Fatalf("definition B's pass: %v", err)
		}
		if pass.Skipped != 1 || pass.Counted != 0 {
			t.Errorf("definition B's pass counted %d and skipped %d while A holds ACME-2, want ACME-2 skipped", pass.Counted, pass.Skipped)
		}
		if _, issueMarks := backlinkOwed(t, database.Pool, b.Definition); issueMarks != 1 {
			t.Errorf("definition B holds %d issue marks while A holds ACME-2, want its mark of ACME-2", issueMarks)
		}
		if parts := storedBacklinkParts(t, database.Pool, "ACME-2", b.Definition); len(parts) != 0 {
			t.Errorf("definition B stored %v of ACME-2 while A held it", parts)
		}
		hold.release()
		if err := testwait.Receive(t, "definition A's pass to end", done); err != nil {
			t.Fatalf("definition A's pass: %v", err)
		}
		settleBacklinks(t, database, a, b)
		requireBacklinkCountsAreQ(t, database, a.Definition, backlinkReaders)
		requireBacklinkCountsAreQ(t, database, b.Definition, backlinkReaders, "ACME-2")
	})

	t.Run("n-fill-passes-in-one-process", func(t *testing.T) {
		database := newFillSeed(t)
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			createFillIssue(t, tx, "ACME-7")
			createFillIssue(t, tx, "ACME-8")
		})
		dropBacklinkMarks(t, database)
		fill := newBacklinkWorker(t, database, "definition")
		marks := &BacklinkWorker{Pool: database.Pool, Definition: fill.Definition, Process: "backlink-test-marks", Logger: fill.Logger, build: fill.build}
		commitBacklinkWrite(t, database, func(tx pgx.Tx) {
			comment := createReferenceComment(t, tx, "ACME-1")
			for _, key := range []string{"ACME-2", "ACME-8"} {
				execFixture(t, tx, "cite "+key, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', $2, 'mentions')`, comment, key)
			}
		})
		var mu sync.Mutex
		claims := map[string]int{}
		var overlaps []string
		watch := func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			mu.Lock()
			defer mu.Unlock()
			switch point {
			case backlinkCountAfterClaim:
				if claims[issue]++; claims[issue] > 1 {
					overlaps = append(overlaps, issue)
				}
			case backlinkCountAfterCommit:
				claims[issue]--
			}
			return nil
		}
		marks.at = watch
		gate := holdFillPasses(fill, func(string) bool { return false }, watch)
		run := startFillRound(t, fill, 4, gate.open)
		held := gate.awaitStanding(t, 4, run)
		pass, err := marks.Pass(ctx)
		if err != nil {
			t.Fatalf("the mark loop's pass while 4 fill passes stand at the gate: %v", err)
		}
		if !slices.Contains(held, "ACME-2") || pass.Skipped == 0 {
			t.Errorf("with 4 fill passes at the gate holding %q, the mark loop's pass counted %d issues and skipped %d, want ACME-2, which a write marked, held and skipped",
				held, pass.Counted, pass.Skipped)
		}
		gate.open()
		run.wait(t)
		settleBacklinks(t, database, marks)
		mu.Lock()
		if len(overlaps) > 0 {
			t.Errorf("two passes were inside the claim of %q at once", overlaps)
		}
		mu.Unlock()
		for n := 1; n <= 8; n++ {
			key := fmt.Sprintf("ACME-%d", n)
			if parts, want := storedBacklinkParts(t, database.Pool, key, fill.Definition), baseBacklinkCount(t, database.Pool, key, nil); parts[""] != want {
				t.Errorf("%s stores %v, want its first part Q(NULL), %d", key, parts, want)
			}
		}
		requireBacklinkCountsAreQ(t, database, fill.Definition, backlinkReaders)
	})
}

func exportedSnapshot(t *testing.T, database *store.Store) (string, pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatalf("begin the snapshot's transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var name string
	if err := tx.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&name); err != nil {
		t.Fatalf("export the snapshot: %v", err)
	}
	return name, tx
}

func snapshotXmin(t *testing.T, q store.Queryer) string {
	t.Helper()
	var xmin string
	if err := q.QueryRow(context.Background(), `select pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&xmin); err != nil {
		t.Fatalf("read the snapshot's xmin: %v", err)
	}
	return xmin
}

// A count pass of ACME-2 run in a snapshot taken before a write into ACME-2
// committed, after another worker has counted ACME-2 with that write, is refused and stores
// nothing, and the later count stands. same-xmin-different-writes holds it where the two
// snapshots have the same xmin, which an open transaction holds back, and still differ by the
// write: a check of the xmin would let the earlier one through. fill-pass holds it of a fill pass,
// whose slot statement, the first of its transaction, took its snapshot: held after that statement
// and before its claim (backlinkFillAfterSlot) while a write cites the issue it took, ACME-3, and
// another worker counts ACME-3 with the write and commits, the pass is refused at its claim and
// stores nothing, and the other worker's count stands.
func TestAnEarlierSnapshotNeverReplacesALaterCount(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, pinned bool) {
		ctx := context.Background()
		database, seed, later := backlinkSettledSeed(t, "definition")
		if pinned {
			holdBack, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds the xmin back: %v", err)
			}
			defer func() { _ = holdBack.Rollback(ctx) }()
			if _, err := holdBack.Exec(ctx, `select pg_current_xact_id()`); err != nil {
				t.Fatalf("give the transaction that holds the xmin back its id: %v", err)
			}
		}
		var snapshot, earlierXmin, laterXmin string
		later.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
			if point == backlinkCountAfterClaim && issue == "ACME-2" {
				laterXmin = snapshotXmin(t, tx)
			}
			return nil
		}
		for attempt := 0; ; attempt++ {
			var earlierTx pgx.Tx
			snapshot, earlierTx = exportedSnapshot(t, database)
			earlierXmin = snapshotXmin(t, earlierTx)
			if _, err := database.Pool.Exec(ctx, `
				insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-2', 'mentions')
			`, fmt.Sprintf("%s-%d", seed.comment, attempt)); err != nil {
				t.Fatalf("cite ACME-2: %v", err)
			}
			settleBacklinks(t, database, later)
			if !pinned || laterXmin == earlierXmin {
				break
			}
			if attempt == 20 {
				t.Fatalf("over %d writes the later count's snapshot never had the earlier one's xmin (last %s and %s)", attempt+1, laterXmin, earlierXmin)
			}
			_ = earlierTx.Rollback(ctx)
		}
		counted := storedBacklinkParts(t, database.Pool, "ACME-2", later.Definition)
		earlier := &BacklinkWorker{Pool: database.Pool, Definition: later.Definition, Process: "backlink-test-earlier", Logger: later.Logger}
		earlier.at = func(ctx context.Context, point backlinkPoint, tx pgx.Tx, issue string) error {
			if point == backlinkCountBegun {
				_, err := tx.Exec(ctx, `set transaction snapshot '`+snapshot+`'`)
				return err
			}
			return nil
		}
		stored, err := earlier.count(ctx, "ACME-2")
		if err != nil {
			t.Fatalf("the count in the earlier snapshot: %v", err)
		}
		if stored {
			t.Error("the count in the snapshot taken before the write stored a count over the later one")
		}
		if parts := storedBacklinkParts(t, database.Pool, "ACME-2", later.Definition); !maps.Equal(parts, counted) {
			t.Errorf("after the earlier snapshot's count ACME-2's parts are %v, want the later count's %v", parts, counted)
		}
		requireBacklinkCountsAreQ(t, database, later.Definition, backlinkReaders)
	}
	run(t, false)
	// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
	t.Run("same-xmin-different-writes", func(t *testing.T) {
		run(t, true)
	})
	t.Run("fill-pass", func(t *testing.T) {
		database := newFillSeed(t)
		var comment string
		commitBacklinkWrite(t, database, func(tx pgx.Tx) { comment = createReferenceComment(t, tx, "ACME-1") })
		fill := newBacklinkWorker(t, database, "definition")
		other := &BacklinkWorker{Pool: database.Pool, Definition: fill.Definition, Process: "backlink-test-other", Logger: fill.Logger, build: fill.build}
		before := baseBacklinkCount(t, database.Pool, "ACME-3", nil)
		var counted map[string]int
		held, claimed := false, false
		fill.at = func(_ context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
			if issue != "ACME-3" {
				return nil
			}
			switch point {
			case backlinkFillAfterSlot:
				if held {
					return nil
				}
				held = true
				ctx := context.Background()
				if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-3', 'mentions')`, comment); err != nil {
					return fmt.Errorf("cite ACME-3 while the fill pass stands after its slot: %w", err)
				}
				stored, err := other.count(ctx, "ACME-3")
				if err != nil || !stored {
					return fmt.Errorf("the other worker's count of ACME-3 stored %t: %v", stored, err)
				}
				counted = storedBacklinkParts(t, database.Pool, "ACME-3", fill.Definition)
			case backlinkCountAfterClaim:
				claimed = true
			}
			return nil
		}
		fillRound(t, fill)
		if !held {
			t.Fatal("the fill never stood between its slot and its claim of ACME-3")
		}
		if claimed {
			t.Error("the fill pass claimed ACME-3 in a snapshot taken before the other worker's count of it committed")
		}
		requireBacklinkQChanged(t, database, "ACME-3", nil, before)
		if parts := storedBacklinkParts(t, database.Pool, "ACME-3", fill.Definition); !maps.Equal(parts, counted) || parts[""] == before {
			t.Errorf("after the fill ACME-3's parts are %v, want the other worker's count with the write, %v", parts, counted)
		}
		fill.at = nil
		settleBacklinks(t, database, fill)
		requireBacklinkCountsAreQ(t, database, fill.Definition, backlinkReaders)
	})
}

// A write into ACME-2 that every reader sees commits after the worker has counted
// ACME-2's first part and before it counts alice's. Counted in two snapshots, alice's part would
// take the write in and the first part would not; counted in one, the pass stores the parts of
// the snapshot before the write, the write's mark is left, and the next pass stores Q.
func TestCommitBetweenPublicAndPrivateCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, seed, worker := backlinkSettledSeed(t, "definition")
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "mark ACME-2", `select issue_backlink_mark_issues(array['ACME-2'], 'check')`)
	})
	before := storedBacklinkParts(t, database.Pool, "ACME-2", worker.Definition)
	if len(before) != 2 {
		t.Fatalf("ACME-2's stored parts are %v, want its first part and alice's", before)
	}
	wrote := false
	worker.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point == backlinkCountAfterPublicPart && issue == "ACME-2" && !wrote {
			wrote = true
			citeFromTheComment(t, database, seed, "ACME-2")
		}
		return nil
	}
	if _, err := worker.Pass(ctx); err != nil {
		t.Fatalf("the pass between whose parts the write commits: %v", err)
	}
	if !wrote {
		t.Fatal("the pass never counted ACME-2's first part")
	}
	if after := storedBacklinkParts(t, database.Pool, "ACME-2", worker.Definition); !maps.Equal(after, before) {
		t.Errorf("the pass stored ACME-2's parts %v, want the parts of its one snapshot, %v", after, before)
	}
	worker.at = nil
	settleBacklinks(t, database, worker)
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

// After a write into ACME-2, a worker is stopped by a fault at one point of a pass, and then a
// new worker of the same definition
// completes. Stopped in a distribution before its commit, or in a take before its commit, the raw
// mark is untaken by the definition and no issue mark of it exists; after the take's commit, the
// mark is taken and its debt is the definition's issue mark of ACME-2. Stopped in a count before
// its commit, after its count or after it stored and deleted, every issue mark it read remains,
// and a second connection sees neither the new counts nor the deletions, there and after the stop;
// after the commit it sees both. In each, once the new worker completes, every stored count is Q,
// and on ACME-2, which the seed's node reserved for alice cites, the first part is Q(NULL),
// alice's part Q(alice) − Q(NULL) and alice's stored read Q(alice).
func TestWorkerStopsAtEachPoint(t *testing.T) {
	t.Parallel()
	for _, point := range []backlinkPoint{
		backlinkDistributeBeforeCommit, backlinkTakeAfterMarkRead, backlinkTakeAfterExpansion, backlinkTakeAfterCommit,
		backlinkCountAfterCount, backlinkCountAfterStoreAndDelete, backlinkCountAfterCommit,
	} {
		// Subtests run in turn, since CI's cap on a test's time counts a parallel subtest's wait for a slot.
		t.Run(string(point), func(t *testing.T) {
			ctx := context.Background()
			database, seed, first := backlinkSettledSeed(t, "definition")
			before := storedBacklinkParts(t, database.Pool, "ACME-2", first.Definition)
			marked := lastMark(t, database.Pool)
			citeFromTheComment(t, database, seed, "ACME-2")
			written := markIDsAbove(t, database.Pool, marked)
			if len(written) != 1 {
				t.Fatalf("the write left the raw marks %v, want one", written)
			}
			issueMarks := func() int {
				var n int
				if err := database.Pool.QueryRow(ctx, `
					select count(*) from issue_backlink_issue_marks where definition_id = $1 and issue_key = 'ACME-2' and mark_id = $2
				`, first.Definition, written[0]).Scan(&n); err != nil {
					t.Fatalf("read ACME-2's issue marks: %v", err)
				}
				return n
			}
			taken := func() bool {
				marks := markIDsAbove(t, database.Pool, written[0]-1)
				return (len(marks) == 0 || marks[0] != written[0]) && definitionMarkRows(t, database.Pool, first.Definition, written[0]) == 0
			}
			unseen := func(where string) {
				if parts := storedBacklinkParts(t, database.Pool, "ACME-2", first.Definition); !maps.Equal(parts, before) {
					t.Errorf("%s a second connection reads ACME-2's parts %v, want the parts before the count, %v", where, parts, before)
				}
				if n := issueMarks(); n != 1 {
					t.Errorf("%s a second connection reads %d issue marks of ACME-2's write, want it", where, n)
				}
			}
			reached := false
			first.at = func(ctx context.Context, at backlinkPoint, _ pgx.Tx, issue string) error {
				if at != point {
					return nil
				}
				reached = true
				switch point {
				case backlinkCountAfterCount, backlinkCountAfterStoreAndDelete:
					unseen("before the count's commit")
				case backlinkCountAfterCommit:
					if parts := storedBacklinkParts(t, database.Pool, "ACME-2", first.Definition); maps.Equal(parts, before) {
						t.Errorf("after the count's commit a second connection reads ACME-2's parts as they were before the write, %v", parts)
					}
					if n := issueMarks(); n != 0 {
						t.Errorf("after the count's commit a second connection reads %d issue marks of ACME-2's write, want none", n)
					}
				}
				return errBacklinkStopped
			}
			if _, err := first.Pass(ctx); !errors.Is(err, errBacklinkStopped) {
				t.Fatalf("the pass stopped at %s answered %v, want the stop", point, err)
			}
			if !reached {
				t.Fatalf("the pass never reached %s", point)
			}
			switch point {
			case backlinkDistributeBeforeCommit, backlinkTakeAfterMarkRead, backlinkTakeAfterExpansion:
				if taken() {
					t.Errorf("the pass stopped at %s, before its take's commit, left the raw mark taken", point)
				}
				if _, n := backlinkOwed(t, database.Pool, first.Definition); n != 0 {
					t.Errorf("the pass stopped at %s, before its take's commit, left %d issue marks", point, n)
				}
			case backlinkTakeAfterCommit:
				if !taken() {
					t.Error("the take stopped after its commit left the raw mark untaken")
				}
				if n := issueMarks(); n != 1 {
					t.Errorf("the take stopped after its commit left %d issue marks of ACME-2's write, want its debt", n)
				}
			case backlinkCountAfterCount, backlinkCountAfterStoreAndDelete:
				unseen("after the stop")
			}
			next := &BacklinkWorker{Pool: database.Pool, Definition: first.Definition, Process: "backlink-test-next", Logger: first.Logger}
			settleBacklinks(t, database, next)
			requireBacklinkCountsAreQ(t, database, next.Definition, backlinkReaders)
			public, alice := baseBacklinkCount(t, database.Pool, "ACME-2", nil), baseBacklinkCount(t, database.Pool, "ACME-2", VisibilityArg(backlinkAlice))
			parts := storedBacklinkParts(t, database.Pool, "ACME-2", next.Definition)
			if aliceKey := backlinkPartOf(t, database.Pool, backlinkAlice); parts[""] != public || parts[aliceKey] != alice-public || alice == public {
				t.Errorf("ACME-2's parts are %v, want %q %d and alice's %q %d", parts, "", public, aliceKey, alice-public)
			}
			read, err := ReadStoredBacklinkCount(ctx, database.Pool, "ACME-2", BacklinkDefinition{ID: next.Definition}, backlinkAlice)
			if err != nil || !read.Stored || read.Count != alice {
				t.Errorf("alice's stored read of ACME-2 is %+v (%v), want Q(alice) = %d", read, err, alice)
			}
		})
	}
}

// TestABurstOfMarksMakesFewerCounts holds the spec's "a burst of marks on one issue makes one
// count": 100 writes into ACME-4, each committed alone, leave 100 raw marks, and the worker
// counts ACME-4 fewer times than that, by its own count of its counts, and stores Q.
func TestABurstOfMarksMakesFewerCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _, worker := backlinkSettledSeed(t, "definition")
	marked := lastMark(t, database.Pool)
	for n := range 100 {
		if _, err := database.Pool.Exec(ctx, `
			insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')
		`, fmt.Sprintf("burst-%d", n)); err != nil {
			t.Fatalf("write %d of the burst: %v", n, err)
		}
	}
	if burst := markIDsAbove(t, database.Pool, marked); len(burst) != 100 {
		t.Fatalf("the burst left %d raw marks, want 100", len(burst))
	}
	counts := 0
	worker.at = func(ctx context.Context, point backlinkPoint, _ pgx.Tx, issue string) error {
		if point == backlinkCountAfterCommit && issue == "ACME-4" {
			counts++
		}
		return nil
	}
	pass := settleBacklinks(t, database, worker)
	if counts == 0 || counts >= 100 || pass.Counted >= 100 {
		t.Errorf("the worker counted ACME-4 %d times (%d counts in all) for 100 marks, want at least once and fewer than 100", counts, pass.Counted)
	}
	requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders)
}

const backlinkWokenWithin = 2 * time.Second

func requireWokenWithin(t *testing.T, what string, start time.Time) {
	t.Helper()
	took := time.Since(start)
	if took > backlinkWokenWithin {
		t.Fatalf("%s took %s, more than %s: the loops were not woken by the signal", what, took.Round(time.Millisecond), backlinkWokenWithin)
	}
	t.Logf("%s took %s, within %s", what, took.Round(time.Millisecond), backlinkWokenWithin)
}

func startBacklinkLoop(t *testing.T, loop func(ctx context.Context)) uint64 {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	ids, done := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(done)
		ids <- goroutinetest.ID()
		loop(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "a backlink loop to return", done)
	})
	return testwait.Receive(t, "a backlink loop to start", ids)
}

func untilBacklinkLoopWaits(t *testing.T, id uint64, what string) {
	t.Helper()
	header := fmt.Sprintf("goroutine %d [select", id)
	testwait.Eventually(t, what, func() bool {
		return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool { return strings.HasPrefix(trace, header) })
	})
}

func backlinkIssuesOwing(t *testing.T, q store.Queryer, definition string) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select distinct issue_key collate "C" from issue_backlink_issue_marks where definition_id = $1 order by 1
	`, definition)
	if err != nil {
		t.Fatalf("read the issues %s owes a mark of: %v", definition, err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the issues %s owes a mark of: %v", definition, err)
	}
	return issues
}

// TestANewDefinitionWakesTheMarkLoopAndTheFill holds the registration's wake: a process whose mark
// loop and fill run while it holds no definition, each standing in its wait, with marks owed (the
// fill's seed's, and a write's that cites ACME-4), comes to hold one (Refresh), and within
// backlinkWokenWithin of it the definition owes no mark and its fill has started. A loop that
// started under the definition only at a tick of a timer would not have begun by then. The fill's
// end is not held to the bound: a round that finds its last issues held by the mark loop's claims
// counts nothing and waits for the pass that counted them (RunBacklinkFill). Once it has ended,
// every stored count is Q.
//
//nolint:paralleltest // it holds the loops to backlinkWokenWithin, a wall-clock bound the parallel tests' load could make them miss.
func TestANewDefinitionWakesTheMarkLoopAndTheFill(t *testing.T) {
	ctx := context.Background()
	database := newFillSeed(t)
	identity := newBacklinkIdentity(database.Pool, "backlink-test", slog.New(slog.DiscardHandler), thisBacklinkBuild())
	marks := startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkMarks(ctx, identity, nil, nil, nil) })
	fill := startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkFill(ctx, identity, 1) })
	untilBacklinkLoopWaits(t, marks, "the mark loop, its process holding no definition, to wait")
	untilBacklinkLoopWaits(t, fill, "the fill, its process holding no definition, to wait")
	before := baseBacklinkCount(t, database.Pool, "ACME-4", nil)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "cite ACME-4", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-4', 'mentions')`,
			createReferenceComment(t, tx, "ACME-1"))
	})
	requireBacklinkQChanged(t, database, "ACME-4", nil, before)

	registered := time.Now()
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the process's definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process holds no definition after its registration")
	}
	testwait.Until(t, "the definition to owe no mark and its fill to start", func() (string, bool) {
		untaken, issueMarks := backlinkOwed(t, database.Pool, definition.ID)
		started, _ := fillTimes(t, database, definition.ID)
		return fmt.Sprintf("%d raw marks untaken, %d issue marks, the fill started at %s", untaken, issueMarks, started),
			untaken == 0 && issueMarks == 0 && !started.IsZero()
	})
	requireWokenWithin(t, "the definition's marks and the start of its fill, from its registration", registered)
	testwait.Until(t, "the definition's fill to end", func() (string, bool) {
		_, ended := fillTimes(t, database, definition.ID)
		return fmt.Sprintf("the fill ended at %s", ended), !ended.IsZero()
	})
	requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
}

// TestAWriteTheFillHoldsIsCountedOnceItsRoundEnds holds the wake at a claim's end: the fill stands
// before the commit of its count of ACME-3, the first of its order, holding ACME-3's claim
// (HoldBacklinkCount), while a write that cites ACME-3 commits; the mark loop then takes the
// write's mark, and its pass skips ACME-3 and counts every other issue it owes. Let go, the fill
// commits the count its snapshot held, without the write, and ends its round, and within
// backlinkWokenWithin of the release the mark loop has counted ACME-3 again, with the write, and
// owes nothing. A loop that passed again only at a tick of a timer would not have by then.
//
//nolint:paralleltest // it holds a count through HoldBacklinkCount, a package variable every worker of the test process reads, and the mark loop to backlinkWokenWithin, a wall-clock bound the parallel tests' load could make it miss.
func TestAWriteTheFillHoldsIsCountedOnceItsRoundEnds(t *testing.T) {
	ctx := context.Background()
	database := newFillSeed(t)
	var comment string
	commitBacklinkWrite(t, database, func(tx pgx.Tx) { comment = createReferenceComment(t, tx, "ACME-1") })
	identity := newBacklinkIdentity(database.Pool, "backlink-test", slog.New(slog.DiscardHandler), thisBacklinkBuild())
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the process's definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process holds no definition after its registration")
	}
	hold, err := HoldBacklinkCount("ACME-3")
	if err != nil {
		t.Fatalf("hold the count of ACME-3: %v", err)
	}
	t.Cleanup(func() { ReleaseBacklinkCount() })
	startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkFill(ctx, identity, 1) })
	testwait.Receive(t, "the fill to stand before the commit of its count of ACME-3", hold.Standing())
	before := baseBacklinkCount(t, database.Pool, "ACME-3", nil)
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'ACME-3', 'mentions')
	`, comment); err != nil {
		t.Fatalf("cite ACME-3 while the fill holds its count: %v", err)
	}
	requireBacklinkQChanged(t, database, "ACME-3", nil, before)

	startBacklinkLoop(t, func(ctx context.Context) { RunBacklinkMarks(ctx, identity, nil, nil, nil) })
	testwait.Until(t, "the mark loop's pass to skip ACME-3 and count every other issue it owes", func() (string, bool) {
		untaken, _ := backlinkOwed(t, database.Pool, definition.ID)
		owing := backlinkIssuesOwing(t, database.Pool, definition.ID)
		return fmt.Sprintf("%d raw marks untaken, issue marks of %v", untaken, owing), untaken == 0 && slices.Equal(owing, []string{"ACME-3"})
	})
	if parts := storedBacklinkParts(t, database.Pool, "ACME-3", definition.ID); len(parts) != 0 {
		t.Fatalf("ACME-3 stores %v while the fill holds its count, want none", parts)
	}

	if !ReleaseBacklinkCount() {
		t.Fatal("the release found no count held")
	}
	released := time.Now()
	want := baseBacklinkCount(t, database.Pool, "ACME-3", nil)
	testwait.Until(t, "ACME-3 to be counted with the write and owe no mark", func() (string, bool) {
		parts := storedBacklinkParts(t, database.Pool, "ACME-3", definition.ID)
		owing := backlinkIssuesOwing(t, database.Pool, definition.ID)
		return fmt.Sprintf("ACME-3 stores %v, issue marks of %v", parts, owing), len(owing) == 0 && parts[""] == want
	})
	requireWokenWithin(t, "the count of ACME-3 with the write, from the release of the fill's count", released)
	requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders)
}

type backlinkMarkClockPool struct {
	BacklinkPool
	at, began time.Time
}

func (p *backlinkMarkClockPool) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "public.issue_backlink_issues_owed(") {
		sql = strings.Replace(sql, "pg_catalog.clock_timestamp()", fmt.Sprintf("$%d::timestamptz", len(args)+1), 1)
		now := p.at
		if !p.began.IsZero() {
			now = now.Add(time.Since(p.began))
		}
		args = append(args, now)
	}
	return p.BacklinkPool.Query(ctx, sql, args...)
}

func onBacklinkMarkClock(t *testing.T, identity *BacklinkIdentity, at time.Time, check func(t *testing.T, pool *backlinkMarkClockPool, wake chan<- struct{})) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		pool := &backlinkMarkClockPool{BacklinkPool: identity.pool, at: at, began: time.Now()}
		identity.pool = pool
		identity.marksRegistered, identity.released = newBacklinkWake(), newBacklinkWake()
		identity.fillCommitted, identity.catalogMoved = newBacklinkWake(), newBacklinkWake()
		ctx, cancel := context.WithCancel(context.Background())
		wake, done := make(chan struct{}, 1), make(chan struct{})
		go func() {
			defer close(done)
			RunBacklinkMarks(ctx, identity, wake, nil, nil)
		}()
		defer func() {
			cancel()
			<-done
		}()
		synctest.Wait()
		check(t, pool, wake)
	})
}

func TestTheMarkLoopCountsAFreshMarkOnceItHasWaited(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seed := newBacklinkSeed(t, database)
	identity := newBacklinkIdentity(database.Pool, "backlink-test", slog.New(slog.DiscardHandler), thisBacklinkBuild())
	if err := identity.Refresh(ctx); err != nil {
		t.Fatalf("register the process's definition: %v", err)
	}
	definition, ok := identity.Current()
	if !ok {
		t.Fatal("the process holds no definition after its registration")
	}
	settleBacklinks(t, database, identity.worker(definition))
	onBacklinkMarkClock(t, identity, time.Time{}, func(t *testing.T, pool *backlinkMarkClockPool, wake chan<- struct{}) {
		before := lastMark(t, database.Pool)
		q := baseBacklinkCount(t, database.Pool, "ACME-4", nil)
		citeFromTheComment(t, database, seed, "ACME-4")
		marks := markIDsAbove(t, database.Pool, before)
		if len(marks) == 0 {
			t.Fatal("the write that cites ACME-4 left no raw mark")
		}
		pool.at, pool.began = backlinkMarkAt(t, database.Pool, marks[0]), time.Now()
		requireBacklinkQChanged(t, database, "ACME-4", nil, q)
		wake <- struct{}{}
		synctest.Wait()
		requireYoung := func() {
			t.Helper()
			if owing := backlinkIssuesOwing(t, database.Pool, definition.ID); !slices.Equal(owing, []string{"ACME-4"}) {
				t.Fatalf("before the mark's delay the loop owes %v, want ACME-4", owing)
			}
			requireStoredOffQ(t, database.Pool, "ACME-4", definition.ID, "before the mark's delay,")
		}
		requireYoung()
		synctest.Sleep(backlinkMarkDelay - time.Millisecond)
		synctest.Wait()
		requireYoung()
		synctest.Sleep(time.Millisecond)
		synctest.Wait()
		if untaken, issueMarks := backlinkOwed(t, database.Pool, definition.ID); untaken+issueMarks != 0 {
			t.Fatalf("once the mark's delay ends the loop owes %d raw marks and %d issue marks, want none", untaken, issueMarks)
		}
		requireBacklinkCountsAreQ(t, database, definition.ID, backlinkReaders, "ACME-4")
	})
}

// TestTwoMarksInsideTheMarkDelayMakeOneCount holds the worker's mark delay to its purpose, over the
// correctness seed settled, with the delay at a minute: a pass after the first mark of ACME-4 and a
// pass after the second each leave ACME-4 uncounted, and once both marks are a minute older, one
// pass counts ACME-4 once, for both, its oldest mark the first.
func TestTwoMarksInsideTheMarkDelayMakeOneCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _, worker := backlinkSettledSeed(t, "definition")
	worker.markDelay = time.Minute
	logs := &logtest.Buffer{}
	worker.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	pass := func(when string, young, counted int) {
		t.Helper()
		pass, err := worker.Pass(ctx)
		if err != nil {
			t.Fatalf("the pass %s: %v", when, err)
		}
		if pass.Taken != young || pass.Young != young || pass.Counted != counted {
			t.Fatalf("the pass %s took %d raw marks, left %d issues and counted %d, want %d taken, %d left and %d counted",
				when, pass.Taken, pass.Young, pass.Counted, young, young, counted)
		}
	}
	first := markBacklinkIssue(t, database, "ACME-4")
	pass("after the first mark", 1, 0)
	markBacklinkIssue(t, database, "ACME-4")
	pass("after the second mark", 1, 0)
	if tag, err := database.Pool.Exec(ctx, `
		update issue_backlink_issue_marks set at = at - interval '1 minute' where definition_id = $1 and issue_key = 'ACME-4'
	`, worker.Definition); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("make both marks of ACME-4 a minute older: %v (%d rows)", err, tag.RowsAffected())
	}
	pass("once both marks have waited", 0, 1)
	var lines []map[string]any
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line["msg"] == "dispatch: backlink count stored" || line["msg"] == "dispatch: backlink count unchanged" {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("the worker logged %d counts for two marks of ACME-4, want one: %v", len(lines), lines)
	}
	if oldest, err := time.Parse(time.RFC3339Nano, fmt.Sprint(lines[0]["oldest_mark_at"])); err != nil || !oldest.Equal(first.Add(-time.Minute)) {
		t.Errorf("the one count of ACME-4 names its oldest mark %v, want the first mark's, now %s (%v)", lines[0]["oldest_mark_at"], first.Add(-time.Minute), err)
	}
	if _, issueMarks := backlinkOwed(t, database.Pool, worker.Definition); issueMarks != 0 {
		t.Errorf("the one count of ACME-4 left %d issue marks, want both acknowledged", issueMarks)
	}
}

func TestAPassWaitsOnlyForTheFirstIssueItLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _, worker := backlinkSettledSeed(t, "definition")
	worker.markDelay = time.Minute
	at := time.Date(2026, time.December, 25, 12, 0, 0, 0, time.UTC)
	commitBacklinkWrite(t, database, func(tx pgx.Tx) {
		execFixture(t, tx, "mark ACME-2 30 s before ACME-5", `
			insert into issue_backlink_marks (at, relation, op, issues, nodes)
			values ($1::timestamptz - interval '30 seconds', 'check', 'check', array['ACME-2'], '[]'::jsonb),
			       ($1::timestamptz, 'check', 'check', array['ACME-5'], '[]'::jsonb)
		`, at)
	})
	worker.Pool = &backlinkMarkClockPool{BacklinkPool: database.Pool, at: at}
	pass, err := worker.Pass(ctx)
	if err != nil {
		t.Fatalf("the pass: %v", err)
	}
	if pass.Young != 2 || pass.Counted != 0 {
		t.Fatalf("the pass left %d issues and counted %d, want ACME-2 and ACME-5 left and none counted", pass.Young, pass.Counted)
	}
	if pass.Ripe <= 0 || pass.Ripe > 30*time.Second {
		t.Errorf("the pass that left ACME-2 and ACME-5 answers a wait of %s, want more than none and at most ACME-2's own, 30s: ACME-5's younger mark would have it wait about a minute", pass.Ripe)
	}
	worker.Pool = database.Pool
	if tag, err := database.Pool.Exec(context.Background(), `
		update issue_backlink_issue_marks
		set at = $2::timestamptz - case issue_key when 'ACME-2' then interval '125 milliseconds' else interval '0' end
		where definition_id = $1
	`, worker.Definition, at); err != nil || tag.RowsAffected() != 2 {
		t.Fatalf("set the two marks on the loop's clock: %v (%d rows)", err, tag.RowsAffected())
	}
	identity := newBacklinkIdentity(database.Pool, "backlink-test", slog.New(slog.DiscardHandler), worker.builtBy())
	if err := identity.Refresh(context.Background()); err != nil {
		t.Fatalf("register the loop's definition: %v", err)
	}
	onBacklinkMarkClock(t, identity, at, func(t *testing.T, _ *backlinkMarkClockPool, _ chan<- struct{}) {
		requireOwing := func(want ...string) {
			t.Helper()
			if owing := backlinkIssuesOwing(t, database.Pool, worker.Definition); !slices.Equal(owing, want) {
				t.Fatalf("the mark loop owes %v, want %v", owing, want)
			}
		}
		requireOwing("ACME-2", "ACME-5")
		synctest.Sleep(124 * time.Millisecond)
		synctest.Wait()
		requireOwing("ACME-2", "ACME-5")
		synctest.Sleep(time.Millisecond)
		synctest.Wait()
		requireOwing("ACME-5")
		synctest.Sleep(125 * time.Millisecond)
		synctest.Wait()
		requireOwing()
		requireBacklinkCountsAreQ(t, database, worker.Definition, backlinkReaders, "ACME-2", "ACME-5")
	})
}

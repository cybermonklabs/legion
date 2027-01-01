//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

const (
	textsModel  = "block-texts"
	textsCommit = "1111111111111111111111111111111111111111"
	textsWords  = "history-001 3"

	textsCheck     = "check-1"
	textsCheckText = ":::check{#check-1 when=\"before_merge\"}\nThe third item stands.\n:::"
)

// TestEachReadOfABlockTextAnswersItsVersion holds each statement of this package that asks
// document_block_history (refstest.HoldBlockTextReads). Item 3 stands in every version, and
// SeededVersions, which a person approved, deletes item 8.
func TestEachReadOfABlockTextAnswersItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := refstest.SeedBlockTexts(t, database)
	placeSeededBlocks(t, database, &documents[0])
	refstest.HoldBlockTextReads(t, database, documents, func(latest int) []refstest.BlockTextRead {
		return blockTextReads(t, database, documents[0], latest)
	})
}

// TestTheBlocksOfALargeDocumentAtACutArePickedOnce holds the two statements of blocksAtTheCutSQL to
// plans in which no node handles more rows than the history has, where one document holds far more of
// them than the others. A plan that picks the rows again for each check handles many times that.
func TestTheBlocksOfALargeDocumentAtACutArePickedOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	document := refstest.SeedBlockTexts(t, database)[0]
	const large = 800
	if _, err := database.Pool.Exec(ctx, `
		insert into document_block_texts (artifact_id, block_id, version, text)
		select $1, 'large-' || n, version, case when n % 8 = 0 then ':::check{#large-' || n || ' when="before_merge"}' || E'\n' || version || E'\n:::'
		                                        else 'Block ' || n || ' at version ' || version end
		from generate_series(1, $2::int) n cross join generate_series(1, $3::int) version`,
		document.ID, large, refstest.SeededVersions); err != nil {
		t.Fatalf("seed the large document's blocks: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the large document's blocks: %v", err)
	}
	var history float64
	if err := database.Pool.QueryRow(ctx, `select count(*) from document_block_history`).Scan(&history); err != nil {
		t.Fatalf("count the rows of the history: %v", err)
	}
	for _, read := range []struct {
		name, statement string
		blocks          int
	}{
		{"the digests of the blocks at a cut", documentkit.BlockDigestsAtTheCutStatementForTest, large + 1 + len(refstest.Kept(refstest.SeededVersions))},
		{"the texts of the checks at a cut", documentkit.CheckTextsAtTheCutStatementForTest, large / 8},
	} {
		bound, err := asof.Bind(read.statement, asof.CutAt(time.Now().Add(time.Hour)))
		if err != nil {
			t.Fatalf("bind %s: %v", read.name, err)
		}
		for _, mode := range explaintest.PlanCacheModes {
			plan := explaintest.ExplainBuffered(t, ctx, database.Pool, explaintest.Statement{SQL: bound, Args: []any{document.ID, 0}}, mode, "json")
			nodes := explaintest.Nodes(t, plan)
			if nodes[0].Rows != float64(read.blocks) {
				t.Errorf("%s under %s answers %.0f blocks, want %d", read.name, mode, nodes[0].Rows, read.blocks)
			}
			for _, node := range nodes {
				if handled := explaintest.RowsHandled([]explaintest.Node{node}); handled > history {
					t.Errorf("%s under %s: %s handles %.0f rows in %.0f loops, of a history of %.0f:\n%s",
						read.name, mode, node, handled, node.Loops, history, explaintest.Outline(t, plan))
				}
			}
		}
	}
}

func blockTextReads(t *testing.T, database *store.Store, document refstest.SeededDocument, latest int) []refstest.BlockTextRead {
	t.Helper()
	const pin = refstest.SeededVersions
	kept, dropped := refstest.SeededItem(3), refstest.SeededItem(8)
	takesKept := []string{refstest.TakeText(kept, refstest.SeededWriter(3, latest))}
	sent := func(columns func(row map[string]any) string, sql string, arguments ...any) func(context.Context, *explaintest.RecordedTx) (string, error) {
		return func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
			rows, err := tx.Query(ctx, sql, arguments...)
			if err != nil {
				return "", err
			}
			read, err := pgx.CollectRows(rows, pgx.RowToMap)
			var lines []string
			for _, row := range read {
				if line := columns(row); line != "" {
					lines = append(lines, line)
				}
			}
			slices.Sort(lines)
			return strings.Join(lines, "\n"), err
		}
	}
	atTheCut := func(statement string) string {
		bound, err := asof.Bind(statement, asof.CutAt(time.Now().Add(time.Hour)))
		if err != nil {
			t.Fatalf("bind a statement of the blocks at a cut: %v", err)
		}
		return bound
	}
	digests := []string{refstest.SeededList + ": " + refs.BlockTextSum(document.List(pin)), textsCheck + ": " + refs.BlockTextSum(textsCheckText)}
	digestTakes := []string{refstest.TakeDigest(refstest.SeededList, pin), refstest.TakeDigest(textsCheck, 2)}
	checkTakes := []string{refstest.TakeOpening(refstest.SeededList, pin), refstest.TakeOpening(textsCheck, 2), refstest.TakeText(textsCheck, 2)}
	for _, n := range refstest.Kept(pin) {
		digests = append(digests, refstest.SeededItem(n)+": "+refs.BlockTextSum(document.Item(n, pin)))
		digestTakes = append(digestTakes, refstest.TakeDigest(refstest.SeededItem(n), refstest.SeededWriter(n, pin)))
		checkTakes = append(checkTakes, refstest.TakeOpening(refstest.SeededItem(n), refstest.SeededWriter(n, pin)))
	}
	slices.Sort(digests)

	caller := model.BrowserActor("alice")
	viewer, err := access.Resolve(t.Context(), database.Pool, caller)
	if err != nil {
		t.Fatalf("resolve what alice may read: %v", err)
	}
	search := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: textsWords, Limit: searchkit.SearchDefaultLimitForTest, Who: caller.Recorded(), Viewer: viewer})
	present := searchkit.SearchKindsStatementsForTest(searchkit.SearchKindsForTest(0))
	hit := func(row map[string]any) string {
		if fmt.Sprint(row["id"]) != document.ID {
			return ""
		}
		return fmt.Sprintf("%v %v", row["kind"], row["hit_block_id"])
	}

	approved := func(row map[string]any) string {
		return fmt.Sprintf("%v@%v: %v", row["block_id"], row["version"], row["text_sha256"])
	}
	approvedArguments := []any{document.ID, pin, []string{refstest.SeededItem(1), kept, dropped}}
	approvedWant := fmt.Sprintf("%s@%d: %s\n%s@%d: %s",
		refstest.SeededItem(1), refstest.SeededWriter(1, pin), refs.BlockTextSum(document.Item(1, pin)),
		kept, refstest.SeededWriter(3, pin), refs.BlockTextSum(document.Item(3, pin)))
	approvedTakes := []string{refstest.TakeDigest(refstest.SeededItem(1), refstest.SeededWriter(1, pin)), refstest.TakeDigest(kept, refstest.SeededWriter(3, pin))}
	return []refstest.BlockTextRead{
		{
			Name:  "the blocks of a document at a cut",
			Read:  sent(func(row map[string]any) string { return fmt.Sprintf("%v: %v", row["block_id"], row["text_sha256"]) }, atTheCut(documentkit.BlockDigestsAtTheCutStatementForTest), document.ID, pin),
			Want:  strings.Join(digests, "\n"),
			Takes: digestTakes,
		},
		{
			Name:  "the checks of a document at a cut",
			Read:  sent(func(row map[string]any) string { return fmt.Sprintf("%v: %v", row["block_id"], row["text"]) }, atTheCut(documentkit.CheckTextsAtTheCutStatementForTest), document.ID, pin),
			Want:  textsCheck + ": " + textsCheckText,
			Takes: checkTakes,
		},
		{
			Name: "the covered block of a search's keyword hit",
			Read: sent(hit, searchkit.SearchStatementsKeywordForTest(present), testserver.PresentKeywordArguments(t, t.Context(), database, search)...),
			Want: "document <nil>",
		},
		{
			Name: "the covered block of a search's meaning hit",
			Read: sent(hit, searchkit.SearchStatementsMeaningEveryForTest(present), testserver.PresentMeaningArguments(t, t.Context(), database, search, apitest.QueryVector(), textsModel)...),
			Want: "document " + kept,
			Takes: []string{
				refstest.TakeText(refstest.SeededItem(1), refstest.SeededWriter(1, latest)),
				refstest.TakeText(kept, refstest.SeededWriter(3, latest)),
			},
		},
		{
			Name: "decisionEntriesRead",
			Read: sent(func(row map[string]any) string {
				for _, value := range row {
					var readings []struct {
						Block *string `json:"block_id"`
						Text  *string `json:"text"`
					}
					if body, err := json.Marshal(value); err == nil && json.Unmarshal(body, &readings) == nil &&
						len(readings) == 1 && readings[0].Block != nil {
						return *readings[0].Block + ": " + core.DerefForTest(readings[0].Text)
					}
				}
				return "no reading"
			}, issues.DecisionEntriesReadForTest(), "BHP-1", refs.VisibilityArg(model.Actor{Kind: "user", ID: "alice"}), issues.EntryFactKindsForTest, pmdoc.WaitingTypes()),
			Want:  kept + ": " + document.Item(3, latest),
			Takes: takesKept,
		},
		{Name: "approvedCheckHistorySQL", Read: sent(approved, checkkit.ApprovedCheckHistorySQLForTest, approvedArguments...), Want: approvedWant, Takes: approvedTakes},
		{Name: "approvedCheckIndexSQL", Read: sent(approved, issues.ApprovedCheckIndexSQLForTest, approvedArguments...), Want: approvedWant, Takes: approvedTakes},
		{
			Name: "indexedCheckBlock of a kept block",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				check, err := issues.IndexedCheckBlockForTest(ctx, tx, issues.CheckBlockRefForTest{ArtifactID: document.ID, BlockID: kept})
				return fmt.Sprintf("approved at %d", issues.IndexedCheckApprovalCandidateForTest(&check)), err
			},
			Want: fmt.Sprintf("approved at %d", pin),
		},
		{
			Name: "indexedCheckBlock of a dropped block",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				check, err := issues.IndexedCheckBlockForTest(ctx, tx, issues.CheckBlockRefForTest{ArtifactID: document.ID, BlockID: dropped})
				return fmt.Sprintf("approved at %d", issues.IndexedCheckApprovalCandidateForTest(&check)), err
			},
			Want: "approved at 0",
		},
		{
			Name: "fallbackMarkedVersionsSQL",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				var before, now string
				err := tx.QueryRow(ctx, checkkit.FallbackMarkedVersionsSQLForTest, []string{document.ID}, []string{kept}, []string{"acme/widgets"}, []string{textsCommit}, []int32{3}).
					Scan(nil, nil, nil, &before, &now, nil, nil, nil, nil)
				return before + "\n" + now, err
			},
			Want:  document.Item(3, 1) + "\n" + document.Item(3, 3),
			Takes: []string{refstest.TakeText(kept, 1), refstest.TakeOpening(kept, 1), refstest.TakeText(kept, 3), refstest.TakeOpening(kept, 3)},
		},
		{
			Name: "goingItemTextQuery",
			Read: sent(func(row map[string]any) string {
				passage, _, _ := strings.Cut(fmt.Sprint(row["substr"]), "\n")
				return passage
			}, going.GoingItemTextQueryForTest, []string{"document"}, []string{document.ID}, []string{refstest.SeededItem(1)}, 600, access.VisibilityArgument(*model.ServerViewer)),
			Want:  document.Item(1, latest),
			Takes: []string{refstest.TakeText(refstest.SeededItem(1), refstest.SeededWriter(1, latest))},
		},
	}
}

func placeSeededBlocks(t *testing.T, database *store.Store, document *refstest.SeededDocument) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin placing the seeded blocks: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(what, statement string, arguments ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, arguments...); err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
	}
	exec("the document's issue", `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('BHP-1', 'BHP', 1, 'Read the texts', 'todo', '{"kind":"user","id":"alice"}', 'U')`)
	if err := tx.QueryRow(ctx, `update artifacts set issue_key = 'BHP-1' where id = $1 returning ref_key`, document.ID).Scan(&document.RefKey); err != nil {
		t.Fatalf("place the document in its issue: %v", err)
	}
	exec("the check block", `insert into document_block_texts (artifact_id, block_id, version, text) values ($1, $2, 2, $3)`,
		document.ID, textsCheck, textsCheckText)
	kept := refstest.SeededItem(3)
	exec("the meaning window", `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
		values ('document_block', $1::text || '#seeded', 'A window of two items', md5($1::text), md5($1::text), $2, $3::vector, now(), $4)`,
		document.ID, textsModel, embed.Literal(apitest.QueryVector()), []string{refstest.SeededItem(1), kept})
	exec("the approval", `
		insert into artifact_reviews (artifact_id, version, state, kind, actor)
		values ($1, $2, 'approved', 'person', '{"kind":"user","id":"alice"}')`, document.ID, refstest.SeededVersions)
	exec("the project's gate", `update projects set gated_steps = '{spec}' where key = 'BHP'`)
	exec("the superseded result", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, commit_repo, verdict, negative_control, actor, ci_absent, ci_superseded)
		values ('BHP-1', 'BHP-1', $1, $2, 1, 'sha', 'tester', $3, 'acme/widgets', 'pass', 'Break it.', '{"kind":"user","id":"alice"}', true, 1)`,
		document.ID, kept, textsCommit)

	ask, reading, at := uuid.NewString(), document.RefKey+"#"+kept, time.Now()
	exec("the reading's ask", `
		insert into asks (id, issue_key, author, question) values ($1, 'BHP-1', '{"kind":"user","id":"alice"}', 'Which item?')`, ask)
	who := model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer}
	node := graphstore.Node{Visibility: graphstore.VisibilityProject, State: graphstore.StateLive, Project: "BHP", MadeAt: at, MadeBy: who, SourceEvent: graphstore.NoEvent}
	askNode, readingNode := node, node
	askNode.Kind, askNode.ID, askNode.Supertag = graphstore.KindAsk, ask, graphstore.KindAsk
	readingNode.Kind, readingNode.ID, readingNode.Supertag = refs.BlockNodeKind, reading, refs.ReadingSupertag
	if err := graphstore.Write(ctx, tx, []graphstore.Node{askNode, readingNode}, []graphstore.Tuple{{
		FromKind: refs.BlockNodeKind, FromID: reading, Kind: graphstore.TuplePartOf, ToKind: graphstore.KindAsk, ToID: ask,
		At: at, Who: who, SourceEvent: graphstore.NoEvent, Asserted: true,
	}}); err != nil {
		t.Fatalf("state the reading's node: %v", err)
	}
	exec("the reading's row", `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, node_kind, node_address)
		values ($1, $2, $3, 'reading', 'sha', 'excerpt', $4, $5, $6, $3)`,
		document.ID, kept, reading, refstest.SeededVersions, at, refs.BlockNodeKind)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seeded blocks: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `analyze`); err != nil {
		t.Fatalf("analyze the seeded blocks: %v", err)
	}
}

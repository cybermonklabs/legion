package issuetree

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

// TestEachReadOfABlockTextAnswersItsVersion holds the tree's read of a document's blocks and the read
// of a plan's words (refstest.HoldBlockTextReads). SeededVersions deletes item 8, whose row the
// index still holds, so the plan's words fall back to its excerpt until SeededEdit.
func TestEachReadOfABlockTextAnswersItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := refstest.SeedBlockTexts(t, database)
	document, items := documents[0], []int{1, 3, 8}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('BHP-1', 'BHP', 1, 'Read the texts', 'todo', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
		t.Fatalf("seed the tree's issue: %v", err)
	}
	if err := database.Pool.QueryRow(t.Context(), `update artifacts set issue_key = 'BHP-1' where id = $1 returning ref_key`,
		document.ID).Scan(&document.RefKey); err != nil {
		t.Fatalf("place the document in the tree's issue: %v", err)
	}
	for _, n := range items {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at, position)
			values ($1, $2, $3, 'requirement', '', 'the excerpt', 1, now(), $4)`,
			document.ID, refstest.SeededItem(n), document.RefKey+"#"+refstest.SeededItem(n), n); err != nil {
			t.Fatalf("seed the row of item %d: %v", n, err)
		}
	}
	refstest.HoldBlockTextReads(t, database, documents, func(latest int) []refstest.BlockTextRead {
		if _, err := database.Pool.Exec(t.Context(), `
			insert into document_block_versions (artifact_id, version, store_version) values ($1, $2, 1)
			on conflict (artifact_id) do update set version = excluded.version`, document.ID, latest); err != nil {
			t.Fatalf("index the document at version %d: %v", latest, err)
		}
		var tree, words, takes []string
		for _, n := range items {
			said := document.Item(n, latest)
			tree = append(tree, refstest.SeededItem(n)+": "+said)
			if said == "" {
				words = append(words, refstest.SeededItem(n)+": the excerpt")
				continue
			}
			words = append(words, refstest.SeededItem(n)+": "+said)
			takes = append(takes, refstest.TakeText(refstest.SeededItem(n), refstest.SeededWriter(n, latest)))
		}
		source := func(tx *explaintest.RecordedTx) *StoreSource {
			return NewStoreSource(tx, "BHP-1", model.Actor{Kind: "user", ID: "alice"}, model.Viewer{Open: true, All: true})
		}
		line := func(node displaymodel.IssueTreeNode) string {
			return strings.TrimPrefix(node.ID, document.RefKey+"#") + ": " + node.Text
		}
		return []refstest.BlockTextRead{
			{
				Name: "Children",
				Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
					children, err := source(tx).Children(ctx, []Position{{Kind: "artifact", ID: document.RefKey}}, len(items)+1)
					if err != nil {
						return "", err
					}
					var lines []string
					for _, row := range children[0].Rows {
						lines = append(lines, line(row.Node))
					}
					return strings.Join(lines, "\n"), nil
				},
				Want:  strings.Join(tree, "\n"),
				Takes: takes,
			},
			{
				Name: "PlanWords",
				Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
					var nodes []displaymodel.IssueTreeNode
					for _, n := range items {
						nodes = append(nodes, displaymodel.IssueTreeNode{Kind: "block", ID: document.RefKey + "#" + refstest.SeededItem(n)})
					}
					err := source(tx).PlanWords(ctx, nodes)
					var lines []string
					for _, node := range nodes {
						lines = append(lines, line(node))
					}
					return strings.Join(lines, "\n"), err
				},
				Want:  strings.Join(words, "\n"),
				Takes: takes,
			},
		}
	})
}

//go:build testhooks

package docs

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type indexedText struct {
	Sum, Excerpt string
	Changed      int
	ChangedAt    time.Time
}

func (d *batchedDocument) indexedTexts(t *testing.T) map[string]indexedText {
	t.Helper()
	rows, err := d.database.Pool.Query(context.Background(), `
		select block_id, text_sha256, excerpt, changed_version, changed_at from document_blocks where artifact_id = $1`, d.id)
	if err != nil {
		t.Fatalf("read the index: %v", err)
	}
	texts := map[string]indexedText{}
	var id string
	var text indexedText
	if _, err := pgx.ForEachRow(rows, []any{&id, &text.Sum, &text.Excerpt, &text.Changed, &text.ChangedAt}, func() error {
		texts[id] = text
		return nil
	}); err != nil {
		t.Fatalf("read the index: %v", err)
	}
	return texts
}

// A list added above others gives each the other marker. Without the rule, one such edit writes every list below it again.
func TestAListThatChangesOnlyItsMarkerKeepsItsRow(t *testing.T) {
	t.Parallel()
	const markdown = "- One.\n- Two.\n\n* Three.\n* Four.\n\n1. Five.\n2. Six.\n\n1) Seven.\n"
	for _, test := range []struct {
		name      string
		bound     int
		byPass    bool
		inBatches bool
	}{
		{name: "written by the version's own write", bound: 1000},
		{name: "written by one pass", bound: 1, byPass: true},
		{name: "written by a pass in batches", bound: 1, byPass: true, inBatches: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, service := batchService(t)
			d := newBatchedDocument(t, database, service, "markers", markdown)
			if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed {
				t.Fatalf("the first pass answered indexed=%t (%v)", indexed, err)
			}
			before, first := d.indexedTexts(t), d.newest()
			var lists []string
			for _, node := range first.tree.Children {
				lists = append(lists, node.ID())
			}
			service.blockIndexBound = test.bound
			added, addedNumbers := parsedNodes(t, "- New.\n"), parsedNodes(t, "1. New too.\n")
			d.edit(t, func(tree *pmdoc.Node) *pmdoc.Node {
				paragraphNodes(tree.Children[1])[0].Children = parsedNodes(t, "Another text.")[0].Children
				tree.Children = slices.Concat(added, tree.Children[:2], addedNumbers, tree.Children[2:])
				return tree
			})
			newest, reworded := d.newest(), lists[1]
			if len(lists) != 4 || newest.number != 2 {
				t.Fatalf("the document has %d lists and stands at version %d, want 4 and 2", len(lists), newest.number)
			}
			for _, list := range lists {
				if marker := func(text string) string { return strings.TrimLeft(text, "0123456789")[:1] }; marker(newest.blocks[list]) == marker(first.blocks[list]) {
					t.Fatalf("list %s keeps its marker in %q, so nothing here is tested", list, newest.blocks[list])
				}
			}
			changedAt := func(list string) (int, time.Time) {
				if list == reworded {
					return newest.number, newest.at
				}
				return first.number, first.at
			}

			if test.byPass {
				d.requireOwed(t, "after the edit")
				var texts refs.VersionTexts
				for _, list := range lists {
					block, held, err := texts.Block(ctx, database.Pool, d.id, newest.number, list)
					if err != nil || !held {
						t.Fatalf("read list %s of version %d: held %t, %v", list, newest.number, held, err)
					}
					node := model.GraphNode{ID: "CORE-1/markers#" + list, BlockID: list, Parent: &model.NodeParent{ID: d.id}, ChangedVersion: newest.number, ChangedAt: &newest.at}
					if err := refs.KeepUnchangedVersion(ctx, database.Pool, &node, block); err != nil {
						t.Fatal(err)
					}
					if version, at := changedAt(list); node.ChangedVersion != version || !node.ChangedAt.Equal(at) || node.Text != newest.blocks[list] {
						t.Errorf("while the index is owed, list %s answers version %d (%s) and %q, want version %d (%s) and %q",
							list, node.ChangedVersion, node.ChangedAt, node.Text, version, at, newest.blocks[list])
					}
				}
				if test.inBatches {
					service.blockBatchSize = 1
				}
				d.batches = 0
				if indexed, err := d.run(ctx, time.Minute); err != nil || !indexed || d.batches > 1 != test.inBatches {
					t.Fatalf("the pass answered indexed=%t (%v) after %d commits", indexed, err, d.batches)
				}
			}
			d.requireIndexed(t, "after the edit")
			after := d.indexedTexts(t)
			for _, list := range lists {
				want := before[list]
				if list == reworded {
					want = indexedText{Sum: refs.BlockTextSum(newest.blocks[list]), Excerpt: newest.blocks[list], Changed: newest.number, ChangedAt: newest.at}
				}
				if got := after[list]; got.Sum != want.Sum || got.Excerpt != want.Excerpt || got.Changed != want.Changed || !got.ChangedAt.Equal(want.ChangedAt) {
					t.Errorf("list %s has the row %+v, want %+v", list, got, want)
				}
				var recorded int
				if err := database.Pool.QueryRow(ctx, `select max(version) from document_block_texts where artifact_id = $1 and block_id = $2`, d.id, list).Scan(&recorded); err != nil {
					t.Fatal(err)
				}
				if recorded != want.Changed {
					t.Errorf("the newest text of list %s is of version %d, want %d", list, recorded, want.Changed)
				}
			}
		})
	}
}

package decisionread

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/explaintest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// TestEachReadOfABlockTextAnswersItsVersion holds the read of a decision's history, which gives the
// text of every version that wrote the block (refstest.HoldBlockTextReads). Item 3 stands in every
// version, and SeededVersions deletes item 8.
func TestEachReadOfABlockTextAnswersItsVersion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documents := refstest.SeedBlockTexts(t, database)
	document, items := documents[0], []int{3, 8}
	who := model.Actor{Kind: "user", ID: "alice", Viewer: model.ServerViewer}
	var nodes []graphstore.Node
	var kinds, ids []string
	for _, n := range items {
		id := document.RefKey + "#" + refstest.SeededItem(n)
		kinds, ids = append(kinds, refs.BlockNodeKind), append(ids, id)
		nodes = append(nodes, graphstore.Node{
			Kind: refs.BlockNodeKind, ID: id, Supertag: refs.DecisionSupertag, Visibility: graphstore.VisibilityProject,
			State: graphstore.StateLive, Project: refstest.SeededProject, MadeAt: time.Now(), MadeBy: who, SourceEvent: graphstore.NoEvent,
		})
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin stating the decisions: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := graphstore.Write(t.Context(), tx, nodes, nil); err != nil {
		t.Fatalf("state the decisions: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the decisions: %v", err)
	}
	refstest.HoldBlockTextReads(t, database, documents, func(latest int) []refstest.BlockTextRead {
		var want, takes []string
		for _, n := range items {
			for version := latest; version >= 1; version-- {
				if refstest.SeededWriter(n, version) != version {
					continue
				}
				said := document.Item(n, version)
				want = append(want, fmt.Sprintf("%s@%d: %s", refstest.SeededItem(n), version, said))
				if said != "" {
					takes = append(takes, refstest.TakeText(refstest.SeededItem(n), version))
				}
			}
		}
		return []refstest.BlockTextRead{{
			Name: "readNodes",
			Read: func(ctx context.Context, tx *explaintest.RecordedTx) (string, error) {
				held, err := readNodes(ctx, tx, who, kinds, ids)
				var lines []string
				for _, asked := range slices.Sorted(maps.Keys(held)) {
					node := held[asked]
					for _, text := range node.texts {
						said := ""
						if text.Text != nil {
							said = *text.Text
						}
						lines = append(lines, fmt.Sprintf("%s@%d: %s", node.blockID, text.Version, said))
					}
				}
				return strings.Join(lines, "\n"), err
			},
			Want:  strings.Join(want, "\n"),
			Takes: takes,
		}}
	})
}

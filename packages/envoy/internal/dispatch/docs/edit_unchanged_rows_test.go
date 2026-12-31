//go:build testhooks

package docs

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

//nolint:paralleltest // it counts the children that the writes of the whole process list (pmdoc.UpdateWork).
func TestAnEditOfOneCellDoesNotCompareTheCellsOfTheOtherRows(t *testing.T) {
	const short, long, childrenOfARow = 20, 220, 10
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("conditional=%v", conditional), func(t *testing.T) {
			listed := func(rows int) uint64 {
				var table strings.Builder
				table.WriteString("Intro.\n\n| A | B | C | D |\n| --- | --- | --- | --- |\n")
				for row := range rows {
					fmt.Fprintf(&table, "| r%dc0 | r%dc1 | r%dc2 | r%dc3 |\n", row, row, row, row)
				}
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, table.String())
				settleCurrentGeneration(t, service, artifactID)
				if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "Intro.", With: "Intro, warmed."}}, editingSession, nil); err != nil {
					t.Fatal(err)
				}
				find := fmt.Sprintf("r%dc3", rows-1)
				var precondition *model.EditPrecondition
				if conditional {
					tree := liveTree(t, service, artifactID)
					block := blockByID(tree, blockIDOfText(t, tree, find))
					token, err := nodeToken(block)
					if err != nil {
						t.Fatal(err)
					}
					precondition = &model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: block.ID(), Token: token}}}
				}
				op := model.EditOp{Op: "replace", Find: find, With: "changed"}
				from := pmdoc.UpdateWork()
				outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{op}, editingSession, precondition)
				work := pmdoc.UpdateWork() - from
				if err != nil || !outcome.Changed {
					t.Fatalf("change a cell of %d rows: outcome=%+v error=%v", rows, outcome, err)
				}
				if stored := documentText(t, service, artifactID); !strings.Contains(stored, fmt.Sprintf("| r%dc2 | changed |", rows-1)) {
					t.Fatalf("the stored table of %d rows does not hold the changed cell:\n%s", rows, stored)
				}
				return work
			}
			if grown := listed(long) - listed(short); grown > childrenOfARow*(long-short) {
				t.Errorf("%d more rows made the write list %d more children, want at most %d a row", long-short, grown, childrenOfARow)
			}
		})
	}
}

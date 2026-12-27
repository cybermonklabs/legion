package docs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAWriteThatDeletesItsOwnTextInALaterOperationLosesNothing: a write's first operation writes
// text in a paragraph and its second operation deletes that paragraph, alone or with a browser's
// keystroke in another paragraph landing between the two. The write lands, as an agent edit and a
// browser edit of other blocks both land, and its loss verdict names no operation: the text went
// with the write's own deletion, not with a concurrent change.
func TestAWriteThatDeletesItsOwnTextInALaterOperationLosesNothing(t *testing.T) {
	t.Parallel()
	const check = "a write's own deletion is no loss"
	for _, row := range []struct {
		name  string
		later func(t *testing.T, service *Service, artifactID string) model.EditOp
	}{
		{
			name: "a delete by text",
			later: func(*testing.T, *Service, string) model.EditOp {
				return model.EditOp{Op: "delete", Find: "Bravo paragraph edited."}
			},
		},
		{
			name: "a delete by block",
			later: func(t *testing.T, service *Service, artifactID string) model.EditOp {
				return model.EditOp{Op: "delete", Block: readPointBlockHolding(t, service, artifactID, "Bravo paragraph.")}
			},
		},
	} {
		for _, keystroke := range []bool{false, true} {
			name := row.name + ", alone"
			if keystroke {
				name = row.name + ", beside a browser keystroke in another paragraph"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				service, artifactID := lostEditService(t)
				later := row.later(t, service, artifactID)
				edit := startEditInFlight(t, service, artifactID, model.EditOp{
					Op: "replace", Find: "Bravo paragraph.", With: "Bravo paragraph edited.",
				})
				if keystroke {
					edit.browserWrites(t, rewritingTopLevelBlock("Alpha paragraph.", "Alpha paragraph.!"))
				}
				if _, err := service.ApplyOps(edit.ctx, artifactID, []model.EditOp{later}, lostEditAgent, nil); err != nil {
					t.Fatalf("the later operation, which deletes the first one's paragraph: %v", err)
				}
				result, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
				if lost := (*ErrEditLost)(nil); errors.As(err, &lost) {
					failAsExpectedAtBase(t, check, "TestAWriteThatDeletesItsOwnTextInALaterOperationLosesNothing/"+name,
						"the write was refused as lost (operations %v): the text it reports lost is the text its own later operation deleted", lost.Ops)
				}
				if err != nil || !result.Wrote {
					t.Fatalf("the version = %+v, %v; want the write's version written", result, err)
				}
				if err := edit.ledger.commit(context.Background()); err != nil {
					t.Fatalf("commit the write: %v", err)
				}
				edit.ledger.publish()
				lost, known := edit.ledger.LostOps(artifactID)
				if !known {
					t.Fatal("the published write holds no loss verdict, want the empty one")
				}
				if len(lost) != 0 {
					failAsExpectedAtBase(t, check, "TestAWriteThatDeletesItsOwnTextInALaterOperationLosesNothing/"+name,
						"the published write reports operations %v lost: the text it reports lost is the text its own later operation deleted", lost)
				}
				if markdown, _ := readPointVersion(t, service, artifactID, result.Version.Number); markdown != "Alpha paragraph.\n" {
					t.Errorf("the write's version renders %q, want the read point's Alpha paragraph alone", markdown)
				}
				live := documentText(t, service, artifactID)
				if strings.Contains(live, "Bravo") {
					t.Errorf("the room renders %q, want the paragraph the write deleted gone from it", live)
				}
				if keystroke && !strings.Contains(live, "Alpha paragraph.!") {
					t.Errorf("the room renders %q, want the browser's keystroke beside the write", live)
				}
			})
		}
	}
}

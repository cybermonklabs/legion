//go:build testhooks

package docs

import (
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func TestAQuestionWithAnIDIsItsTypistsWhereTheDocumentCannotBeRead(t *testing.T) {
	t.Parallel()
	const withID, withoutID = "With an id?", "Without an id?"
	question := func(text string) string {
		return ":::ask{urgency=\"med\" multiple=\"false\"}\n" + text + "\n:::\n"
	}
	bob, alice := model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "alice"}
	for _, test := range []struct {
		name          string
		typedLate     bool
		aliceAtRead   bool
		aliceAtRepair bool
		openedAtOnce  int
		withoutIDBy   model.Actor
	}{
		{name: "nobody else edits", openedAtOnce: 2, withoutIDBy: bob},
		{name: "Alice's edits outrun the repairs", aliceAtRepair: true, withoutIDBy: bob},
		{name: "Alice edits before the block ids are written", aliceAtRead: true, withoutIDBy: alice},
		{name: "Bob types after the settlement read the document", typedLate: true, withoutIDBy: bob},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Kept.\n")
			settleCurrentGeneration(t, service, artifactID)
			bobAsks := func() {
				service.addConnection(artifactID, 1, bob)
				editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					if test.aliceAtRepair {
						tree = appendBlocks(t, limitedAsk)(tree)
						emptyMalformedOption(tree)
					}
					tree = appendBlocks(t, question(withID))(tree)
					return appendUnidentifiedBlocks(t, question(withoutID))(tree)
				})
				service.removeConnection(artifactID, 1)
			}
			edits := 0
			aliceEdits := func() {
				edits++
				service.addConnection(artifactID, 2, alice)
				editAsPeer(t, service, artifactID, appendBlocks(t, fmt.Sprintf("Alice's line %d.\n", edits)))
				service.removeConnection(artifactID, 2)
			}
			reads, counts := 0, 0
			service.afterSettleRead = func(string) {
				if reads++; reads > 1 {
					return
				}
				if test.aliceAtRead {
					aliceEdits()
				}
				if test.typedLate {
					bobAsks()
				}
			}
			service.afterSettleItemsCounted = func() {
				if counts++; test.aliceAtRepair && counts > 1 && counts <= 1+itemCountAttempts {
					aliceEdits()
				}
			}

			if test.typedLate {
				editAsBrowserPeer(t, service, artifactID, 2, alice, appendBlocks(t, "Alice's line.\n"))
			} else {
				bobAsks()
			}
			settleCurrentGeneration(t, service, artifactID)
			if opened := asksOn(t, service, artifactID); opened != test.openedAtOnce {
				t.Errorf("the first settlement opened %d questions, want %d", opened, test.openedAtOnce)
			}
			settleCurrentGeneration(t, service, artifactID)
			for asked, want := range map[string]model.Actor{withID: bob, withoutID: test.withoutIDBy} {
				if author := askAuthorByQuestion(t, service, artifactID, asked); author != want {
					t.Errorf("%q is by %s, want %s", asked, author.ID, want.ID)
				}
			}
		})
	}
}

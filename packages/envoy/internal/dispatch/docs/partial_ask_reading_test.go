package docs

import (
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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

func TestAPartialReadingAddsToTheKnownQuestions(t *testing.T) {
	t.Parallel()
	bob, alice := model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "alice"}
	read := map[string]struct{}{"typed": {}}

	unread := &roomState{}
	if attributed := unread.observeMoreAskBlocks(read, &bob); attributed != nil || unread.askBlocks != nil || unread.askAuthors != nil {
		t.Errorf("a room that never read its questions attributes %v and knows %v by %v, want none", attributed, unread.askBlocks, unread.askAuthors)
	}

	known := &roomState{askBlocks: map[string]struct{}{"missed": {}}, askAuthors: map[string]model.Actor{"missed": alice}}
	attributed := known.observeMoreAskBlocks(read, &bob)
	if want := map[string]model.Actor{"typed": bob}; !maps.Equal(attributed, want) {
		t.Errorf("the reading attributes %v, want %v", attributed, want)
	}
	if want := map[string]struct{}{"missed": {}, "typed": {}}; !maps.Equal(known.askBlocks, want) {
		t.Errorf("the room knows %v, want %v", known.askBlocks, want)
	}
	if want := map[string]model.Actor{"missed": alice, "typed": bob}; !maps.Equal(known.askAuthors, want) {
		t.Errorf("the room holds the authors %v, want %v", known.askAuthors, want)
	}
}

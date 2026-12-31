package docs

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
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

func TestAQuestionThatReusesAnIDIsItsTypistsWhereTheDocumentCannotBeRendered(t *testing.T) {
	t.Parallel()
	bob, alice := model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "alice"}
	ask := func(attributes, question string) string {
		return ":::ask{" + attributes + "urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	for _, goes := range []bool{false, true} {
		for _, twoProcesses := range []bool{false, true} {
			t.Run(fmt.Sprintf("the question without an id goes %t, in two processes %t", goes, twoProcesses), func(t *testing.T) {
				t.Parallel()
				pair := newProcessPair(t)
				second := pair.taskA
				if twoProcesses {
					second = pair.taskB
					if err := second.warmLiveDocument(t.Context(), pair.artifactID); err != nil {
						t.Fatal(err)
					}
				}
				editAsBrowserPeer(t, pair.taskA, pair.artifactID, 1, alice, func(tree *pmdoc.Node) *pmdoc.Node {
					return appendUnidentifiedBlocks(t, ask("", "Without an id?"))(appendBlocks(t, ask("#reused ", "Alice's question?"))(tree))
				})
				waitForLandedAppends(t, pair.taskA, pair.artifactID)
				if twoProcesses {
					if _, err := second.catchUpRoom(t.Context(), pair.database.Pool, pair.artifactID, second.srv.GetDoc(pair.artifactID)); err != nil {
						t.Fatal(err)
					}
				}
				for _, edit := range []func(*pmdoc.Node) *pmdoc.Node{removeBlockWithID("reused"), func(tree *pmdoc.Node) *pmdoc.Node {
					if goes {
						tree = removeBlockWithID("")(tree)
					}
					return appendBlocks(t, ask("#reused ", "Bob's question?"))(tree)
				}} {
					editAsBrowserPeer(t, second, pair.artifactID, 2, bob, edit)
					waitForLandedAppends(t, second, pair.artifactID)
				}
				settleCurrentGeneration(t, second, pair.artifactID)
				settleCurrentGeneration(t, second, pair.artifactID)
				if author := askAuthorByQuestion(t, second, pair.artifactID, "Bob's question?"); author != bob {
					t.Errorf("Bob's question is by %s, want bob", author.ID)
				}
			})
		}
	}
}

func TestTheFirstQuestionTypedAfterALoadIsItsTypistsWhereTheDocumentCannotBeRendered(t *testing.T) {
	t.Parallel()
	const question = ":::ask{urgency=\"med\" multiple=\"false\"}\nWithout an id?\n:::\n"
	bob, alice := model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "alice"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Kept.\n")
	settleCurrentGeneration(t, service, artifactID)
	editAsBrowserPeer(t, service, artifactID, 1, alice, appendUnidentifiedBlocks(t, question))
	waitForLandedAppends(t, service, artifactID)
	if err := service.Evict(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}

	editAsBrowserPeer(t, service, artifactID, 2, bob, appendBlocks(t, strings.ReplaceAll(question, "Without", "With")))
	editAsBrowserPeer(t, service, artifactID, 1, alice, appendBlocks(t, "Alice's line.\n"))
	settleCurrentGeneration(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)

	if author := askAuthorByQuestion(t, service, artifactID, "With an id?"); author != bob {
		t.Errorf("Bob's question is by %s, want bob", author.ID)
	}
}

func TestAQuestionKeepsItsTypistWhileItsBlockCannotBeReadAlone(t *testing.T) {
	t.Parallel()
	question := func(id, text string) string {
		return fmt.Sprintf(":::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s\n:::\n", id, text)
	}
	alice, bob, carol := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "carol"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Kept.\n")
	settleCurrentGeneration(t, service, artifactID)
	editAsBrowserPeer(t, service, artifactID, 1, alice, appendBlocks(t, question("alices", "Alice's question?")))
	_, bobsEdit := peerEdit(t, service.srv.GetDoc(artifactID), appendBlocks(t, question("bobs", "Bob's question?")))
	apply := func(connection uint64, actor model.Actor, update []byte) {
		service.addConnection(artifactID, connection, actor)
		defer service.removeConnection(artifactID, connection)
		if err := crdt.ApplyUpdateV1(service.srv.GetDoc(artifactID), update, "peer"); err != nil {
			t.Fatalf("apply %s's edit to the room: %v", actor.ID, err)
		}
	}
	editAlicesText := func(connection uint64, actor model.Actor, change func(*crdt.Transaction, *crdt.YXmlText)) {
		peer := newDocumentCopy()
		testcleanup.Add(t, peer.Destroy)
		if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(service.srv.GetDoc(artifactID), nil), nil); err != nil {
			t.Fatalf("sync %s's copy from the room: %v", actor.ID, err)
		}
		text := firstPageText(t, elementOfType(t, peer.GetXmlFragment(fragmentName), "ask"))
		apply(connection, actor, docspeer.Transact(peer, func(tx *crdt.Transaction) { change(tx, text) }))
	}

	editAlicesText(1, alice, func(tx *crdt.Transaction, text *crdt.YXmlText) {
		text.InsertEmbed(tx, 0, map[string]any{"unreadable": true}, nil)
	})
	waitForLandedAppends(t, service, artifactID)
	if err := service.Evict(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
		t.Fatal(err)
	}
	apply(2, bob, bobsEdit)
	editAlicesText(3, carol, func(tx *crdt.Transaction, text *crdt.YXmlText) { text.Delete(tx, 0, 1) })
	settleCurrentGeneration(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)

	if author := askAuthorByQuestion(t, service, artifactID, "Alice's question?"); author != alice {
		t.Errorf("Alice's question is by %s after Carol made its block readable again, want alice", author.ID)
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

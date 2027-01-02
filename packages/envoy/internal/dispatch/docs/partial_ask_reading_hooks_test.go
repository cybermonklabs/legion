//go:build testhooks

package docs

import (
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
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

func TestTheRoomWaitsForNoQuestionThatTheWriteRenamedAndRemoved(t *testing.T) {
	t.Parallel()
	const question = ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich region goes last?\n:::\n"
	bob, agent := model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "session", ID: "session-agent-writer"}
	for _, test := range []struct {
		name    string
		removed string
		awaited int
	}{
		{"the question stays", "aside", 1},
		{"the question goes", "holder", 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "::::callout{#holder kind=\"note\" title=\"\"}\nHeld.\n::::\n\n::::callout{#aside kind=\"note\" title=\"\"}\nAside.\n::::\n\nLast.\n")
			settleCurrentGeneration(t, service, artifactID)
			if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
				t.Fatal(err)
			}
			editAsBrowserPeer(t, service, artifactID, 1, bob, func(tree *pmdoc.Node) *pmdoc.Node {
				holder := tree.Children[0]
				holder.Children = append(holder.Children, askNodeOf(t, question))
				return prependParagraphWithID(t, "Bob's preface.", "shared")(tree)
			})
			waitForLandedAppends(t, service, artifactID)
			var renamed int
			service.beforePublish = func(write *liveWrite) { renamed = len(write.renamedAskBlockIDs) }
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "delete", Block: test.removed}}, agent, nil); err != nil {
				t.Fatalf("the agent's edit: %v", err)
			}
			if renamed != test.awaited {
				t.Errorf("the room is told to wait for %d renamed questions, want %d", renamed, test.awaited)
			}
		})
	}
}

func TestAQuestionThatAWriteStoresKeepsItsAuthorWhereTheRoomTakesItUnread(t *testing.T) {
	t.Parallel()
	const (
		asked    = "Which region goes last?"
		question = ":::ask{#shared urgency=\"med\" multiple=\"false\"}\n" + asked + "\n:::\n"
	)
	bob, carol := model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "carol"}
	agent := model.Actor{Kind: "session", ID: "session-agent-writer"}
	for _, test := range []struct {
		name   string
		before func(t *testing.T, service *Service, artifactID string)
		edit   func(held string) model.EditOp
		known  map[string]struct{}
		author model.Actor
	}{
		{
			name:   "a question that the agent adds",
			before: func(*testing.T, *Service, string) {},
			edit: func(held string) model.EditOp {
				return model.EditOp{Op: "insert", After: "block:" + held, Markdown: question}
			},
			author: agent,
		},
		{
			name: "bob's question that the agent's edit gives a new id",
			before: func(t *testing.T, service *Service, artifactID string) {
				editAsBrowserPeer(t, service, artifactID, 1, bob, func(tree *pmdoc.Node) *pmdoc.Node {
					holder := tree.Children[0]
					holder.Children = append(holder.Children, askNodeOf(t, question))
					return prependParagraphWithID(t, "Bob's preface.", "shared")(tree)
				})
			},
			edit: func(string) model.EditOp {
				return model.EditOp{Op: "insert", After: "end", Markdown: "The agent's line.\n"}
			},
			known:  map[string]struct{}{"shared": {}},
			author: bob,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "::::callout{#holder kind=\"note\" title=\"\"}\nHeld.\n::::\n")
			settleCurrentGeneration(t, service, artifactID)
			if err := service.warmLiveDocument(t.Context(), artifactID); err != nil {
				t.Fatal(err)
			}
			test.before(t, service, artifactID)
			waitForLandedAppends(t, service, artifactID)
			room := service.srv.GetDoc(artifactID)
			carolEdits := func(updates ...[]byte) {
				service.addConnection(artifactID, 2, carol)
				defer service.removeConnection(artifactID, 2)
				for _, update := range updates {
					if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
						t.Fatalf("apply carol's edit to the room: %v", err)
					}
				}
			}
			var repair []byte
			service.beforePublish = func(*liveWrite) {
				peer, line := peerEdit(t, room, appendBlocks(t, "Carol's line.\n"))
				held := firstPageText(t, elementOfType(t, peer.GetXmlFragment(fragmentName), "callout"))
				unreadable := docspeer.Transact(peer, func(tx *crdt.Transaction) {
					held.InsertEmbed(tx, 0, map[string]any{"unreadable": true}, nil)
				})
				repair = docspeer.Transact(peer, func(tx *crdt.Transaction) { held.Delete(tx, 0, 1) })
				carolEdits(line, unreadable)
			}
			edit := test.edit(blockIDOfText(t, liveTree(t, service, artifactID), "Held."))
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{edit}, agent, nil); err != nil {
				t.Fatalf("the agent's edit: %v", err)
			}
			service.beforePublish = nil
			state := service.lockState(artifactID)
			known := maps.Clone(state.askBlocks)
			service.unlockState(artifactID, state)
			if repair == nil || !maps.Equal(known, test.known) {
				t.Fatalf("after the agent's edit the room knows the questions %v, want %v: it read the new id, so nothing here is tested", known, test.known)
			}

			carolEdits(repair)
			settleCurrentGeneration(t, service, artifactID)
			if author := askAuthorByQuestion(t, service, artifactID, asked); author != test.author {
				t.Errorf("the question is by %s once carol made its block readable, want %s", author.ID, test.author.ID)
			}
		})
	}
}

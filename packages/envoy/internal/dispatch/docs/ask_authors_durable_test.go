package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func recordedAskAuthors(t *testing.T, database *store.Store, artifactID string) map[string]model.Actor {
	t.Helper()
	recorded, err := readRecordedAskAuthors(context.Background(), database.Pool, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return recorded
}

func makeAliceTheLatestEditSource(t *testing.T, service *Service, artifactID string) model.Actor {
	t.Helper()
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	editAsBrowserPeer(t, service, artifactID, 2, alice, appendBlocks(t, "Alice's later line.\n"))
	waitForLandedAppends(t, service, artifactID)
	_, lastActor, err := readOwedSettlement(context.Background(), service.store.Pool, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if lastActor == nil || *lastActor != alice {
		t.Fatalf("the document's latest edit source is %+v, want alice, so the fallback author would not differ from the block's", lastActor)
	}
	return alice
}

func requireNoRecordedAskAuthors(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if recorded := recordedAskAuthors(t, database, artifactID); len(recorded) != 0 {
		t.Fatalf("doc_ask_block_authors still holds %+v after the settlement, want no row", recorded)
	}
}

func TestAnAskBlockTypedOnOneProcessIsItsTypistsWhenAnotherProcessSettlesIt(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-a"}
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 1, bob,
		appendBlocks(t, ":::ask{#bob-ask urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n:::\n"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	if recorded := recordedAskAuthors(t, pair.database, pair.artifactID); recorded["bob-ask"] != bob {
		t.Fatalf("doc_ask_block_authors after bob's append = %+v, want bob-ask recorded as bob", recorded)
	}
	makeAliceTheLatestEditSource(t, pair.taskA, pair.artifactID)

	settleCurrentGeneration(t, pair.taskB, pair.artifactID)
	if author := blockAskAuthor(t, pair.taskB, pair.artifactID, "bob-ask"); author != bob {
		t.Fatalf("task B made bob's ask with author %+v, want bob, who typed it on task A", author)
	}
	if actor := blockAskOpenedActor(t, pair.taskB, pair.artifactID, "bob-ask"); actor != bob {
		t.Fatalf("task B's ask.opened names %+v, want bob", actor)
	}
	requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
}

func TestALiveWritesAskBlockKeepsItsWriterWhenAnotherProcessSettlesIt(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	agent := model.Actor{Kind: "session", ID: "session-agent-writer"}
	writeThroughLedger(t, pair.taskA, pair.artifactID, agent,
		":::ask{#agent-ask urgency=\"high\" multiple=\"false\"}\nShip it today?\n:::\n", withoutVersion)
	if recorded := recordedAskAuthors(t, pair.database, pair.artifactID); recorded["agent-ask"] != agent {
		t.Fatalf("doc_ask_block_authors after the agent's commit = %+v, want agent-ask recorded as the agent", recorded)
	}
	makeAliceTheLatestEditSource(t, pair.taskA, pair.artifactID)

	settleCurrentGeneration(t, pair.taskB, pair.artifactID)
	if author := blockAskAuthor(t, pair.taskB, pair.artifactID, "agent-ask"); author != agent {
		t.Fatalf("task B made the agent's ask with author %+v, want the agent, who wrote it on task A", author)
	}
	requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
}

func TestASeededAskBlockIsTheSeedersWhenAnotherProcessSettlesIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
	seeder := model.Actor{Kind: "user", ID: "seed"}
	seedServiceText(t, taskA, artifactID, ":::ask{#seeded-ask urgency=\"med\" multiple=\"false\"}\nWho owns the rollout?\n:::\n")
	if recorded := recordedAskAuthors(t, database, artifactID); recorded["seeded-ask"] != seeder {
		t.Fatalf("doc_ask_block_authors after the seed = %+v, want seeded-ask recorded as the seeder", recorded)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		update doc_settlements_pending set last_actor = null where artifact_id = $1
	`, artifactID); err != nil {
		t.Fatalf("clear the pending row's latest edit source: %v", err)
	}

	settleCurrentGeneration(t, taskB, artifactID)
	if author := blockAskAuthor(t, taskB, artifactID, "seeded-ask"); author != seeder {
		t.Fatalf("task B made the seeded ask with author %+v, want the seeder", author)
	}
	if actor := blockAskOpenedActor(t, taskB, artifactID, "seeded-ask"); actor != seeder {
		t.Fatalf("task B's ask.opened for the seeded ask names %+v, want the seeder", actor)
	}
	requireNoRecordedAskAuthors(t, database, artifactID)
}

func TestAStampedAskBlockKeepsItsAuthorWhenAnotherProcessSettlesIt(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-a"}
	const question = "Which transport do we pick?"
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 1, bob,
		appendBlockWithCraftedID(t, ":::ask{urgency=\"high\" multiple=\"false\"}\n"+question+"\n:::\n", "bad\x00id"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	if recorded := recordedAskAuthors(t, pair.database, pair.artifactID); len(recorded) != 0 {
		t.Fatalf("doc_ask_block_authors holds %+v for a block id Postgres cannot store, want no row", recorded)
	}
	if report := pair.taskA.backfillBlockIDs(context.Background(), pair.artifactID); report.Err != nil || report.Stamped == 0 {
		t.Fatalf("backfill the document's block ids = %+v, want a stamp", report)
	}
	recorded := recordedAskAuthors(t, pair.database, pair.artifactID)
	if len(recorded) != 1 {
		t.Fatalf("doc_ask_block_authors after the stamp = %+v, want the minted id recorded as bob", recorded)
	}
	for minted, author := range recorded {
		if author != bob || !storableAskBlockID(minted) {
			t.Fatalf("doc_ask_block_authors after the stamp = %+v, want the minted id recorded as bob", recorded)
		}
	}
	makeAliceTheLatestEditSource(t, pair.taskA, pair.artifactID)

	settleCurrentGeneration(t, pair.taskB, pair.artifactID)
	if author := askAuthorByQuestion(t, pair.taskB, pair.artifactID, question); author != bob {
		t.Fatalf("task B made the stamped ask with author %+v, want bob", author)
	}
	requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
}

func TestASettlementsStampCarriesTheAuthorAnotherProcessRecorded(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	const question = "Who signs off on the launch?"
	pair.leaveTaskABehind(t, 1, bob, ":::ask{#shared urgency=\"med\" multiple=\"false\"}\n"+question+"\n:::\n")
	if recorded := recordedAskAuthors(t, pair.database, pair.artifactID); recorded["shared"] != bob {
		t.Fatalf("doc_ask_block_authors after bob's append = %+v, want shared recorded as bob", recorded)
	}
	if outcome, err := pair.taskA.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, pair.taskA.srv.GetDoc(pair.artifactID)); err != nil || outcome != catchUpApplied {
		t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
	}
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 2, alice, prependParagraphWithID(t, "Alice's preface.", "shared"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)

	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	if author := askAuthorByQuestion(t, pair.taskA, pair.artifactID, question); author != bob {
		t.Fatalf("task A made the restamped ask with author %+v, want bob, whose author it carried from the replaced id", author)
	}
	requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
}

func TestAQuestionUnderAReusedIDIsItsTypistsWhenAnotherProcessFinishesItsSettlement(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		full bool
	}{
		{name: "the repairs fit"},
		{name: "the repairs do not fit", full: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pair := newProcessPair(t)
			bob, alice := model.Actor{Kind: "user", ID: "bob-on-task-a"}, model.Actor{Kind: "user", ID: "alice-on-task-a"}
			const question = "Which region goes last?"
			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
			for _, edit := range []struct {
				by   model.Actor
				edit func(*pmdoc.Node) *pmdoc.Node
			}{
				{bob, appendBlocks(t, ":::ask{#reused urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n:::\n")},
				{bob, removeBlockWithID("reused")},
				{alice, func(tree *pmdoc.Node) *pmdoc.Node {
					tree = appendBlocks(t, limitedAsk+"\n:::ask{#reused urgency=\"med\" multiple=\"false\"}\n"+question+"\n:::\n")(tree)
					emptyMalformedOption(tree)
					return tree
				}},
			} {
				editAsBrowserPeer(t, pair.taskA, pair.artifactID, 1, edit.by, edit.edit)
				waitForLandedAppends(t, pair.taskA, pair.artifactID)
			}
			if recorded := recordedAskAuthors(t, pair.database, pair.artifactID); recorded["reused"] != bob {
				t.Fatalf("doc_ask_block_authors before the settlement = %+v, want reused still recorded as bob", recorded)
			}
			opened := 1
			if test.full {
				pair.taskA.roomItemLimit = 1
				opened = 0
			}

			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
			if asked := asksOn(t, pair.taskA, pair.artifactID); asked != opened {
				t.Fatalf("task A's settlement opened %d questions, want %d", asked, opened)
			}
			if owed, err := settlementPending(t.Context(), pair.database.Pool, pair.artifactID); err != nil || owed != test.full {
				t.Fatalf("after task A's settlement the document owes one: %t (%v), want %t", owed, err, test.full)
			}

			settleCurrentGeneration(t, pair.taskB, pair.artifactID)
			if author := askAuthorByQuestion(t, pair.taskB, pair.artifactID, question); author != alice {
				t.Fatalf("alice's question has author %+v, want alice", author)
			}
			if author, stored := recordedAskAuthors(t, pair.database, pair.artifactID)["reused"]; stored {
				t.Fatalf("the settled question still has the recorded author %+v", author)
			}
		})
	}
}

func TestAQuestionWhoseIDWasReplacedIsItsTypistsWhenAnotherProcessMakesTheRepairsThatDidNotFit(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob, alice := model.Actor{Kind: "user", ID: "bob-on-task-a"}, model.Actor{Kind: "user", ID: "alice-on-task-a"}
	const question = "Which region goes last?"
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 1, alice, func(tree *pmdoc.Node) *pmdoc.Node {
		tree = appendBlocks(t, limitedAsk+askingFor(question))(tree)
		emptyMalformedOption(tree)
		tree.Children[len(tree.Children)-1].SetID(tree.Children[0].ID())
		return tree
	})
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	unlimited := pair.taskA.roomItemLimit
	pair.taskA.afterSettleItemsCounted = func() { pair.taskA.roomItemLimit = 1 }

	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	pair.taskA.afterSettleItemsCounted, pair.taskA.roomItemLimit = nil, unlimited
	if asked := asksOn(t, pair.taskA, pair.artifactID); asked != 0 {
		t.Fatalf("the settlement with no room for its repairs opened %d questions, want none", asked)
	}
	stored, err := treeOf(loadDocument(t, NewPgVersioned(pair.database), pair.artifactID).Doc)
	if err != nil {
		t.Fatal(err)
	}
	if missing := pmdoc.BlockIDRepairCount(stored); missing != 0 {
		t.Fatalf("after that settlement %d stored blocks need an id, want none", missing)
	}
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 2, bob, appendBlocks(t, "Bob's later line.\n"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)

	settleCurrentGeneration(t, pair.taskB, pair.artifactID)
	if author := askAuthorByQuestion(t, pair.taskB, pair.artifactID, question); author != alice {
		t.Errorf("the question is by %+v, want alice, who typed it", author)
	}
}

func TestASettlementDeletesTheRecordedAuthorOfABlockGoneFromTheDocument(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	bob := model.Actor{Kind: "user", ID: "bob-on-task-a"}
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 1, bob,
		appendBlocks(t, ":::ask{#gone-ask urgency=\"low\" multiple=\"false\"}\nStill needed?\n:::\n"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 1, bob, removeBlockWithID("gone-ask"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	if recorded := recordedAskAuthors(t, pair.database, pair.artifactID); recorded["gone-ask"] != bob {
		t.Fatalf("doc_ask_block_authors before the settlement = %+v, want gone-ask still recorded as bob", recorded)
	}

	settleCurrentGeneration(t, pair.taskB, pair.artifactID)
	var asks int
	if err := pair.database.Pool.QueryRow(context.Background(), `
		select count(*) from asks where block_artifact_id = $1
	`, pair.artifactID).Scan(&asks); err != nil {
		t.Fatalf("count the document's asks: %v", err)
	}
	if asks != 0 {
		t.Fatalf("the settlement made %d ask(s) of a deleted block, want none", asks)
	}
	requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
}

func prependParagraphWithID(t *testing.T, text, id string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(text + "\n")
	if err != nil {
		t.Fatalf("parse the prepended paragraph: %v", err)
	}
	paragraph := parsed.Children[0]
	paragraph.Attrs.BlockID = pmdoc.Some(id)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append([]*pmdoc.Node{paragraph}, tree.Children...)
		return tree
	}
}

func removeBlockWithID(id string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		kept := tree.Children[:0]
		for _, child := range tree.Children {
			if child.ID() != id {
				kept = append(kept, child)
			}
		}
		tree.Children = kept
		return tree
	}
}

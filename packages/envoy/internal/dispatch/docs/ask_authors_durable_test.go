package docs

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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
	commitTheStampAlone(t, pair.taskA, pair.artifactID, moveTheRoomsGeneration(pair.taskA, pair.artifactID))
	recorded := recordedAskAuthors(t, pair.database, pair.artifactID)
	if len(recorded) != 1 {
		t.Fatalf("doc_ask_block_authors after the stamp = %+v, want the minted id recorded as bob", recorded)
	}
	for minted, author := range recorded {
		if author != bob || !storableID(minted) {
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
			if recorded := recordedAskAuthors(t, pair.database, pair.artifactID); recorded["reused"] != alice {
				t.Fatalf("doc_ask_block_authors before the settlement = %+v, want reused recorded as alice", recorded)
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

func TestAQuestionUnderAReusedIDIsItsTypistsWhenAServerThatIsBehindSettlesIt(t *testing.T) {
	t.Parallel()
	alice, bob := model.Actor{Kind: "user", ID: "alice-on-task-a"}, model.Actor{Kind: "user", ID: "bob-on-task-b"}
	agent := model.Actor{Kind: "session", ID: "session-agent-writer"}
	const first, second = "Which region goes first?", "Which region goes last?"
	block := func(question string) string {
		return ":::ask{#reused urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	type step func(t *testing.T, service *Service, artifactID string)
	inBrowser := func(connection uint64, by model.Actor, edit func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node) step {
		return func(t *testing.T, service *Service, artifactID string) {
			editAsBrowserPeer(t, service, artifactID, connection, by, edit(t))
			waitForLandedAppends(t, service, artifactID)
		}
	}
	adds := func(question string) func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node {
		return func(t *testing.T) func(*pmdoc.Node) *pmdoc.Node { return appendBlocks(t, block(question)) }
	}
	removes := func(*testing.T) func(*pmdoc.Node) *pmdoc.Node { return removeBlockWithID("reused") }
	byAgent := func(ops ...model.EditOp) step {
		return func(t *testing.T, service *Service, artifactID string) {
			if _, err := joinedApplyOps(service, artifactID, ops, agent, nil); err != nil {
				t.Fatalf("the agent's edit: %v", err)
			}
		}
	}
	remove, add := model.EditOp{Op: "delete", Block: "reused"}, model.EditOp{Op: "insert", After: "end", Markdown: block(second)}
	for _, test := range []struct {
		name     string
		asked    step
		replaced []step
		author   model.Actor
	}{
		{
			name:     "a person replaces a person's question",
			asked:    inBrowser(1, alice, adds(first)),
			replaced: []step{inBrowser(2, bob, removes), inBrowser(2, bob, adds(second))},
			author:   bob,
		},
		{
			name:     "a person replaces an agent's question",
			asked:    byAgent(model.EditOp{Op: "insert", After: "end", Markdown: block(first)}),
			replaced: []step{inBrowser(2, bob, removes), inBrowser(2, bob, adds(second))},
			author:   bob,
		},
		{
			name:     "a person asks under the id of a question that an agent removed",
			asked:    inBrowser(1, alice, adds(first)),
			replaced: []step{byAgent(remove), inBrowser(2, bob, adds(second))},
			author:   bob,
		},
		{
			name:     "an agent replaces a person's question",
			asked:    inBrowser(1, alice, adds(first)),
			replaced: []step{byAgent(remove), byAgent(add)},
			author:   agent,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pair := newProcessPair(t)
			test.asked(t, pair.taskA, pair.artifactID)
			for _, replace := range test.replaced {
				replace(t, pair.taskB, pair.artifactID)
			}
			if behind := roomBehind(t, pair.taskA, pair.artifactID); !behind {
				t.Fatal("task A's room stands at the head after task B's edits, so nothing here is tested")
			}
			if outcome, err := pair.taskA.catchUpRoom(t.Context(), pair.database.Pool, pair.artifactID, pair.taskA.srv.GetDoc(pair.artifactID)); err != nil || outcome != catchUpApplied {
				t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
			}

			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
			if author := askAuthorByQuestion(t, pair.taskA, pair.artifactID, second); author != test.author {
				t.Errorf("task A opened the second question with author %+v, want %+v", author, test.author)
			}
			requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
		})
	}
}

func TestAQuestionAnAgentsWriteRenamesKeepsTheAuthorThatOnlyTheStoreHolds(t *testing.T) {
	t.Parallel()
	alice, bob := model.Actor{Kind: "user", ID: "alice-on-task-b"}, model.Actor{Kind: "user", ID: "bob"}
	carol := model.Actor{Kind: "user", ID: "carol-on-task-a"}
	agent := model.Actor{Kind: "session", ID: "session-agent-writer"}
	const question = "Who signs off on the launch?"
	ask := func(question string) string {
		return ":::ask{#shared urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	taskA := func(pair processPair) *Service { return pair.taskA }
	taskB := func(pair processPair) *Service { return pair.taskB }
	for _, test := range []struct {
		name    string
		replace bool
		asks    func(pair processPair) *Service
		settles func(pair processPair) *Service
	}{
		{name: "the server that wrote it settles", asks: taskA, settles: taskA},
		{name: "the other server settles", asks: taskA, settles: taskB},
		{name: "the room that writes is behind and remembers an earlier question of that id", replace: true, asks: taskB, settles: taskA},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pair := newProcessPair(t)
			type edit struct {
				on *Service
				by model.Actor
				do func(*pmdoc.Node) *pmdoc.Node
			}
			edits := []edit{
				{test.asks(pair), bob, appendBlocks(t, ask(question))},
				{pair.taskB, alice, prependParagraphWithID(t, "Alice's preface.", "shared")},
			}
			if test.replace {
				edits = append([]edit{{pair.taskA, carol, appendBlocks(t, ask("An earlier question?"))}, {pair.taskB, alice, removeBlockWithID("shared")}}, edits...)
			}
			for index, edit := range edits {
				editAsBrowserPeer(t, edit.on, pair.artifactID, uint64(index+1), edit.by, edit.do)
				waitForLandedAppends(t, edit.on, pair.artifactID)
			}
			if behind := roomBehind(t, pair.taskA, pair.artifactID); !behind {
				t.Fatal("task A's room stands at the head, so nothing here is tested")
			}
			if !test.replace {
				if outcome, err := pair.taskA.catchUpRoom(t.Context(), pair.database.Pool, pair.artifactID, pair.taskA.srv.GetDoc(pair.artifactID)); err != nil || outcome != catchUpApplied {
					t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
				}
			}
			if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "The agent's line.\n"}}, agent, nil); err != nil {
				t.Fatalf("the agent's edit: %v", err)
			}
			recorded := recordedAskAuthors(t, pair.database, pair.artifactID)
			delete(recorded, "shared")
			if authors := slices.Collect(maps.Values(recorded)); !slices.Equal(authors, []model.Actor{bob}) {
				t.Errorf("after the agent's write the authors recorded under new ids are %v, want bob alone", authors)
			}

			settler := test.settles(pair)
			if roomBehind(t, settler, pair.artifactID) {
				if outcome, err := settler.catchUpRoom(t.Context(), pair.database.Pool, pair.artifactID, settler.srv.GetDoc(pair.artifactID)); err != nil || outcome != catchUpApplied {
					t.Fatalf("catch the settling server's room up = %v, %v, want catchUpApplied", outcome, err)
				}
			}
			settleCurrentGeneration(t, settler, pair.artifactID)
			if author := askAuthorByQuestion(t, settler, pair.artifactID, question); author != bob {
				t.Errorf("the question opened with author %+v, want bob", author)
			}
			requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
		})
	}
}

func TestAQuestionUnderAReusedIDIsItsWritersWhereNoPageWasOpen(t *testing.T) {
	t.Parallel()
	first, second := model.Actor{Kind: "session", ID: "session-first-writer"}, model.Actor{Kind: "session", ID: "session-second-writer"}
	person := model.Actor{Kind: "user", ID: "bob"}
	const question = "Which region goes last?"
	ask := func(question string) string {
		return ":::ask{#reused urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	byAgent := func(t *testing.T, service *Service, artifactID string, agent model.Actor, op model.EditOp) {
		t.Helper()
		if _, err := joinedApplyOps(service, artifactID, []model.EditOp{op}, agent, nil); err != nil {
			t.Fatalf("the edit of %s: %v", agent.ID, err)
		}
	}
	taskA := func(pair processPair) *Service { return pair.taskA }
	taskB := func(pair processPair) *Service { return pair.taskB }
	for _, test := range []struct {
		name   string
		second func(processPair) *Service
		author model.Actor
	}{
		{"an agent writes the question anew on the same server", taskA, second},
		{"an agent writes the question anew on another server", taskB, second},
		{"a person opens the document and pastes the question on the same server", taskA, person},
		{"a person opens the document and pastes the question on another server", taskB, person},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pair := newProcessPair(t)
			closeDocumentRoom(t, pair.taskA, pair.artifactID)
			byAgent(t, pair.taskA, pair.artifactID, first, model.EditOp{Op: "insert", After: "end", Markdown: ask("Which region goes first?")})
			service := test.second(pair)
			byAgent(t, service, pair.artifactID, second, model.EditOp{Op: "delete", Block: "reused"})
			if pair.taskA.srv.GetDoc(pair.artifactID) != nil || pair.taskB.srv.GetDoc(pair.artifactID) != nil {
				t.Fatal("the document has a room after the agents' edits, so nothing here is tested")
			}
			if test.author == person {
				editAsConnectedPeer(t, service, pair.artifactID, 1, person, appendBlocks(t, ask(question)))
				waitForLandedAppends(t, service, pair.artifactID)
			} else {
				byAgent(t, service, pair.artifactID, second, model.EditOp{Op: "insert", After: "end", Markdown: ask(question)})
			}

			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
			if author := askAuthorByQuestion(t, pair.taskA, pair.artifactID, question); author != test.author {
				t.Errorf("the question opened with author %+v, want %+v", author, test.author)
			}
			requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
		})
	}
}

func TestAQuestionUnderTheIDOfAnEarlierOneIsItsTypistsOnTheServerThatSawBoth(t *testing.T) {
	t.Parallel()
	carol, bob := model.Actor{Kind: "user", ID: "carol"}, model.Actor{Kind: "user", ID: "bob"}
	const question = "Which region goes last?"
	ask := func(id, question string) string {
		return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	for _, test := range []struct {
		name   string
		settle func(t *testing.T, service *Service, artifactID string)
		edits  func(t *testing.T, minted string) []func(*pmdoc.Node) *pmdoc.Node
	}{
		{
			name:   "the id that a settlement took from an opened question",
			settle: settleCurrentGeneration,
			edits: func(t *testing.T, _ string) []func(*pmdoc.Node) *pmdoc.Node {
				return []func(*pmdoc.Node) *pmdoc.Node{appendBlocks(t, ask("shared", question))}
			},
		},
		{
			name: "the id that a settlement gave a question and did not open",
			settle: func(t *testing.T, service *Service, artifactID string) {
				commitTheStampAlone(t, service, artifactID, moveTheRoomsGeneration(service, artifactID))
			},
			edits: func(t *testing.T, minted string) []func(*pmdoc.Node) *pmdoc.Node {
				return []func(*pmdoc.Node) *pmdoc.Node{removeBlockWithID(minted), appendBlocks(t, ask(minted, question))}
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Opening.\n")
			settleCurrentGeneration(t, service, artifactID)
			editAsBrowserPeer(t, service, artifactID, 1, carol, appendBlocks(t, ask("shared", "Which region goes first?")))
			editAsBrowserPeer(t, service, artifactID, 1, carol, prependParagraphWithID(t, "Carol's preface.", "shared"))
			waitForLandedAppends(t, service, artifactID)
			test.settle(t, service, artifactID)
			held := slices.Sorted(maps.Keys(askBlockIDs(liveTree(t, service, artifactID))))
			if len(held) != 1 || held[0] == "shared" {
				t.Fatalf("after the settlement the document holds the questions %q, want carol's alone under a new id", held)
			}

			for _, edit := range test.edits(t, held[0]) {
				editAsBrowserPeer(t, service, artifactID, 3, bob, edit)
				waitForLandedAppends(t, service, artifactID)
			}
			makeAliceTheLatestEditSource(t, service, artifactID)
			settleCurrentGeneration(t, service, artifactID)
			if author := askAuthorByQuestion(t, service, artifactID, question); author != bob {
				t.Errorf("bob's question has author %+v, want bob", author)
			}
		})
	}
}

func TestTheSourcesOfAQuestionsAuthorPutWhatIsNotStoredYetBeforeTheStore(t *testing.T) {
	t.Parallel()
	actor := func(id string) model.Actor { return model.Actor{Kind: "user", ID: id} }
	held := &inflightCredit{seq: 13, askAuthors: map[string]model.Actor{"typed": actor("last")}}
	state := &roomState{
		askAuthors: map[string]model.Actor{"un\x00storable": actor("remembered")},
		inflight: map[uint64]*inflightCredit{
			14: {seq: 14, askAuthors: map[string]model.Actor{"typed": actor("later")}},
			13: held,
			12: {seq: 12, askAuthors: map[string]model.Actor{"typed": actor("first")}},
		},
	}
	sources := state.askSources(12, []*inflightCredit{held}, nil)
	sources.recorded = map[string]model.Actor{"stored": actor("newest"), "typed": actor("earlier")}
	for id, want := range map[string]string{"stored": "newest", "typed": "last", "un\x00storable": "remembered"} {
		if author, named := sources.author(id, SettlementActor); !named || author != actor(want) {
			t.Errorf("the author of %q is %+v (%t), want %s", id, author, named, want)
		}
	}
}

func TestAnEditThatDoesNotWriteAQuestionAnewKeepsItsStoredAuthor(t *testing.T) {
	t.Parallel()
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	agent := model.Actor{Kind: "session", ID: "session-agent-writer"}
	const (
		ask      = ":::ask{#shared urgency=\"med\" multiple=\"false\"}\nWhich cache TTL?\n\n- Short: 60 seconds\n- Long: one hour\n:::\n"
		decision = ":::decision{#shared}\nShip it.\n:::\n"
	)
	edits := func(ops ...model.EditOp) func(*Service, string) error {
		return func(service *Service, artifactID string) error {
			_, err := joinedApplyOps(service, artifactID, ops, agent, nil)
			return err
		}
	}
	for _, test := range []struct {
		name   string
		asked  string
		before func(t *testing.T, service *Service, artifactID string)
		edit   func(*Service, string) error
	}{
		{
			name:  "an edit beside a decision and a later question of its id",
			asked: decision,
			before: func(t *testing.T, service *Service, artifactID string) {
				editAsConnectedPeer(t, service, artifactID, 2, bob, appendBlocks(t, ask))
			},
			edit: edits(model.EditOp{Op: "insert", After: "end", Markdown: "The agent's line.\n"}),
		},
		{
			name:  "an edit that makes an unreadable question readable",
			asked: ask,
			before: func(t *testing.T, service *Service, artifactID string) {
				editAsConnectedPeer(t, service, artifactID, 2, bob, func(tree *pmdoc.Node) *pmdoc.Node {
					question := tree.Children[len(tree.Children)-1]
					question.Children[1].Children[0].Children[0].Children = []*pmdoc.Node{{Type: "text", Text: ": 60 seconds"}}
					return tree
				})
			},
			edit: edits(model.EditOp{Op: "replace", Find: ": 60 seconds", With: "Short: 60 seconds"}),
		},
		{
			name:  "an upload over a document that cannot be read",
			asked: ask,
			before: func(t *testing.T, service *Service, artifactID string) {
				if err := service.srv.Apply(t.Context(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
					fragment := doc.GetXmlFragment(fragmentName)
					transact(func(txn *crdt.Transaction) {
						fragment.InsertElement(txn, 0, crdt.NewYXmlElement("list_item"))
					})
				}); err != nil {
					t.Fatalf("write an element outside the schema: %v", err)
				}
				waitForLandedAppends(t, service, artifactID)
				if _, err := service.Text(t.Context(), artifactID); !errors.Is(err, ErrDocSchema) {
					t.Fatalf("read the document with an element outside the schema: %v, want ErrDocSchema", err)
				}
			},
			edit: func(service *Service, artifactID string) error {
				_, err := joinedReplaceText(service, artifactID, "Repaired.\n\n"+ask, agent)
				return err
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Opening.\n")
			editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, test.asked))
			waitForLandedAppends(t, service, artifactID)
			test.before(t, service, artifactID)
			waitForLandedAppends(t, service, artifactID)
			if err := test.edit(service, artifactID); err != nil {
				t.Fatalf("the agent's edit: %v", err)
			}
			if recorded := recordedAskAuthors(t, service.store, artifactID); recorded["shared"] != alice {
				t.Errorf("after the edit the recorded authors are %v, want alice for the block that alice wrote", recorded)
			}
		})
	}
}

func TestADecisionThatAWriteRenamesIsDecidedByItsAuthorInTheVersionOfThatWrite(t *testing.T) {
	t.Parallel()
	alice, bob, carol := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "carol"}
	agent := model.Actor{Kind: "session", ID: "session-agent-writer"}
	const decision = ":::decision{#shared}\nShip it.\n:::\n"
	for _, test := range []struct {
		name    string
		preface func(processPair) *Service
		before  func(t *testing.T, ctx context.Context, service *Service, artifactID string) error
	}{
		{
			name:    "the write loads the document",
			preface: func(pair processPair) *Service { return pair.taskB },
			before:  func(*testing.T, context.Context, *Service, string) error { return nil },
		},
		{
			name:    "a person decides anew under the id after the write copied the room",
			preface: func(pair processPair) *Service { return pair.taskA },
			before: func(t *testing.T, ctx context.Context, service *Service, artifactID string) error {
				if err := service.ProjectMark(ctx, artifactID, "margin-note", MarkRecord{
					Kind: "comment", By: MarkAuthorOf(agent), CreatedAt: time.Now().UTC().Format(time.RFC3339Nano), Text: "A note.",
				}, agent); err != nil {
					return err
				}
				if joinedLiveWrite(ctx, artifactID).cold {
					t.Error("the write loaded the document, so nothing here is tested")
				}
				editAsConnectedPeer(t, service, artifactID, 3, carol, removeBlockWithID("shared"))
				editAsConnectedPeer(t, service, artifactID, 3, carol, appendBlocks(t, decision))
				return nil
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			pair := newProcessPair(t)
			pair.leaveTaskABehind(t, 1, bob, decision)
			preface := test.preface(pair)
			if roomBehind(t, preface, pair.artifactID) {
				if outcome, err := preface.catchUpRoom(t.Context(), pair.database.Pool, pair.artifactID, preface.srv.GetDoc(pair.artifactID)); err != nil || outcome != catchUpApplied {
					t.Fatalf("catch the room up = %v, %v, want catchUpApplied", outcome, err)
				}
			}
			editAsBrowserPeer(t, preface, pair.artifactID, 2, alice, prependParagraphWithID(t, "Alice's preface.", "shared"))
			waitForLandedAppends(t, preface, pair.artifactID)
			if err := joinedWrite(pair.taskA, func(ctx context.Context) error {
				if err := test.before(t, ctx, pair.taskA, pair.artifactID); err != nil {
					return err
				}
				if _, err := pair.taskA.ApplyOps(ctx, pair.artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: "The agent's line.\n"}}, agent, nil); err != nil {
					return err
				}
				_, err := pair.taskA.NamedVersion(ctx, pair.artifactID, "The launch", agent)
				return err
			}); err != nil {
				t.Fatalf("the agent's edit and its version: %v", err)
			}
			var deciders []string
			if err := pair.database.Pool.QueryRow(t.Context(), `
				select coalesce(array_agg(to_id order by block_id), '{}') from block_refs where artifact_id = $1::uuid and kind = $2
			`, pair.artifactID, graphstore.TupleDecidedBy).Scan(&deciders); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(deciders, []string{bob.ID}) {
				t.Errorf("the version of the write that renames the decision stores the deciders %v, want bob alone", deciders)
			}
		})
	}
}

func TestAnEditReplacesTheRecordedAuthorsOfTheQuestionsItWritesAnewAlone(t *testing.T) {
	t.Parallel()
	service, artifactID, recorder := tracedRoomService(t)
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	agent := model.Actor{Kind: "session", ID: "session-agent-writer"}
	browser := func(edit func(*pmdoc.Node) *pmdoc.Node) func(t *testing.T) {
		return func(t *testing.T) { editAsConnectedPeer(t, service, artifactID, 1, bob, edit) }
	}
	inOneWrite := func(ops ...model.EditOp) func(t *testing.T) {
		return func(t *testing.T) {
			if err := joinedWrite(service, func(ctx context.Context) error {
				for _, op := range ops {
					if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{op}, agent, nil); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("the agent's write: %v", err)
			}
		}
	}
	editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, `:::ask{#one urgency="med" multiple="false"}
First?
:::

:::ask{#two urgency="med" multiple="false"}
Second?
:::

:::ask{#three urgency="med" multiple="false"}
Third?
:::

:::decision{#four}
Ship it.
:::
`))
	waitForLandedAppends(t, service, artifactID)
	recorded := map[string]model.Actor{"one": alice, "two": alice, "three": alice, "four": alice}
	ask := func(id, question string) string {
		return ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	readsAuthors := func() bool {
		return slices.ContainsFunc(recorder.recorded(), func(trip roundTrip) bool {
			return !trip.prepare && slices.ContainsFunc(trip.sql, func(sql string) bool { return strings.Contains(sql, "actor from doc_ask_block_authors") })
		})
	}
	for _, step := range []struct {
		name   string
		edit   func(t *testing.T)
		change func()
	}{
		{"a browser types", browser(appendBlocks(t, "A line.\n")), func() {}},
		{"an agent types", inOneWrite(model.EditOp{Op: "insert", After: "end", Markdown: "Another line.\n"}), func() {}},
		{"an agent rewords a question", inOneWrite(model.EditOp{Op: "replace", Find: "Third?", With: "Third, in other words?"}), func() {}},
		{"a browser removes a question", browser(removeBlockWithID("one")), func() {}},
		{"an agent removes a question", inOneWrite(model.EditOp{Op: "delete", Block: "two"}), func() {}},
		{"a browser writes the removed question again", browser(appendBlocks(t, ask("one", "First again?"))), func() { recorded["one"] = bob }},
		{"an agent writes the removed question again", inOneWrite(model.EditOp{Op: "insert", After: "end", Markdown: ask("two", "Second again?")}), func() { recorded["two"] = agent }},
		{"an agent removes a question and writes it again", inOneWrite(
			model.EditOp{Op: "delete", Block: "three"},
			model.EditOp{Op: "insert", After: "end", Markdown: ask("three", "Third again?")},
		), func() { recorded["three"] = agent }},
	} {
		recorder.reset()
		step.edit(t)
		waitForLandedAppends(t, service, artifactID)
		step.change()
		if readsAuthors() {
			t.Errorf("%s: the edit read the question authors, though it renames no question", step.name)
		}
		if stored := recordedAskAuthors(t, service.store, artifactID); !maps.Equal(stored, recorded) {
			t.Errorf("%s: the recorded authors are %v, want %v", step.name, stored, recorded)
		}
	}
	editAsBrowserPeer(t, service, artifactID, 2, alice, prependParagraphWithID(t, "Alice's preface.", "one"))
	waitForLandedAppends(t, service, artifactID)
	recorder.reset()
	inOneWrite(model.EditOp{Op: "insert", After: "end", Markdown: "A third line.\n"})(t)
	if !readsAuthors() {
		t.Error("the edit that renames a question reads no question authors, so the steps above prove nothing")
	}
	stored := recordedAskAuthors(t, service.store, artifactID)
	maps.DeleteFunc(stored, func(id string, _ model.Actor) bool { return recorded[id] != (model.Actor{}) })
	if authors := slices.Collect(maps.Values(stored)); !slices.Equal(authors, []model.Actor{bob}) {
		t.Errorf("the authors recorded under new ids are %v, want bob alone, who wrote the renamed question", authors)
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

func recordAuthorAsEarlierRelease(t *testing.T, database *store.Store, artifactID, block string, author model.Actor) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the earlier release's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := recordChosenAskAuthors(ctx, tx, artifactID, map[string]model.Actor{block: author}); err != nil {
		t.Fatalf("record %s as the author of %s: %v", author.ID, block, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the earlier release's write: %v", err)
	}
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

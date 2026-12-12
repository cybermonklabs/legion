package docs

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The author of an ask block no settlement has indexed yet is recorded in doc_ask_block_authors
// where it is known, in the transaction that makes the block durable, so a settlement on another
// process - one that never saw the write, or the one that resumed the document after the writer's
// stopped - creates the ask with the right author (plan D6). Each test settles on task B, a fresh
// process whose room loads the document with the block already in it, after alice's later browser
// edit on task A made her the document's latest edit source: without the durable record, task B's
// settlement would name her, the fallback for a block its room did not see introduced
// (askBlockSources.author).

// recordedAskAuthors is artifactID's durable ask block authors, keyed by block id.
func recordedAskAuthors(t *testing.T, database *store.Store, artifactID string) map[string]model.Actor {
	t.Helper()
	recorded, _, err := readRecordedAskAuthors(context.Background(), database.Pool, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	return recorded
}

// makeAliceTheLatestEditSource has alice's browser on service append a line, so the document's
// pending-settlement row names her as its latest edit source.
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

// requireNoRecordedAskAuthors fails unless artifactID's durable ask authors are gone: deleted by
// the settlement that created the ask rows, or for blocks its tree no longer held.
func requireNoRecordedAskAuthors(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if recorded := recordedAskAuthors(t, database, artifactID); len(recorded) != 0 {
		t.Fatalf("doc_ask_block_authors still holds %+v after the settlement, want no row", recorded)
	}
}

// Bob types an ask block in his browser on task A; its append records him in the update's own
// transaction. Task B, which never saw the update, settles the document and the ask is his, and
// the row goes with the transaction that created the ask.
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

// An agent's live write introduces an ask block on task A; its commit records the agent in the
// same transaction (Ledger.recordSettlementCredit), and task B's settlement keeps the writer.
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

// A seed records its ask blocks' author in its own transaction. Its pending-settlement row can
// name no latest edit source - a seed whose own version lists the seeder writes none
// (Ledger.recordSettlementCredit, releasedAuthors) - and a settlement then names SettlementActor on
// its events: before the durable record, a process other than the seeder's, which never
// registered the seed's blocks, made the seeded ask SettlementActor's rather than the seeder's.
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
	// The row a seed whose own version listed the seeder leaves: owed, naming no edit source.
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

// Bob's browser on task A leaves an ask block whose id Postgres cannot store, so it has no row of
// its own; the backfill's stamp mints it a new id and records the author it carries to it in the
// transaction that stores the stamp, and task B's settlement keeps bob.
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

// Bob types an ask block on task B; then alice, on task A, whose room took the block in through a
// catch-up and so knows no author for it, puts a paragraph carrying the same id ahead of it. Task
// A's settlement stamps the ask a new id, carries bob's recorded author to it from the id it
// replaced (recordStampedAskAuthors), and makes the ask his; the replaced id's row goes with it,
// since no ask block of the settled tree carries it.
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

func TestAPersonTypedLiveWriteKeepsItsMarkWhenAnotherProcessSettlesItsAskBlocks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		typed        bool
		latestEditor string
	}{
		{"person typed, writer settles", true, "writer"},
		{"person typed, same person edits last", true, "same person"},
		{"person typed, another person edits last", true, "another person"},
		{"untyped session, writer settles", false, "writer"},
		{"untyped session, another person edits last", false, "another person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pair := newProcessPair(t)
			owner := "bob"
			actor := model.Actor{Kind: "session", ID: "session-writer", Owner: &owner}
			apply := func(typed bool, op model.EditOp) {
				t.Helper()
				applyAskOriginWrite(t, pair.taskA, pair.artifactID, actor, typed, op)
			}
			previous := ""
			for _, step := range []struct {
				question string
				event    string
				typed    bool
			}{
				{"Which region goes first?", "ask.opened", tc.typed},
				{"Which region goes second?", "ask.edited", tc.typed},
				{"Which region goes last?", "ask.edited", false},
			} {
				if previous == "" {
					apply(step.typed, model.EditOp{
						Op: "insert", After: "end",
						Markdown: ":::ask{#session-ask urgency=\"med\" multiple=\"false\"}\n" + step.question + "\n:::\n",
					})
				} else {
					apply(step.typed, model.EditOp{Op: "replace", Find: previous, With: step.question})
				}
				recorded, typed, err := readRecordedAskAuthors(context.Background(), pair.database.Pool, pair.artifactID)
				if err != nil {
					t.Fatalf("read the session write's durable authors: %v", err)
				}
				if typed["session-ask"] != step.typed {
					t.Fatalf("the write of %q recorded marks %+v, want person_typed %t", step.question, typed, step.typed)
				}
				if previous == "" || step.typed {
					if !reflect.DeepEqual(recorded["session-ask"], actor) {
						t.Fatalf("the write of %q recorded authors %+v, want the session with its owner", step.question, recorded)
					}
				}
				wantActor := actor
				wantTyped := step.typed
				switch {
				case previous == "":
					makeAliceTheLatestEditSource(t, pair.taskA, pair.artifactID)
				case tc.latestEditor == "another person":
					wantActor = makeAliceTheLatestEditSource(t, pair.taskA, pair.artifactID)
					wantTyped = false
				case tc.latestEditor == "same person":
					wantActor = model.Actor{Kind: "user", ID: owner}
					editAsBrowserPeer(t, pair.taskA, pair.artifactID, 2, wantActor, appendBlocks(t, "Bob's later line.\n"))
					waitForLandedAppends(t, pair.taskA, pair.artifactID)
				}
				if previous != "" {
					// The pair runs no room sync; catch up task B after its first settlement loads it.
					if outcome, err := pair.taskB.catchUpRoom(context.Background(), pair.database.Pool, pair.artifactID, pair.taskB.srv.GetDoc(pair.artifactID)); err != nil || outcome != catchUpApplied {
						t.Fatalf("catch task B's room up = %v, %v, want catchUpApplied", outcome, err)
					}
				}
				settleCurrentGeneration(t, pair.taskB, pair.artifactID)
				if author := blockAskAuthor(t, pair.taskB, pair.artifactID, "session-ask"); !reflect.DeepEqual(author, actor) {
					t.Fatalf("the ask's author after %q is %+v, want the original session %+v", step.question, author, actor)
				}
				var eventTyped, markPresent bool
				var eventActorJSON []byte
				var scope string
				if err := pair.database.Pool.QueryRow(context.Background(), `
					select e.actor, e.payload ? 'person_typed',
						coalesce((e.payload->>'person_typed')::boolean, false), coalesce(e.payload->>'scope_artifact_id', '')
					from events e
					join asks a on e.payload->>'id' = a.id::text
					where e.type = $1 and a.block_artifact_id = $2 and e.payload->>'question' = $3
				`, step.event, pair.artifactID, step.question).Scan(&eventActorJSON, &markPresent, &eventTyped, &scope); err != nil {
					t.Fatalf("read the %s for %q: %v", step.event, step.question, err)
				}
				var eventActor model.Actor
				if err := json.Unmarshal(eventActorJSON, &eventActor); err != nil {
					t.Fatalf("decode the %s actor for %q: %v", step.event, step.question, err)
				}
				if !reflect.DeepEqual(eventActor, wantActor) || eventTyped != wantTyped || markPresent != wantTyped || scope != pair.artifactID {
					t.Fatalf("%s for %q has actor %+v, person_typed %t (present %t), scope %q; want actor %+v, mark %t, scope %q", step.event, step.question, eventActor, eventTyped, markPresent, scope, wantActor, wantTyped, pair.artifactID)
				}
				requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
				previous = step.question
			}
		})
	}
}

// applyAskOriginWrite runs a real API document mutation and its commit under one origin context.
func applyAskOriginWrite(t *testing.T, service *Service, artifactID string, actor model.Actor, typed bool, ops ...model.EditOp) {
	t.Helper()
	ctx := context.Background()
	if typed {
		ctx = store.WithPersonTyped(ctx)
	}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the session's write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, ops, actor, nil); err != nil {
		t.Fatalf("apply the session's write: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the session's write: %v", err)
	}
}

func TestATypedClosersSettlementKeepsEachPendingBlocksOwnOrigin(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	owner := "bob@example.com"
	for _, typed := range []bool{false, true} {
		id := "agent"
		if typed {
			id = "typed"
		}
		actor := model.Actor{Kind: "session", ID: id + "-writer", Owner: &owner}
		applyAskOriginWrite(t, pair.taskA, pair.artifactID, actor, typed, model.EditOp{
			Op: "insert", After: "end",
			Markdown: ":::ask{#" + id + " urgency=\"med\" multiple=\"false\"}\nWhich region for " + id + "?\n:::\n",
		})
	}
	makeAliceTheLatestEditSource(t, pair.taskA, pair.artifactID)
	// This is the synchronous settlement used by issue close, on the closer's typed context.
	if err := pair.taskB.settleOwedNow(store.WithPersonTyped(context.Background()), pair.artifactID,
		pair.taskB.clock.Now().Add(issueSettleBudget)); err != nil {
		t.Fatalf("settle on the typed closer's context: %v", err)
	}
	for _, id := range []string{"agent", "typed"} {
		var marked bool
		if err := pair.database.Pool.QueryRow(context.Background(), `
			select coalesce((e.payload->>'person_typed')::boolean, false)
			from events e join asks a on e.payload->>'id' = a.id::text
			where e.type = 'ask.opened' and a.block_artifact_id = $1 and a.block_id = $2
		`, pair.artifactID, id).Scan(&marked); err != nil {
			t.Fatalf("read %s opening: %v", id, err)
		}
		if marked != (id == "typed") {
			t.Fatalf("%s opening person_typed = %t, want %t", id, marked, id == "typed")
		}
		want := model.Actor{Kind: "session", ID: id + "-writer", Owner: &owner}
		if got := blockAskOpenedActor(t, pair.taskB, pair.artifactID, id); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s opening actor = %+v, want %+v", id, got, want)
		}
	}
	requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
}

// The opening event publishes the last wording, not the first write's wording. Its actor is
// still the first author; its mark belongs to that person's last question/options change.
func TestAnAskOpeningUsesTheLastWordingChangesPersonTypedMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		firstTyped  bool
		secondTyped bool
		change      string
		otherOwner  bool
		wantTyped   bool
	}{
		{"agent then same person typed", false, true, "question", false, true},
		{"typed then agent", true, false, "question", false, false},
		{"typed unrelated block leaves agent ask alone", false, true, "unrelated", false, false},
		{"agent unrelated block leaves typed ask alone", true, false, "unrelated", false, true},
		{"different owner typed wording", false, true, "question", true, false},
		{"typed then browser wording", true, false, "browser", false, false},
		{"just loaded room browser wording", true, false, "loaded browser", false, false},
		{"agent then typed option only", false, true, "option", false, true},
		{"typed then agent option only", true, false, "option", false, false},
		{"typed session without an owner", false, true, "ownerless question", false, false},
		{"typed session with a blank owner", false, true, "blank owner question", false, false},
		{"typed context on another actor kind", false, true, "other actor question", false, false},
		{"typed user actor for the same person", false, true, "user question", false, true},
		{"typed then browser option only", true, false, "browser option", false, false},
		{"typed urgency change leaves agent wording alone", false, true, "urgency", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pair := newProcessPair(t)
			owner, laterOwner := "BOB@example.com", " bob@EXAMPLE.com "
			if tc.otherOwner {
				laterOwner = "alice@example.com"
			}
			original := model.Actor{Kind: "session", ID: "first-session", Owner: &owner}
			later := model.Actor{Kind: "session", ID: "later-session", Owner: &laterOwner}
			switch tc.change {
			case "ownerless question":
				original.Owner, later.Owner = nil, nil
			case "blank owner question":
				owner, laterOwner = " \n", ""
			case "other actor question":
				later.Kind = "service"
			case "user question":
				later.Kind, later.ID = "user", "bob@example.com"
			}
			const initial = "Which region goes first?"
			const reworded = "Which region goes second?"
			applyAskOriginWrite(t, pair.taskA, pair.artifactID, original, tc.firstTyped, model.EditOp{
				Op: "insert", After: "end",
				Markdown: ":::ask{#origin-ask urgency=\"med\" multiple=\"false\"}\n" + initial + "\n\n- East: Start here.\n- West: Start later.\n:::\n",
			})
			question := initial
			options := []model.AskOption{{Label: "East", Description: "Start here."}, {Label: "West", Description: "Start later."}}
			changed := model.EditOp{Op: "replace", Find: initial, With: reworded}
			browserService := pair.taskA
			switch tc.change {
			case "unrelated":
				changed = model.EditOp{Op: "replace", Find: "First.", With: "The unrelated paragraph changed."}
			case "urgency":
				changed = model.EditOp{Op: "retype", Block: "origin-ask", Type: "ask", Attributes: map[string]any{"urgency": "high"}}
			case "option", "browser option":
				changed = model.EditOp{Op: "replace", Find: "Start here.", With: "Start tomorrow."}
				options[0].Description = "Start tomorrow."
			case "loaded browser":
				browserService = pair.taskB
				question = reworded
			default:
				question = reworded
			}
			switch tc.change {
			case "browser", "loaded browser", "browser option":
				editAsBrowserPeer(t, browserService, pair.artifactID, 1, model.Actor{Kind: "user", ID: "bob@example.com"}, func(tree *pmdoc.Node) *pmdoc.Node {
					replaceText(tree, changed.Find, changed.With)
					return tree
				})
				waitForLandedAppends(t, browserService, pair.artifactID)
			default:
				applyAskOriginWrite(t, pair.taskA, pair.artifactID, later, tc.secondTyped, changed)
			}
			recorded, marks, err := readRecordedAskAuthors(context.Background(), pair.database.Pool, pair.artifactID)
			if err != nil {
				t.Fatalf("read the unsettled block's origin: %v", err)
			}
			if !reflect.DeepEqual(recorded["origin-ask"], original) || marks["origin-ask"] != tc.wantTyped {
				t.Fatalf("unsettled origin = %+v, marks %+v; want original actor %+v, mark %t", recorded, marks, original, tc.wantTyped)
			}
			settleCurrentGeneration(t, pair.taskB, pair.artifactID)
			if actor := blockAskAuthor(t, pair.taskB, pair.artifactID, "origin-ask"); !reflect.DeepEqual(actor, original) {
				t.Fatalf("ask author = %+v, want original actor and owner %+v", actor, original)
			}
			if actor := blockAskOpenedActor(t, pair.taskB, pair.artifactID, "origin-ask"); !reflect.DeepEqual(actor, original) {
				t.Fatalf("ask.opened actor = %+v, want original actor and owner %+v", actor, original)
			}
			var raw []byte
			if err := pair.database.Pool.QueryRow(context.Background(), `
				select e.payload from events e
				join asks a on e.payload->>'id' = a.id::text
				where e.type = 'ask.opened' and a.block_artifact_id = $1 and a.block_id = 'origin-ask'
			`, pair.artifactID).Scan(&raw); err != nil {
				t.Fatalf("read the opening event: %v", err)
			}
			var payload model.AskEventPayload
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("decode the opening event: %v", err)
			}
			// An option's part id is the index's, not the wording's, so only labels and
			// descriptions are compared.
			published := make([]model.AskOption, len(payload.Options))
			for index, option := range payload.Options {
				published[index] = model.AskOption{Label: option.Label, Description: option.Description}
			}
			if payload.Question != question || !reflect.DeepEqual(published, options) || payload.PersonTyped != tc.wantTyped || payload.ScopeArtifactID != pair.artifactID {
				t.Fatalf("ask.opened = %+v, want question %q, options %+v, person_typed %t, scope %q", payload, question, options, tc.wantTyped, pair.artifactID)
			}
			requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
		})
	}
}

// A typed write that leaves an ask's question and options alone records no row for it: the
// write changed none of the wording a settlement publishes.
func TestATypedWriteOfAnotherBlockRecordsNoAskOrigin(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	owner := "bob@example.com"
	writer := model.Actor{Kind: "session", ID: "original", Owner: &owner}
	applyAskOriginWrite(t, pair.taskA, pair.artifactID, writer, false, model.EditOp{
		Op: "insert", After: "end",
		Markdown: ":::ask{#unchanged urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n:::\n",
	})
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
	applyAskOriginWrite(t, pair.taskA, pair.artifactID, writer, true, model.EditOp{
		Op: "replace", Find: "First.", With: "Only this paragraph changed.",
	})
	requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	if actor := blockAskAuthor(t, pair.taskA, pair.artifactID, "unchanged"); !reflect.DeepEqual(actor, writer) {
		t.Fatalf("unchanged ask author = %+v, want %+v", actor, writer)
	}
}

// An API write's own block-id stamp moves the replaced id's first author and mark to the minted
// id, as a settlement's stamp does, whatever the write's own context marks.
func TestAnAPIBlockIDStampKeepsThePreviousWordingMark(t *testing.T) {
	t.Parallel()
	pair := newProcessPair(t)
	owner := "bob@example.com"
	original := model.Actor{Kind: "session", ID: "typed-session", Owner: &owner}
	agent := model.Actor{Kind: "session", ID: "agent-session", Owner: &owner}
	const question = "Which team owns the rollout?"
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load the writing room: %v", err)
	}
	applyAskOriginWrite(t, pair.taskA, pair.artifactID, original, true, model.EditOp{
		Op: "insert", After: "end",
		Markdown: ":::ask{#restamp urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n",
	})
	editAsBrowserPeer(t, pair.taskA, pair.artifactID, 1, model.Actor{Kind: "user", ID: "alice"},
		prependParagraphWithID(t, "A preface.", "restamp"))
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	applyAskOriginWrite(t, pair.taskA, pair.artifactID, agent, false, model.EditOp{
		Op: "replace", Find: "First.", With: "Only this paragraph changed.",
	})
	settleCurrentGeneration(t, pair.taskB, pair.artifactID)
	var id string
	var typed bool
	if err := pair.database.Pool.QueryRow(context.Background(), `
		select a.block_id, coalesce((e.payload->>'person_typed')::boolean, false)
		from events e join asks a on e.payload->>'id' = a.id::text
		where e.type = 'ask.opened' and a.block_artifact_id = $1 and e.payload->>'question' = $2
	`, pair.artifactID, question).Scan(&id, &typed); err != nil {
		t.Fatalf("read the opening after the API's stamp: %v", err)
	}
	if id == "restamp" || !typed {
		t.Fatalf("API-restamped opening id %q, person_typed %t; want a minted id and the prior true mark", id, typed)
	}
	if actor := blockAskOpenedActor(t, pair.taskB, pair.artifactID, id); !reflect.DeepEqual(actor, original) {
		t.Fatalf("API-restamped opening actor = %+v, want %+v", actor, original)
	}
	requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
}

// A settlement's stamp preserves the person-typed mark another process recorded, even though
// the settlement's own context has no mark and its author row is still queued when read back.
func TestASettlementsStampKeepsTheMarkOfABlockAPersonTyped(t *testing.T) {
	t.Parallel()
	for _, sameProcess := range []bool{false, true} {
		name := "author known only to another process"
		if sameProcess {
			name = "settling room already knows author"
		}
		t.Run(name, func(t *testing.T) {
			pair := newProcessPair(t)
			owner := "bob@example.com"
			bob := model.Actor{Kind: "session", ID: "typed-session", Owner: &owner}
			alice := model.Actor{Kind: "user", ID: "alice"}
			const question = "Which team owns the rollout?"
			ctx := context.Background()
			writer := pair.taskA
			if err := pair.taskA.warmLiveDocument(ctx, pair.artifactID); err != nil {
				t.Fatalf("load the settling room before the write: %v", err)
			}
			if !sameProcess {
				writer = pair.taskB
			}
			applyAskOriginWrite(t, writer, pair.artifactID, bob, true, model.EditOp{
				Op: "insert", After: "end",
				Markdown: ":::ask{#typed urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n",
			})
			if !sameProcess {
				if outcome, err := pair.taskA.catchUpRoom(ctx, pair.database.Pool, pair.artifactID, pair.taskA.srv.GetDoc(pair.artifactID)); err != nil || outcome != catchUpApplied {
					t.Fatalf("catch task A's room up = %v, %v, want catchUpApplied", outcome, err)
				}
			} else {
				// The publish's observer consumes the commit's registration into the room's authors.
				pair.taskA.observeRoomDoc(pair.artifactID, pair.taskA.srv.GetDoc(pair.artifactID))
				state := pair.taskA.lockState(pair.artifactID)
				known, held := state.askAuthors["typed"]
				pair.taskA.unlockState(pair.artifactID, state)
				if !held || !reflect.DeepEqual(known, bob) {
					t.Fatalf("settling room knows author %+v, held %t; want %+v", known, held, bob)
				}
			}
			editAsBrowserPeer(t, pair.taskA, pair.artifactID, 2, alice, prependParagraphWithID(t, "Alice's preface.", "typed"))
			waitForLandedAppends(t, pair.taskA, pair.artifactID)
			settleCurrentGeneration(t, pair.taskA, pair.artifactID)
			if author := askAuthorByQuestion(t, pair.taskA, pair.artifactID, question); !reflect.DeepEqual(author, bob) {
				t.Fatalf("restamped ask author = %+v, want original session and owner %+v", author, bob)
			}
			var blockID string
			var typed bool
			if err := pair.database.Pool.QueryRow(ctx, `
				select a.block_id, coalesce((e.payload->>'person_typed')::boolean, false)
				from events e
				join asks a on e.payload->>'id' = a.id::text
				where e.type = 'ask.opened' and a.block_artifact_id = $1 and a.question = $2
			`, pair.artifactID, question).Scan(&blockID, &typed); err != nil {
				t.Fatalf("read the ask.opened of the restamped ask: %v", err)
			}
			if blockID == "typed" || !typed {
				t.Fatalf("ask.opened block id %q, person_typed %t; want a minted id with the original true mark", blockID, typed)
			}
			if actor := blockAskOpenedActor(t, pair.taskA, pair.artifactID, blockID); !reflect.DeepEqual(actor, bob) {
				t.Fatalf("ask.opened actor = %+v, want original session and owner %+v", actor, bob)
			}
			requireNoRecordedAskAuthors(t, pair.database, pair.artifactID)
		})
	}
}

// A block deleted before any settlement indexed it leaves its durable author behind until the next
// settlement, which deletes it with the block gone from its tree.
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

// prependParagraphWithID returns a live edit that puts a paragraph of text carrying block id id
// ahead of every block.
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

// removeBlockWithID returns a live edit that deletes the top-level block carrying block id id.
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

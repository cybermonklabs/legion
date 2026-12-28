package docs

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest, in its subtests of a build at the next schema version).
func TestTheFleetGuardReadsAnotherBuildByTheSchemaVersionTheProcessesRegister(t *testing.T) {
	database := storetest.Open(t)
	ctx := context.Background()
	type process struct {
		commit  string
		version *int
	}
	current, base := pmdoc.SchemaVersion(), pmdoctest.MarkdownAnswersSchemaVersion
	next := current + 1
	for _, test := range []struct {
		name      string
		fleet     []process
		twoBuilds bool
		later     bool
	}{
		{name: "no process registered"},
		{name: "this build alone", fleet: []process{{"this-release", &current}}},
		{name: "base processes alone", fleet: []process{{"the-release-before", &base}, {"the-release-before", &base}}, twoBuilds: true},
		{name: "this build beside a base process", fleet: []process{{"this-release", &current}, {"the-release-before", &base}}, twoBuilds: true},
		{name: "two commits both at this build's schema version", fleet: []process{{"this-release", &current}, {"the-release-after", &current}}},
		{name: "a process that registers no schema number alone", fleet: []process{{"the-release-before", nil}}, twoBuilds: true},
		{name: "a process that registers no schema number beside this build", fleet: []process{{"this-release", &current}, {"an-older-release", nil}}, twoBuilds: true},
		{name: "a later build at the next schema version beside this build", fleet: []process{{"the-release-after", &next}, {"this-release", &current}}, later: true},
		{name: "a later build at the next schema version beside a base process", fleet: []process{{"the-release-after", &next}, {"the-release-before", &base}}, twoBuilds: true, later: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.later {
				restore, err := pmdoc.UseStagedBlockForTest("future", true)
				if err != nil {
					t.Fatalf("act as a build of the next schema version: %v", err)
				}
				defer restore()
				if pmdoc.SchemaVersion() != next {
					t.Fatalf("the staged schema is at version %d, want %d", pmdoc.SchemaVersion(), next)
				}
			}
			if _, err := database.Pool.Exec(ctx, `delete from server_processes`); err != nil {
				t.Fatalf("empty the registry: %v", err)
			}
			for _, process := range test.fleet {
				var err error
				if process.version == nil {
					_, err = database.Pool.Exec(ctx, `
						insert into server_processes (instance, commit, heartbeat_at, owner_lock_protocol)
						values (gen_random_uuid(), $1, now() + interval '1 hour', $2)`, process.commit, store.OwnerLockProtocol)
				} else {
					_, err = database.Pool.Exec(ctx, `
						insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
						values (gen_random_uuid(), $1, $2, $2, now() + interval '1 hour', $3)`, process.commit, *process.version, store.OwnerLockProtocol)
				}
				if err != nil {
					t.Fatalf("register a process of %s: %v", process.commit, err)
				}
			}
			twoBuilds, err := anotherBuildServes(ctx, database.Pool)
			if err != nil {
				t.Fatalf("read the fleet: %v", err)
			}
			if twoBuilds != test.twoBuilds {
				t.Fatalf("anotherBuildServes = %t, want %t", twoBuilds, test.twoBuilds)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestSettlementWithholdsOnlyTheAnswerWordsItsRepairsWrite(t *testing.T) {
	t.Parallel()
	const blocks = ":::ask{#early urgency=\"med\" multiple=\"false\"}\nShip it?\n:::\n\n" +
		":::ask{#late urgency=\"med\" multiple=\"false\"}\nShip what?\n:::\n"
	answered := func(id, login, words string) model.Ask {
		return model.Ask{ID: id, State: asks.StateAnswered, Answer: &model.AskAnswer{
			User: login, Selected: []string{}, Text: &words, At: time.Date(2026, 11, 17, 6, 0, 0, 123456000, time.UTC),
		}}
	}
	early := answered("early-ask", "bob", strings.Repeat("e", 1000))
	late := answered("late-ask", "alice", strings.Repeat("l", 2000))
	withLateWords := func(markdown string) *pmdoc.Node {
		t.Helper()
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			t.Fatalf("parse the document: %v", err)
		}
		nodes, _ := askNodes(tree)
		if !askReadableWrite(pmdoc.CurrentSchemaContext(), true, late, "")(nodes["late"]) {
			t.Fatal("the roll window wrote nothing into late's block")
		}
		return tree
	}
	held, err := renderTree(withLateWords(blocks))
	if err != nil {
		t.Fatalf("render the blocks: %v", err)
	}
	prose := strings.TrimSpace(strings.Repeat("word ", (pmdoc.MaxDocumentBytes-500-len(held))/len("word ")))
	tree := withLateWords(prose + "\n\n" + blocks)
	before, err := renderTree(tree)
	if err != nil {
		t.Fatalf("render the document settlement reads: %v", err)
	}
	if room := pmdoc.MaxDocumentBytes - len(before); room < 100 || room > 1000 {
		t.Fatalf("the document settlement reads is %d bytes, %d short of the cap, want 100 to 1,000: room for early's state and none for its words", len(before), room)
	}
	live, err := pmdoc.ParseRendering(before)
	if err != nil {
		t.Fatalf("parse the live document: %v", err)
	}
	read, _ := askNodes(tree)
	standing, _ := askNodes(live)
	for _, flagged := range []*pmdoc.Node{read["late"], standing["late"]} {
		flagged.Attrs.Block["invalid"] = `ask block "late" has an empty question`
	}

	var reconciliation settlementReconciliation
	reconciliation.repairAskInStep(pmdoc.CurrentSchemaContext(), read["early"], "early", true, early, "", nil)
	reconciliation.repairAskInStep(pmdoc.CurrentSchemaContext(), read["late"], "late", true, late, "", nil)
	reconciliation.withholdAnswersWithoutRoom(pmdoc.CurrentSchemaContext(), nil, "the document", tree, before)
	if !reconciliation.repairLive(pmdoc.CurrentSchemaContext(), live) {
		t.Fatal("settlement's repairs changed nothing in the live document")
	}
	for name, document := range map[string]*pmdoc.Node{"the tree settlement versions": tree, "the live document": live} {
		shown, _ := askNodes(document)
		if words, _ := shown["late"].Attrs.Block["answer"].(string); words != *late.Answer.Text {
			t.Errorf("%s: late's block holds the words %.40q (%d characters), want the %d it held before settlement", name, words, len(words), len(*late.Answer.Text))
		}
		if reason, flagged := shown["late"].Attrs.Block["invalid"]; flagged {
			t.Errorf("%s: late's block is still flagged %v, want the flag its repair clears", name, reason)
		}
		if words, held := shown["early"].Attrs.Block["answer"].(string); held || shown["early"].Attrs.Block["answered_by"] != "bob" {
			t.Errorf("%s: early's block holds the answerer %v and %d characters of words, want who answered and when, without the words the document has no room for",
				name, shown["early"].Attrs.Block["answered_by"], len(words))
		}
		rendered, err := renderTree(document)
		if err != nil {
			t.Fatalf("%s: render: %v", name, err)
		}
		if len(rendered) > pmdoc.MaxDocumentBytes {
			t.Errorf("%s is %d bytes, past the %d one upload may hold", name, len(rendered), pmdoc.MaxDocumentBytes)
		}
	}
}

func TestAVersionWrittenBeforeTheCatchUpKeepsTheAnswerTheReleaseBeforeWroteIntoTheRow(t *testing.T) {
	t.Parallel()
	words := "Ship it on Monday."
	answer := model.AskAnswer{User: "bob", Selected: []string{"Yes"}, Text: &words, At: time.Date(2026, 11, 20, 9, 0, 0, 123456000, time.UTC)}
	changed := model.AskAnswer{User: "alice", Selected: []string{"No"}, At: time.Date(2026, 11, 20, 8, 30, 0, 0, time.UTC)}
	for name, test := range map[string]struct {
		behind func(t *testing.T, service *Service, askID string)
		node   *model.AskAnswer
	}{
		"the release before made it: its row names no node and no tuple states its answer": {behind: func(t *testing.T, service *Service, askID string) {
			ctx := context.Background()
			if _, err := service.store.Pool.Exec(ctx, `update asks set node_kind = null, node_address = null where id = $1`, askID); err != nil {
				t.Fatalf("leave the ask's row naming no node: %v", err)
			}
			if _, err := service.store.Pool.Exec(ctx, `delete from graph_tuples where from_kind = 'ask' and from_id = $1 and kind = any($2)`, askID, asks.AnswerKinds()); err != nil {
				t.Fatalf("take the answer's tuples off the ask's node: %v", err)
			}
		}},
		"this build opened it: its node holds no answer state": {behind: func(*testing.T, *Service, string) {}},
		"the backfill stated it open on its node": {behind: func(t *testing.T, service *Service, askID string) {
			change := asks.Recorded(asks.StateOpen, nil, nil)
			change.Who, change.At = model.Actor{Kind: "user", ID: "seed"}, time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
			settleAskOnItsNode(t, service, askID, change)
		}},
		"this build answered it, and the release before changed the answer in its row alone": {behind: func(t *testing.T, service *Service, askID string) {
			answerAskOnItsNode(t, service, askID, changed)
		}, node: &changed},
	} {
		t.Run(name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			ctx := context.Background()
			seedServiceText(t, service, artifactID, "Context\n\n"+shipBlock)
			settleCurrentGeneration(t, service, artifactID)
			ask := blockAskOn(t, service, artifactID, "ship")
			test.behind(t, service, ask.ID)

			stored, err := json.Marshal(answer)
			if err != nil {
				t.Fatalf("encode the row's answer: %v", err)
			}
			if _, err := service.store.Pool.Exec(ctx, `update asks set state = 'answered', answer = $2 where id = $1`, ask.ID, stored); err != nil {
				t.Fatalf("answer the ask's row alone, as the release before writes it: %v", err)
			}
			answered := ask
			answered.State, answered.Answer = asks.StateAnswered, &answer
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				if !rollWindowAskAttributes(pmdoc.CurrentSchemaContext(), true, answered, "")(firstAsk(tree)) {
					t.Fatal("the release before's settlement wrote nothing onto the block")
				}
				return tree
			})
			editLiveTree(t, service, artifactID, replaceRun("Context", "Context, revisited"))
			settleCurrentGeneration(t, service, artifactID)

			markdown := latestVersionMarkdown(t, service, artifactID)
			tree, err := pmdoc.ParseRendering(markdown)
			if err != nil {
				t.Fatalf("parse the latest version: %v\n%s", err, markdown)
			}
			if !strings.Contains(markdown, "Context, revisited") {
				t.Fatalf("the latest version does not hold the change of prose:\n%s", markdown)
			}
			ship, _ := askNodes(tree)
			want := pmdoc.BlockValues{"state": asks.StateAnswered, "answered_by": "bob", "answered_at": asks.AnsweredAtValue(answer.At)}
			for _, name := range pmdoc.CurrentSchemaContext().ServerAttributesInMarkdown(ship["ship"].Type) {
				if got, held := ship["ship"].Attrs.Block[name]; got != want[name] || held != (want[name] != nil) {
					t.Errorf("the latest version's opener of ship holds %s=%v (held %t), want %v, the row's:\n%s", name, got, held, want[name], markdown)
				}
			}

			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the node's read: %v", err)
			}
			defer tx.Rollback(ctx)
			nodes, err := askNodeAnswers(ctx, tx, []string{ask.ID})
			if err != nil {
				t.Fatalf("read the ask's node: %v", err)
			}
			switch held, want := nodes[ask.ID], test.node; {
			case want == nil && held.State == asks.StateAnswered:
				t.Errorf("the ask's node holds it answered by %q after the write, want it as the window left it, for the catch-up to state", held.AnsweredBy)
			case want != nil && (held.State != asks.StateAnswered || held.AnsweredBy != want.User || held.AnsweredAt == nil || !held.AnsweredAt.Equal(want.At)):
				t.Errorf("the ask's node holds it %s by %q at %v after the write, want it as the window left it, answered by %q at %s, for the catch-up to state",
					held.State, held.AnsweredBy, held.AnsweredAt, want.User, want.At)
			}
		})
	}
}

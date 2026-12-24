package docs

import (
	"context"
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
		if !askReadableWrite(true, late, "")(nodes["late"]) {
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
	reconciliation.repairAskInStep(read["early"], "early", true, early, "", nil)
	reconciliation.repairAskInStep(read["late"], "late", true, late, "", nil)
	reconciliation.withholdAnswersWithoutRoom(nil, "the document", tree, before)
	if !reconciliation.repairLive(live) {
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





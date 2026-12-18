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
)

// While another build serves, settlement weighs against what one upload may hold only the answer
// words its own repairs write into their blocks (repairAskInStep, withholdAnswersWithoutRoom), as
// the release before weighed only a repair that wrote an answer. The document, as settlement reads
// it, is some hundreds of bytes short of the cap. Its block late already holds its answer's 2,000
// characters of words, as the roll window wrote them, and is flagged invalid in the live tree,
// which its repair clears; its block early, before it, shows none of its ask's state, and its
// repair writes the 1,000 characters of words that ask was answered in since. The document has no
// room for early's words, which are withheld: its block says who answered and when. Late keeps the
// words it held, in the tree settlement versions and in the repairs it makes on the live document,
// which stays within the cap. Weighed beside early's, late's words gave the room to early's, and
// the document lost words it already held.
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
	// withLateWords parses markdown and writes into its block late the words late held already,
	// as the roll window wrote them while the document had room for them.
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

// The window before the decisions step's catch-up, on a fleet of one build. A process of the
// release before answered the ask ship, which writes its row alone and settles its block with the
// answer's state, answerer, time, options and words, and then left the fleet; the decisions step
// has not yet stated the answer on the ask's node. The ask is one that release made, whose row
// names no node and whose answer no tuple states; one this build opened, whose node holds no
// answer state; one the step's backfill stated open on its node at this build's boot; or one this
// build answered, whose answer that release then changed - the ask stays answered, with another
// answerer and time in its row, and its node holds the answer it changed. A change of the
// document's prose settles into a version whose opener of ship keeps the state, the answerer and
// the time of the row, which that release's CLI and pages read off the version (R5), and neither
// the options nor the words; and the write states nothing on the node, which only the catch-up
// brings up to the row (R3).
func TestAVersionWrittenBeforeTheCatchUpKeepsTheAnswerTheReleaseBeforeWroteIntoTheRow(t *testing.T) {
	t.Parallel()
	words := "Ship it on Monday."
	answer := model.AskAnswer{User: "bob", Selected: []string{"Yes"}, Text: &words, At: time.Date(2026, 11, 20, 9, 0, 0, 123456000, time.UTC)}
	changed := model.AskAnswer{User: "alice", Selected: []string{"No"}, At: time.Date(2026, 11, 20, 8, 30, 0, 0, time.UTC)}
	for name, test := range map[string]struct {
		behind func(t *testing.T, service *Service, askID string)
		// node is the answer the ask's node holds as the window left it, nil for none, which the
		// write leaves as it is.
		node *model.AskAnswer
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
			// The release before's settlement of its answer, onto the live block; then the change of
			// prose, this build's first write of the document on a fleet of one build.
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				if !rollWindowAskAttributes(true, answered, "")(firstAsk(tree)) {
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
			for _, name := range pmdoc.ServerAttributesInMarkdown(ship["ship"].Type) {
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

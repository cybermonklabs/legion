package docs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var expectedAskServerAttributes = [...]string{
	"state", "answered_by", "answered_at", "selected", "answer", "invalid", "copied_from", "copied_from_document",
}

func decisionBlockFixture(t *testing.T, name string) string {
	t.Helper()
	content, err := os.ReadFile("../../../../contracts/fixtures/decision-blocks/" + name)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	markdown := string(content)
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse fixture %s: %v", name, err)
	}
	rendered, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render fixture %s: %v", name, err)
	}
	if rendered != markdown {
		t.Fatalf("fixture %s is not written as pmdoc.Render writes it; rendered:\n%s", name, rendered)
	}
	return markdown
}

func askNodeOf(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse block %q: %v", markdown, err)
	}
	node := firstAsk(tree)
	if node == nil {
		t.Fatalf("block %q parsed to no ask node", markdown)
	}
	return node
}

func withAttr(node *pmdoc.Node, name string, value any) *pmdoc.Node {
	node.Attrs.Block[name] = value
	return node
}

const (
	ownAnswered   = `:::ask{#own urgency="low" multiple="false" state="answered" answered_by="alice" answered_at="2026-10-02T10:00:00.123456Z"`
	ownDecided    = ownAnswered + ` selected="[&#x22;East&#x22;]" answer="The quiet one first."}` + "\n"
	ownWithheld   = ownAnswered + "}\n"
	ownBare       = `:::ask{#own urgency="low" multiple="false"}` + "\n"
	ownBody       = "Which region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"
	openDirective = `:::ask{#open urgency="med" multiple="false" state="open"}` + "\n"
	openBare      = `:::ask{#open urgency="med" multiple="false"}` + "\n"
	openBody      = "How many regions take the first wave?\n:::\n"
)

func ownAndOpenRows() map[string]model.Ask {
	text := "The quiet one first."
	return map[string]model.Ask{
		"own": {
			ID: "own-ask", State: "answered", Urgency: "low", Question: "Which region goes first?",
			Options: []model.AskOption{{Label: "East", Description: "The quiet one."}, {Label: "West", Description: "The busy one."}},
			Answer:  &model.AskAnswer{User: "alice", Selected: []string{"East"}, Text: &text, At: time.Date(2026, 10, 2, 10, 0, 0, 123456000, time.UTC)},
		},
		"open": {ID: "open-ask", State: "open", Urgency: "med", Question: "How many regions take the first wave?", Options: []model.AskOption{}},
	}
}

func TestAnAskAgreesWithItsNodeShowingNoAnswerStateOrTheRowsOwn(t *testing.T) {
	t.Parallel()
	rows := ownAndOpenRows()
	for name, test := range map[string]struct {
		id     string
		node   *pmdoc.Node
		agrees bool
	}{
		"a decided block with none of the attributes":               {"own", askNodeOf(t, ownBare+ownBody), true},
		"an open block with none of the attributes":                 {"open", askNodeOf(t, openBare+openBody), true},
		"a decided block as the roll window keeps it in step":       {"own", askNodeOf(t, ownDecided+ownBody), true},
		"an open block as the roll window keeps it in step":         {"open", askNodeOf(t, openDirective+openBody), true},
		"a decided block with its answer left out for want of room": {"own", askNodeOf(t, ownWithheld+ownBody), true},
		"an open row's block reworded":                              {"open", askNodeOf(t, openBare+"How many cloud regions take the first wave?\n\n- Two: The fewest.\n:::\n"), true},

		"a copied node":                     {"own", withAttr(askNodeOf(t, ownDecided+ownBody), "copied_from", "ask-1"), false},
		"a node settlement could not read":  {"open", withAttr(askNodeOf(t, openBare+openBody), "invalid", `ask block "open" has an empty question`), false},
		"a decided node flagged invalid":    {"own", withAttr(askNodeOf(t, ownBare+ownBody), "invalid", `ask block "own" has an empty question`), false},
		"a decided node asking other words": {"own", askNodeOf(t, ownBare+"Which region goes last?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"), false},
		"a decided node asking other options": {
			"own", askNodeOf(t, ownBare+"Which region goes first?\n\n- East: The quiet one.\n:::\n"), false,
		},
		"a decided node settlement cannot read": {"own", askNodeOf(t, ownBare+"Which region goes first?\n\n- : The quiet one.\n:::\n"), false},
		"a decided node showing open":           {"own", askNodeOf(t, `:::ask{#own urgency="low" multiple="false" state="open"}`+"\n"+ownBody), false},
		"a decided node showing another answerer": {
			"own", askNodeOf(t, `:::ask{#own urgency="low" multiple="false" state="answered" answered_by="bob" answered_at="2026-10-02T10:00:00.123456Z" selected="[&#x22;East&#x22;]" answer="The quiet one first."}`+"\n"+ownBody), false,
		},
		"a decided node showing another answered_at": {
			"own", askNodeOf(t, `:::ask{#own urgency="low" multiple="false" state="answered" answered_by="alice" answered_at="2026-10-02T10:00:00Z" selected="[&#x22;East&#x22;]" answer="The quiet one first."}`+"\n"+ownBody), false,
		},
		"a decided node with its answer left out showing another answerer": {
			"own", askNodeOf(t, `:::ask{#own urgency="low" multiple="false" state="answered" answered_by="bob" answered_at="2026-10-02T10:00:00.123456Z"}`+"\n"+ownBody), false,
		},
		"a decided node showing its selection without its words": {"own", askNodeOf(t, ownAnswered+` selected="[&#x22;East&#x22;]"}`+"\n"+ownBody), false},
		"a decided node showing another selection":               {"own", askNodeOf(t, ownAnswered+` selected="[&#x22;West&#x22;]" answer="The quiet one first."}`+"\n"+ownBody), false},
		"a decided node showing other answer text":               {"own", askNodeOf(t, ownAnswered+` selected="[&#x22;East&#x22;]" answer="The busy one first."}`+"\n"+ownBody), false},
		"an open node showing answered":                          {"open", askNodeOf(t, `:::ask{#open urgency="med" multiple="false" state="answered" answered_by="alice" answered_at="2026-10-02T10:00:00Z"}`+"\n"+openBody), false},
		"an open node showing a selection":                       {"open", askNodeOf(t, `:::ask{#open urgency="med" multiple="false" state="open" selected="[&#x22;Two&#x22;]"}`+"\n"+openBody), false},
		"an open node showing a forged answerer alone":           {"open", askNodeOf(t, `:::ask{#open urgency="med" multiple="false" answered_by="mallory"}`+"\n"+openBody), false},
	} {
		if agrees := askAgreesWithItsNode(test.node, rows[test.id], rows[test.id]); agrees != test.agrees {
			t.Errorf("%s: agrees with its node = %v, want %v (attributes %#v)", name, agrees, test.agrees, test.node.Attrs)
		}
	}

	const source = "dispatch://TEST-1/artifact/source-md"
	copyOf := ownAnswered + ` copied_from="own-ask" copied_from_document="` + source + `"`
	const copyWords = ` selected="[&#x22;East&#x22;]" answer="The quiet one first."`
	for name, test := range map[string]struct {
		node   *pmdoc.Node
		agrees bool
	}{
		"a copy with none of the attributes":                   {askNodeOf(t, ownBare+ownBody), true},
		"a copy as the roll window keeps it in step":           {askNodeOf(t, copyOf+copyWords+"}\n"+ownBody), true},
		"a copy with its answer left out for want of room":     {askNodeOf(t, copyOf+"}\n"+ownBody), true},
		"a copy showing another answerer, its answer left out": {askNodeOf(t, strings.Replace(copyOf, `answered_by="alice"`, `answered_by="bob"`, 1)+"}\n"+ownBody), false},
		"a copy naming no source, its answer left out":         {askNodeOf(t, ownWithheld+ownBody), false},
		"a copy showing its selection without its words":       {askNodeOf(t, copyOf+` selected="[&#x22;East&#x22;]"}`+"\n"+ownBody), false},
		"a copy settlement could not read":                     {withAttr(askNodeOf(t, copyOf+"}\n"+ownBody), "invalid", `ask block "own" has an empty question`), false},
	} {
		if agrees := copyAgreesWithItsSource(test.node, copiedSource{ask: rows["own"], document: source}, rows["own"]); agrees != test.agrees {
			t.Errorf("%s: agrees with its source = %v, want %v (attributes %#v)", name, agrees, test.agrees, test.node.Attrs)
		}
	}

	behind := rows["own"]
	behind.State, behind.Answer = asks.StateOpen, nil
	for name, test := range map[string]struct {
		node   *pmdoc.Node
		agrees bool
	}{
		"a decided block showing its row's answer":               {askNodeOf(t, ownWithheld+ownBody), true},
		"a decided block with none of the attributes":            {askNodeOf(t, ownBare+ownBody), true},
		"a decided block showing open":                           {askNodeOf(t, `:::ask{#own urgency="low" multiple="false" state="open"}`+"\n"+ownBody), false},
		"a decided block showing resolved":                       {askNodeOf(t, `:::ask{#own urgency="low" multiple="false" state="resolved"}`+"\n"+ownBody), false},
		"a decided block showing the node open with an answerer": {askNodeOf(t, `:::ask{#own urgency="low" multiple="false" answered_by="alice"}`+"\n"+ownBody), false},
	} {
		if agrees := askAgreesWithItsNode(test.node, rows["own"], behind); agrees != test.agrees {
			t.Errorf("%s, its node behind its row: agrees with its node = %v, want %v (attributes %#v)", name, agrees, test.agrees, test.node.Attrs)
		}
	}
	if !copyAgreesWithItsSource(askNodeOf(t, `:::ask{#own urgency="low" multiple="false" copied_from="own-ask" copied_from_document="`+source+`"}`+"\n"+ownBody),
		copiedSource{ask: rows["own"], document: source}, behind) {
		t.Error("a copy showing its provenance and no state, its source's node open behind its row: disagrees with its source, want it to agree")
	}
	if copyAgreesWithItsSource(askNodeOf(t, `:::ask{#own urgency="low" multiple="false" copied_from="own-ask" copied_from_document="`+source+`"}`+"\n"+ownBody),
		copiedSource{ask: rows["own"], document: source}, rows["own"]) {
		t.Error("a copy showing its provenance and no state, its source answered on its node and its row: agrees with its source, want it to disagree")
	}
	reopened := rows["own"]
	reopened.State, reopened.Answer = asks.StateOpen, nil
	if !copyAgreesWithItsSource(askNodeOf(t, `:::ask{#own urgency="low" multiple="false" copied_from="own-ask" copied_from_document="`+source+`"}`+"\n"+ownBody),
		copiedSource{ask: reopened, document: source}, rows["own"]) {
		t.Error("a copy showing its provenance and no state, its source reopened on its row and answered on its node: disagrees with its source, want it to agree")
	}
	if copyAgreesWithItsSource(askNodeOf(t, `:::ask{#own urgency="low" multiple="false" state="resolved" copied_from="own-ask" copied_from_document="`+source+`"}`+"\n"+ownBody),
		copiedSource{ask: reopened, document: source}, rows["own"]) {
		t.Error("a copy showing resolved, its source reopened on its row and answered on its node: agrees with its source, want it to disagree")
	}
}

// If this test fails because it is brittle, delete it.
func TestWithoutAskServerAttributesTakesTheEightOffEveryAskBlock(t *testing.T) {
	t.Parallel()
	quoted := "> " + strings.ReplaceAll(strings.TrimSuffix(openDirective+openBody, "\n"), "\n", "\n> ") + "\n"
	tree, err := pmdoc.Parse("Context.\n\n" + ownDecided + ownBody + "\n" + quoted)
	if err != nil {
		t.Fatalf("parse the document: %v", err)
	}
	own := firstAsk(tree)
	own.Attrs.Block["invalid"] = "a reason no rendering writes"
	stripped, took := withoutAskServerAttributes(tree)
	if !took {
		t.Fatal("taking the attributes off a tree whose ask blocks hold them took nothing")
	}
	asks := 0
	pmdoc.Walk(stripped, func(node *pmdoc.Node) bool {
		if node.Type == "ask" {
			asks++
			for _, name := range expectedAskServerAttributes {
				if value, held := node.Attrs.Block[name]; held {
					t.Errorf("ask block %v still holds %s=%v", node.ID(), name, value)
				}
			}
		}
		return true
	})
	if asks != 2 {
		t.Fatalf("the stripped tree holds %d ask blocks, want both", asks)
	}
	if _, held := own.Attrs.Block["state"]; !held {
		t.Fatal("taking the attributes off changed the tree it was given")
	}
	if again, took := withoutAskServerAttributes(stripped); took || again != stripped {
		t.Fatalf("a tree holding none of the attributes was taken through as a copy, took %v; want itself, nothing taken", took)
	}
	if stripped.Children[0] != tree.Children[0] {
		t.Fatal("the paragraph beside the ask blocks was copied, want the tree's own node")
	}
}

func TestAskNodesOfTheCarriedVersionReadEveryBlockOnceAndRefuseARepeatedID(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.Parse(decisionBlockFixture(t, "answered.md"))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]*pmdoc.Node{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "ask" {
			want[node.ID()] = node
		}
		return true
	})
	for _, id := range []string{"wave-size", "rollback", "regions", "budget", "second-wave"} {
		if _, held := want[id]; !held {
			t.Fatalf("the fixture holds no block %q", id)
		}
	}
	if got, readable := askNodes(tree); !readable || !reflect.DeepEqual(got, want) {
		t.Fatalf("askNodes = %#v, %v; want %#v, readable", got, readable, want)
	}
	if got, readable := askNodes(nil); got != nil || !readable {
		t.Fatalf("askNodes(nil) = %#v, %v; want none, readable", got, readable)
	}

	const wave = `:::ask{#wave urgency="med" multiple="false"}` + "\nHow many regions take the first wave?\n:::\n"
	repeated := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		askNodeOf(t, wave),
		{Type: "blockquote", Children: []*pmdoc.Node{askNodeOf(t, wave)}},
	}}
	if got, readable := askNodes(repeated); got != nil || readable {
		t.Fatalf("askNodes of a tree repeating a block id = %#v, %v; want none, not readable", got, readable)
	}
}

// If this test fails because it is brittle, delete it.
func TestCarryVerdictOverTheApprovedAndTheNewVersion(t *testing.T) {
	t.Parallel()
	const prose = "# Rollout\n\nThe service ships behind a flag.\n\n"
	approvedText := prose + ownDecided + ownBody + "\n" + openDirective + openBody
	parse := func(markdown string) *pmdoc.Node {
		t.Helper()
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		return tree
	}
	if rendered, err := pmdoc.Render(parse(approvedText)); err != nil || rendered != approvedText {
		t.Fatalf("the approved fixture renders %q (%v), want itself: the verdict compares stored bytes", rendered, err)
	}
	answeredOpen := `:::ask{#open urgency="med" multiple="false" state="answered" answered_by="bob" answered_at="2026-10-03T10:00:00Z" selected="[]" answer="Two."}` + "\n"
	for _, test := range []struct {
		name     string
		approved string
		version  string
		carry    bool
	}{
		{"the attributes dropped, every other byte the same", approvedText, prose + ownBare + ownBody + "\n" + openBare + openBody, true},
		{"the attributes kept in step with an answer given since", approvedText, prose + ownDecided + ownBody + "\n" + answeredOpen + openBody, true},
		{"one word of prose changed beside the removal", approvedText, strings.Replace(prose, "a flag", "a switch", 1) + ownBare + ownBody + "\n" + openBare + openBody, false},
		{"an ask's question changed beside the removal", approvedText, prose + ownBare + ownBody + "\n" + openBare + "How many regions take the second wave?\n:::\n", false},
		{"a block added beside the removal", approvedText, prose + ownBare + ownBody + "\n" + openBare + openBody + "\nA new paragraph.\n", false},
		{"a block the approved version held removed", approvedText, prose + ownBare + ownBody, false},
		{"nothing a case takes out: neither version holds the attributes", prose + ownBare + ownBody + "\n" + openBare + openBody, prose + ownBare + ownBody + "\n" + openBare + openBody, false},
		{"approved bytes this build does not render so", strings.Replace(approvedText, "# Rollout\n\n", "Rollout\n=======\n\n", 1), prose + ownBare + ownBody + "\n" + openBare + openBody, false},
	} {
		change, carried, err := carryVerdict(carryInput{approved: parse(test.approved), approvedText: test.approved, version: parse(test.version)})
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if carried != test.carry {
			t.Errorf("%s: carry = %v, want %v", test.name, carried, test.carry)
		}
		if want := attributeRemovalCase.change + carriedReasonEnd; carried && change != want {
			t.Errorf("%s: the carried change reads %q, want %q", test.name, change, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCarryVerdictCarriesTheApproversAnswersGivenSinceTheApproval(t *testing.T) {
	t.Parallel()
	const prose = "# Rollout\n\nThe service ships behind a flag.\n\n"
	const waveBody = "How many regions take the first wave?\n\n- One: One region.\n- Two: Two regions.\n:::\n"
	own := ownWithheld + ownBody
	waveOpen := `:::ask{#wave urgency="med" multiple="false"}` + "\n" + waveBody
	waveAnswered := `:::ask{#wave urgency="med" multiple="false" state="answered" answered_by="alice" answered_at="2026-10-03T10:00:00Z"}` + "\n" + waveBody
	waveReworded := `:::ask{#wave urgency="med" multiple="false"}` + "\nHow many regions go first?\n\n- One: One region.\n- Two: Two regions.\n:::\n"
	waveResolved := `:::ask{#wave urgency="med" multiple="false" state="resolved"}` + "\n" + waveBody
	waveOpenInStep := `:::ask{#wave urgency="med" multiple="false" state="open"}` + "\n" + waveBody
	approvers := map[string]bool{"wave": true}
	quoted := func(markdown string) string {
		lines := strings.Split(strings.TrimSuffix(markdown, "\n"), "\n")
		for index, line := range lines {
			if line == "" {
				lines[index] = ">"
				continue
			}
			lines[index] = "> " + line
		}
		return strings.Join(lines, "\n") + "\n"
	}
	called := func(markdown string) string {
		return `::::callout{#holder kind="note" title=""}` + "\n" + markdown + "::::\n"
	}
	parse := func(markdown string) *pmdoc.Node {
		t.Helper()
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		return tree
	}
	answers := answerCase.change + carriedReasonEnd
	attributes := attributeRemovalCase.change + carriedReasonEnd
	for _, test := range []struct {
		name              string
		approved, version string
		approverAnswered  map[string]bool
		change            string
	}{
		{"the approver's answer to a block added since the approval", prose + own, prose + own + "\n" + waveAnswered, approvers, answers},
		{"the approver's answer to a block the approved version held open under other words", prose + own + "\n" + waveReworded, prose + own + "\n" + waveAnswered, approvers, answers},
		{"the approver's answer to a block alone in a blockquote, held open under other words", prose + own + "\n" + quoted(waveReworded), prose + own + "\n" + quoted(waveAnswered), approvers, answers},
		{"the approver's answer to a block alone in a callout, held open under other words", prose + own + "\n" + called(waveReworded), prose + own + "\n" + called(waveAnswered), approvers, answers},
		{"the approver's answer to the document's one block, held open under other words", waveReworded, waveAnswered, approvers, answers},
		{"the approver's answer to a block added since, the attributes dropped from another", prose + ownDecided + ownBody, prose + ownBare + ownBody + "\n" + waveAnswered, approvers, answerCase.change + ", and " + attributes},
		{"a block added since that someone else answered", prose + own, prose + own + "\n" + waveAnswered, nil, ""},
		{"a block added since and left open", prose + own, prose + own + "\n" + waveOpen, nil, ""},
		{"the approver's answer to a block added since beside an edit outside the blocks", prose + own, strings.Replace(prose, "a flag", "a switch", 1) + own + "\n" + waveAnswered, approvers, ""},
		{"the approver's answer beside a block they approved removed", prose + own + "\n" + waveOpen, prose + waveAnswered, approvers, ""},
		{"the reopen: the question the close withdrew open again", prose + own + "\n" + waveResolved, prose + own + "\n" + waveOpen, nil, attributes},
		{"the reopen while two builds serve", prose + own + "\n" + waveResolved, prose + own + "\n" + waveOpenInStep, nil, attributes},
	} {
		if rendered, err := pmdoc.Render(parse(test.approved)); err != nil || rendered != test.approved {
			t.Fatalf("%s: the approved version renders %q (%v), want itself: the verdict compares stored bytes", test.name, rendered, err)
		}
		change, carried, err := carryVerdict(carryInput{
			approved: parse(test.approved), approvedText: test.approved, version: parse(test.version), approverAnswered: test.approverAnswered,
		})
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if carried != (test.change != "") || change != test.change {
			t.Errorf("%s: carry = %v with the change %q, want carry %v with %q", test.name, carried, change, test.change != "", test.change)
		}
	}
}

func TestApproverAnswersAreTheApproversOwnGivenSinceTheApproval(t *testing.T) {
	t.Parallel()
	approvedAt := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	alice := model.ArtifactReview{State: "approved", Actor: model.Actor{Kind: "user", ID: "alice"}, CreatedAt: approvedAt}
	narrow := &model.ActorAct{Session: "session-agent", TokenID: "token-1", TokenName: "planner", Scopes: []string{model.ScopePerson}}
	approving := &model.ActorAct{Session: "session-agent", TokenID: "token-1", TokenName: "architect", Scopes: []string{model.ScopePerson, model.ScopeApprove}}
	wave := askNodeOf(t, `:::ask{#wave urgency="med" multiple="false"}`+"\nHow many regions take the first wave?\n:::\n")
	answered := func(by string, at time.Time, act *model.ActorAct) versionAsks {
		user := model.CanonicalLogin(by)
		return versionAsks{
			nodes:   map[string]*pmdoc.Node{"wave": wave},
			rows:    map[string]model.Ask{"wave": {ID: "wave-ask", State: asks.StateAnswered, Answer: &model.AskAnswer{User: by, Selected: []string{}, At: at, Act: act}}},
			answers: map[string]askNodeAnswer{"wave-ask": {NodeAnswer: asks.NodeAnswer{Named: true, State: asks.StateAnswered, AnsweredBy: user, AnsweredAt: &at}}},
		}
	}
	since, before := approvedAt.Add(time.Minute), approvedAt.Add(-time.Minute)
	behind := answered("alice", since, nil)
	behind.answers = map[string]askNodeAnswer{"wave-ask": {NodeAnswer: asks.NodeAnswer{Named: true}}}
	copied := answered("alice", since, nil)
	copied.sources = map[string]copiedSource{"wave": {ask: copied.rows["wave"]}}
	copied.rows = nil
	session := alice
	session.Actor = model.Actor{Kind: "session", ID: "alice"}
	for _, test := range []struct {
		name   string
		shown  versionAsks
		review model.ArtifactReview
		ours   bool
	}{
		{"the approver's answer since, at a browser", answered("alice", since, nil), alice, true},
		{"the approver's answer since, by an agent whose act holds approve", answered("alice", since, approving), alice, true},
		{"the approver's answer since, by an agent whose act holds the person scope alone", answered("alice", since, narrow), alice, false},
		{"another person's answer since", answered("bob", since, nil), alice, false},
		{"the approver's answer before the approval", answered("alice", before, nil), alice, false},
		{"the approver's answer at the approval's own instant", answered("alice", approvedAt, nil), alice, false},
		{"the approver's answer the row holds and the node does not yet", behind, alice, false},
		{"the approver's answer to the source of a copy", copied, alice, false},
		{"an approval no person gave", answered("alice", since, nil), session, false},
	} {
		if got := approverAnswers(test.shown, test.review)["wave"]; got != test.ours {
			t.Errorf("%s: the approver's answer = %v, want %v", test.name, got, test.ours)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCarryVerdictCarriesTheReadingsOfDecisionsAndAnsweredAsks(t *testing.T) {
	t.Parallel()
	const prose = "# Rollout\n\nThe service ships behind a flag.\n\n"
	decision := func(words string, closing ...string) string {
		if len(closing) == 0 {
			return `:::decision{#d1 replaced="false"}` + "\n" + words + "\n:::\n"
		}
		return `::::decision{#d1 replaced="false"}` + "\n" + words + "\n\n" + strings.Join(closing, "\n") + "::::\n"
	}
	reading := func(id, text string) string { return ":::reading{#" + id + "}\n" + text + "\n:::\n" }
	const shipped = "We ship on Friday."
	readOnce := reading("r1", "The agent reads it as Friday.")
	readAgain := reading("r1", "The agent reads it as Friday morning.")
	retyped := `:::decision{#r1 replaced="false"}` + "\nThe agent reads it as Friday.\n:::\n"
	ownWithReading := `::::ask{#own urgency="low" multiple="false"}` + "\n" + strings.TrimSuffix(ownBody, ":::\n") + "\n" +
		reading("r3", "The agent reads it as East.") + "::::\n"
	ownWithReadingDecided := ":" + ownDecided + strings.TrimPrefix(ownWithReading, `::::ask{#own urgency="low" multiple="false"}`+"\n")
	answered := map[string]bool{"own": true}
	parse := func(markdown string) *pmdoc.Node {
		t.Helper()
		tree, err := pmdoc.ParseRendering(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		return tree
	}
	readings := readingCase.change + carriedReasonEnd
	attributes := attributeRemovalCase.change + carriedReasonEnd
	both := readingCase.change + ", and " + attributeRemovalCase.change + carriedReasonEnd
	for _, test := range []struct {
		name              string
		approved, version string
		answered          map[string]bool
		change            string
	}{
		{"a reading added under a decision", prose + decision(shipped), prose + decision(shipped, readOnce), nil, readings},
		{"a reading's text edited", prose + decision(shipped, readOnce), prose + decision(shipped, readAgain), nil, readings},
		{"a reading removed", prose + decision(shipped, readOnce), prose + decision(shipped), nil, readings},
		{"a second reading beside the first", prose + decision(shipped, readOnce), prose + decision(shipped, readOnce, reading("r2", "The agent reads it as this week.")), nil, readings},
		{"a reading added inside an answered ask", prose + ownBare + ownBody, prose + ownWithReading, answered, readings},
		{"a reading inside an ask that holds no answer", prose + ownBare + ownBody, prose + ownWithReading, nil, ""},
		{"a decision's own words changed beside a reading", prose + decision(shipped, readOnce), prose + decision("We ship on Monday.", readAgain), nil, ""},
		{"a reading retyped into a decision", prose + decision(shipped, readOnce), prose + decision(shipped, retyped), nil, ""},
		{"prose changed beside a reading", prose + decision(shipped), strings.Replace(prose, "a flag", "a switch", 1) + decision(shipped, readOnce), nil, ""},
		{"the attributes dropped and a reading added in one version", prose + decision(shipped) + "\n" + ownDecided + ownBody,
			prose + decision(shipped, readOnce) + "\n" + ownBare + ownBody, nil, both},
		{"the attributes dropped beside readings that stand unchanged", prose + decision(shipped, readOnce) + "\n" + ownDecided + ownBody,
			prose + decision(shipped, readOnce) + "\n" + ownBare + ownBody, nil, attributes},
		{"the attributes dropped beside a reading in an answered ask that stands unchanged", prose + ownWithReadingDecided,
			prose + ownWithReading, answered, attributes},
		{"readings that stand unchanged and nothing else", prose + decision(shipped, readOnce), prose + decision(shipped, readOnce), nil, ""},
	} {
		if rendered, err := pmdoc.Render(parse(test.approved)); err != nil || rendered != test.approved {
			t.Fatalf("%s: the approved version renders %q (%v), want itself: the verdict compares stored bytes", test.name, rendered, err)
		}
		change, carried, err := carryVerdict(carryInput{approved: parse(test.approved), approvedText: test.approved, version: parse(test.version), answered: test.answered})
		if err != nil {
			t.Fatalf("%s: %v", test.name, err)
		}
		if carried != (test.change != "") || change != test.change {
			t.Errorf("%s: carry = %v with the change %q, want carry %v with %q", test.name, carried, change, test.change != "", test.change)
		}
	}
}

func approveStoredVersion(t *testing.T, database *store.Store, artifactID string, number int, login string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into artifact_reviews (artifact_id, version, state, actor)
		values ($1, $2, 'approved', $3)
	`, artifactID, number, `{"kind":"user","id":"`+login+`"}`); err != nil {
		t.Fatalf("approve version %d as %s: %v", number, login, err)
	}
}

func TestChangesRequestedSinceFollowsTheOrderTheReviewsCommitted(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Context\n")
	early := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	late := early.Add(time.Minute)
	insert := func(state string, at time.Time, seq *int64) model.ArtifactReview {
		t.Helper()
		review, err := ScanReview(database.Pool.QueryRow(context.Background(), `
			insert into artifact_reviews (artifact_id, version, state, actor, created_at, event_seq)
			values ($1, 1, $2, '{"kind":"user","id":"alice"}', $3, $4)
			returning `+ReviewColumns, artifactID, state, at, seq))
		if err != nil {
			t.Fatalf("insert %s review: %v", state, err)
		}
		return review
	}
	sequence := func(n int64) *int64 { return &n }
	for _, test := range []struct {
		name                    string
		approvalAt, requestAt   time.Time
		approvalSeq, requestSeq *int64
		since                   bool
	}{
		{"a request committed after the approval though its transaction began first", late, early, sequence(5), sequence(6), true},
		{"a request committed before the approval though its transaction began last", early, late, sequence(6), sequence(5), false},
		{"a sequenced request after an approval recorded before the sequence was kept", late, early, nil, sequence(6), true},
		{"an unsequenced request before a sequenced approval", early, late, sequence(6), nil, false},
		{"neither sequenced, the request later", early, late, nil, nil, true},
		{"neither sequenced, the request earlier", late, early, nil, nil, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := database.Pool.Exec(context.Background(), `delete from artifact_reviews where artifact_id = $1`, artifactID); err != nil {
				t.Fatal(err)
			}
			approval := insert("approved", test.approvalAt, test.approvalSeq)
			insert("changes_requested", test.requestAt, test.requestSeq)
			got, err := changesRequestedSince(context.Background(), database.Pool, approval)
			if err != nil {
				t.Fatal(err)
			}
			if got != test.since {
				t.Fatalf("changes requested since the approval = %v, want %v", got, test.since)
			}
		})
	}
}

func forgedAnsweredAsk(id, login string, answeredAt time.Time, body ...*pmdoc.Node) func(*pmdoc.Node) *pmdoc.Node {
	answered := answeredAt.UTC().Format(time.RFC3339Nano)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, &pmdoc.Node{
			Type: "ask",
			Attrs: pmdoc.Attrs{BlockID: pmdoc.Some(id), Block: pmdoc.BlockValues{
				"urgency": "high", "multiple": false,
				"state": "answered", "answered_by": login, "answered_at": answered,
			}},
			Children: body,
		})
		return tree
	}
}

func carriedReviews(t *testing.T, database *store.Store, artifactID string) (reviews, approvals int) {
	t.Helper()
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, `select count(*) from artifact_reviews where artifact_id = $1`, artifactID).Scan(&reviews); err != nil {
		t.Fatalf("count reviews: %v", err)
	}
	if err := database.Pool.QueryRow(ctx, `select count(*) from events where type = 'artifact.approved' and payload->>'artifact_id' = $1`, artifactID).Scan(&approvals); err != nil {
		t.Fatalf("count artifact.approved events: %v", err)
	}
	return reviews, approvals
}

func storedVersionMarkdown(t *testing.T, database *store.Store, artifactID string, number int) string {
	t.Helper()
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number).Scan(&markdown); err != nil {
		t.Fatalf("read version %d: %v", number, err)
	}
	return markdown
}

func TestAForgedAnsweredBlockOnTheSocketCarriesNoApproval(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Context\n")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: stagedAhead})
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, "Context\n")
	approveStoredVersion(t, database, artifactID, 1, "alice")
	var answeredAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&answeredAt); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}

	editLiveTree(t, service, artifactID, forgedAnsweredAsk("forged", "alice", answeredAt, &pmdoc.Node{Type: "paragraph"}))
	settleCurrentGeneration(t, service, artifactID)
	waitForDocumentVersion(t, database, artifactID, 2)
	markdown := storedVersionMarkdown(t, database, artifactID, 2)
	if !strings.Contains(markdown, `:::ask{#forged urgency="high" multiple="false"}`) {
		t.Fatalf("version 2 = %q, want the forged block with none of its forged attributes", markdown)
	}
	forged := firstAsk(liveTree(t, service, artifactID))
	if invalid, _ := forged.Attrs.Block["invalid"].(string); !strings.Contains(invalid, "empty question") {
		t.Fatalf("forged block invalid = %q, want settlement to have flagged its empty question", invalid)
	}
	for _, name := range pmdoc.ServerAttributesInMarkdown(forged.Type) {
		if value, held := forged.Attrs.Block[name]; held {
			t.Errorf("the forged block keeps %s=%v in the live tree, want none of the seven on a fleet of one build", name, value)
		}
	}
	var rows int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from asks where block_artifact_id = $1 and block_id = 'forged'`, artifactID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("rows for the forged block = %d, want none", rows)
	}
	if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 1 || approvals != 0 {
		t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of version 1 alone and no event", reviews, approvals)
	}
}

func joined(t *testing.T, service *Service, op func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	tx, err := service.store.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(context.Background())
	ctx, ledger := service.Join(context.Background(), tx)
	defer ledger.Discard()
	if err := op(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

func answerBlockAs(t *testing.T, service *Service, artifactID, blockID, login string, selected []string) {
	t.Helper()
	person := model.Actor{Kind: "user", ID: login}
	at := time.Now().UTC()
	change := asks.Answered(model.AskAnswer{User: login, Selected: selected, At: at})
	change.Who, change.At = person, at
	settleAskAs(t, service, artifactID, blockID, blockAskOn(t, service, artifactID, blockID).ID, person, change)
}

func formKept(context.Context, pgx.Tx, *model.AskApproval, model.AskApprovalDocument) (bool, error) {
	return false, nil
}

const regionSpec = "Context\n\n:::ask{#region urgency=\"low\" multiple=\"false\"}\nWhich region goes first?\n\n- East: The quiet one.\n- West: The busy one.\n:::\n"

const stagedAhead = 24 * time.Hour

func seededRegionDocument(t *testing.T) (*store.Store, *Service, string) {
	t.Helper()
	return seededRegionDocumentGated(t, formKept)
}

func seededRegionDocumentGated(t *testing.T, gate FormGate) (*store.Store, *Service, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, regionSpec)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: stagedAhead})
	if gate != nil {
		service.SetFormGate(gate)
	}
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedServiceText(t, service, artifactID, regionSpec)
	service.SettleNow(artifactID)
	reading := testwait.ReadingContext(t)
	testwait.Until(t, "settlement to index the block", func() (readOrError[int], bool) {
		var rows readOrError[int]
		rows.Err = database.Pool.QueryRow(reading, `select count(*) from asks where block_artifact_id = $1 and block_id = 'region'`, artifactID).Scan(&rows.Read)
		return rows, rows.Err == nil && rows.Read == 1
	})
	return database, service, artifactID
}

func appendSecondRegionAsk(t *testing.T) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	return func(tree *pmdoc.Node) *pmdoc.Node {
		second, err := pmdoc.Parse(":::ask{#region urgency=\"low\" multiple=\"false\"}\nWhich region goes last?\n\n- North: The cold one.\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		tree.Children = append(tree.Children, second.Children...)
		return tree
	}
}

func TestAVersionHoldingARepeatedBlockIDCarriesNothing(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, repeat bool) (reviews, approvals int) {
		database, service, artifactID := seededRegionDocument(t)
		serveTwoBuilds(t, database)
		approveStoredVersion(t, database, artifactID, 1, "alice")

		answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
		if repeat {
			editLiveTree(t, service, artifactID, appendSecondRegionAsk(t))
		}
		joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
			_, err := service.NamedVersion(ctx, artifactID, "Named by the agent", model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
			return err
		})
		return carriedReviews(t, database, artifactID)
	}
	t.Run("without the repeat", func(t *testing.T) {
		t.Parallel()
		if reviews, approvals := run(t, false); reviews != 2 || approvals != 1 {
			t.Fatalf("without the repeat: reviews = %d, artifact.approved events = %d; want the version holding her answer to carry her approval", reviews, approvals)
		}
	})
	t.Run("with the repeat", func(t *testing.T) {
		t.Parallel()
		if reviews, approvals := run(t, true); reviews != 1 || approvals != 0 {
			t.Fatalf("with the repeat: reviews = %d, artifact.approved events = %d; want alice's approval of version 1 alone and no event", reviews, approvals)
		}
	})
}

func TestAnApprovalOfAFileVersionCarriesNothing(t *testing.T) {
	t.Parallel()
	database, service, artifactID := seededRegionDocument(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `update artifact_versions set number = 2 where artifact_id = $1 and number = 1`, artifactID); err != nil {
		t.Fatalf("move the document's text to version 2: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
		values ($1, 1, $2::bytea, 'text/plain', octet_length($2::bytea), encode(sha256($2::bytea), 'hex'), '[{"kind":"user","id":"alice"}]')
	`, artifactID, []byte("The plan, saved as a text file.\n")); err != nil {
		t.Fatalf("store the file the document was as its version 1: %v", err)
	}
	approveStoredVersion(t, database, artifactID, 1, "alice")

	answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
	joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
		_, err := service.NamedVersion(ctx, artifactID, "Named by the agent", model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
		return err
	})
	var newest int
	if err := database.Pool.QueryRow(ctx, `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&newest); err != nil {
		t.Fatalf("read the newest version: %v", err)
	}
	if markdown := storedVersionMarkdown(t, database, artifactID, newest); newest < 3 || !strings.Contains(markdown, `answered_by="alice"`) {
		t.Fatalf("the newest version is %d holding %q; want a version after 2 holding alice's answer", newest, markdown)
	}
	if reviews, approvals := carriedReviews(t, database, artifactID); reviews != 1 || approvals != 0 {
		t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval of the file alone and no event", reviews, approvals)
	}
}

// If this test fails because it is brittle, delete it.
func TestOnOneBuildAVersionTakenBeforeSettlementKeepsOnlyTheAsksStateAndCarriesTheApproval(t *testing.T) {
	t.Parallel()
	const spec = "Context\n\n:::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for _, write := range []struct {
		name    string
		version func(ctx context.Context, service *Service, artifactID string) error
		carries bool
	}{
		{"a named version", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.NamedVersion(ctx, artifactID, "Named by the agent", agent)
			return err
		}, true},
		{"an edit's version", func(ctx context.Context, service *Service, artifactID string) error {
			if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Context", With: "Context, edited"}}, agent, nil); err != nil {
				return err
			}
			_, err := service.SnapshotVersion(ctx, artifactID, agent)
			return err
		}, false},
	} {
		t.Run(write.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			serveTwoBuilds(t, service.store)
			seedServiceText(t, service, artifactID, spec)
			settleCurrentGeneration(t, service, artifactID)
			approved := latestVersionMarkdown(t, service, artifactID)
			if !strings.Contains(approved, `#ask-1 urgency="med" multiple="false" state="open"}`) {
				t.Fatalf("the version written while the release before serves = %q, want the ask's block holding its open state", approved)
			}
			var number int
			if err := service.store.Pool.QueryRow(context.Background(), `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
				t.Fatal(err)
			}
			approveStoredVersion(t, service.store, artifactID, number, "alice")

			bob := model.Actor{Kind: "user", ID: "bob"}
			at := time.Now().UTC()
			change := asks.Answered(model.AskAnswer{User: "bob", Selected: []string{"Yes"}, At: at})
			change.Who, change.At = bob, at
			settleAskAs(t, service, artifactID, "ask-1", blockAskOn(t, service, artifactID, "ask-1").ID, bob, change)
			if selected, held := pmdoc.AskOf(firstAsk(liveTree(t, service, artifactID))).Selected(); !held || !slices.Equal(selected, []string{"Yes"}) {
				t.Fatalf("the live block after bob's answer holds selected %v, want the roll window's [Yes]", selected)
			}
			if _, err := service.store.Pool.Exec(context.Background(), `delete from server_processes where schema_version < $1`, pmdoc.SchemaVersion()); err != nil {
				t.Fatalf("remove the release before's process: %v", err)
			}

			if err := joinedWrite(service, func(ctx context.Context) error { return write.version(ctx, service, artifactID) }); err != nil {
				t.Fatalf("write the version: %v", err)
			}
			var written int
			if err := service.store.Pool.QueryRow(context.Background(), `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&written); err != nil {
				t.Fatal(err)
			}
			if written != number+1 {
				t.Fatalf("the latest version is %d after the write, want the one it wrote, %d", written, number+1)
			}
			version := latestVersionMarkdown(t, service, artifactID)
			kept := fmt.Sprintf(`#ask-1 urgency="med" multiple="false" state="answered" answered_by="bob" answered_at=%q}`, asks.AnsweredAtValue(at))
			if !strings.Contains(version, kept) {
				t.Fatalf("the version taken before settlement = %q, want the ask's opener %s: its state, answerer and time and none of the other four", version, kept)
			}
			if !write.carries {
				return
			}
			if reviews, approvals := carriedReviews(t, service.store, artifactID); reviews != 2 || approvals != 1 {
				t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to the named version", reviews, approvals)
			}
			var reason string
			if err := service.store.Pool.QueryRow(context.Background(), `
				select coalesce(reason, '') from artifact_reviews where artifact_id = $1 and version = $2 and state = 'approved'
			`, artifactID, number+1).Scan(&reason); err != nil {
				t.Fatalf("read the carried review: %v", err)
			}
			if !strings.Contains(reason, attributeRemovalCase.change) {
				t.Fatalf("the carried review's reason = %q, want the server-owned ask attributes' case %q", reason, attributeRemovalCase.change)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestACarryOfACarriedApprovalNamesTheVersionThePersonApproved(t *testing.T) {
	t.Parallel()
	const spec = "Context\n\n:::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	serveTwoBuilds(t, service.store)
	seedServiceText(t, service, artifactID, spec)
	settleCurrentGeneration(t, service, artifactID)
	latest := func() int {
		t.Helper()
		var number int
		if err := service.store.Pool.QueryRow(context.Background(), `select max(number) from artifact_versions where artifact_id = $1`, artifactID).Scan(&number); err != nil {
			t.Fatal(err)
		}
		return number
	}
	approved := latest()
	approveStoredVersion(t, service.store, artifactID, approved, "alice")
	if _, err := service.store.Pool.Exec(context.Background(), `delete from server_processes where schema_version < $1`, pmdoc.SchemaVersion()); err != nil {
		t.Fatalf("remove the release before's process: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob"}
	at := time.Now().UTC()
	change := asks.Answered(model.AskAnswer{User: "bob", Selected: []string{"Yes"}, At: at})
	change.Who, change.At = bob, at
	settleAskAs(t, service, artifactID, "ask-1", blockAskOn(t, service, artifactID, "ask-1").ID, bob, change)
	named := func(summary string) {
		t.Helper()
		if err := joinedWrite(service, func(ctx context.Context) error {
			_, err := service.NamedVersion(ctx, artifactID, summary, agent)
			return err
		}); err != nil {
			t.Fatalf("name %q: %v", summary, err)
		}
	}
	carriedReason := func(number int) string {
		t.Helper()
		var reason string
		if err := service.store.Pool.QueryRow(context.Background(), `
			select coalesce(reason, '') from artifact_reviews where artifact_id = $1 and version = $2 and state = 'approved'
		`, artifactID, number).Scan(&reason); err != nil {
			t.Fatalf("read the review carried to version %d: %v", number, err)
		}
		return reason
	}
	want := fmt.Sprintf(carriedReasonPrefix, approved)

	named("The state dropped")
	dropped := latest()
	if reason := carriedReason(dropped); reason != want+attributeRemovalCase.change+carriedReasonEnd {
		t.Fatalf("the review carried to version %d reads %q, want %q", dropped, reason, want+attributeRemovalCase.change+carriedReasonEnd)
	}
	withReading, err := pmdoc.Parse("::::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n\n:::reading{#ask-1-r1}\nThe agent reads it as now.\n:::\n::::\n")
	if err != nil {
		t.Fatal(err)
	}
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		ask := firstAsk(tree)
		answer := withReading.Children[0]
		ask.Children = append(ask.Children, answer.Children[len(answer.Children)-1])
		return tree
	})
	named("A reading under bob's answer")
	read := latest()
	if read != dropped+1 {
		t.Fatalf("the latest version is %d after the reading, want %d", read, dropped+1)
	}
	if reason, chained := carriedReason(read), want+readingCase.change+fmt.Sprintf(carriedChainReasonEnd, dropped); reason != chained {
		t.Fatalf("the review carried to version %d, over the carry to version %d, reads %q, want %q: it opens on the version alice approved and names the version it was carried to", read, dropped, reason, chained)
	}
}

func attributeRemovalReason(from int) string {
	return fmt.Sprintf("Carried forward from the approval of version %d: the server-owned attributes of its ask blocks, which hold no answer, were the whole change since it.", from)
}

func approvedReasonAt(t *testing.T, service *Service, artifactID string, number int) string {
	t.Helper()
	var reason string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(reason, '') from artifact_reviews where artifact_id = $1 and version = $2 and state = 'approved'
	`, artifactID, number).Scan(&reason); err != nil {
		t.Fatalf("read the approval of version %d: %v", number, err)
	}
	return reason
}

func askOpeningLine(markdown, blockID string) string {
	for line := range strings.SplitSeq(markdown, "\n") {
		if strings.HasPrefix(strings.TrimLeft(line, ":"), "ask{#"+blockID+" ") {
			return line
		}
	}
	return ""
}

// If this test fails because it is brittle, delete it.
func TestAnAnswerLeftOutOfItsBlockForWantOfRoomCarriesTheApproval(t *testing.T) {
	t.Parallel()
	const ask = ":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"
	prose := strings.TrimSpace(strings.Repeat("word ", (pmdoc.MaxDocumentBytes-1000)/len("word ")))
	words := strings.TrimSpace(strings.Repeat("words ", 4000/len("words ")))
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	serveTwoBuilds(t, service.store)
	seedServiceText(t, service, artifactID, prose+"\n\n"+ask)
	settleCurrentGeneration(t, service, artifactID)
	approved := latestVersionNumber(t, service, artifactID)
	if line := askOpeningLine(latestVersionMarkdown(t, service, artifactID), "ask-1"); line != `:::ask{#ask-1 urgency="med" multiple="false" state="open"}` {
		t.Fatalf("the version written while the release before serves holds the block %q, want it holding its open state", line)
	}
	approveStoredVersion(t, service.store, artifactID, approved, "alice")

	bob := model.Actor{Kind: "user", ID: "bob"}
	at := time.Now().UTC()
	change := asks.Answered(model.AskAnswer{User: "bob", Selected: []string{"Yes"}, Text: &words, At: at})
	change.Who, change.At = bob, at
	settleAskAs(t, service, artifactID, "ask-1", blockAskOn(t, service, artifactID, "ask-1").ID, bob, change)
	settleCurrentGeneration(t, service, artifactID)

	written := latestVersionNumber(t, service, artifactID)
	if written != approved+1 {
		t.Fatalf("the latest version is %d after bob's answer settled, want the one version settlement wrote of it, %d", written, approved+1)
	}
	version := latestVersionMarkdown(t, service, artifactID)
	if len(version) > pmdoc.MaxDocumentBytes {
		t.Fatalf("the version settlement wrote of bob's answer is %d bytes, past the %d one upload may hold", len(version), pmdoc.MaxDocumentBytes)
	}
	if line := askOpeningLine(version, "ask-1"); !strings.HasPrefix(line, `:::ask{#ask-1 urgency="med" multiple="false" state="answered" answered_by="bob" answered_at="`) ||
		strings.Contains(line, "selected=") || strings.Contains(line, "answer=") {
		t.Fatalf("the version settlement wrote of bob's answer holds the block %q, want who answered and when, without the words the document has no room for", line)
	}
	if kept := blockAskOn(t, service, artifactID, "ask-1"); kept.Answer == nil || kept.Answer.Text == nil || *kept.Answer.Text != words {
		t.Fatalf("the ask after bob's answer = %#v, want it holding his words whole", kept.Answer)
	}
	if reviews, approvals := carriedReviews(t, service.store, artifactID); reviews != 2 || approvals != 1 {
		t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to version %d", reviews, approvals, written)
	}
	if reason := approvedReasonAt(t, service, artifactID, written); reason != attributeRemovalReason(approved) {
		t.Fatalf("the review carried to version %d reads %q, want %q", written, reason, attributeRemovalReason(approved))
	}
}

// If this test fails because it is brittle, delete it.
func TestACarryOverReadingsThatStandUnchangedNamesTheAttributeRemovalAlone(t *testing.T) {
	t.Parallel()
	const reading = ":::reading{#r1}\nThe agent reads it as Friday.\n:::\n"
	const spec = "Context\n\n::::decision{#d1}\nWe ship on Friday.\n\n" + reading + "::::\n\n" +
		":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	serveTwoBuilds(t, service.store)
	seedServiceText(t, service, artifactID, spec)
	settleCurrentGeneration(t, service, artifactID)
	answerBlockAs(t, service, artifactID, "ask-1", "bob", []string{"Yes"})
	settleCurrentGeneration(t, service, artifactID)
	approved := latestVersionNumber(t, service, artifactID)
	answered := askOpeningLine(latestVersionMarkdown(t, service, artifactID), "ask-1")
	if markdown := latestVersionMarkdown(t, service, artifactID); !strings.Contains(markdown, reading) ||
		!strings.HasPrefix(answered, `:::ask{#ask-1 urgency="med" multiple="false" state="answered" answered_by="bob" answered_at="`) ||
		!strings.HasSuffix(answered, ` selected="[&#x22;Yes&#x22;]"}`) {
		t.Fatalf("the version written while the release before serves = %q, want the decision's reading and the ask's block holding its answer whole", markdown)
	}
	kept := strings.TrimSuffix(answered, ` selected="[&#x22;Yes&#x22;]"}`) + "}"
	approveStoredVersion(t, service.store, artifactID, approved, "alice")

	if _, err := service.store.Pool.Exec(context.Background(), `delete from server_processes where schema_version < $1`, pmdoc.SchemaVersion()); err != nil {
		t.Fatalf("remove the release before's process: %v", err)
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.NamedVersion(ctx, artifactID, "Named by the agent", model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
		return err
	}); err != nil {
		t.Fatalf("name a version: %v", err)
	}
	named := latestVersionNumber(t, service, artifactID)
	if named != approved+1 {
		t.Fatalf("the latest version is %d after the named version, want %d", named, approved+1)
	}
	if markdown := latestVersionMarkdown(t, service, artifactID); !strings.Contains(markdown, reading) ||
		askOpeningLine(markdown, "ask-1") != kept {
		t.Fatalf("the named version = %q, want the decision's reading as it was and the ask's block holding the attributes a version keeps, %q", markdown, kept)
	}
	if reviews, approvals := carriedReviews(t, service.store, artifactID); reviews != 2 || approvals != 1 {
		t.Fatalf("reviews = %d, artifact.approved events = %d; want alice's approval carried to the named version", reviews, approvals)
	}
	if reason := approvedReasonAt(t, service, artifactID, named); reason != attributeRemovalReason(approved) {
		t.Fatalf("the review carried to version %d reads %q, want %q: its readings stand as they were", named, reason, attributeRemovalReason(approved))
	}
}

const carrySpec = "Context\n\n:::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

func approvedBeforeOneBuild(t *testing.T, reason string) (*Service, string, int) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	serveTwoBuilds(t, service.store)
	seedServiceText(t, service, artifactID, carrySpec)
	settleCurrentGeneration(t, service, artifactID)
	answerBlockAs(t, service, artifactID, "ask-1", "bob", []string{"Yes"})
	settleCurrentGeneration(t, service, artifactID)
	approved := latestVersionNumber(t, service, artifactID)
	if line := askOpeningLine(latestVersionMarkdown(t, service, artifactID), "ask-1"); !strings.Contains(line, ` state="answered" answered_by="bob" `) ||
		!strings.HasSuffix(line, ` selected="[&#x22;Yes&#x22;]"}`) {
		t.Fatalf("the version written while the release before serves holds the block %q, want it holding its answer whole", line)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `
		insert into artifact_reviews (artifact_id, version, state, actor, reason)
		values ($1, $2, 'approved', '{"kind":"user","id":"alice"}', nullif($3, ''))
	`, artifactID, approved, reason); err != nil {
		t.Fatalf("approve version %d as alice: %v", approved, err)
	}
	if _, err := service.store.Pool.Exec(context.Background(), `delete from server_processes where schema_version < $1`, pmdoc.SchemaVersion()); err != nil {
		t.Fatalf("remove the release before's process: %v", err)
	}
	return service, artifactID, approved
}

func namedVersionByTheAgent(t *testing.T, service *Service, artifactID, summary string) int {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.NamedVersion(ctx, artifactID, summary, model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
		return err
	}); err != nil {
		t.Fatalf("name %q: %v", summary, err)
	}
	return latestVersionNumber(t, service, artifactID)
}

// If this test fails because it is brittle, delete it.
func TestACarriedReasonAPersonWroteNamesNoVersionTheyDidNotApprove(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, reason string
		bob          int
	}{
		{"a version past any the document holds", "Carried forward from the approval of version 99: as I read it.", 0},
		{"a version before hers that nobody approved", "Carried forward from the approval of version 1: as I read it.", 0},
		{"a version before hers that only bob approved", "Carried forward from the approval of version 1: as I read it.", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID, approved := approvedBeforeOneBuild(t, test.reason)
			if test.bob > 0 {
				approveStoredVersion(t, service.store, artifactID, test.bob, "bob")
				if _, err := service.store.Pool.Exec(context.Background(), `
					update artifact_reviews set created_at = created_at - interval '1 hour' where artifact_id = $1 and version = $2
				`, artifactID, test.bob); err != nil {
					t.Fatalf("age bob's approval: %v", err)
				}
			}
			named := namedVersionByTheAgent(t, service, artifactID, "The state dropped")
			if named != approved+1 {
				t.Fatalf("the latest version is %d after the named version, want %d", named, approved+1)
			}
			if reason := approvedReasonAt(t, service, artifactID, named); reason != attributeRemovalReason(approved) {
				t.Fatalf("the review carried to version %d over alice's approval of version %d, whose reason reads %q, reads %q; want %q",
					named, approved, test.reason, reason, attributeRemovalReason(approved))
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARestoreOfACarriedVersionNamesTheVersionWhoseTextItHolds(t *testing.T) {
	t.Parallel()
	service, artifactID, approved := approvedBeforeOneBuild(t, "")
	dropped := namedVersionByTheAgent(t, service, artifactID, "The state dropped")
	if reason := approvedReasonAt(t, service, artifactID, dropped); reason != attributeRemovalReason(approved) {
		t.Fatalf("the review carried to version %d reads %q, want %q", dropped, reason, attributeRemovalReason(approved))
	}
	droppedText := latestVersionMarkdown(t, service, artifactID)
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	edit := func(find, with string) int {
		t.Helper()
		if err := joinedWrite(service, func(ctx context.Context) error {
			if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, agent, nil); err != nil {
				return err
			}
			_, err := service.SnapshotVersion(ctx, artifactID, agent)
			return err
		}); err != nil {
			t.Fatalf("replace %q with %q: %v", find, with, err)
		}
		return latestVersionNumber(t, service, artifactID)
	}
	if edited := edit("Context", "Context, edited"); edited != dropped+1 {
		t.Fatalf("the latest version is %d after the edit, want %d", edited, dropped+1)
	}
	restored := edit("Context, edited", "Context")
	if restored != dropped+2 {
		t.Fatalf("the latest version is %d after the edit was undone, want %d", restored, dropped+2)
	}
	if text := latestVersionMarkdown(t, service, artifactID); text != droppedText {
		t.Fatalf("version %d reads %q, want version %d's text %q byte for byte", restored, text, dropped, droppedText)
	}
	want := fmt.Sprintf("Carried forward from the approval of version %d: this version's text is version %d's, unchanged, which that approval was carried to.", approved, dropped)
	if reason := approvedReasonAt(t, service, artifactID, restored); reason != want {
		t.Fatalf("the review carried to version %d reads %q, want %q", restored, reason, want)
	}
}

func TestATransactionCannotCarryOneDocumentsApprovalTwice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Context\n")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: stagedAhead})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := docstest.Shutdown(t, ctx, service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	service.SetFormGate(formKept)
	seedServiceText(t, service, artifactID, "Context\n")
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
		_, err := service.NamedVersion(ctx, artifactID, "Named before the approval", agent)
		return err
	})
	approveStoredVersion(t, database, artifactID, 2, "alice")

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	joinedCtx, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	restored, err := service.NamedVersion(joinedCtx, artifactID, "Restores the approved text", agent)
	if err != nil {
		t.Fatalf("the version restoring the approved text: %v", err)
	}
	if _, carried := ledger.PendingReview(artifactID); !carried {
		t.Fatal("the version restoring the approved text carried no approval, so the second version faces no first carry")
	}
	if _, err := service.NamedVersion(joinedCtx, artifactID, "A second version of the same document", agent); !errors.Is(err, errApprovalCarriedTwice) {
		t.Fatalf("the second version of the document in the same transaction = %v, want %v", err, errApprovalCarriedTwice)
	}
	if err := CarryUploadedApproval(joinedCtx, tx, service.events, formKept, artifactID, restored.Version.Number, "Context\n", nil, service.origins); !errors.Is(err, errApprovalCarriedTwice) {
		t.Fatalf("the upload route's carry over the same document in the same transaction = %v, want %v", err, errApprovalCarriedTwice)
	}
}

func TestAServiceBuiltWithNoFormGateCarriesNoApproval(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, gate FormGate) (reviews, approvals int) {
		database, service, artifactID := seededRegionDocumentGated(t, gate)
		approveStoredVersion(t, database, artifactID, 1, "alice")
		answerBlockAs(t, service, artifactID, "region", "alice", []string{"East"})
		joined(t, service, func(ctx context.Context, tx pgx.Tx) error {
			_, err := service.NamedVersion(ctx, artifactID, "Named by the agent", model.Actor{Kind: "session", ID: "session-0123456789abcdef"})
			return err
		})
		return carriedReviews(t, database, artifactID)
	}
	t.Run("control, with a gate", func(t *testing.T) {
		t.Parallel()
		if reviews, approvals := run(t, formKept); reviews != 2 || approvals != 1 {
			t.Fatalf("control, with a gate: reviews = %d, artifact.approved events = %d; want her answer to carry her approval", reviews, approvals)
		}
	})
	t.Run("with no gate", func(t *testing.T) {
		t.Parallel()
		if reviews, approvals := run(t, nil); reviews != 1 || approvals != 0 {
			t.Fatalf("with no gate: reviews = %d, artifact.approved events = %d; want alice's approval of version 1 alone and no event", reviews, approvals)
		}
	})
}

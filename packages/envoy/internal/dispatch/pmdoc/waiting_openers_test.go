//go:build testhooks

package pmdoc

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func useWaitingCopy(t *testing.T) {
	t.Helper()
	schema, err := WaitingCopySchemaForTest("poll")
	if err != nil {
		t.Fatalf("make poll the waiting type: %v", err)
	}
	useTestBlockSchema(t, schema)
	if types := WaitingTypes(); !slices.Equal(types, []string{"poll"}) {
		t.Fatalf("the waiting types are %q, want poll alone", types)
	}
}

func useAskAndPollWaiting(t *testing.T) {
	t.Helper()
	schema, err := BothWaitingSchemaForTest("poll")
	if err != nil {
		t.Fatalf("make ask and poll the waiting types: %v", err)
	}
	useTestBlockSchema(t, schema)
	if types := WaitingTypes(); !slices.Equal(types, []string{"ask", "poll"}) {
		t.Fatalf("the waiting types are %q, want ask then poll", types)
	}
}

type waitingRow struct {
	name, markdown string
	holdsWaiting   bool
}

const waitingPlan = ":::plan_task{#t1}\nRead the version.\n:::\n"

func waitingPlacements(typeName string) []waitingRow {
	block := ":::" + typeName + "{#a1}\nShip it?\n:::\n"
	return []waitingRow{
		{name: "a " + typeName + " block at the top", markdown: block, holdsWaiting: true},
		{name: "a " + typeName + " block in a list item", markdown: "- Context\n\n  :::" + typeName + "{#a1}\n  Ship it?\n  :::\n", holdsWaiting: true},
		{name: "a " + typeName + " block in a blockquote", markdown: "> :::" + typeName + "{#a1}\n> Ship it?\n> :::\n", holdsWaiting: true},
		{name: "a " + typeName + " block in a callout", markdown: "::::callout{#c1 kind=\"note\" title=\"T\"}\nA note.\n\n" + block + "::::\n", holdsWaiting: true},
	}
}

func forEachWaitingSchema(t *testing.T, check func(t *testing.T, rows []waitingRow)) {
	t.Run("shipped", func(t *testing.T) {
		check(t, append(
			waitingPlacements("ask"),
			waitingRow{name: "a plan document", markdown: waitingPlan},
			waitingRow{name: "a plan task beside an ask block", markdown: waitingPlan + "\n:::ask{#a1}\nShip it?\n:::\n", holdsWaiting: true},
		))
	})
	t.Run("poll waits", func(t *testing.T) {
		useWaitingCopy(t)
		check(t, append(
			waitingPlacements("poll"),
			waitingRow{name: "an ask block alone", markdown: ":::ask{#a1}\nShip it?\n:::\n"},
			waitingRow{name: "a plan document", markdown: waitingPlan},
			waitingRow{name: "a plan task beside a poll block", markdown: waitingPlan + "\n:::poll{#a1}\nShip it?\n:::\n", holdsWaiting: true},
		))
	})
	t.Run("ask and poll wait", func(t *testing.T) {
		useAskAndPollWaiting(t)
		check(t, append(append(waitingPlacements("ask"), waitingPlacements("poll")...), waitingRow{name: "a plan document", markdown: waitingPlan}))
	})
}

func recordedPoll(t *testing.T, markdown string) *Node {
	t.Helper()
	asking := strings.ReplaceAll(markdown, ":::poll{", ":::ask{")
	tree := recorded(t, asking)
	if asking != markdown {
		Walk(tree, func(node *Node) bool {
			if node.Type == "ask" {
				node.Type = "poll"
			}
			return true
		})
	}
	return tree
}

func TestHoldsWaitingOpenerFindsAnOpenerWhereverTheRendererWritesOne(t *testing.T) {
	forEachWaitingSchema(t, func(t *testing.T, rows []waitingRow) {
		for _, test := range rows {
			if held := HoldsAskBlock(recordedPoll(t, test.markdown)); held != test.holdsWaiting {
				t.Fatalf("%s: the tree of %q holds a block that waits on a person: %t, want %t", test.name, test.markdown, held, test.holdsWaiting)
			}
			if found := HoldsWaitingOpener(test.markdown); found != test.holdsWaiting {
				t.Errorf("%s: HoldsWaitingOpener of %q = %t, want %t, as its tree holds a block that waits on a person or not", test.name, test.markdown, found, test.holdsWaiting)
			}
		}
	})
}

func TestWaitingOpenersFindTheBlockAsItsMarkdownIsWrittenAndRendered(t *testing.T) {
	requireWaitingOpenersFindTheBlock(t, func(_ *testing.T, markdown string) string { return markdown })
}

func requireWaitingOpenersFindTheBlock(t *testing.T, as func(t *testing.T, markdown string) string) {
	ids := []string{"q1", "a b", `a"b`, "100%_done", "q:1"}
	written := func(typeName, id, rest string) string {
		return ":::" + typeName + "{" + TypedBlockIDAttribute(id) + rest + "}\nShip it?\n:::\n"
	}
	forms := func(typeName, id string) []string {
		return []string{written(typeName, id, ""), written(typeName, id, ` urgency="med"`)}
	}
	holds := func(markdown, id, fence string) bool {
		return slices.ContainsFunc(WaitingOpeners(id), func(opener string) bool { return strings.Contains(markdown, fence+opener) })
	}
	check := func(t *testing.T, waiting, other string) {
		t.Helper()
		for _, id := range ids {
			for _, markdown := range forms(waiting, id) {
				markdown := as(t, markdown)
				if !holds(markdown, id, "::") {
					t.Errorf("no opener of %q stands in %q", id, markdown)
				}
			}
			refused := append(forms(waiting, id+"-other"), ":::plan_task{"+TypedBlockIDAttribute(id)+"}\nRead it.\n:::\n")
			if other != "" {
				refused = append(refused, forms(other, id)...)
			}
			for _, markdown := range refused {
				markdown := as(t, markdown)
				if holds(markdown, id, "") {
					t.Errorf("an opener of %q stands in %q", id, markdown)
				}
			}
		}
	}
	t.Run("shipped", func(t *testing.T) { check(t, "ask", "") })
	t.Run("poll waits", func(t *testing.T) {
		useWaitingCopy(t)
		check(t, "poll", "ask")
	})
	t.Run("ask and poll wait", func(t *testing.T) {
		useAskAndPollWaiting(t)
		check(t, "ask", "")
		check(t, "poll", "")
	})
}

// A scan that installs overtake reads every line under one schema, so it finds each block that
// waits on a person under that schema and none that waits under the other.
func TestAQuestionBlockScanReadsItsLinesUnderOneSchema(t *testing.T) {
	poll, err := WaitingCopySchemaForTest("poll")
	if err != nil {
		t.Fatalf("make poll the waiting type: %v", err)
	}
	askAndPoll, err := BothWaitingSchemaForTest("poll")
	if err != nil {
		t.Fatalf("make ask and poll the waiting types: %v", err)
	}
	useTestBlockSchema(t, poll)
	pollWaits := active.Load()
	useTestBlockSchema(t, askAndPoll)
	bothWait := active.Load()
	const each = 4000
	var markdown strings.Builder
	for index := range each {
		fmt.Fprintf(&markdown, ":::ask{#a%d}\nShip it?\n:::\n\n:::poll{#p%d}\nShip it?\n:::\n\n", index, index)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				pollWaits.install()
				bothWait.install()
			}
		}
	}()
	defer func() {
		close(stop)
		<-stopped
	}()
	for range 20 {
		if found := len(QuestionBlocks(markdown.String())); found != each && found != 2*each {
			t.Fatalf("a scan that installs overtook found %d blocks that wait on a person, want the %d polls or all %d blocks", found, each, 2*each)
		}
	}
}

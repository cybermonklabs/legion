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

func TestHoldsWaitingOpenerFindsAnOpenerWhereverTheRendererWritesOne(t *testing.T) {
	type row struct {
		name, markdown string
		holdsWaiting   bool
	}
	placements := func(typeName string) []row {
		block := ":::" + typeName + "{#a1}\nShip it?\n:::\n"
		return []row{
			{name: "a " + typeName + " block at the top", markdown: block, holdsWaiting: true},
			{name: "a " + typeName + " block in a list item", markdown: "- Context\n\n  :::" + typeName + "{#a1}\n  Ship it?\n  :::\n", holdsWaiting: true},
			{name: "a " + typeName + " block in a blockquote", markdown: "> :::" + typeName + "{#a1}\n> Ship it?\n> :::\n", holdsWaiting: true},
			{name: "a " + typeName + " block in a callout", markdown: "::::callout{#c1 kind=\"note\" title=\"T\"}\nA note.\n\n" + block + "::::\n", holdsWaiting: true},
		}
	}
	const plan = ":::plan_task{#t1}\nRead the version.\n:::\n"
	check := func(t *testing.T, rows []row) {
		t.Helper()
		for _, test := range rows {
			tree, err := Parse(test.markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", test.markdown, err)
			}
			if held := HoldsAskBlock(tree); held != test.holdsWaiting {
				t.Fatalf("%s: the tree of %q holds a block that waits on a person: %t, want %t", test.name, test.markdown, held, test.holdsWaiting)
			}
			rendered, err := Render(tree)
			if err != nil {
				t.Fatalf("render %q: %v", test.markdown, err)
			}
			if found := HoldsWaitingOpener(rendered); found != test.holdsWaiting {
				t.Errorf("%s: HoldsWaitingOpener of the rendering %q = %t, want %t, as its tree holds a block that waits on a person or not", test.name, rendered, found, test.holdsWaiting)
			}
		}
	}
	t.Run("shipped", func(t *testing.T) {
		check(t, append(placements("ask"),
			row{name: "a plan document", markdown: plan},
			row{name: "a plan task beside an ask block", markdown: plan + "\n:::ask{#a1}\nShip it?\n:::\n", holdsWaiting: true},
		))
	})
	t.Run("poll waits", func(t *testing.T) {
		useWaitingCopy(t)
		check(t, append(placements("poll"),
			row{name: "an ask block alone", markdown: ":::ask{#a1}\nShip it?\n:::\n"},
			row{name: "a plan document", markdown: plan},
			row{name: "a plan task beside a poll block", markdown: plan + "\n:::poll{#a1}\nShip it?\n:::\n", holdsWaiting: true},
		))
	})
	t.Run("ask and poll wait", func(t *testing.T) {
		useAskAndPollWaiting(t)
		check(t, append(append(placements("ask"), placements("poll")...), row{name: "a plan document", markdown: plan}))
	})
}

func TestWaitingOpenersFindTheBlockAsItsMarkdownIsWrittenAndRendered(t *testing.T) {
	ids := []string{"q1", "a b", `a"b`, "100%_done", "q:1"}
	written := func(typeName, id, rest string) string {
		return ":::" + typeName + "{" + TypedBlockIDAttribute(id) + rest + "}\nShip it?\n:::\n"
	}
	forms := func(typeName, id string) []string {
		return []string{written(typeName, id, ""), written(typeName, id, ` urgency="med"`)}
	}
	holds := func(t *testing.T, markdown, id, fence string) (inWritten, inRendered bool) {
		t.Helper()
		tree, err := Parse(markdown)
		if err != nil {
			t.Fatalf("parse %q: %v", markdown, err)
		}
		rendered, err := Render(tree)
		if err != nil {
			t.Fatalf("render %q: %v", markdown, err)
		}
		for _, opener := range WaitingOpeners(id) {
			inWritten = inWritten || strings.Contains(markdown, fence+opener)
			inRendered = inRendered || strings.Contains(rendered, fence+opener)
		}
		return inWritten, inRendered
	}
	check := func(t *testing.T, waiting, other string) {
		t.Helper()
		for _, id := range ids {
			for _, markdown := range forms(waiting, id) {
				if inWritten, inRendered := holds(t, markdown, id, "::"); !inWritten || !inRendered {
					t.Errorf("an opener of %q stands in the written %q: %t, and in its rendering: %t; want both", id, markdown, inWritten, inRendered)
				}
			}
			refused := append(forms(waiting, id+"-other"), ":::plan_task{"+TypedBlockIDAttribute(id)+"}\nRead it.\n:::\n")
			if other != "" {
				refused = append(refused, forms(other, id)...)
			}
			for _, markdown := range refused {
				if inWritten, inRendered := holds(t, markdown, id, ""); inWritten || inRendered {
					t.Errorf("an opener of %q stands in the written %q: %t, and in its rendering: %t; want neither", id, markdown, inWritten, inRendered)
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
	pollWaits := servedManifest()
	useTestBlockSchema(t, askAndPoll)
	bothWait := servedManifest()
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

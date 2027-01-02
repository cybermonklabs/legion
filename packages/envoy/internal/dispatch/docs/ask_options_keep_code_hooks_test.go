//go:build testhooks

package docs

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // installs pmdoc's process-wide block schema. Both manifests are built from the shipped one before either is installed.
func TestAnOptionMovedOutOfAnOpenBlockOfAWaitingTypeIsRefused(t *testing.T) {
	pollWaits := pmdoctest.WaitingCopySchema("poll")
	bothWait := pmdoctest.WaitingCopySchema("poll")
	at := slices.IndexFunc(bothWait.Types, func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == "ask" })
	bothWait.Types[at].WaitsOnPerson = true
	flat := func(typ string) string {
		return ":::" + typ + "{#lists urgency=\"med\" multiple=\"false\"}\nWhich build?\n\n- Yes: Ship it\n- Hold: Wait\n:::\n"
	}
	nested := func(outer, inner string) string {
		return "::::" + outer + "{#outer urgency=\"med\" multiple=\"false\"}\nWhich store?\n\n- Outer: Kept\n\n  Outer note.\n\n  :::" + inner +
			"{#inner urgency=\"med\" multiple=\"false\"}\n  Which shelf?\n\n  Shelf note.\n\n  - In: Target\n  - In: Other\n  :::\n- Outer: Second\n::::\n"
	}
	subList := ":::ask{#lists urgency=\"med\" multiple=\"false\"}\nWhich build?\n\n- Yes: Ship it\n\n  - detail: A\n  - detail: B\n- Hold: Wait\n:::\n"
	threeOptions := ":::ask{#lists urgency=\"med\" multiple=\"false\"}\nWhich build?\n\n- First: A\n\n  - first: x\n- Middle: B\n- Last: C\n\n  - last: x\n  - last: y\n:::\n"
	open, answered := map[string]string{"lists": "open"}, map[string]string{"lists": "answered"}
	bothOpen := map[string]string{"outer": "open", "inner": "open"}
	type row struct {
		name, markdown string
		states         map[string]string
		move           string
		lift           string
		before         string
		refused        string
	}
	for _, manifest := range []struct {
		name    string
		schema  *pmdoc.BlockSchema
		waiting []string
		rows    []row
	}{
		{name: "shipped", waiting: []string{"ask"}, rows: []row{
			{name: "ask in ask, an inner option into the outer list", markdown: nested("ask", "ask"), states: bothOpen, move: "In: Target", before: "Outer: Kept", refused: "inner"},
			{name: "ask in ask, the inner question moved out of both", markdown: nested("ask", "ask"), states: bothOpen, move: "Which shelf?", before: "Intro.", refused: "outer"},
			{name: "ask in ask, the inner question's note moved within the inner block", markdown: nested("ask", "ask"), states: bothOpen, move: "Shelf note.", before: "Which shelf?"},
			{name: "an open ask's option list moved out", markdown: flat("ask"), states: open, move: "Yes: Ship it", lift: "bullet_list", before: "Intro.", refused: "lists"},
			{name: "a sub-item of an option moved out", markdown: subList, states: open, move: "detail: B", before: "Intro.", refused: "lists"},
			{name: "a sub-item of an option moved within it", markdown: subList, states: open, move: "detail: B", before: "detail: A"},
			{name: "an option moved into a sub-list under another option", markdown: subList, states: open, move: "Hold: Wait", before: "detail: A", refused: "lists"},
			{name: "an option moved by its own list item into a sub-list under another option", markdown: subList, states: open, move: "Hold: Wait", lift: "list_item", before: "detail: A", refused: "lists"},
			{name: "an option moved among the direct options", markdown: subList, states: open, move: "Hold: Wait", before: "Yes: Ship it"},
			{name: "a sub-item promoted to a direct option", markdown: subList, states: open, move: "detail: B", before: "Hold: Wait"},
			{name: "the first of three options, with its sub-list, moved under the last option's sub-list", markdown: threeOptions, states: open, move: "First: A", lift: "list_item", before: "last: x", refused: "lists"},
		}},
		{name: "poll waits", schema: &pollWaits, waiting: []string{"poll"}, rows: []row{
			{name: "an open poll's option moved out", markdown: flat("poll"), states: open, move: "Hold: Wait", before: "Intro.", refused: "lists"},
			{name: "an open poll's option list moved out", markdown: flat("poll"), states: open, move: "Yes: Ship it", lift: "bullet_list", before: "Intro.", refused: "lists"},
			{name: "a poll with no state yet, its option moved out", markdown: flat("poll"), move: "Hold: Wait", before: "Intro.", refused: "lists"},
			{name: "an answered poll's option moved out", markdown: flat("poll"), states: answered, move: "Hold: Wait", before: "Intro."},
			{name: "a resolved poll's option moved out", markdown: flat("poll"), states: map[string]string{"lists": "resolved"}, move: "Hold: Wait", before: "Intro."},
			{name: "an open poll's option moved within", markdown: flat("poll"), states: open, move: "Hold: Wait", before: "Yes: Ship it"},
			{name: "an ask's option moved out", markdown: flat("ask"), states: open, move: "Hold: Wait", before: "Intro."},
			{name: "an ask in a poll's option, its option moved out", markdown: nested("poll", "ask"), states: bothOpen, move: "In: Target", before: "Intro.", refused: "outer"},
		}},
		{name: "ask and poll wait", schema: &bothWait, waiting: []string{"ask", "poll"}, rows: []row{
			{name: "an open ask's option moved out", markdown: flat("ask"), states: open, move: "Hold: Wait", before: "Intro.", refused: "lists"},
			{name: "an open poll's option moved out", markdown: flat("poll"), states: open, move: "Hold: Wait", before: "Intro.", refused: "lists"},
			{name: "an open ask's option moved within", markdown: flat("ask"), states: open, move: "Hold: Wait", before: "Yes: Ship it"},
			{name: "an open poll's option moved within", markdown: flat("poll"), states: open, move: "Hold: Wait", before: "Yes: Ship it"},
			{name: "ask in poll, an inner option into the outer list", markdown: nested("poll", "ask"), states: bothOpen, move: "In: Target", before: "Outer: Kept", refused: "inner"},
			{name: "poll in ask, an inner option into the outer list", markdown: nested("ask", "poll"), states: bothOpen, move: "In: Target", before: "Outer: Kept", refused: "inner"},
			{name: "ask in poll, an inner option moved within", markdown: nested("poll", "ask"), states: bothOpen, move: "In: Other", before: "In: Target"},
			{name: "ask in poll, the outer option's paragraph beside it moved out", markdown: nested("poll", "ask"), states: bothOpen, move: "Outer note.", before: "Intro.", refused: "outer"},
			{name: "ask in poll, an outer option into the inner list", markdown: nested("poll", "ask"), states: bothOpen, move: "Outer: Second", before: "In: Target", refused: "outer"},
			{name: "an answered ask in an open poll, its option moved out", markdown: nested("poll", "ask"), states: map[string]string{"outer": "open", "inner": "answered"}, move: "In: Target", before: "Intro."},
			{name: "an answered ask in an open poll, its option into the outer list", markdown: nested("poll", "ask"), states: map[string]string{"outer": "open", "inner": "answered"}, move: "In: Target", before: "Outer: Kept"},
			{name: "an open ask in an answered poll, its option into the outer list", markdown: nested("poll", "ask"), states: map[string]string{"outer": "answered", "inner": "open"}, move: "In: Target", before: "Outer: Kept", refused: "inner"},
		}},
	} {
		t.Run(manifest.name, func(t *testing.T) {
			if manifest.schema != nil {
				pmdoctest.UseBlockSchema(t, *manifest.schema)
			}
			if types := pmdoc.WaitingTypes(); !slices.Equal(types, manifest.waiting) {
				t.Fatalf("the waiting types are %q, want %q", types, manifest.waiting)
			}
			for _, row := range manifest.rows {
				tree, err := parseInput("Intro.\n\n" + row.markdown)
				if err != nil {
					t.Fatalf("%s: %v", row.name, err)
				}
				for id := range row.states {
					if typedBlockWithID(tree, id) == nil {
						t.Fatalf("%s: the parsed tree holds no block %s", row.name, id)
					}
				}
				moved := blockIDOfText(t, tree, row.move)
				if row.lift != "" {
					path, err := pmdoc.BlockPathOf(tree, moved)
					if err != nil {
						t.Fatalf("%s: %v", row.name, err)
					}
					at := len(path.Path) - 1
					for at >= 0 && path.Path[at].Type != row.lift {
						at--
					}
					if at < 0 || path.Path[at].ID == "" {
						t.Fatalf("%s: no %s with an id holds %q", row.name, row.lift, row.move)
					}
					moved = path.Path[at].ID
				}
				start := newBatchTree(tree)
				start.askIsOpen = func(ask *pmdoc.Node) (bool, error) {
					state, stored := row.states[ask.ID()]
					return !stored || state == "open", nil
				}
				_, err = applyBatch(start, []model.EditOp{{Op: "move", Block: moved, Before: row.before}}, nil, notInTransaction)
				var invalid *ErrInvalidOp
				switch {
				case row.refused != "" && (!errors.As(err, &invalid) || !strings.Contains(err.Error(), fmt.Sprintf("open ask %q", row.refused))):
					t.Errorf("%s: the move answered %v, want a refusal naming the block %s", row.name, err, row.refused)
				case row.refused == "" && err != nil:
					t.Errorf("%s: the move answered %v, want it applied", row.name, err)
				}
			}
		})
	}
	t.Run("the option list moved under one of its own sub-items in a batch", func(t *testing.T) {
		tree, err := parseInput("Intro.\n\n:::ask{#lists urgency=\"med\" multiple=\"false\"}\nQuestion one.\n\nQuestion two.\n\n- Alpha: Keep\n- Beta: Keep\n\n  - detail: A\n  - detail: B\n- Gamma: Drop\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		pmdoc.AskOf(typedBlockWithID(tree, "lists")).SetState(pmdoc.AskStateOpen)
		detail := blockIDOfText(t, tree, "detail: A")
		path, err := pmdoc.BlockPathOf(tree, detail)
		if err != nil {
			t.Fatal(err)
		}
		var lists []string
		for _, entry := range path.Path {
			if entry.Type == "bullet_list" {
				lists = append(lists, entry.ID)
			}
		}
		if len(lists) != 2 {
			t.Fatalf("detail: A stands in lists %q, want the option list and Beta's sub-list", lists)
		}
		question := blockIDOfText(t, tree, "Question two.")
		_, err = applyOperations(tree, []model.EditOp{
			{Op: "retype", Block: question, Type: "callout", Attributes: map[string]json.RawMessage{"kind": json.RawMessage(`"warning"`)}},
			{Op: "move", Block: lists[1], Before: "block:" + question},
			{Op: "move", Block: lists[0], After: "block:" + detail},
			{Op: "move", Block: question, Before: "Intro."},
		})
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "operation 2:") || !strings.Contains(err.Error(), `open ask "lists"`) {
			t.Fatalf("the batch answered %v, want its third operation refused naming the block lists", err)
		}
	})
}

func typedBlockWithID(tree *pmdoc.Node, id string) *pmdoc.Node {
	var found *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == id {
			found = node
		}
		return found == nil
	})
	return found
}

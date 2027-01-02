//go:build testhooks

package editcompare

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/editgen"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type writtenEditor struct {
	doctext.Codec
	answer func(request []byte) string
}

func (e writtenEditor) Editor() (doctext.Editor, bool) { return e, true }

func (e writtenEditor) Edit(_ context.Context, request []byte) ([]byte, error) {
	return []byte(e.answer(request)), nil
}

func answering(answer string) doctext.Codec {
	return writtenEditor{Codec: doctext.Go(), answer: func([]byte) string { return answer }}
}

func encodedJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

var refusalKinds = []string{
	"anchor ambiguous", "block not found", "error", "find crosses span", "heading not found", "insert does not fit",
	"invalid op", "quote not found", "quote spans blocks",
}

func TestEachRefusalCrosses(t *testing.T) {
	t.Parallel()
	crossed := map[string]int{}
	for _, asked := range readEdits(t, recordedEdits) {
		if asked.Refused == nil || asked.Refused.Change != 0 || strings.HasPrefix(asked.changes()[0].Op, "delete_") {
			continue
		}
		kind := asked.Refused.Refusal["kind"].(string)
		for _, place := range []string{"ahead", "outside"} {
			if other, answered := asked.Refused.Refusal[place].(map[string]any); answered {
				refused := other["refused"].(map[string]any)
				refused["guard"] = map[string]any{}
				other["steps"] = slices.Repeat([]any{map[string]any{"guard": map[string]any{}, "put": []any{}}}, int(refused["change"].(float64)))
			}
		}
		answer, err := asked.answeredBy(t.Context(), answering(encodedJSON(t, map[string]any{
			"is": "refused", "steps": []any{},
			"refused": map[string]any{"change": 0, "guard": map[string]any{}, "refusal": asked.Refused.Refusal},
		})))
		if kind == "insert does not fit" && errors.Is(err, doctext.ErrNoAnswer) && strings.Contains(err.Error(), "lacks an answer for another place") {
			continue
		}
		if err != nil {
			t.Errorf("the refusal of %q: %v", asked.Name, err)
			continue
		}
		crossed[kind]++
		if canonical([]byte(answer.Refusal)) != canonical([]byte(asked.Answer.Refusal)) {
			t.Errorf("the refusal of %q differs: %s", asked.Name, differing(canonical([]byte(asked.Answer.Refusal)), canonical([]byte(answer.Refusal))))
		}
	}
	if kinds := slices.Sorted(maps.Keys(crossed)); !slices.Equal(kinds, refusalKinds) {
		t.Errorf("refusals of the kinds %q crossed, and of %q not", kinds, refusalKinds)
	}
	t.Logf("crossed: %v", crossed)
}

const (
	tableID     = "b2"
	paragraphID = "b1"
)

const tableMarkdown = "Intro.\n\n| a | b |\n| --- | --- |\n| one | two |\n| three | four |\n"

func documentOfMarkdown(t *testing.T, markdown string) json.RawMessage {
	t.Helper()
	minted := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		minted++
		return fmt.Sprintf("b%d", minted)
	})
	if err != nil {
		t.Fatal(err)
	}
	document, err := pmdoc.NodeJSONForTest(tree)
	if err != nil {
		t.Fatal(err)
	}
	return document
}

func rowDeletion(t *testing.T) edit {
	t.Helper()
	return edit{
		Name: "a deleted row", Document: documentOfMarkdown(t, tableMarkdown), Guard: unguarded(),
		Ops: []model.EditOp{{Op: "delete_row", Block: tableID, Index: json.RawMessage("1")}},
	}
}

func settledDeletion(t *testing.T, asked edit) string {
	t.Helper()
	by, err := asked.answeredBy(t.Context(), doctext.Go())
	if err != nil || by.Refusal != "" {
		t.Fatalf("the server's rules answer %+v, %v", by, err)
	}
	put := map[string]any{"where": map[string]any{"is": "blocks", "from": 1, "to": 2}, "nodes": []json.RawMessage{by.Blocks[1]}}
	table := strings.TrimPrefix(by.Markdown, "Intro.\n\n")
	return encodedJSON(t, map[string]any{
		"is":    "settled",
		"steps": []any{map[string]any{"guard": map[string]any{}, "put": []any{put}}},
		"settled": []any{map[string]any{
			"put": put, "markdown": table, "starts": []int{0}, "same": true,
			"offsets": []any{map[string]any{"id": tableID, "type": "table", "from": 0, "to": len(table) - 1}},
			"grew":    map[string]int{"elements": 0, "nodes": 0, "cells": 0},
		}},
	})
}

func settledWhole(t *testing.T, asked edit, guard, deleted map[string]any) string {
	t.Helper()
	before, err := asked.tree()
	if err != nil {
		t.Fatal(err)
	}
	by, err := asked.answeredBy(t.Context(), doctext.Go())
	if err != nil || by.Refusal != "" {
		t.Fatalf("the server's rules answer %+v, %v", by, err)
	}
	after, err := documentOf(by.Blocks)
	if err != nil {
		t.Fatal(err)
	}
	writings, err := doctext.Go().Write(t.Context(), []doctext.Run{{Blocks: before.Children, Place: doctext.Whole}, {Blocks: after.Children, Place: doctext.Whole}})
	if err != nil {
		t.Fatal(err)
	}
	was, written := writings[0], writings[1]
	put := map[string]any{"where": map[string]any{"is": "blocks", "from": 0, "to": len(before.Children)}, "nodes": by.Blocks}
	step := map[string]any{"guard": guard, "put": []any{put}}
	if deleted != nil {
		step["deleted"] = deleted
	}
	return encodedJSON(t, map[string]any{
		"is": "settled", "steps": []any{step},
		"settled": []any{map[string]any{
			"put": put, "markdown": written.Markdown, "starts": written.Starts, "same": written.Same,
			"offsets": mapped(written.Offsets, func(offset pmdoc.BlockOffset) doctext.EditorOffset {
				return doctext.EditorOffset{ID: offset.ID, Type: offset.Type, From: offset.From, To: offset.To}
			}),
			"grew": map[string]int{
				"elements": written.Counts.Elements - was.Counts.Elements, "nodes": written.Counts.Nodes - was.Counts.Nodes, "cells": written.Counts.Cells - was.Counts.Cells,
			},
		}},
	})
}

func TestTheEditorsAnswerIsTaken(t *testing.T) {
	t.Parallel()
	quoted := map[string]any{"quoteBlock": paragraphID}
	for name, row := range map[string]struct {
		markdown       string
		op             model.EditOp
		guard, deleted map[string]any
		named, other   []string
	}{
		"a row":   {op: rowDeletion(t).Ops[0], guard: map[string]any{}, named: []string{tableID}, other: []string{paragraphID}},
		"a block": {op: model.EditOp{Op: "delete", Block: paragraphID}, guard: map[string]any{"removes": []int{0}}, deleted: map[string]any{"block": paragraphID, "held": []string{}}, named: []string{paragraphID}, other: []string{tableID}},
		"a quote": {op: model.EditOp{Op: "delete", Find: "Intro"}, guard: quoted, deleted: map[string]any{"held": []string{}}, named: []string{paragraphID}, other: []string{tableID}},
		"a quote that takes its blockquote with it": {
			markdown: "> Alone.\n\nOutro.\n", op: model.EditOp{Op: "delete", Find: "Alone."}, guard: map[string]any{"quoteBlock": "b2", "removes": []int{0}}, deleted: map[string]any{"held": []string{}},
			named: []string{"b1", "b2"}, other: []string{"b2"},
		},
		"other words":      {op: model.EditOp{Op: "replace", Find: "Intro", With: "Start"}, guard: quoted, named: []string{paragraphID}, other: []string{tableID}},
		"a block moved":    {op: model.EditOp{Op: "move", Block: paragraphID, After: "block:" + tableID}, guard: map[string]any{"removes": []int{0}}, named: []string{paragraphID, tableID}, other: []string{tableID}},
		"a block inserted": {op: model.EditOp{Op: "insert", Markdown: "More.", After: "Intro."}, guard: quoted, named: []string{paragraphID}, other: []string{tableID}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			asked := edit{Name: name, Document: documentOfMarkdown(t, cmp.Or(row.markdown, tableMarkdown)), Ops: []model.EditOp{row.op}, Guard: unguarded()}
			answer := settledWhole(t, asked, row.guard, row.deleted)
			tree, err := asked.tree()
			if err != nil {
				t.Fatal(err)
			}
			_, blocks := editgen.Tokens(tree)
			var byServer []docs.EditAnswerForTest
			for _, named := range [][]string{nil, row.named, row.other} {
				guarded := asked
				if named != nil {
					guarded.Guard.Blocks = slices.DeleteFunc(slices.Clone(blocks), func(block model.EditBlockPrecondition) bool { return !slices.Contains(named, block.ID) })
				}
				given, err := guarded.answeredBy(t.Context(), doctext.Go())
				if err != nil {
					t.Fatal(err)
				}
				byServer = append(byServer, given)
				taken, err := guarded.answeredBy(t.Context(), askingFirst(t, answer))
				if err != nil {
					t.Fatal(err)
				}
				if differs := judge(guarded, side{given, goCopy{}}, side{taken, goCopy{}}); differs.kind != sameAnswer {
					t.Errorf("guarded by %q, the answers differ in %s: %s", named, differs.kind, differs.detail)
				}
			}
			if byServer[1].Refusal != "" || byServer[2].Refusal == "" && byServer[1].Facts == byServer[2].Facts {
				t.Errorf("the server's rules answer %+v guarded by %q, and %+v guarded by %q", byServer[1], row.named, byServer[2], row.other)
			}
		})
	}
}

func askingFirst(t *testing.T, answer string) doctext.Codec {
	t.Helper()
	calls := 0
	t.Cleanup(func() {
		if calls != 2 {
			t.Errorf("the editor's code was asked %d times, want 2", calls)
		}
	})
	return writtenEditor{Codec: doctext.Go(), answer: func(request []byte) string {
		var sent struct {
			FreshIDs []string       `json:"freshIds"`
			HeldIDs  map[string]int `json:"heldIds"`
			Words    []string       `json:"words"`
		}
		if err := json.Unmarshal(request, &sent); err != nil {
			t.Error(err)
		}
		switch calls++; {
		case len(sent.FreshIDs) < 9:
			return `{"is":"missing","needs":[{"is":"fresh ids","count":9},{"is":"count of ids","ids":["b2"]},{"is":"blocks with words","words":["one"]}]}`
		case len(sent.FreshIDs) != 9 || sent.HeldIDs["b2"] != 1 || !slices.Equal(sent.Words, []string{"one"}):
			t.Errorf("the second call holds %+v", sent)
		}
		return answer
	}}
}

func TestAnAnswerThatDoesNotFitIsNoAnswer(t *testing.T) {
	t.Parallel()
	asked := rowDeletion(t)
	settled := settledDeletion(t, asked)
	swapped := func(from, to string) string {
		t.Helper()
		if !strings.Contains(settled, from) {
			t.Fatalf("%q is not in %s", from, settled)
		}
		return strings.Replace(settled, from, to, 1)
	}
	refused := func(refusal string) string {
		return `{"is":"refused","steps":[],"refused":{"change":0,"guard":{},"refusal":` + refusal + `}}`
	}
	const misfit = `{"kind":"insert does not fit","op":"insert","field":"after","anchor":"x","holder":{"type":"callout","id":"c1"},"rule":"paragraph+","broken":"a heading"}`
	for name, answer := range map[string]string{
		"no JSON":                          `{`,
		"two values":                       settled + `{}`,
		"another field":                    swapped(`"is":"settled"`, `"is":"settled","more":1`),
		"a field less":                     swapped(`,"same":true`, ``),
		"a failure":                        `{"error":{"message":"it broke","stack":"at a line"}}`,
		"another kind":                     `{"is":"found"}`,
		"a step less":                      `{"is":"settled","steps":[],"settled":[]}`,
		"a step too many":                  `{"is":"settled","steps":[{"guard":{},"put":[]},{"guard":{},"put":[]}],"settled":[]}`,
		"a refusal beside a text":          swapped(`"is":"settled"`, `"is":"settled","refused":{"change":0,"refusal":{"kind":"invalid op","field":"a","reason":"b"}}`),
		"a deletion that is none":          swapped(`"steps":[{"guard":{}`, `"steps":[{"deleted":{"held":[]},"guard":{}`),
		"text read by a deletion":          swapped(`"steps":[{"guard":{}`, `"steps":[{"read":[{"type":"check","attrs":{"id":"c1"},"content":[{"type":"paragraph"}]}],"guard":{}`),
		"nodes past the end":               `{"is":"settled","steps":[{"guard":{},"put":[{"where":{"is":"blocks","from":1,"to":3},"nodes":[]}]}],"settled":[]}`,
		"nodes in a block that is none":    `{"is":"settled","steps":[{"guard":{},"put":[{"where":{"is":"children","of":[7],"from":0,"to":0},"nodes":[]}]}],"settled":[]}`,
		"nodes in the wrong order":         `{"is":"settled","steps":[{"guard":{},"put":[{"where":{"is":"blocks","from":1,"to":2},"nodes":[]},{"where":{"is":"blocks","from":0,"to":1},"nodes":[]}]}],"settled":[]}`,
		"words of a paragraph":             `{"is":"settled","steps":[{"guard":{},"put":[{"where":{"is":"content","of":[0],"from":0,"to":1},"nodes":[]}]}],"settled":[]}`,
		"a document without a block":       `{"is":"settled","steps":[{"guard":{},"put":[{"where":{"is":"blocks","from":0,"to":2},"nodes":[]}]}],"settled":[]}`,
		"a node that no document holds":    strings.ReplaceAll(settled, `"type":"table"`, `"type":"chart"`),
		"an unknown attribute":             swapped(`"attrs":{`, `"attrs":{"tint":"red",`),
		"a text of a part of a block":      `{"is":"settled","steps":[{"guard":{},"put":[]}],"settled":[` + `{"put":{"where":{"is":"children","of":[1],"from":1,"to":2},"nodes":[]},"markdown":"","starts":[],"offsets":[],"grew":{"elements":0,"nodes":0,"cells":0},"same":true}` + `]}`,
		"a start less":                     swapped(`"starts":[0]`, `"starts":[]`),
		"a start past the text":            swapped(`"starts":[0]`, `"starts":[9000]`),
		"a place past the text":            swapped(`"offsets":[{"from":0,`, `"offsets":[{"from":9000,`),
		"a place for another block":        swapped(`"id":"b2","to"`, `"id":"b9","to"`),
		"a refusal of no kind":             refused(`{"kind":"no idea"}`),
		"a refusal that lacks a field":     refused(`{"kind":"invalid op","field":"block"}`),
		"a refusal for no cause":           refused(`{"kind":"error","wraps":"bad luck","message":"bad luck"}`),
		"a refusal that hides its cause":   refused(`{"kind":"error","wraps":"target not found","message":"no block"}`),
		"a refusal at no place":            refused(`{"kind":"anchor ambiguous","names":"quote","target":"x","candidates":[{"from":{"block":[0],"offset":1},"to":{"block":[9],"offset":2},"context":"x"}]}`),
		"a refusal past the end":           refused(`{"kind":"anchor ambiguous","names":"quote","target":"x","candidates":[{"from":{"block":[0],"offset":1},"to":{"block":[1],"offset":900},"context":"x"}]}`),
		"a misfit without its other place": refused(misfit),
		"a refusal of no change":           `{"is":"refused","steps":[],"refused":{"change":1,"guard":{},"refusal":{"kind":"invalid op","field":"a","reason":"b"}}}`,
		"a need for a block it has":        `{"is":"missing","needs":[{"is":"blocks","at":[0]}]}`,
		"a need for the document":          `{"is":"missing","needs":[{"is":"document"}]}`,
		"no need":                          `{"is":"missing","needs":[]}`,
		"a need without end":               `{"is":"missing","needs":[{"is":"blocks with words","words":["one"]}]}`,
		"a need for too many ids":          `{"is":"missing","needs":[{"is":"fresh ids","count":900000000}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			given, err := asked.answeredBy(t.Context(), answering(answer))
			if !errors.Is(err, doctext.ErrUnavailable) {
				t.Errorf("the edit is answered with %+v, %v, want doctext.ErrUnavailable", given, err)
				return
			}
			t.Log(err)
		})
	}
}

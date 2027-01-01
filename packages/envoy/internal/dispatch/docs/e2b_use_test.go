package docs

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestE2bUse(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "# Plan\n\nIntro says **what** it says.\n\n:::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n\n- one: First.\n- two: Second.\n:::\n\n| a | b |\n| --- | --- |\n| 1 | 2 |\n| 3 | 4 |\n\n:::plan_task{#t1}\nBuild it.\n:::\n\nMiddle.\n\nTail.\n")
	ctx := context.Background()
	idOf := func(nodeType string, at int) string {
		id := ""
		pmdoc.Walk(liveTree(t, service, artifactID), func(node *pmdoc.Node) bool {
			if node.Type == nodeType {
				if at == 0 && id == "" {
					id = node.ID()
				}
				at--
			}
			return true
		})
		return id
	}
	token := func() *model.EditPrecondition {
		token, err := nodeToken(liveTree(t, service, artifactID))
		if err != nil {
			t.Fatal(err)
		}
		return &model.EditPrecondition{Document: token}
	}
	stale := token()
	var out strings.Builder
	for _, edit := range []struct {
		name  string
		guard func() *model.EditPrecondition
		ops   func() []model.EditOp
	}{
		{"a replace", nil, func() []model.EditOp { return []model.EditOp{{Op: "replace", Find: "Intro says", With: "Intro said"}} }},
		{"a question reworded", nil, func() []model.EditOp {
			return []model.EditOp{{Op: "replace", Find: "Which one?", With: "Which of them?"}}
		}},
		{"a question added", nil, func() []model.EditOp {
			return []model.EditOp{{Op: "insert", After: "end", Markdown: ":::ask{#q2 urgency=\"low\" multiple=\"false\"}\nWhen?\n\n- now: Now.\n- later: Later.\n:::"}}
		}},
		{"wrong: a pointer to no block", nil, func() []model.EditOp {
			return []model.EditOp{{Op: "insert", After: "end", Markdown: ":::plan_task{#t2 needs=\"dispatch://DOC-1/artifact/plan#b-absent\"}\nShip it.\n:::"}}
		}},
		{"wrong: a check of CI without words", nil, func() []model.EditOp {
			return []model.EditOp{{Op: "insert", After: "end", Markdown: ":::check{#c1 ci_check=\"build\" branches=\"a..b\"}\nIt builds.\n:::"}}
		}},
		{"wrong: a question without a question", nil, func() []model.EditOp {
			return []model.EditOp{{Op: "insert", After: "end", Markdown: ":::ask{#q3 urgency=\"low\" multiple=\"false\"}\n- now: Now.\n:::"}}
		}},
		{"a question moved", nil, func() []model.EditOp { return []model.EditOp{{Op: "move", Block: "q2", After: "start"}} }},
		{"a question deleted", nil, func() []model.EditOp { return []model.EditOp{{Op: "delete", Block: "q1"}} }},
		{"a question deleted by a token", token, func() []model.EditOp { return []model.EditOp{{Op: "delete", Block: "q1"}} }},
		{"a row deleted by a token", token, func() []model.EditOp {
			return []model.EditOp{{Op: "delete_row", Block: idOf("table", 0), Index: []byte("1")}}
		}},
		{"wrong: a row deleted by an old token", func() *model.EditPrecondition { return stale }, func() []model.EditOp {
			return []model.EditOp{{Op: "delete_row", Block: idOf("table", 0), Index: []byte("1")}}
		}},
		{"several operations", nil, func() []model.EditOp {
			return []model.EditOp{{Op: "replace", Find: "Tail", With: "End"}, {Op: "insert", After: "start", Markdown: "First.\n\n- a\n- b"}, {Op: "replace", Find: "When?", With: "At what time?"}, {Op: "delete", Find: "Middle."}}
		}},
		{"a retype", nil, func() []model.EditOp {
			return []model.EditOp{{Op: "retype", Block: idOf("paragraph", 0), Type: "callout", Attributes: model.EditAttributes{"kind": []byte(`"note"`)}}}
		}},
		{"wrong: a replace by an old token", func() *model.EditPrecondition { return stale }, func() []model.EditOp {
			return []model.EditOp{{Op: "replace", Find: "First.", With: "Start."}}
		}},
		{"wrong: words that are not there", nil, func() []model.EditOp { return []model.EditOp{{Op: "replace", Find: "Nowhere to be found", With: "x"}} }},
	} {
		var last int64
		if err := service.store.Pool.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&last); err != nil {
			t.Fatal(err)
		}
		var guard *model.EditPrecondition
		if edit.guard != nil {
			guard = edit.guard()
		}
		outcome, err := joinedApplyOps(service, artifactID, edit.ops(), model.Actor{Kind: "session", ID: "writer"}, guard)
		fmt.Fprintf(&out, "== %s\nerror: %v\napplied %d changed %t unchanged %v token %s added %+v unguarded %+v rewords %t\nanswer:\n%s\n", edit.name, err,
			outcome.Applied, outcome.Changed, outcome.Unchanged, outcome.Token, outcome.AddedAskBlocks, outcome.UnguardedBlocks, outcome.RewordsAsks(), outcome.Written)
		markdown, err := renderTree(liveTree(t, service, artifactID))
		fmt.Fprintf(&out, "stored (%v):\n%s", err, markdown)
		rows, err := service.store.Pool.Query(ctx, `select type, coalesce(payload->>'block_id', '') from events where id > $1 order by id`, last)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var kind, block string
			if err := rows.Scan(&kind, &block); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&out, "event %s %s\n", kind, block)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	fresh := map[string]string{}
	text := mintedBlockID.ReplaceAllStringFunc(out.String(), func(id string) string {
		if fresh[id] == "" {
			fresh[id] = fmt.Sprintf("fresh%d", len(fresh)+1)
		}
		return fresh[id]
	})
	if err := os.WriteFile(os.Getenv("E2B_USE_OUT"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

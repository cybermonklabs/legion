package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	editStepsShort = "# Spec\n\nThe service reads the queue.\n\n:::callout{#lane}\nThe lane is free.\n:::\n"
	editStepsMost  = 40
)

func editStepsBlocks(blocks int) string {
	made := make([]string, blocks)
	for i := range made {
		made[i] = [...]string{
			"The worker waits.",
			fmt.Sprintf("- Read job %d.\n- Ack it.", i),
			fmt.Sprintf("```\njob %04d %s\n```", i, strings.Repeat("value ", 90)),
			fmt.Sprintf("- Keep job %d.", i),
			fmt.Sprintf(":::callout{#note-%d}\nJob %d is late.\n:::", i, i),
			fmt.Sprintf("| Job | State |\n| --- | --- |\n| %d | late |", i),
		}[i%6]
	}
	return strings.Join(made, "\n\n")
}

func TestAFallbackWalkSplitsALargeChangeIntoDocumentsAFreshWalkFinds(t *testing.T) {
	t.Parallel()
	short := editStepsShort
	long := strings.Replace(short, "free", "taken", 1) + "\n" + editStepsBlocks(838) + "\n"
	for _, text := range []*string{&short, &long} {
		tree, err := pmdoc.ParseRendering(*text)
		if err != nil {
			t.Fatal(err)
		}
		*text, err = pmdoc.Render(tree)
		if err != nil {
			t.Fatal(err)
		}
	}
	vs := []mixEditVersion{{number: 2, text: long}, {number: 1, text: short}}
	walk := planEditWalk(vs)
	if walk == nil || !walk.fallback {
		t.Fatalf("UNKNOWN: the walk between the two texts is %+v, want a fallback", walk)
	}
	if len(walk.steps) < 838/editStepsMost {
		t.Fatalf("a change of 838 blocks takes %d edits, want at least %d", len(walk.steps), 838/editStepsMost)
	}
	if walk.texts[0] != long || walk.texts[len(walk.texts)-1] != short {
		t.Error("the walk does not run from the newer version's text to the older one's")
	}
	fresh := planEditWalk(vs)
	for depth, text := range walk.texts {
		if !fresh.align(text) || fresh.depth != depth {
			t.Fatalf("a walk planned again finds the text at depth %d at %d", depth, fresh.depth)
		}
		tree, err := pmdoc.ParseRendering(text)
		if err != nil {
			t.Fatalf("the text at depth %d is no document: %v", depth, err)
		}
		if again, err := pmdoc.Render(tree); err != nil || again != text {
			t.Fatalf("the text at depth %d does not render as it reads: %v", depth, err)
		}
		n := 0
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.ID() == "lane" {
				n++
			}
			return true
		})
		if n != 1 {
			t.Fatalf("the text at depth %d holds the block that both versions hold %d times, want 1", depth, n)
		}
	}
}

func TestAnExactWalkSendsNoEditOverTheMostOperations(t *testing.T) {
	t.Parallel()
	var items strings.Builder
	for i := range 45 {
		fmt.Fprintf(&items, "- Drain lane %d now.\n", i)
	}
	walk := planEditWalk([]mixEditVersion{{number: 2, text: editStepsShort + "\n" + items.String()}, {number: 1, text: editStepsShort}})
	if walk == nil {
		t.Fatal("the removal of a list of 45 items has no walk")
	}
	for i, step := range walk.steps {
		if n := max(len(step.undo.Ops), len(step.redo.Ops)); n > editStepsMost {
			t.Errorf("step %d sends an edit of %d operations, want at most %d", i, n, editStepsMost)
		}
	}
}

func TestAChangeOverTheMostOperationsIsCarriedOverToTheDocumentsNextEdits(t *testing.T) {
	t.Parallel()
	taken := map[string]any{"op": "replace", "find": "The lane is free.", "with": "The lane is taken."}
	var paragraphs []string
	var reworded []map[string]any
	for i := range 25 {
		paragraphs = append(paragraphs, fmt.Sprintf("Lane %d is open.", i), fmt.Sprintf("Its owner is worker %d.", i))
		reworded = append(reworded, map[string]any{"op": "replace", "find": paragraphs[2*i], "with": fmt.Sprintf("Lane %d is shut.", i)})
	}
	for name, tc := range map[string]struct {
		first   string
		ops     []map[string]any
		refused bool
	}{
		"a fallback": {first: editStepsShort,
			ops: []map[string]any{taken, {"op": "insert", "after": "end", "markdown": editStepsBlocks(100)}}},
		"an exact walk the server refused": {first: "# Spec\n\n" + strings.Join(paragraphs, "\n\n") + "\n", ops: reworded, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := writeEditHistory(t, 0, tc.first, tc.ops)
			s := &mixSetup{edits: newMixEditWalks(h.url)}
			t.Cleanup(s.edits.close)
			if walk := planEditWalk([]mixEditVersion{{number: 2, text: h.texts[2]}, {number: 1, text: h.texts[1]}}); walk == nil || walk.fallback == tc.refused {
				t.Fatalf("UNKNOWN: the walk between the two versions is %+v, want one with fallback %t", walk, !tc.refused)
			}
			seed := uint64(0)
			edit := func(call func(body any) callResult) (callResult, bool) {
				seed++
				return h.replayed(t, s, seed).(*mixEdit).write(context.Background(), call)
			}
			if tc.refused {
				edit(func(any) callResult { return callResult{status: http.StatusConflict} })
			}
			for _, end := range []int{1, 2} {
				for sent, now := 0, ""; now != h.texts[end]; sent++ {
					if sent == 10 {
						t.Fatalf("10 edits do not bring the document to the text of version %d, byte for byte", end)
					}
					before, _ := newestVersion(t, h.database.Pool, h.doc)
					ops := 0
					res, _ := edit(func(body any) callResult {
						ops = len(body.(mixEditRequest).Ops)
						status, answer := editTestCall(t, h.handler, http.MethodPost, "/api/v1/artifacts/"+h.doc+"/edits", "", body)
						return callResult{status: status, body: answer}
					})
					var after int
					after, now = newestVersion(t, h.database.Pool, h.doc)
					if res.status != http.StatusOK || after != before+1 {
						t.Fatalf("edit %d towards version %d was answered %d %.300s and left version %d (from %d), want 200 and the next version", sent+1, end, res.status, res.body, after, before)
					}
					if ops == 0 || ops > editStepsMost {
						t.Errorf("edit %d towards version %d holds %d operations, want 1 to %d", sent+1, end, ops, editStepsMost)
					}
				}
			}
		})
	}
}

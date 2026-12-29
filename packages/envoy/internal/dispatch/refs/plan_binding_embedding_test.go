package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

const (
	planBindingNeed  = "dispatch://OTHER-1/artifact/plan-md#b-build"
	planBindingIssue = "dispatch://OTHER-2"
	planBindingNoted = "dispatch://OTHER-3/artifact/plan-md#b-note"
	planBindingKeys  = "OTHER-1,OTHER-2"
)

func planBindingTask(id, attributes, body string) string {
	return ":::plan_task{#" + id + " " + attributes + "}\n" + body + "\n:::"
}

func planBindingFootnoteTask(label, id, attributes, body string) string {
	return "[^" + label + "]: " + planBindingTask(id, attributes, body)
}

func planBindingLongTask() string {
	needs := make([]string, 0, 26)
	for i := range 25 {
		needs = append(needs, fmt.Sprintf("dispatch://FILLER-%d/artifact/plan-md#b-part%02d", i+1, i+1))
	}
	needs = append(needs, planBindingNeed)
	body := strings.TrimSpace(strings.Repeat("The task says what it says, at length. ", 12))
	return planBindingTask("long", `role="implementer" needs="`+strings.Join(needs, " ")+`"`, body)
}

func planBindingDocument() (string, []part) {
	parts := []part{
		{"b1", "heading", "# Plan"},
		{"b2", "paragraph", "The delivery plan stays readable."},
		{"b3", "plan_task", planBindingTask("assemble",
			`role="implementer" needs="`+planBindingNeed+`" issue="`+planBindingIssue+`"`, "Assemble the parts.")},
		{"b4", "plan_task", planBindingFootnoteTask("note", "noted",
			`needs="`+planBindingNoted+`"`, "Note the parts.")},
		{"b5", "plan_task", planBindingLongTask()},
	}
	markdown, _ := documentOf(parts)
	return markdown, parts
}

func requireNoPlanBinding(t *testing.T, what string, texts map[string]string, keys []string) {
	t.Helper()
	for id, stored := range texts {
		for _, key := range keys {
			if strings.Contains(stored, key) {
				t.Errorf("%s %s embeds %s, an issue its reader may not see:\n%s", what, id, key, stored)
			}
		}
	}
}

func requireCutByTheSearchFunction(t *testing.T, tx pgx.Tx, what string, texts map[string]string) {
	t.Helper()
	for id, stored := range texts {
		var cut string
		if err := tx.QueryRow(context.Background(),
			`select public.search_without_plan_bindings($1)`, stored).Scan(&cut); err != nil {
			t.Fatalf("cut %s %s: %v", what, id, err)
		}
		if cut != stored {
			t.Errorf("%s %s embeds a text the search cut still changes:\n stored %q\n cut    %q", what, id, stored, cut)
		}
	}
}

func windowTextsIn(t *testing.T, tx pgx.Tx, kind, ownerKey string) map[string]string {
	t.Helper()
	texts := map[string]string{}
	for id, row := range windowRowsOf(t, tx, kind, ownerKey) {
		texts[id] = row.text
	}
	return texts
}

func TestADocumentsWindowsEmbedNoPlanBindingValue(t *testing.T) {
	t.Parallel()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "plan-md")
	markdown, parts := planBindingDocument()
	_, blocks := documentOf(parts)
	indexVersionAndWindow(t, tx, artifact, 1, markdown, blocks, "the plan")

	windows := windowTextsIn(t, tx, DocumentWindowKind, artifact)
	if len(windows) == 0 {
		t.Fatal("the plan holds no window: this test would prove nothing")
	}
	requireNoPlanBinding(t, "window", windows, strings.Split(planBindingKeys, ","))
	requireCutByTheSearchFunction(t, tx, "window", windows)

	var footnoteCut string
	if err := tx.QueryRow(context.Background(), `select public.search_without_plan_bindings($1)`,
		planBindingFootnoteTask("note", "noted", `needs="`+planBindingNoted+`"`, "Note the parts.")).Scan(&footnoteCut); err != nil {
		t.Fatalf("cut the footnote task: %v", err)
	}
	embedded, searched := false, strings.Contains(footnoteCut, "OTHER-3")
	held := false
	for _, stored := range windows {
		embedded = embedded || strings.Contains(stored, "OTHER-3")
		held = held || strings.Contains(stored, "Assemble the parts.") && strings.Contains(stored, ":::plan_task{#assemble")
	}
	if embedded != searched {
		t.Errorf("the windows hold the footnote task's value %t and the search text holds it %t: both texts take the one cut", embedded, searched)
	}
	if !held {
		t.Errorf("no window holds the task's own words under its opening line: the cut took more than the binding values:\n%v", windows)
	}
}

func TestADocumentWithNoPlanTaskEmbedsTheTextItEmbeddedBefore(t *testing.T) {
	t.Parallel()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "notes-md")
	markdown, blocks := documentOf([]part{
		{"b1", "heading", "# Notes"},
		{"b2", "paragraph", "A paragraph that names no task."},
		{"b3", "heading", "# More"},
		{"b4", "paragraph", "Another paragraph, with a needs=\"dispatch://OTHER-1\" of prose alone."},
	})
	indexVersionAndWindow(t, tx, artifact, 1, markdown, blocks, "the notes")

	stored := windowTextsIn(t, tx, DocumentWindowKind, artifact)
	want := map[string]string{}
	for _, window := range DocumentWindows("notes-md", markdown, blocks) {
		want[window.IDSuffix] = window.Text
	}
	if len(want) == 0 {
		t.Fatal("the notes hold no window: this test would prove nothing")
	}
	for id, text := range want {
		if stored[id] != text {
			t.Errorf("window %s of a document holding no plan task embeds %q, want %q, the text this build builds with no cut",
				id, stored[id], text)
		}
	}
	if len(stored) != len(want) {
		t.Errorf("the document holds %d windows, want %d", len(stored), len(want))
	}
}

func TestTheCutLeavesATextHoldingNoPlanTaskUntouched(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	texts := []string{"A paragraph.", "", "needs=\"dispatch://OTHER-1\" in prose", strings.Repeat("x", itemblocks.WindowTextChars)}
	cut, err := cutPlanBindings(ctx, tx, texts)
	if err != nil {
		t.Fatalf("cut the texts: %v", err)
	}
	for i, text := range texts {
		if cut[i] != text {
			t.Errorf("the cut answered %q for %q, want it unchanged: none holds a plan task's opening line", cut[i], text)
		}
	}
}

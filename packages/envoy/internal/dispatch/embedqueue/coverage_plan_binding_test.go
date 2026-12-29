package embedqueue

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	planBindingNeed  = "dispatch://OTHER-1/artifact/plan-md#b-build"
	planBindingIssue = "dispatch://OTHER-2"
	planBindingProse = "dispatch://OTHER-9"
)

var planBindingKeys = []string{"OTHER-1", "OTHER-2"}

func planBindingTask(attributes string) string {
	return ":::plan_task{#assemble " + attributes + "}\nAssemble the parts.\n:::"
}

func planBindingOpener(t *testing.T, runes int) string {
	t.Helper()
	body := strings.TrimSpace(strings.Repeat("The task says what it says, at length. ", 12))
	task := func(fillers int) string {
		needs := make([]string, 0, fillers+1)
		for index := range fillers {
			needs = append(needs, fmt.Sprintf("dispatch://FILLER-%d/artifact/plan-md#b-part%02d", index+1, index+1))
		}
		needs = append(needs, planBindingNeed)
		return ":::plan_task{#assemble role=\"implementer\" issue=\"" + planBindingIssue + "\" needs=\"" +
			strings.Join(needs, " ") + "\"}\n" + body + "\n:::"
	}
	fillers := 0
	for len([]rune(strings.Split(task(fillers+1), "\n")[0])) <= runes {
		fillers++
	}
	text := task(fillers)
	if length := len([]rune(strings.Split(text, "\n")[0])); length > runes || length < runes-80 {
		t.Fatalf("the opening line is %d runes, want about %d: the test would window something else", length, runes)
	}
	if len([]rune(text)) <= itemblocks.WindowTextChars {
		t.Fatalf("the task is %d runes, no longer than one window: the test would window something else", len([]rune(text)))
	}
	return text
}

type planBindingDocument struct {
	artifact string
	blocks   []itemblocks.WindowBlock
	markdown string
}

func seedPlanBindingDocument(t *testing.T, database *store.Store, project string, blocks []itemblocks.WindowBlock) planBindingDocument {
	t.Helper()
	ctx := context.Background()
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ($1, 'Test', 'alice') on conflict (key) do nothing`, project)
	texts := make([]string, len(blocks))
	for index, block := range blocks {
		texts[index] = block.Text
	}
	document := planBindingDocument{blocks: blocks, markdown: strings.Join(texts, "\n\n")}
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by, ref_key)
		values ($1, 'plan-md', 'plan.md', 'doc', '{"kind":"user","id":"alice"}', $1 || '/plan-md')
		returning id::text`, project).Scan(&document.artifact); err != nil {
		t.Fatalf("seed the document of %s: %v", project, err)
	}
	addVersion(t, database.Pool, document.artifact, 1, document.markdown)
	mustExec(t, database.Pool, `
		insert into document_block_versions (artifact_id, version, windows_owed_at) values ($1::uuid, 1, null)
		on conflict (artifact_id) do update set version = 1, windows_owed_at = null`, document.artifact)
	return document
}

func writeWindowsAsTheReleaseBefore(t *testing.T, database *store.Store, document planBindingDocument) {
	t.Helper()
	for _, window := range itemblocks.DocumentWindows("plan.md", document.blocks) {
		enqueueWindow(t, database.Pool, "document_block", document.artifact, window.IDSuffix, window.Text, window.Covers...)
	}
}

func windowTextsOf(t *testing.T, database *store.Store, artifact string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select id, text_snapshot from embeddings where kind = 'document_block' and split_part(id, '#', 1) = $1`, artifact)
	if err != nil {
		t.Fatalf("read the windows of %s: %v", artifact, err)
	}
	defer rows.Close()
	texts := map[string]string{}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			t.Fatalf("read a window of %s: %v", artifact, err)
		}
		texts[id] = text
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s: %v", artifact, err)
	}
	return texts
}

func requireAWindowHoldsAKey(t *testing.T, texts map[string]string, what string) {
	t.Helper()
	for _, text := range texts {
		for _, key := range planBindingKeys {
			if strings.Contains(text, key) {
				return
			}
		}
	}
	t.Fatalf("%s: no window holds a binding value, so this test would prove nothing:\n%v", what, texts)
}

func owesWindows(t *testing.T, database *store.Store, artifact string) bool {
	t.Helper()
	var owed bool
	if err := database.Pool.QueryRow(context.Background(),
		`select windows_owed_at is not null from document_block_versions where artifact_id = $1::uuid`, artifact).Scan(&owed); err != nil {
		t.Fatalf("read the window marker of %s: %v", artifact, err)
	}
	return owed
}

// A server of the release before writes windows from raw Markdown until it is gone, and a plan
// task's opening line longer than a window keeps its values through embeddings_enqueue_window. So
// the pass marks nothing while such a server is live, marks each document with a window showing a
// plan task once every live server serves this build, and does it one time.
func TestTheCoveragePassMarksPlanTaskDocumentsOnceEveryServerServesItsBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	heading := itemblocks.WindowBlock{ID: "b1", Type: "heading", Text: "# Plan"}
	seed := func(project string, block itemblocks.WindowBlock) planBindingDocument {
		document := seedPlanBindingDocument(t, database, project, []itemblocks.WindowBlock{heading, block})
		writeWindowsAsTheReleaseBefore(t, database, document)
		return document
	}
	short := seed("SHRT", itemblocks.WindowBlock{ID: "b2", Type: "plan_task",
		Text: planBindingTask(`role="implementer" needs="` + planBindingNeed + `" issue="` + planBindingIssue + `"`)})
	insidePiece := seed("LONA", itemblocks.WindowBlock{ID: "b2", Type: "plan_task", Text: planBindingOpener(t, 1100)})
	overAWindow := seed("LONB", itemblocks.WindowBlock{ID: "b2", Type: "plan_task", Text: planBindingOpener(t, 1600)})
	noTask := seed("NONE", itemblocks.WindowBlock{ID: "b2", Type: "paragraph",
		Text: `A paragraph with needs="` + planBindingProse + `" of prose alone.`})
	for _, document := range []planBindingDocument{insidePiece, overAWindow} {
		requireAWindowHoldsAKey(t, windowTextsOf(t, database, document.artifact), "the older server's write of a long opening line")
	}
	before := liveProcess(t, database, configuredIdentity, time.Hour)
	mustExec(t, database.Pool, `update server_processes set commit = 'before' where instance = $1::uuid`, before)
	deps := Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity), Build: "after"}
	marked := func(when string, want bool) {
		t.Helper()
		for name, document := range map[string]planBindingDocument{"short": short, "inside a window": insidePiece, "over a window": overAWindow} {
			if got := owesWindows(t, database, document.artifact); got != want {
				t.Errorf("%s: the document with the %s opening line owes windows: %t, want %t", when, name, got, want)
			}
		}
		if owesWindows(t, database, noTask.artifact) {
			t.Errorf("%s: a document that shows no plan task is marked", when)
		}
	}

	after := liveProcess(t, database, configuredIdentity, time.Minute)
	mustExec(t, database.Pool, `update server_processes set commit = 'after' where instance = $1::uuid`, after)
	cover(t, deps)
	marked("while a server of the release before is live beside this one", false)

	expireProcess(t, database, before)
	cover(t, deps)
	marked("once every live server serves this build", true)

	mustExec(t, database.Pool, `update document_block_versions set windows_owed_at = null`)
	cover(t, deps)
	marked("at a later pass", false)
}

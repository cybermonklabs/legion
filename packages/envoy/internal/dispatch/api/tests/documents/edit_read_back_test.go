//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func listedBlocks(t *testing.T, handler http.Handler, artifactID string) []model.ArtifactBlock {
	t.Helper()
	return apitest.DecodeBody[[]model.ArtifactBlock](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice"))
}

func TestDocumentEditReadBackNamesAnEmptiedBlock(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Emptied block", "Intro.\n\nPlanning notes.\n\nOutro.\n")
	blocks := listedBlocks(t, handler, issue.PrimaryArtifactID)
	if len(blocks) != 3 {
		t.Fatalf("blocks = %#v, want the three paragraphs", blocks)
	}
	edited := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Planning notes.", "with": ""}},
	})
	if want := blocks[1].ID + " paragraph: emptied"; edited.Written != want {
		t.Fatalf("written = %q, want %q", edited.Written, want)
	}
}

func TestDocumentEditReadBackNamesAMovedBlock(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Moved block", "Alpha.\n\nBravo.\n\nCharlie.\n")
	blocks := listedBlocks(t, handler, issue.PrimaryArtifactID)
	if len(blocks) != 3 {
		t.Fatalf("blocks = %#v, want the three paragraphs", blocks)
	}
	alpha, bravo, charlie := blocks[0].ID, blocks[1].ID, blocks[2].ID

	toStart := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "move", "block": bravo, "before": "block:" + alpha}},
	})
	if want := bravo + " paragraph: moved to the start of the document"; toStart.Written != want {
		t.Fatalf("move to the start: written = %q, want %q", toStart.Written, want)
	}
	if !toStart.Changed {
		t.Fatalf("move to the start: changed = false, want a changed document")
	}

	afterBravo := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "move", "block": charlie, "after": "block:" + bravo}},
	})
	if want := charlie + " paragraph: moved after " + bravo; afterBravo.Written != want {
		t.Fatalf("move after a block: written = %q, want %q", afterBravo.Written, want)
	}
}

func TestDocumentEditReadBackNamesABlockMovedIntoOrOutOfATypedBlock(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Typed move", "Outside paragraph O.\n\n:::requirement{#r-a}\nInner paragraph A.\n\nInner paragraph B.\n:::\n")
	var paragraphs []string
	for _, block := range listedBlocks(t, handler, issue.PrimaryArtifactID) {
		if block.Type == "paragraph" {
			paragraphs = append(paragraphs, block.ID)
		}
	}
	if len(paragraphs) != 3 {
		t.Fatalf("paragraphs = %q, want O, A and B", paragraphs)
	}
	outside, inner, last := paragraphs[0], paragraphs[1], paragraphs[2]

	into := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "move", "block": outside, "before": "block:" + last}},
	})
	if want := outside + " paragraph: moved into requirement r-a"; !into.Changed || !strings.Contains(into.Written, want) || strings.Contains(into.Written, "removed") {
		t.Fatalf("move into the requirement: changed = %v, written = %q, want it to hold %q and nothing removed", into.Changed, into.Written, want)
	}

	out := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "move", "block": inner, "before": "block:r-a"}},
	})
	if want := inner + " paragraph: moved to the start of the document"; !out.Changed || !strings.Contains(out.Written, want) {
		t.Fatalf("move out of the requirement: changed = %v, written = %q, want it to hold %q", out.Changed, out.Written, want)
	}

	refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "before": "block:" + last, "markdown": "## A heading"}},
	}, "alice")
	if code, text := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INSERT_DOES_NOT_FIT" || !strings.Contains(text, "paragraph+") {
		t.Fatalf("insert of a heading in the requirement: status %d, code %q, %q; want 400 INSERT_DOES_NOT_FIT naming the rule", refused.Code, code, text)
	}

	plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md",
		"# Plan\n\n:::plan_task{#t1 steps=\"implementer reviewer\"}\nTask paragraph P1.\n\nTask paragraph P2.\n:::\n\nOutside paragraph P.\n")
	moved := testserver.ParagraphIDOf(t, handler, plan.ID, "Outside paragraph P.")
	intoTask := apitest.ApplyEdit(t, handler, plan.ID, map[string]any{
		"ops": []map[string]any{{"op": "move", "block": moved, "before": "block:" + testserver.ParagraphIDOf(t, handler, plan.ID, "Task paragraph P2.")}},
	})
	if got := testserver.ParagraphIDOf(t, handler, plan.ID, "Outside paragraph P."); got != moved {
		t.Fatalf("the moved paragraph's id after the move into the plan task = %q, want %q kept", got, moved)
	}
	const holding = ":::plan_task{#t1 steps=\"implementer reviewer\"}\nTask paragraph P1.\n\nOutside paragraph P.\n\nTask paragraph P2.\n:::"
	if markdown := testserver.DocumentMarkdown(t, handler, plan.ID); markdown != "# Plan\n\n"+holding+"\n" {
		t.Fatalf("plan after the move into the plan task = %q, want %q", markdown, "# Plan\n\n"+holding+"\n")
	}
	entries := strings.Split(intoTask.Written, "\n\n")
	if want := moved + " paragraph: moved into plan_task t1"; !intoTask.Changed || !slices.Contains(entries, want) ||
		slices.Contains(entries, moved+" paragraph: removed") || slices.Contains(entries, moved+" paragraph: emptied") {
		t.Fatalf("move into the plan task: changed = %v, written = %q, want the line %q and none naming %s removed or emptied", intoTask.Changed, intoTask.Written, want, moved)
	}
	if !strings.Contains(intoTask.Written, holding) {
		t.Fatalf("move into the plan task: written = %q, want the task holding the moved paragraph: %q", intoTask.Written, holding)
	}

	changedOut := testserver.CreateIssueDocument(t, handler, issue.Key, "changed-out.md",
		"Outside paragraph O.\n\n:::requirement{#r-a}\nInner paragraph A.\n\nInner paragraph B.\n:::\n")
	movedOut := testserver.ParagraphIDOf(t, handler, changedOut.ID, "Inner paragraph B.")
	outChanged := apitest.ApplyEdit(t, handler, changedOut.ID, map[string]any{
		"ops": []map[string]any{
			{"op": "move", "block": movedOut, "before": "block:r-a"},
			{"op": "replace", "find": "Inner paragraph B.", "with": "Changed paragraph B."},
		},
	})
	if !strings.Contains(outChanged.Written, "Changed paragraph B.") || strings.Contains(outChanged.Written, movedOut+" paragraph: moved") {
		t.Fatalf("move out of the requirement and change: written = %q, want the new text and no line naming %s moved", outChanged.Written, movedOut)
	}

	between := testserver.CreateIssueDocument(t, handler, issue.Key, "between.md",
		":::requirement{#r-a}\nInner paragraph A.\n\nInner paragraph B.\n:::\n\n:::requirement{#r-b}\nInner paragraph C.\n:::\n")
	crossing := testserver.ParagraphIDOf(t, handler, between.ID, "Inner paragraph B.")
	across := apitest.ApplyEdit(t, handler, between.ID, map[string]any{
		"ops": []map[string]any{{"op": "move", "block": crossing, "before": "block:" + testserver.ParagraphIDOf(t, handler, between.ID, "Inner paragraph C.")}},
	})
	if want := crossing + " paragraph: moved into requirement r-b"; !slices.Contains(strings.Split(across.Written, "\n\n"), want) {
		t.Fatalf("move from one requirement into another: written = %q, want the line %q", across.Written, want)
	}
}

func TestDocumentEditReadBackOfABatchThatChangedNothingIsEmpty(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Unchanged", "Alpha.\n\nBravo.\n")
	edited := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Alpha.", "with": "Alpha."}},
	})
	if edited.Changed || edited.Written != "" {
		t.Fatalf("written = %q, changed = %v, want no markdown for a batch that changed nothing", edited.Written, edited.Changed)
	}
}

func longReadBackOps() (ops []map[string]any, written []string) {
	for _, replacement := range []struct{ find, with string }{
		{find: "Alpha.", with: strings.TrimSpace(strings.Repeat("alpha ", 134))},
		{find: "Bravo.", with: strings.TrimSpace(strings.Repeat("bravo ", 134))},
		{find: "Charlie.", with: strings.TrimSpace(strings.Repeat("charlié ", 100))},
		{find: "Delta.", with: strings.TrimSpace(strings.Repeat("delta ", 134))},
	} {
		ops = append(ops, map[string]any{"op": "replace", "find": replacement.find, "with": replacement.with})
		written = append(written, replacement.with)
	}
	return ops, written
}

func checkBoundedReadBack(t *testing.T, got string, blocks []string) {
	t.Helper()
	if held := utf8.RuneCountInString(got); held > 2000 {
		t.Fatalf("written holds %d characters, want the 2,000-character bound", held)
	}
	if !utf8.ValidString(got) {
		t.Fatalf("written = %q, want a cut that never splits a rune", got)
	}
	entries := strings.Split(got, "\n\n")
	if len(entries) != 4 {
		t.Fatalf("written = %q, want two whole blocks, a cut one and the line that names the rest", got)
	}
	if entries[0] != blocks[0] || entries[1] != blocks[1] {
		t.Fatalf("written opens %q and %q, want the first two blocks whole", entries[0], entries[1])
	}
	cut := entries[2]
	if cut == blocks[2] || !strings.HasPrefix(blocks[2], cut) {
		t.Fatalf("written cut %q, want a piece of the third block %q", cut, blocks[2])
	}
	if printed := utf8.RuneCountInString(cut); printed != 268 {
		t.Fatalf("written cut the third block after %d characters, want 268: the cut falls where the bound leaves no more room", printed)
	}
	left := utf8.RuneCountInString(blocks[2]) - utf8.RuneCountInString(cut) + utf8.RuneCountInString(blocks[3])
	if want := docs.ReadBackCutLine(left, 2, 0); entries[3] != want {
		t.Fatalf("written ends %q, want %q", entries[3], want)
	}
}

func TestDocumentEditReadBackStopsAtItsBound(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Long edit", "Alpha.\n\nBravo.\n\nCharlie.\n\nDelta.\n")
	ops, blocks := longReadBackOps()
	edited := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{"ops": ops})
	if edited.Applied != 4 {
		t.Fatalf("applied = %d, want 4", edited.Applied)
	}
	checkBoundedReadBack(t, edited.Written, blocks)
}

func TestDocumentEditReadBackOfAGrownBlockSaysWhatItDoesNotShow(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Grown block", "Alpha.\n\nBravo.\n")
	before := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID)
	grown := strings.TrimSpace(strings.Repeat("bravo ", 500))
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "Bravo.", "with": grown}},
	}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("edit: status=%d body=%s", response.Code, response.Body.String())
	}
	answer := response.Body.String()
	written := apitest.DecodeBody[apitest.EditReadBack](t, response).Written

	if held := utf8.RuneCountInString(written); held > 2000 {
		t.Fatalf("written holds %d characters, want the 2,000-character bound", held)
	}
	shown, line, closed := strings.Cut(written, "\n\n")
	if !closed || shown == grown || !strings.HasPrefix(grown, shown) {
		t.Fatalf("written = %q, want the opening of the grown block and the line closing the read-back", written)
	}
	left := utf8.RuneCountInString(grown) - utf8.RuneCountInString(shown)
	if want := docs.ReadBackCutLine(left, 1, 0); line != want {
		t.Fatalf("written ends %q, want %q", line, want)
	}
	for _, says := range []string{"read-back", fmt.Sprintf("%d characters", left), "not shown", "the document holds them"} {
		if !strings.Contains(line, says) {
			t.Fatalf("written ends %q, want a line that says %q: what the read-back leaves unshown and that the document holds it", line, says)
		}
	}
	if cut := regexp.MustCompile(`(?i)\bcut\b`).FindString(answer); cut != "" {
		t.Fatalf("the answer says %q: %s; want no text saying the document, the edit or a block was cut", cut, answer)
	}

	if after, want := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), strings.Replace(before, "Bravo.", grown, 1); after != want {
		t.Fatalf("the document reads %q after the edit, want every character the replace wrote: %q", after, want)
	}
}

func TestDocumentEditReadBackPastItsBoundCountsTheRemovedBlocksApart(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Grown, then two deleted", "Alpha.\n\nBravo.\n\nCharlie.\n\nDelta.\n")
	grown := strings.TrimSpace(strings.Repeat("alpha ", 400))
	edited := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{"ops": []map[string]any{
		{"op": "replace", "find": "Alpha.", "with": grown},
		{"op": "delete", "find": "Bravo."},
		{"op": "delete", "find": "Charlie."},
	}})
	if held := utf8.RuneCountInString(edited.Written); edited.Applied != 3 || held > 2000 {
		t.Fatalf("applied = %d, written holds %d characters; want 3 applied within the 2,000-character bound", edited.Applied, held)
	}
	shown, line, closed := strings.Cut(edited.Written, "\n\n")
	if !closed || shown == grown || !strings.HasPrefix(grown, shown) {
		t.Fatalf("written = %q, want the opening of the grown block and the line closing the read-back", edited.Written)
	}
	left := utf8.RuneCountInString(grown) - utf8.RuneCountInString(shown)
	want := fmt.Sprintf("the read-back shows at most 2000 characters; %d characters of 1 block are not shown here, and the document holds them; 2 lines naming blocks the edit removed, left empty or moved are not shown either", left)
	if line != want || line != docs.ReadBackCutLine(left, 1, 2) {
		t.Fatalf("written ends %q, want %q", line, want)
	}
	if after, wantDocument := testserver.DocumentMarkdown(t, handler, issue.PrimaryArtifactID), grown+"\n\nDelta.\n"; after != wantDocument {
		t.Fatalf("the document reads %q after the edit, want %q", after, wantDocument)
	}
}

func TestDocumentEditReadBackLeavesOutTheNamedLineItsBoundFallsIn(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Grown, deleted, grown", "Alpha.\n\nBravo.\n\nCharlie.\n")
	blocks := listedBlocks(t, handler, issue.PrimaryArtifactID)
	if len(blocks) != 3 {
		t.Fatalf("blocks = %#v, want the three paragraphs", blocks)
	}
	charlie := strings.TrimSpace(strings.Repeat("charlie ", 40))
	line := utf8.RuneCountInString(docs.ReadBackCutLine(1000, 2, 1))
	grown := strings.Repeat("a", 2000-2-line-2-5)
	if characters := utf8.RuneCountInString(grown) + utf8.RuneCountInString(charlie); characters < 1000 || characters > 9999 {
		t.Fatalf("the two blocks hold %d characters, want four digits of them, as the room is measured at", characters)
	}
	named := blocks[1].ID + " paragraph: removed"
	edited := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{"ops": []map[string]any{
		{"op": "replace", "find": "Alpha.", "with": grown},
		{"op": "delete", "find": "Bravo."},
		{"op": "replace", "find": "Charlie.", "with": charlie},
	}})
	if want := grown + "\n\n" + docs.ReadBackCutLine(utf8.RuneCountInString(charlie), 1, 1); edited.Written != want {
		t.Fatalf("written = %q, want the grown block whole and the line closing the read-back, with no part of %q", edited.Written, named)
	}
}

func TestDocumentEditReadBackUnderABlockPreconditionIsTheSame(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Guarded long edit", "Alpha.\n\nBravo.\n\nCharlie.\n\nDelta.\n")
	listed := listedBlocks(t, handler, issue.PrimaryArtifactID)
	if len(listed) != 4 {
		t.Fatalf("blocks = %#v, want the four paragraphs", listed)
	}
	guard := make([]map[string]string, 0, len(listed))
	for _, block := range listed {
		guard = append(guard, map[string]string{"id": block.ID, "token": block.Token})
	}
	ops, blocks := longReadBackOps()
	edited := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
		"ops":          ops,
		"precondition": map[string]any{"blocks": guard},
	})
	if edited.Applied != 4 {
		t.Fatalf("applied = %d, want 4", edited.Applied)
	}
	checkBoundedReadBack(t, edited.Written, blocks)
}

func TestDocumentEditReadBackBoundIsCharactersNotBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		blocks  []string
		printed int
	}{
		{name: "control: 1000 Latin letters read back whole", blocks: []string{strings.Repeat("a", 1000)}},
		{name: "control: 2001 Latin letters are cut", blocks: []string{strings.Repeat("a", 2001)}, printed: 1879},
		{name: "1000 Chinese characters read back whole", blocks: []string{strings.Repeat("界", 1000)}},
		{name: "2000 Chinese characters read back whole", blocks: []string{strings.Repeat("界", 2000)}},
		{name: "2001 Chinese characters are cut", blocks: []string{strings.Repeat("界", 2001)}, printed: 1879},
		{name: "2000 characters outside the BMP read back whole", blocks: []string{strings.Repeat("𠀀", 2000)}},
		{name: "2001 characters outside the BMP are cut", blocks: []string{strings.Repeat("𠀀", 2001)}, printed: 1879},
		{
			name:    "700 Chinese characters read back whole before a Latin block is cut",
			blocks:  []string{strings.Repeat("界", 700), strings.Repeat("a", 1500)},
			printed: 1176,
		},
		{
			name:    "two paragraphs of 1000 Chinese characters are cut for their blank line",
			blocks:  []string{strings.Repeat("界", 1000), strings.Repeat("界", 1000)},
			printed: 876,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler := testserver.NewTestHandler(t)
			issue := apitest.CreateInteractionIssue(t, handler, "TEST", row.name, "Intro.\n")
			markdown := strings.Join(row.blocks, "\n\n")
			written := apitest.ApplyEdit(t, handler, issue.PrimaryArtifactID, map[string]any{
				"ops": []map[string]any{{"op": "insert", "markdown": markdown, "after": "end"}},
			}).Written
			sent, held := utf8.RuneCountInString(markdown), utf8.RuneCountInString(written)
			t.Logf("sent %d blocks, %d characters with their blank lines (%d UTF-8 bytes), written holds %d characters (%d bytes)",
				len(row.blocks), sent, len(markdown), held, len(written))
			if held > 2000 {
				t.Fatalf("written holds %d characters, over the 2,000-character bound", held)
			}
			if row.printed == 0 {
				if written != markdown {
					t.Fatalf("%d characters, inside the 2,000-character bound, read back as %d characters: %.80q",
						sent, held, written)
				}
				return
			}
			entries := strings.Split(written, "\n\n")
			last := len(row.blocks) - 1
			if len(entries) != len(row.blocks)+1 {
				t.Fatalf("written holds %d entries ending %.80q, want %d: each block before the last whole, a piece of the last and the line naming the rest",
					len(entries), entries[len(entries)-1], len(row.blocks)+1)
			}
			for index, block := range row.blocks[:last] {
				if entries[index] != block {
					t.Fatalf("written entry %d holds %d characters, want block %d whole (%d characters)",
						index, utf8.RuneCountInString(entries[index]), index, utf8.RuneCountInString(block))
				}
			}
			piece := entries[last]
			printed := utf8.RuneCountInString(piece)
			if !utf8.ValidString(piece) || !strings.HasPrefix(row.blocks[last], piece) {
				t.Fatalf("written cut %.80q, want a piece of the last block cut between two characters", piece)
			}
			if printed != row.printed {
				t.Fatalf("written cut the last block after %d characters, want %d: the cut falls where the bound leaves no more room",
					printed, row.printed)
			}
			if want := docs.ReadBackCutLine(utf8.RuneCountInString(row.blocks[last])-printed, 1, 0); entries[last+1] != want {
				t.Fatalf("written ends %q after %d characters, want %q", entries[last+1], printed, want)
			}
		})
	}
}

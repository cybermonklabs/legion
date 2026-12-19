//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A whole-document upload over an open anchor first writes its target into a scratch document,
// where it marks each anchor again (ReplaceText). That document starts empty, so the target is
// judged against itself there, the parse having judged it against the document: an upload that
// repeats the size its task holds is taken, and keeps it. Before the raise that creates size, a
// stored size="90m" stays in that form; in a process that creates what the manifest stages, as the
// build that creates size does, a stored count of 0, which a version-16 build stored as 0m and no
// write may set, stays as size="0". Each upload changes another paragraph, and the comment's mark
// stands on its quote again.
func TestAnUploadOverAnOpenAnchorKeepsTheSizeItsTaskHolds(t *testing.T) {
	// Not parallel: a case makes the process create what the manifest stages (CreateStagedForTest).
	for _, test := range []struct {
		name    string
		minutes float64
		staged  bool
		written string
	}{
		{"a stored 90m before the raise", 90, false, `size="90m"`},
		{"a stored 0m where the build creates size", 0, true, `size="0"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.staged {
				testcleanup.Add(t, pmdoc.CreateStagedForTest())
			}
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, ":::plan_task{#a}\nDraft the plan.\n:::\n\nNotes.\n")
			setLiveAttribute(t, service, artifactID, "a", "size", test.minutes)
			alice := model.Actor{Kind: "user", ID: "alice"}
			const markID, rowID, quote = "estimate", "00000000-0000-4000-8000-0000000000e1", "Draft the plan"
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: alice}, quote, nil); err != nil {
				t.Fatalf("mark %q: %v", quote, err)
			}
			insertAnchorRow(t, service, artifactID, "comment", rowID, markID, quote)
			current, err := service.Text(context.Background(), artifactID)
			if err != nil || !strings.Contains(current, test.written) {
				t.Fatalf("the document reads %q (%v), want task a holding %s", current, err, test.written)
			}
			if _, err := joinedReplaceText(service, artifactID, strings.Replace(current, "Notes.", "More notes.", 1), alice); err != nil {
				t.Fatalf("the upload repeating %s over an open anchor = %v, want it taken", test.written, err)
			}
			after, err := service.Text(context.Background(), artifactID)
			if err != nil || !strings.Contains(after, test.written) || !strings.Contains(after, "More notes.") {
				t.Errorf("after the upload the document reads %q (%v), want task a holding %s and the changed paragraph", after, err, test.written)
			}
			if _, covered, found := pmdoc.FindMark(liveTree(t, service, artifactID), string(MarkComment), markID); !found || covered != quote {
				t.Errorf("after the upload the comment's mark covers %q (found %t), want it marked again on %q", covered, found, quote)
			}
		})
	}
}

// In a build that creates size, a write refuses the `m` form only in text the writer brings. A task
// that holds 90 minutes, a number in the live tree (a version-16 document's stored "90m" reads as
// one, and a page's Yjs update brings one), reads back as size="90", so an upload of that text
// that changes only another paragraph is taken; an upload of old text that spells the same 90
// minutes as size="90m" is refused.
func TestABuildThatCreatesSizeRefusesTheMFormOnlyInTheTextAWriteBrings(t *testing.T) {
	// Not parallel: it makes the process create what the manifest stages (CreateStagedForTest).
	testcleanup.Add(t, pmdoc.CreateStagedForTest())
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, ":::plan_task{#a}\nDraft the plan.\n:::\n\nNotes.\n")
	setLiveAttribute(t, service, artifactID, "a", "size", float64(90))
	alice := model.Actor{Kind: "user", ID: "alice"}
	current, err := service.Text(context.Background(), artifactID)
	if err != nil || !strings.Contains(current, `{#a size="90"}`) {
		t.Fatalf("the document reads %q (%v), want task a holding size=\"90\"", current, err)
	}
	if _, err := joinedReplaceText(service, artifactID, strings.Replace(current, "Notes.", "More notes.", 1), alice); err != nil {
		t.Errorf("the upload changing only another paragraph = %v, want it taken", err)
	}
	old := strings.Replace(current, `{#a size="90"}`, `{#a size="90m"}`, 1)
	if _, err := joinedReplaceText(service, artifactID, old, alice); err == nil {
		t.Errorf("the upload of old text spelling the same size as size=\"90m\" was taken, want it refused")
	}
}

// An accepted suggestion is a write, so until the raise that creates size it sets and changes a
// size as the version-16 build of the release before does: a heading that splits a sized task
// leaves a second block of the task's id holding the size, and a rewrite of the first of two copies
// of a task under its id with the copy's size changes the size that first copy holds. Both are
// taken, as is the same split of a task that holds no size, and all are taken in a process that
// creates what the manifest stages, as the build of the raise does. A rewrite spelling a size no
// build takes (1d) is refused as markdown outside the schema, which the route answers 400
// INVALID_MARKDOWN, and leaves the document as it was.
func TestAnAcceptThatSetsOrChangesASizeIsTakenBeforeAndAfterTheRaise(t *testing.T) {
	// Not parallel: a case makes the process create what the manifest stages (CreateStagedForTest).
	splitTask := func(minutes any) func(*testing.T, *Service, string) {
		return func(t *testing.T, service *Service, artifactID string) {
			seedServiceText(t, service, artifactID, splitPlan)
			if minutes != nil {
				setLiveAttribute(t, service, artifactID, "a", "size", minutes)
			}
		}
	}
	copiedTask := func(t *testing.T, service *Service, artifactID string) {
		seedServiceText(t, service, artifactID, sizedTasks)
		repeatSizedTask(t, service, artifactID, new(float64(90)), 45)
	}
	const split, rewrite, unspelled = "## Heading", ":::plan_task{#a size=\"45\"}\nFirst task.\n:::", ":::plan_task{#a size=\"1d\"}\nFirst task.\n:::"
	splitBlocks, copiedBlocks := []string{"plan_task", "heading", "plan_task", "paragraph"}, []string{"plan_task", "plan_task", "paragraph"}
	for _, test := range []struct {
		name        string
		seed        func(*testing.T, *Service, string)
		quote, with string
		staged      bool
		// says is the whole refusal, or "" when the accept is taken; blocks are then the
		// types of the document's top-level blocks after it, and sizes the count each task holds,
		// "" for none. A count is compared as its digits: a value the accept wrote reaches the
		// room through its Yjs encoding, which narrows a float64 that fits to a float32.
		says   string
		blocks []string
		sizes  []string
	}{
		{name: "a heading splitting a sized task", seed: splitTask(float64(90)), quote: "Beta.", with: split,
			blocks: splitBlocks, sizes: []string{"90", "90"}},
		{name: "a rewrite giving the first of two copies the other's size", seed: copiedTask, quote: "First task.", with: rewrite,
			blocks: copiedBlocks, sizes: []string{"45", "45"}},
		{name: "a rewrite spelling a size in days", seed: copiedTask, quote: "First task.", with: unspelled,
			says: `markdown is not a Proof document: outside Proof schema: typed block "plan_task" attribute "size": attribute "size" must be a whole number of minutes, written in whole hours and minutes (45m, 2h or 1h30m) or as the number of minutes (90)`},
		{name: "a heading splitting a task with no size", seed: splitTask(nil), quote: "Beta.", with: split,
			blocks: splitBlocks, sizes: []string{"", ""}},
		{name: "a heading splitting a sized task where the build creates size", seed: splitTask(float64(90)), quote: "Beta.", with: split, staged: true,
			blocks: splitBlocks, sizes: []string{"90", "90"}},
		{name: "a rewrite giving the first of two copies the other's size where the build creates size", seed: copiedTask, quote: "First task.", with: rewrite, staged: true,
			blocks: copiedBlocks, sizes: []string{"45", "45"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.staged {
				testcleanup.Add(t, pmdoc.CreateStagedForTest())
			}
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			test.seed(t, service, artifactID)
			if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}, test.quote, nil); err != nil {
				t.Fatalf("mark the suggestion over %q: %v", test.quote, err)
			}
			before := liveTree(t, service, artifactID)
			err := joinedAcceptSuggestion(service, artifactID, "s1", test.with, model.Actor{Kind: "user", ID: "alice"})
			after := liveTree(t, service, artifactID)
			if test.says != "" {
				if !errors.Is(err, ErrInvalidMarkdown) || err.Error() != test.says {
					t.Errorf("the accept = %v, want the refusal of its markdown %q", err, test.says)
				}
				if !after.Equal(before) {
					t.Error("the refused accept changed the document")
				}
				return
			}
			if err != nil {
				t.Fatalf("the accept = %v, want it taken", err)
			}
			var blocks, sizes []string
			for _, block := range after.Children {
				blocks = append(blocks, block.Type)
				if block.Type != "plan_task" {
					continue
				}
				size := ""
				if value := block.Attrs.Block["size"]; value != nil {
					size = fmt.Sprint(value)
				}
				sizes = append(sizes, size)
			}
			if !slices.Equal(blocks, test.blocks) || !slices.Equal(sizes, test.sizes) {
				t.Errorf("after the accept the document holds blocks %q with task sizes %q, want %q with %q", blocks, sizes, test.blocks, test.sizes)
			}
		})
	}
}

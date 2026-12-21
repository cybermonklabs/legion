package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// sizedTasks is a plan of two tasks, a and b, which the tests below give sizes in the room.
const sizedTasks = ":::plan_task{#a}\nFirst task.\n:::\n\n:::plan_task{#b}\nSecond task.\n:::\n\nNotes.\n"

// useTheBuildBeforeTheRaise makes the process the build of block schema 18, which reads plan_task's
// size and writes it as the version-16 build of the release before does, until t ends: a test of
// what a build before the raise to 19 does with a size installs it, since this build creates size.
// The manifest is the process's, so a test that calls it is not parallel.
func useTheBuildBeforeTheRaise(t *testing.T) {
	t.Helper()
	manifest, err := pmdoc.ManifestAsOfForTest(18)
	if err != nil {
		t.Fatal(err)
	}
	restore, err := pmdoc.UseManifestForTest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, restore)
}

// setLiveAttribute sets attribute name of the top-level block id names to value, straight into
// the room as a browser's update reaches it: the room judges no element or value of it, so a test
// can put there a size no write of this build sets.
func setLiveAttribute(t *testing.T, service *Service, artifactID, id, name string, value any) {
	t.Helper()
	err := service.srv.Apply(context.Background(), artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		element, _, err := elementOfBlock(doc.GetXmlFragment(fragmentName), id)
		if err != nil {
			t.Errorf("set %s of block %s: %v", name, id, err)
			return
		}
		transact(func(txn *crdt.Transaction) { element.SetAttributeValue(txn, name, value) })
	})
	if err != nil {
		t.Fatalf("set %s of block %s in the room: %v", name, id, err)
	}
}

// repeatSizedTask gives task b of sizedTasks's live document the size copied, and task a the size
// first where it is not nil, and then b the id a, as a browser's copy of a task leaves it until a
// settlement stamps it.
func repeatSizedTask(t *testing.T, service *Service, artifactID string, first *float64, copied float64) {
	t.Helper()
	if first != nil {
		setLiveAttribute(t, service, artifactID, "a", "size", *first)
	}
	setLiveAttribute(t, service, artifactID, "b", "size", copied)
	setLiveAttribute(t, service, artifactID, "b", pmdoc.BlockIDAttr, "a")
	if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 1 {
		t.Fatalf("the live document needs %d block ids repaired, want 1: task b's repeat of a", repairs)
	}
}

// requireTaskSizes fails the test unless the live document's block ids are each its own, its
// first task is a, holding size 90, and its second has an id of its own and holds size 45. The
// tree read returns a size as the room holds it: the float64 setLiveAttribute gave it, which no
// write of these tests replaces, since a write leaves an attribute it does not change as it is.
func requireTaskSizes(t *testing.T, service *Service, artifactID, what string) {
	t.Helper()
	live := liveTree(t, service, artifactID)
	if repairs := pmdoc.BlockIDRepairCount(live); repairs != 0 {
		t.Errorf("after %s the live document needs %d block ids repaired, want none", what, repairs)
	}
	var tasks []*pmdoc.Node
	for _, block := range live.Children {
		if block.Type == "plan_task" {
			tasks = append(tasks, block)
		}
	}
	if len(tasks) != 2 {
		t.Fatalf("after %s the live document holds %d tasks, want 2", what, len(tasks))
	}
	first, second := tasks[0], tasks[1]
	if first.ID() != "a" || first.Attrs.Block["size"] != float64(90) {
		t.Errorf("after %s the first task is %q holding size %#v, want a holding float64(90)", what, first.ID(), first.Attrs.Block["size"])
	}
	if second.ID() == "" || second.ID() == first.ID() || second.Attrs.Block["size"] != float64(45) {
		t.Errorf("after %s the second task is %q holding size %#v, want an id of its own holding float64(45)", what, second.ID(), second.Attrs.Block["size"])
	}
}

// A whole-document upload over an open anchor first writes its target into a scratch document,
// where it marks each anchor again (ReplaceText). That document starts empty, so the target is
// judged against itself there, the parse having judged it against the document: an upload that
// repeats the size its task holds is taken, and keeps it. In a build before the raise that creates
// size, a stored size="90m" stays in that form; in this build, which creates size, a stored count
// of 0, which a version-16 build stored as 0m and no write may set, stays as size="0". Each upload
// changes another paragraph, and the comment's mark stands on its quote again.
//
//nolint:paralleltest // a case installs the process-wide manifest of the build before the raise.
func TestAnUploadOverAnOpenAnchorKeepsTheSizeItsTaskHolds(t *testing.T) {
	for _, test := range []struct {
		name        string
		minutes     float64
		beforeRaise bool
		written     string
	}{
		{"a stored 90m before the raise", 90, true, `size="90m"`},
		{"a stored 0m where the build creates size", 0, false, `size="0"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.beforeRaise {
				useTheBuildBeforeTheRaise(t)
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

// This build creates size (block schema 19), so a write refuses a size spelled with a unit only in
// text the writer brings. A task that holds 90 minutes, a number in the live tree (a version-16
// document's stored "90m" reads as one, and a page's Yjs update brings one), reads back as
// size="90", so an upload of that text that changes only another paragraph is taken; an upload of
// old text that spells the same 90 minutes as size="90m" or as size="1h30m" is refused, naming
// size, and leaves the document as it was.
func TestABuildThatCreatesSizeRefusesAUnitOnlyInTheTextAWriteBrings(t *testing.T) {
	t.Parallel()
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
	before, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	for _, spelled := range []string{`size="90m"`, `size="1h30m"`} {
		old := strings.Replace(before, `{#a size="90"}`, `{#a `+spelled+`}`, 1)
		if old == before {
			t.Fatalf("the document reads %q, want task a holding size=\"90\"", before)
		}
		if _, err := joinedReplaceText(service, artifactID, old, alice); err == nil || !strings.Contains(err.Error(), `attribute "size" must be a whole number of minutes from 1 to 10000`) {
			t.Errorf("the upload of old text spelling the same size as %s = %v, want it refused naming size", spelled, err)
		}
		if after, err := service.Text(context.Background(), artifactID); err != nil || after != before {
			t.Errorf("after the refused upload spelling %s the document reads %q (%v), want %q", spelled, after, err, before)
		}
	}
}

// In a build before the raise that creates size, a settlement stamps a sized plan_task whose id
// repeats another's and keeps both sizes: the stamp changes block ids alone and is judged against
// the tree it stamped (writeJudged), so the id it mints names no size the write sets. The room
// stays up, and the settlement's version holds each task with its size in the stored form.
//
//nolint:paralleltest // it installs the process-wide manifest of the build before the raise.
func TestASettlementStampsASizedTaskWhoseIDIsRepeated(t *testing.T) {
	useTheBuildBeforeTheRaise(t)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, sizedTasks)
	repeatSizedTask(t, service, artifactID, new(float64(90)), 45)

	settleCurrentGeneration(t, service, artifactID)
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the settlement failed the room: %v", err)
	}
	requireTaskSizes(t, service, artifactID, "the settlement")
	stored := latestVersionMarkdown(t, service, artifactID)
	for _, want := range []string{":::plan_task{#a size=\"90m\"}\nFirst task.\n", " size=\"45m\"}\nSecond task.\n"} {
		if !strings.Contains(stored, want) {
			t.Errorf("the settlement's version reads %q, want it to hold %q", stored, want)
		}
	}
}

// In a build before the raise that creates size, an edit of a document whose sized plan_task
// repeats another's id, before a settlement stamps it, is taken through both edit routes, with a
// precondition and without: the edit stamps the ids the document lacks or repeats on the tree it
// starts from (stampAskBlockIDs), and its write is judged against that stamped tree (finishBatch).
// Both sizes are kept. An edit that then changes a task's size is taken too, as the version-16
// build of the release before takes it, and the size is written in the stored form.
//
//nolint:paralleltest // it installs the process-wide manifest of the build before the raise.
func TestAnEditBesideASizedTaskWhoseIDIsRepeatedKeepsTheSizes(t *testing.T) {
	useTheBuildBeforeTheRaise(t)
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("with a precondition %t", conditional), func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, sizedTasks)
			repeatSizedTask(t, service, artifactID, new(float64(90)), 45)
			alice := model.Actor{Kind: "user", ID: "alice"}
			edit := func(op model.EditOp) error {
				t.Helper()
				var precondition *model.EditPrecondition
				if conditional {
					var err error
					if precondition, err = replacementPrecondition(context.Background(), service, artifactID); err != nil || precondition == nil {
						t.Fatalf("read the document's token: %v", err)
					}
				}
				_, err := joinedApplyOps(service, artifactID, []model.EditOp{op}, alice, precondition)
				return err
			}

			if err := edit(model.EditOp{Op: "replace", Find: "Notes.", With: "More notes."}); err != nil {
				t.Fatalf("the edit of another paragraph = %v, want it taken", err)
			}
			requireTaskSizes(t, service, artifactID, "the edit")
			if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, "More notes.") {
				t.Errorf("after the edit the document reads %q (%v), want the changed paragraph", text, err)
			}
			if err := edit(model.EditOp{Op: "retype", Block: "a", Type: "plan_task", Attributes: map[string]any{"size": float64(30)}}); err != nil {
				t.Fatalf("the edit changing task a's size to 30 = %v, want it taken", err)
			}
			if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, `{#a size="30m"}`) || !strings.Contains(text, ` size="45m"}`) {
				t.Errorf("after the retype the document reads %q (%v), want task a holding size=\"30m\" and the copy size=\"45m\"", text, err)
			}
		})
	}
}

// Two plan_tasks share an id and hold different sizes, as a browser's copy of a sized task leaves
// them once a page of the version-16 build that stored the form changes the copy's size, until a
// settlement stamps the copy. In a build before the raise that creates size, a write judged against
// the document as it stands keeps the size each holds: an accepted suggestion beside them
// (applySuggestion), and an upload of the document over an open comment, which gives the copy an id
// of its own (ReplaceText's parse, its scratch copy and its write). An upload that then changes both
// sizes is taken, as the version-16 build of the release before takes it, and writes them in the
// stored form.
//
//nolint:paralleltest // it installs the process-wide manifest of the build before the raise.
func TestWritesBesideACopiedTaskOfAnotherSizeKeepBothSizes(t *testing.T) {
	useTheBuildBeforeTheRaise(t)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, sizedTasks)
	repeatSizedTask(t, service, artifactID, new(float64(90)), 45)
	alice := model.Actor{Kind: "user", ID: "alice"}

	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "rep", By: model.Actor{Kind: "session", ID: "s1"}}, "Notes.", nil); err != nil {
		t.Fatalf("mark the suggestion beside the copied task: %v", err)
	}
	if err := joinedAcceptSuggestion(service, artifactID, "rep", "Notes, accepted.", alice); err != nil {
		t.Fatalf("the accept beside the copied task = %v, want it taken", err)
	}
	const markID, rowID, quote = "estimate", "00000000-0000-4000-8000-0000000000e2", "First task"
	if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: alice}, quote, nil); err != nil {
		t.Fatalf("mark %q: %v", quote, err)
	}
	insertAnchorRow(t, service, artifactID, "comment", rowID, markID, quote)
	current, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := joinedReplaceText(service, artifactID, strings.Replace(current, "Notes, accepted.", "Notes, uploaded.", 1), alice); err != nil {
		t.Fatalf("the upload repeating both sizes over an open comment = %v, want it taken", err)
	}
	requireTaskSizes(t, service, artifactID, "the upload")
	uploaded, err := service.Text(context.Background(), artifactID)
	if err != nil || !strings.Contains(uploaded, "Notes, uploaded.") {
		t.Errorf("after the upload the document reads %q (%v), want the changed paragraph", uploaded, err)
	}
	if _, covered, found := pmdoc.FindMark(liveTree(t, service, artifactID), string(MarkComment), markID); !found || covered != quote {
		t.Errorf("after the upload the comment's mark covers %q (found %t), want it marked again on %q", covered, found, quote)
	}

	changed := strings.NewReplacer(`{#a size="90m"}`, `{#a size="30m"}`, ` size="45m"}`, ` size="1h"}`).Replace(uploaded)
	if changed == uploaded {
		t.Fatalf("the document reads %q, which holds no sizes 90m and 45m to change", uploaded)
	}
	if _, err := joinedReplaceText(service, artifactID, changed, alice); err != nil {
		t.Fatalf("the upload changing both sizes = %v, want it taken", err)
	}
	if after, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(after, `{#a size="30m"}`) || !strings.Contains(after, ` size="60m"}`) {
		t.Errorf("after the upload changing both sizes the document reads %q (%v), want task a holding size=\"30m\" and the copy size=\"60m\"", after, err)
	}
}

// Two plan_tasks share an id, the first holding no size and the copy 45. In a build before the
// raise that creates size, an upload giving the first the copy's size is taken, as the version-16
// build of the release before takes it: each task holds 45, written in the stored form, and the
// copy has an id of its own.
//
//nolint:paralleltest // it installs the process-wide manifest of the build before the raise.
func TestAnUploadGivingACopysSizeToATaskThatHoldsNoneIsTaken(t *testing.T) {
	useTheBuildBeforeTheRaise(t)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, sizedTasks)
	repeatSizedTask(t, service, artifactID, nil, 45)
	current, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(current, "{#a}\n", `{#a size="45m"}`+"\n", 1)
	if changed == current || strings.Count(changed, `{#a size="45m"}`) != 2 {
		t.Fatalf("the document reads %q, want a first task holding no size beside a copy holding 45m", current)
	}
	if _, err := joinedReplaceText(service, artifactID, changed, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("the upload giving both tasks size 45m = %v, want it taken", err)
	}
	if after, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(after, `{#a size="45m"}`) || strings.Count(after, ` size="45m"}`) != 2 {
		t.Errorf("after the upload the document reads %q (%v), want task a and the copy each holding size=\"45m\"", after, err)
	}
}

// In a build before the raise that creates size, an upload of a plan's own text beside a browser's
// copy of a sized task, which repeats the task's id and size, is taken. The parse's id repair keeps
// the id for the first block in document order, and the upload's write keeps the copy's size under
// the id it gives the copy (writeJudged).
//
//nolint:paralleltest // it sets pmdoc's block ID generator, which every parse in the process draws from (pmdoc.SetBlockIDGenerator in installCounterIDs), and it installs the process-wide manifest of the build before the raise.
func TestAnUploadBesideASizedTasksCopyGivesTheCopyAnIDOfItsOwn(t *testing.T) {
	useTheBuildBeforeTheRaise(t)
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, sizedTasks)
	repeatSizedTask(t, service, artifactID, new(float64(90)), 90)
	before, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(before, `{#a size="90m"}`) != 2 {
		t.Fatalf("the live document's two tasks do not each open {#a size=\"90m\"}: %q", before)
	}
	upload, uploaded := ownTextUpload("{#a ")
	if err := upload(t, service, artifactID); err != nil {
		t.Fatalf("the upload of the plan's own text beside the copy = %v, want it taken", err)
	}
	waitForDocumentText(t, service, artifactID, uploaded(before))
}

// splitPlan is a plan of one task, a, holding three paragraphs. A build that creates no widened
// content holds a task to paragraphs alone, so an accept that writes a heading over the middle one
// splits the task around the heading, and the second half keeps the task's id and attributes; a
// build that creates the task's widened rule, block+, writes the heading inside the task.
const splitPlan = ":::plan_task{#a}\nAlpha.\n\nBeta.\n\nGamma.\n:::\n\nNotes.\n"

// An accepted suggestion is a write, so until the raise that creates size it sets and changes a
// size as the version-16 build of the release before does: a heading that splits a sized task
// leaves a second block of the task's id holding the size, and a rewrite of the first of two copies
// of a task under its id with the copy's size changes the size that first copy holds. Both are
// taken, as is the same split of a task that holds no size, and both are taken by a build that
// creates size: the split by one that creates no widened content, and the rewrite by this build,
// which writes the heading inside the sized task, all of whose text and whose size the task keeps.
// A rewrite spelling a size no build takes (1d) is refused there as markdown outside the schema,
// which the route answers 400 INVALID_MARKDOWN, and leaves the document as it was.
//
//nolint:paralleltest // a case installs a process-wide manifest, the build before the raise's or one that creates no widened content (useUncreatableShapes).
func TestAnAcceptThatSetsOrChangesASizeIsTakenBeforeAndAfterTheRaise(t *testing.T) {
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
		beforeRaise bool
		// noWidened installs a build that creates size and no widened content.
		noWidened bool
		// says is the whole refusal, or "" when the accept is taken; blocks are then the
		// types of the document's top-level blocks after it, and sizes the count each task holds,
		// "" for none. A count is compared as its digits: a value the accept wrote reaches the
		// room through its Yjs encoding, which narrows a float64 that fits to a float32.
		says   string
		blocks []string
		sizes  []string
		// task is the first task's blocks (blockShape), where the case names them.
		task []string
	}{
		{name: "a heading splitting a sized task", seed: splitTask(float64(90)), quote: "Beta.", with: split, beforeRaise: true,
			blocks: splitBlocks, sizes: []string{"90", "90"}},
		{name: "a rewrite giving the first of two copies the other's size", seed: copiedTask, quote: "First task.", with: rewrite, beforeRaise: true,
			blocks: copiedBlocks, sizes: []string{"45", "45"}},
		{name: "a rewrite spelling a size in days", seed: copiedTask, quote: "First task.", with: unspelled, beforeRaise: true,
			says: `markdown is not a Proof document: outside Proof schema: typed block "plan_task" attribute "size": attribute "size" must be a whole number of minutes, written in whole hours and minutes (45m, 2h or 1h30m) or as the number of minutes (90)`},
		{name: "a heading splitting a task with no size", seed: splitTask(nil), quote: "Beta.", with: split, beforeRaise: true,
			blocks: splitBlocks, sizes: []string{"", ""}},
		{name: "a heading splitting a sized task where the build creates size and no widened content", seed: splitTask(float64(90)), quote: "Beta.", with: split, noWidened: true,
			blocks: splitBlocks, sizes: []string{"90", "90"}},
		{name: "a heading in a sized task where the build creates size and the task's widened rule", seed: splitTask(float64(90)), quote: "Beta.", with: split,
			blocks: []string{"plan_task", "paragraph"}, sizes: []string{"90"}, task: []string{"Alpha.", "heading", "Gamma."}},
		{name: "a rewrite giving the first of two copies the other's size where the build creates size", seed: copiedTask, quote: "First task.", with: rewrite,
			blocks: copiedBlocks, sizes: []string{"45", "45"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if test.beforeRaise {
				useTheBuildBeforeTheRaise(t)
			}
			if test.noWidened {
				useUncreatableShapes(t)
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
			if task := blockShape(after.Children[0]); test.task != nil && !slices.Equal(task, test.task) {
				t.Errorf("after the accept the first task holds %q, want %q", task, test.task)
			}
		})
	}
}

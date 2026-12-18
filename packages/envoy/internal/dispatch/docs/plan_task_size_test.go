package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// sizedTasks is a plan of two tasks, a and b, which the tests below give sizes in the room.
const sizedTasks = ":::plan_task{#a}\nFirst task.\n:::\n\n:::plan_task{#b}\nSecond task.\n:::\n\nNotes.\n"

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

// A settlement stamps a sized plan_task whose id repeats another's and keeps both sizes: the stamp
// changes block ids alone and is judged against the tree it stamped (writeJudged), so the id it
// mints names no size the write sets. The room stays up, and the settlement's version holds each
// task with its size in the stored form.
func TestASettlementStampsASizedTaskWhoseIDIsRepeated(t *testing.T) {
	t.Parallel()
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

// An edit of a document whose sized plan_task repeats another's id, before a settlement stamps it,
// is taken through both edit routes, with a precondition and without: the edit stamps the ids the
// document lacks or repeats on the tree it starts from (stampAskBlockIDs), and its write is judged
// against that stamped tree (finishBatch). Both sizes are kept. An edit that then changes a task's
// size is taken too, as the version-16 build of the release before takes it, and the size is
// written in the stored form.
func TestAnEditBesideASizedTaskWhoseIDIsRepeatedKeepsTheSizes(t *testing.T) {
	t.Parallel()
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
// settlement stamps the copy. A write judged against the document as it stands keeps the size each
// holds: an accepted suggestion beside them (applySuggestion), and an upload of the document over
// an open comment, which gives the copy an id of its own (ReplaceText's parse, its scratch copy and
// its write). An upload that then changes both sizes is taken, as the version-16 build of the
// release before takes it, and writes them in the stored form.
func TestWritesBesideACopiedTaskOfAnotherSizeKeepBothSizes(t *testing.T) {
	t.Parallel()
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

// Two plan_tasks share an id, the first holding no size and the copy 45. An upload giving the
// first the copy's size is taken, as the version-16 build of the release before takes it: each
// task holds 45, written in the stored form, and the copy has an id of its own.
func TestAnUploadGivingACopysSizeToATaskThatHoldsNoneIsTaken(t *testing.T) {
	t.Parallel()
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

// An upload of a plan's own text beside a browser's copy of a sized task, which repeats the task's
// id and size, is taken. The parse's id repair keeps the id for the first block in document order,
// and the upload's write keeps the copy's size under the id it gives the copy (writeJudged).
func TestAnUploadBesideASizedTasksCopyGivesTheCopyAnIDOfItsOwn(t *testing.T) {
	// Not parallel: it sets pmdoc's block ID generator, which every parse in the process draws from
	// (pmdoc.SetBlockIDGenerator in installCounterIDs).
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

// splitPlan is a plan of one task, a, holding three paragraphs. A task holds paragraphs alone, so
// an accept that writes a heading over the middle one splits the task around the heading, and the
// second half keeps the task's id and attributes.
const splitPlan = ":::plan_task{#a}\nAlpha.\n\nBeta.\n\nGamma.\n:::\n\nNotes.\n"

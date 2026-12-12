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
	"github.com/sjawhar/envoy/internal/testcleanup"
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

// repeatSizedTask gives the live document of sizedTasks the sizes 90 on task a and 45 on task b,
// and then b the id a, as a browser's copy of a task leaves it until a settlement stamps it.
func repeatSizedTask(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	setLiveAttribute(t, service, artifactID, "a", "size", float64(90))
	setLiveAttribute(t, service, artifactID, "b", "size", float64(45))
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

// A settlement stamps a sized plan_task whose id repeats another's and keeps both sizes: the stamp
// changes block ids alone and is judged against the tree it stamped (writeStamped), so the id it
// mints names no size the write sets. The room stays up, and the settlement's version holds each
// task with its size in the stored form.
func TestASettlementStampsASizedTaskWhoseIDIsRepeated(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, sizedTasks)
	repeatSizedTask(t, service, artifactID)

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
// against that stamped tree (finishBatch), so the id it mints names no size the write sets. Both
// sizes are kept. An edit that changes a task's size is still refused, naming the count it holds.
func TestAnEditBesideASizedTaskWhoseIDIsRepeatedKeepsTheSizes(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		t.Run(fmt.Sprintf("with a precondition %t", conditional), func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, sizedTasks)
			repeatSizedTask(t, service, artifactID)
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

			err := edit(model.EditOp{Op: "retype", Block: "a", Type: "plan_task", Attributes: map[string]any{"size": float64(45)}})
			if refusal := `typed block "a" of type "plan_task" holds attribute "size" as 90, and this Dispatch build cannot change it yet`; err == nil || !strings.Contains(err.Error(), refusal) {
				t.Errorf("the edit changing task a's size to 45 = %v, want the refusal saying %q", err, refusal)
			}
			if err := edit(model.EditOp{Op: "replace", Find: "Notes.", With: "More notes."}); err != nil {
				t.Fatalf("the edit of another paragraph = %v, want it taken", err)
			}
			requireTaskSizes(t, service, artifactID, "the edit")
			if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, "More notes.") {
				t.Errorf("after the edit the document reads %q (%v), want the changed paragraph", text, err)
			}
		})
	}
}

// Two plan_tasks share an id and hold different sizes, as a browser's copy of a sized task leaves
// them once a page of the version-16 build that stored the form changes the copy's size, until a
// settlement stamps the copy. A write judged against the document as it stands keeps a size
// either holder of the id holds: an accepted suggestion beside them (applySuggestion), and an
// upload of the document over an open comment, which gives the copy an id of its own
// (ReplaceText's parse, its scratch copy and its write). An upload that changes either size is
// still refused, naming the count the first holder holds, and leaves the document as it was.
func TestWritesBesideACopiedTaskOfAnotherSizeKeepBothSizes(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, sizedTasks)
	repeatSizedTask(t, service, artifactID)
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

	const refusal = `typed block "a" of type "plan_task" holds attribute "size" as 90, and this Dispatch build cannot change it yet`
	for _, change := range []struct{ name, from string }{
		{"the first task's size", `{#a size="90m"}`},
		{"the copy's size", `{#a size="45m"}`},
	} {
		changed := strings.Replace(current, change.from, `{#a size="30m"}`, 1)
		if changed == current {
			t.Fatalf("the document reads %q, which holds no %s to change", current, change.from)
		}
		if _, err := joinedReplaceText(service, artifactID, changed, alice); err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("the upload changing %s to 30 = %v, want the refusal saying %q", change.name, err, refusal)
		}
		if after, err := service.Text(context.Background(), artifactID); err != nil || after != current {
			t.Errorf("the refused upload changing %s left the document reading %q (%v), want %q", change.name, after, err, current)
		}
	}

	if _, err := joinedReplaceText(service, artifactID, strings.Replace(current, "Notes, accepted.", "Notes, uploaded.", 1), alice); err != nil {
		t.Fatalf("the upload repeating both sizes over an open comment = %v, want it taken", err)
	}
	requireTaskSizes(t, service, artifactID, "the upload")
	if text, err := service.Text(context.Background(), artifactID); err != nil || !strings.Contains(text, "Notes, uploaded.") {
		t.Errorf("after the upload the document reads %q (%v), want the changed paragraph", text, err)
	}
	if _, covered, found := pmdoc.FindMark(liveTree(t, service, artifactID), string(MarkComment), markID); !found || covered != quote {
		t.Errorf("after the upload the comment's mark covers %q (found %t), want it marked again on %q", covered, found, quote)
	}
}

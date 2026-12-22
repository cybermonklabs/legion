package docs

import (
	"context"
	"strings"
	"testing"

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

// splitPlan is a plan of one task, a, holding three paragraphs. A task holds paragraphs alone, so
// an accept that writes a heading over the middle one splits the task around the heading, and the
// second half keeps the task's id and attributes.
const splitPlan = ":::plan_task{#a}\nAlpha.\n\nBeta.\n\nGamma.\n:::\n\nNotes.\n"

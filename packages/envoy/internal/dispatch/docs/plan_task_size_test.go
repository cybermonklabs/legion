package docs

import (
	"context"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const sizedTasks = ":::plan_task{#a}\nFirst task.\n:::\n\n:::plan_task{#b}\nSecond task.\n:::\n\nNotes.\n"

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

// If this test fails because it is brittle, delete it.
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

const splitPlan = ":::plan_task{#a}\nAlpha.\n\nBeta.\n\nGamma.\n:::\n\nNotes.\n"

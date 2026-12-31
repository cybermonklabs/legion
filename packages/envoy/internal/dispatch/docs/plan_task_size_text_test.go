package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func elementOfBlock(fragment *crdt.YXmlFragment, id string) (*crdt.YXmlElement, int, error) {
	var found *crdt.YXmlElement
	at := -1
	fragment.EachChild(func(index int, child crdt.XMLNode) bool {
		element, ok := child.(*crdt.YXmlElement)
		if !ok {
			return true
		}
		if value, _ := element.GetAttributeValue(pmdoc.BlockIDAttr); value == id {
			found, at = element, index
			return false
		}
		return true
	})
	if found == nil {
		return nil, -1, fmt.Errorf("the document holds no top-level block %q", id)
	}
	return found, at, nil
}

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

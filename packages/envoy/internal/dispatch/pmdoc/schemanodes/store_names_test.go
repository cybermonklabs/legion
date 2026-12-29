package schemanodes

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestNoAttributeNodeStoresItsValuesUnderABaseAttribute(t *testing.T) {
	database := storetest.Open(t)
	nodes, err := graphstore.NodesOfKind[AttributeAttributes](context.Background(), database.Pool, KindAttribute)
	if err != nil {
		t.Fatalf("read the attribute nodes: %v", err)
	}
	checked := 0
	for _, node := range nodes {
		if node.State != graphstore.StateLive {
			continue
		}
		checked++
		stored := node.Attributes.(AttributeAttributes).StoreName
		switch {
		case stored == "":
			t.Errorf("attribute node %s carries no store name, want the name its values are stored under (StoreName)", node.ID)
		case graphstore.IsBaseAttribute(stored):
			t.Errorf("attribute node %s stores its values under %q, which is a base attribute of every node (graphstoretest.BaseAttributes %v)",
				node.ID, stored, graphstoretest.BaseAttributes())
		}
	}
	if checked == 0 {
		t.Fatal("the migrated store holds no live attribute node, so this test would prove nothing")
	}
	t.Logf("checked the store names of %d live attribute nodes against the base attributes %v", checked, graphstoretest.BaseAttributes())
}

func TestEveryStoreNameStaysOffTheBaseAttributes(t *testing.T) {
	for _, base := range graphstoretest.BaseAttributes() {
		for _, typeName := range []string{"ask", "callout", "claim"} {
			if stored := StoreName(typeName, base); graphstore.IsBaseAttribute(stored) {
				t.Errorf("StoreName(%q, %q) = %q, which is a base attribute", typeName, base, stored)
			}
		}
	}
	if stored := StoreName("ask", "state"); stored != "answer_state" {
		t.Errorf("StoreName(\"ask\", \"state\") = %q, want answer_state", stored)
	}
	for _, name := range []string{"urgency", "answered_by", "kind", "serves", "ci_check"} {
		if stored := StoreName("ask", name); stored != name {
			t.Errorf("StoreName(\"ask\", %q) = %q, want the name itself", name, stored)
		}
	}
}

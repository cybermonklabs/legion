package docs

import (
	"errors"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

func storedAttributeTestCallout() *crdt.YXmlElement {
	block := crdt.NewYXmlElement("callout")
	block.SetAttributeValue(nil, pmdoc.BlockIDAttr, "callout-id")
	block.InsertElement(nil, 0, crdt.NewYXmlElement("paragraph"))
	return block
}

func storedAttributeTestFragment(element *crdt.YXmlElement) *crdt.YXmlFragment {
	doc := crdt.New()
	frag := doc.GetXmlFragment("prosemirror")
	doc.Transact(func(txn *crdt.Transaction) { frag.InsertElement(txn, 0, element) })
	return frag
}

func TestATypedBlockWithANumericIDReadsAsOutsideSchema(t *testing.T) {
	t.Parallel()
	block := storedAttributeTestCallout()
	block.SetAttributeValue(nil, pmdoc.BlockIDAttr, 42)
	_, err := pmdoc.Read(storedAttributeTestFragment(block))
	err = documentSchemaError(err)
	var outside *OutsideSchemaError
	if !errors.As(err, &outside) || errors.Is(err, ErrDocNewerContent) {
		t.Fatalf("document read = %T: %v; want OutsideSchemaError, not ErrDocNewerContent", err, err)
	}
	if !strings.Contains(err.Error(), "blockId must be a string") || !strings.Contains(err.Error(), outsideSchemaRepair) {
		t.Errorf("outside-schema error does not describe the malformed ID and its repair: %v", err)
	}
}

func TestEditNoticeComparisonIgnoresMalformedSpreadAroundATypedBlock(t *testing.T) {
	t.Parallel()
	for _, malformed := range []string{"ordered_list", "list_item"} {
		t.Run(malformed, func(t *testing.T) {
			read := func(malformed string) *pmdoc.Node {
				list := crdt.NewYXmlElement("ordered_list")
				list.SetAttributeValue(nil, "order", 3)
				item := crdt.NewYXmlElement("list_item")
				item.InsertElement(nil, 0, crdt.NewYXmlElement("paragraph"))
				item.InsertElement(nil, 1, storedAttributeTestCallout())
				list.InsertElement(nil, 0, item)
				for _, element := range []*crdt.YXmlElement{list, item} {
					if element.NodeName == malformed {
						element.SetAttributeValue(nil, "spread", "not a boolean")
					}
				}
				tree, err := pmdoc.Read(storedAttributeTestFragment(list))
				if err != nil {
					t.Fatal(err)
				}
				return tree
			}

			before, after := read(""), read(malformed)
			if before.Equal(after) {
				t.Fatal("the readings compare equal before clearing spread")
			}
			// serverStateOnly gets its trees from markdown, which cannot carry malformed spread.
			// Compare the stored trees after the same spread normalization instead.
			stripListSpread(before)
			stripListSpread(after)
			if !before.Equal(after) {
				t.Fatalf("readings differing only in stored %s spread compare unequal after clearing spread", malformed)
			}
		})
	}
}

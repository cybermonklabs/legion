package pmdoc

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestNonfiniteAttributesEncodeAsNullWithoutChangingTheTree(t *testing.T) {
	t.Parallel()
	for _, value := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(fmt.Sprint(value), func(t *testing.T) {
			peer, frag := nonfiniteNumberDoc(t, "colspan", value)
			cell := frag.Children()[0].(*crdt.YXmlElement).Children()[1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlElement)
			peer.Transact(func(txn *crdt.Transaction) {
				cell.SetAttributeValue(txn, "colwidth", []any{7, value})
				cell.SetAttributeValue(txn, "future", []any{7, map[string]any{"number": value}})
			})
			doc := crdt.New(crdt.WithClientID(2))
			before := crdt.EncodeStateAsUpdateV1(peer, nil)
			if err := crdt.ApplyUpdateV1(doc, before, nil); err != nil {
				t.Fatal(err)
			}
			frag = doc.GetXmlFragment("prosemirror")
			tree, err := Read(frag)
			if err != nil {
				t.Fatal(err)
			}

			for _, encoding := range []struct {
				name   string
				encode func() ([]byte, error)
			}{
				// DisplayJSON uses this encoder for ReadForDisplay's markdown tree.
				{"display", func() ([]byte, error) { return json.Marshal(tree.toDisplayJSON()) }},
				{"full", tree.JSON},
				{"token", func() ([]byte, error) { return EncodeTokenJSON(tree, nil) }},
			} {
				t.Run(encoding.name, func(t *testing.T) {
					wire, err := encoding.encode()
					if err != nil {
						t.Fatalf("encode a cell with non-finite attributes: %v; want JSON nulls", err)
					}
					var decoded nonfiniteJSONNode
					if err := json.Unmarshal(wire, &decoded); err != nil {
						t.Fatalf("decode %s: %v", wire, err)
					}
					attrs := decoded.cellAttrs()
					for name, want := range map[string]string{
						"colspan": "null", "colwidth": "[7,null]", "future": `[7,{"number":null}]`,
					} {
						if got := string(attrs[name]); got != want {
							t.Errorf("table_cell %s = %q; want %s", name, got, want)
						}
					}
				})
			}

			var writeErr error
			doc.Transact(func(txn *crdt.Transaction) { writeErr = Update(txn, frag, tree) })
			if writeErr != nil {
				t.Fatal(writeErr)
			}
			if after := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(before, after) {
				t.Error("encoding and updating the unchanged tree changed the Yjs document")
			}
			reread, err := Read(frag)
			if err != nil {
				t.Fatal(err)
			}
			for _, read := range []*Node{tree, reread} {
				var got float64
				switch raw := cellColspan(t, firstTableCell(read)).(type) {
				case float32:
					got = float64(raw) // Before typed fields, Yjs can leave infinities as float32.
				case float64:
					got = raw
				default:
					t.Fatalf("in-memory colspan has type %T; want a number", raw)
				}
				if got != value && !(math.IsNaN(got) && math.IsNaN(value)) {
					t.Errorf("in-memory colspan = %v; want %v", got, value)
				}
			}
			if !tree.Equal(reread) || !tree.EqualWithBlockIDs(reread) {
				t.Error("the encoded tree and the tree read back from unchanged Yjs differ")
			}
		})
	}
}

type nonfiniteJSONNode struct {
	Type    string                     `json:"type"`
	Attrs   map[string]json.RawMessage `json:"attrs"`
	Content []nonfiniteJSONNode        `json:"content"`
}

func (n nonfiniteJSONNode) cellAttrs() map[string]json.RawMessage {
	if n.Type == "table_cell" {
		return n.Attrs
	}
	for _, child := range n.Content {
		if attrs := child.cellAttrs(); attrs != nil {
			return attrs
		}
	}
	return nil
}

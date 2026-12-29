package crafted

import (
	"bytes"
	"encoding/json"
	"math"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func TestNestedLinkUpdatePreservesWrittenAttributeJSON(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		nested      any
		wireLength  byte
		wantJSON    string
	}{
		{"nil", nil, 44, `{"href":"https://example.com","nested":null}`},
		{"text", "text", 46, `{"href":"https://example.com","nested":"text"}`},
		{"escaped_text", "<&>", 60, `{"href":"https://example.com","nested":"\u003c\u0026\u003e"}`},
		{"empty_array", []any{}, 42, `{"href":"https://example.com","nested":[]}`},
		{"nested_arrays", []any{[]any{nil, "x", []any{}, []any{1, 1.5}}}, 63, `{"href":"https://example.com","nested":[[null,"x",[],[1,1.5]]]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			writer := crdt.New(crdt.WithClientID(41))
			fragment := writer.GetXmlFragment("prosemirror")
			writer.Transact(func(txn *crdt.Transaction) {
				paragraph := crdt.NewYXmlElement("paragraph")
				fragment.InsertElement(txn, 0, paragraph)
				text := crdt.NewYXmlText()
				paragraph.InsertText(txn, 0, text)
				text.Insert(txn, 0, "ab", nil)
			})
			received := crdt.New(crdt.WithClientID(42))
			if err := crdt.ApplyUpdateV1(received, crdt.EncodeStateAsUpdateV1(writer, nil), nil); err != nil {
				t.Fatalf("apply the text: %v", err)
			}
			update, err := NestedLinkUpdate(writer, test.nested)
			if err != nil {
				t.Fatalf("write the nested link: %v", err)
			}
			written := append([]byte{test.wireLength}, []byte(test.wantJSON)...)
			if count := bytes.Count(update, written); count != 1 {
				t.Errorf("update %x holds written JSON %x %d times, want once", update, written, count)
			}
			if bytes.Contains(update, []byte(`"nested":"placeholder"`)) {
				t.Error("the returned update still holds the placeholder")
			}
			if err := crdt.ApplyUpdateV1(received, update, nil); err != nil {
				t.Fatalf("apply the nested link: %v", err)
			}
			for _, check := range []struct {
				name string
				doc  *crdt.Doc
				want string
			}{
				{"received", received, test.wantJSON},
				{"writer", writer, `{"href":"https://example.com","nested":"placeholder"}`},
			} {
				delta := FirstText(check.doc.GetXmlFragment("prosemirror")).ToDelta()
				if len(delta) != 1 || delta[0].Insert != "ab" {
					t.Fatalf("%s text delta = %#v, want one insert of ab", check.name, delta)
				}
				got, err := json.Marshal(delta[0].Attributes["link"])
				if err != nil {
					t.Fatalf("encode the %s link: %v", check.name, err)
				}
				if string(got) != check.want {
					t.Errorf("%s link = %s, want %s", check.name, got, check.want)
				}
			}
		})
	}
	t.Run("encoding_failure", func(t *testing.T) {
		t.Parallel()
		writer := crdt.New(crdt.WithClientID(41))
		text := crdt.NewYXmlText()
		fragment := writer.GetXmlFragment("prosemirror")
		writer.Transact(func(txn *crdt.Transaction) {
			fragment.InsertText(txn, 0, text)
			text.Insert(txn, 0, "ab", nil)
		})
		update, err := NestedLinkUpdate(writer, math.NaN())
		const wantError = "encode map[string]interface {} as JSON: json: unsupported value: NaN"
		if err == nil || err.Error() != wantError || update != nil {
			t.Fatalf("NestedLinkUpdate(NaN) = %x, %v; want nil, %q", update, err, wantError)
		}
		delta := text.ToDelta()
		if len(delta) != 1 || delta[0].Insert != "ab" {
			t.Fatalf("writer text delta = %#v, want one insert of ab", delta)
		}
		got, err := json.Marshal(delta[0].Attributes["link"])
		if err != nil {
			t.Fatal(err)
		}
		const wantJSON = `{"href":"https://example.com","nested":"placeholder"}`
		if string(got) != wantJSON {
			t.Errorf("writer link after encoding failure = %s, want %s", got, wantJSON)
		}
	})
}

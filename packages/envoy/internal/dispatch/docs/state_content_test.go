//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/docspeer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func anyBytesOf(values ...any) int64 {
	encoder := encoding.NewEncoder()
	encoder.WriteVarUint(uint64(len(values)))
	for _, value := range values {
		encoder.WriteAny(value)
	}
	return int64(len(encoder.Bytes()))
}

func textBytesOf(texts ...string) int64 {
	encoder := encoding.NewEncoder()
	for _, text := range texts {
		encoder.WriteVarString(text)
	}
	return int64(len(encoder.Bytes()))
}

func TestAStatesContentIsCounted(t *testing.T) {
	t.Parallel()
	everyValue := []any{nil, true, false, int64(-70_000), 1.5, 0.1, encoding.BigInt(1 << 60), "a text", []byte{1, 2, 3},
		[]any{"nested", []any{int64(7)}}, map[string]any{"key": map[string]any{"inner": "value"}, "other": nil}}
	for _, test := range []struct {
		name  string
		write func(txn *crdt.Transaction)
		want  stateContent
	}{
		{"nothing", func(*crdt.Transaction) {}, stateContent{}},
		{"a heading with an attribute and bold prose", func(txn *crdt.Transaction) {
			heading, run := crdt.NewYXmlElement("heading"), crdt.NewYXmlText()
			txn.GetXmlFragment(fragmentName).InsertElement(txn, 0, heading)
			heading.SetAttributeValue(txn, "level", int64(2))
			heading.InsertText(txn, 0, run)
			run.Insert(txn, 0, "plain and bold", nil)
			run.Format(txn, 10, 4, crdt.Attributes{"strong": map[string]any{}})
		}, stateContent{types: 2, keyed: 1, valueBytes: anyBytesOf(int64(2)) + textBytesOf("strong", "{}", "strong", "null")}},
		{"a text with every other character deleted", func(txn *crdt.Transaction) {
			text := txn.GetText("text")
			text.Insert(txn, 0, "abababab", nil)
			for at := range 4 {
				text.Delete(txn, at, 1)
			}
		}, stateContent{}},
		{"an array of every kind of value", func(txn *crdt.Transaction) {
			txn.GetArray("array").Insert(txn, 0, everyValue)
		}, stateContent{valueBytes: anyBytesOf(everyValue...)}},
		{"a map that replaced one of its values", func(txn *crdt.Transaction) {
			values := txn.GetMap("map")
			values.Set(txn, "first", "old")
			values.Set(txn, "first", "new")
			values.Set(txn, "second", crdt.NewYXmlText())
		}, stateContent{types: 1, keyed: 3, valueBytes: anyBytesOf("new")}},
		{"a picture in a text", func(txn *crdt.Transaction) {
			txn.GetText("text").InsertEmbed(txn, 0, map[string]any{"image": "a"}, nil)
		}, stateContent{valueBytes: textBytesOf(`{"image":"a"}`)}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			doc := crdt.New()
			docspeer.Transact(doc, test.write)
			docspeer.Transact(doc, func(txn *crdt.Transaction) { txn.GetText("another root").Insert(txn, 0, "a second piece", nil) })
			writer := crdt.New()
			if err := crdt.ApplyUpdateV1(doc, docspeer.Transact(writer, limitParagraph("Another writer.")), nil); err != nil {
				t.Fatalf("take another writer's paragraph: %v", err)
			}
			want := test.want
			want.types += 2
			if got := stateContentOf(crdt.EncodeStateAsUpdateV1(doc, nil)); got != want {
				t.Errorf("the state is counted as %+v, want %+v", got, want)
			}
		})
	}
}

func TestAnUpdateThatCannotBeReadIsPricedByItsBytes(t *testing.T) {
	t.Parallel()
	doc := crdt.New()
	whole := docspeer.Transact(doc, limitParagraph("A paragraph."))
	unread := docspeer.Transact(doc, func(txn *crdt.Transaction) {
		txn.GetArray("array").Insert(txn, 0, []any{"a value"})
	})
	aValue, nested := []byte("\x77\x07a value"), append(bytes.Repeat([]byte{anyArray, 1}, maxValueDepth+1), anyNull)
	for name, update := range map[string][]byte{
		"an update cut short":                   whole[:len(whole)/2],
		"a value that the decoder refuses":      bytes.Replace(unread, aValue, nested, 1),
		"a kind of content that no page writes": append([]byte{1, 1, 1, 0, 0x0b}, unread...),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got, want := stateContentOf(update), (stateContent{unread: int64(len(update))}); got != want {
				t.Errorf("the update is counted as %+v, want %+v", got, want)
			}
		})
	}
}

func TestAnUpdateThatCannotBeReadIsLogged(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	service := New(Deps{Logger: logger})
	testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
	const line = "its charge cannot count"
	whole := docspeer.Transact(crdt.New(), limitParagraph("A paragraph."))
	load := &residentLoad{}
	service.countTakenUpdates("a document", load, whole)
	if logged := linesHolding(logs.String(), line); logged != "" {
		t.Errorf("an update that can be read is logged as one that cannot: %s", logged)
	}
	charged, unread := load.charge, whole[:len(whole)/2]
	service.countTakenUpdates("a document", load, unread)
	if added, want := load.charge-charged, int64(len(unread))*roomHeapPerStoredByte; added != want {
		t.Errorf("an update that cannot be read adds %d to the charge, want %d", added, want)
	}
	logged := linesHolding(logs.String(), line)
	for _, want := range []string{"level=WARN", `room="a document"`, fmt.Sprintf("update_bytes=%d", len(unread))} {
		if strings.Count(logged, want) != 1 {
			t.Errorf("the line for an update that cannot be read, %q, does not hold %s", logged, want)
		}
	}
}

func TestATakenUpdateIsPricedByItsBytesAndItsDeletions(t *testing.T) {
	t.Parallel()
	doc := crdt.New()
	var run *crdt.YXmlText
	written := docspeer.Transact(doc, func(txn *crdt.Transaction) {
		limitParagraph("")(txn)
		run = crdt.NewYXmlText()
		txn.GetXmlFragment(fragmentName).InsertText(txn, 0, run)
		run.Insert(txn, 0, "abababab and the end", nil)
	})
	apart := docspeer.Transact(doc, func(txn *crdt.Transaction) {
		for at := range 4 {
			run.Delete(txn, at, 1)
		}
	})
	together := docspeer.Transact(doc, func(txn *crdt.Transaction) { run.Delete(txn, 4, 4) })
	const noPieces = 1
	for _, test := range []struct {
		name   string
		update []byte
		want   int64
	}{
		{"a paragraph", written, int64(len(written)) * roomHeapPerStoredByte},
		{"four characters deleted apart", apart, noPieces*roomHeapPerStoredByte + 4*2*roomHeapPerPiece},
		{"four characters deleted together", together, int64(len(together)) * roomHeapPerStoredByte},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			if content, charge := takenUpdate(test.update); charge != test.want || content != stateContentOf(test.update) {
				t.Errorf("the update is charged %d for %+v, want %d for %+v", charge, content, test.want, stateContentOf(test.update))
			}
		})
	}
}

func TestAnUpdateWithAGapIsCounted(t *testing.T) {
	t.Parallel()
	doc := crdt.New()
	first := docspeer.Transact(doc, limitParagraph("One."))
	docspeer.Transact(doc, limitParagraph("Two."))
	third := docspeer.Transact(doc, limitParagraph("Three."))
	gapped, err := mergeUpdates([][]byte{first, third})
	if err != nil {
		t.Fatalf("merge two updates of which the second needs another: %v", err)
	}
	want := stateContentOf(first)
	want.add(stateContentOf(third))
	if got := stateContentOf(gapped); got != want {
		t.Errorf("the merged update is counted as %+v, want %+v", got, want)
	}
}

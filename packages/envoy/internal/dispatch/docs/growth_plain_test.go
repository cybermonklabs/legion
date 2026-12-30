//go:build !race

package docs

import (
	"errors"
	"runtime"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

func refuseWholeDocumentDecode(doc *crdt.Doc) error {
	var read speculation
	_, err := doc.Speculate(0, nil, func(*crdt.Transaction) error { return nil }, crdt.WithoutFormatCleanup(), crdt.WithoutPendingRetry(), crdt.WithEncodeStructCount(func(count int) { read.structs = count }))
	if err != nil {
		return err
	}
	return refuseUndecodable(read)
}

//nolint:paralleltest // it reads the whole process's heap statistics (runtime.ReadMemStats, TotalAlloc) around the check, which every goroutine's allocations move, and it holds a document of a million items.
func TestTheDecodeCapCheckDecodesOnlyADocumentWhoseItemsPassTheCap(t *testing.T) {
	long := crdt.New()
	text := long.GetText("long")
	long.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, strings.Repeat("a", maxUpdateItems+1), nil) })
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err := refuseWholeDocumentDecode(long)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Errorf("the check of a document whose clocks pass the cap but whose items (%d) do not answered %v, want no refusal", long.StructCount(), err)
	}
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated >= maxUpdateItems {
		t.Errorf("the check of a document whose clocks pass the cap but whose items (%d) do not allocated %d bytes, want fewer than the %d characters of its text: it encoded and decoded the document", long.StructCount(), allocated, maxUpdateItems+1)
	}

	many := crdt.New()
	array := many.GetArray(oversizedArray)
	many.Transact(func(txn *crdt.Transaction) {
		for range maxUpdateItems - 2 {
			array.Insert(txn, 0, []any{1})
		}
	})
	writer := crdt.New()
	written := writer.GetArray("gap")
	insert := func() []byte {
		held := writer.StateVector()
		writer.Transact(func(txn *crdt.Transaction) { written.Insert(txn, 0, []any{1}) })
		return crdt.EncodeStateAsUpdateV1(writer, held)
	}
	first, missing, parked := insert(), insert(), insert()
	for _, update := range [][]byte{first, parked} {
		if err := crdt.ApplyUpdateV1(many, update, nil); err != nil {
			t.Fatalf("apply the second client's items on both sides of its clock gap: %v", err)
		}
	}
	if stored, held := many.StructCount(), many.PendingStats().Items; stored != maxUpdateItems-1 || held != 1 {
		t.Fatalf("the document holds %d items and parks %d, want %d and 1", stored, held, maxUpdateItems-1)
	}
	if err := refuseWholeDocumentDecode(many); !errors.Is(err, ErrDocumentTooLarge) {
		t.Errorf("the check of %d items with one more parked past a clock gap answered %v, want ErrDocumentTooLarge", many.StructCount(), err)
	}

	if err := crdt.ApplyUpdateV1(many, missing, nil); err != nil {
		t.Fatalf("fill the second client's clock gap: %v", err)
	}
	if err := refuseWholeDocumentDecode(many); !errors.Is(err, ErrDocumentTooLarge) {
		t.Errorf("the check of %d items, %d parked, answered %v, want ErrDocumentTooLarge", many.StructCount(), many.PendingStats().Items, err)
	}
}

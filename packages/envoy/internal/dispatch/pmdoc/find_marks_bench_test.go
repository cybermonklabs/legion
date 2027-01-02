package pmdoc

import (
	"fmt"
	"testing"
)

func BenchmarkFindMarks(b *testing.B) {
	for _, size := range realSizeDocuments {
		doc := realSizeDocument(size.sections, size.seed)
		refs := placeAnchorMarks(doc, 100, size.seed)
		if len(refs) < 80 {
			b.Fatalf("%s: %d distinct marks placed, want at least 80", size.name, len(refs))
		}
		for _, count := range []int{10, 40, 80} {
			keys := refs[:count]
			b.Run(fmt.Sprintf("%s/%d/FindMarks", size.name, count), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					if found := FindMarks(doc, keys); len(found) != count {
						b.Fatalf("found %d of %d marks", len(found), count)
					}
				}
			})
			b.Run(fmt.Sprintf("%s/%d/FindMarkLoop", size.name, count), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					for _, key := range keys {
						if _, _, ok := frozenFindMark(doc, key.Type, key.ID); !ok {
							b.Fatalf("mark %s %s not found", key.Type, key.ID)
						}
						if _, ok := frozenMarkAttrs(doc, key.Type, key.ID); !ok {
							b.Fatalf("mark %s %s has no attributes", key.Type, key.ID)
						}
					}
				}
			})
		}
	}
}

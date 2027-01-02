//go:build !race && testhooks

package docs

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func allocated(run func()) int64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	run()
	runtime.ReadMemStats(&after)
	return int64(after.TotalAlloc - before.TotalAlloc)
}

// TestAnEditReadsTheDocumentsTreeOnceInFiveMinutes edits one block three times: after five minutes in
// which no agent used the document, right after that, and four minutes later. Only the first edit
// reads the whole tree. What that allocates more than the second edit's load is bounded, and no edit
// renders or reads back the whole document. TestAnEditOfAnOpenDocumentAllocatesWithinItsBound bounds
// the bytes of a whole edit.
//
//nolint:paralleltest // it counts the bytes that the process allocates, and every render it makes (countRenders).
func TestAnEditReadsTheDocumentsTreeOnceInFiveMinutes(t *testing.T) {
	for _, document := range []struct {
		name      string
		size      int
		firstMore int64
	}{
		{"100 KiB", 100 << 10, 3 << 19},
		{"1 MiB", 1 << 20, 13 << 20},
	} {
		t.Run(document.name, func(t *testing.T) {
			database := storetest.Open(t)
			id := createDocument(t, database, "# First")
			service, idle := newIdleClockService(t, database)
			leavesOpenDocumentsUnchecked(service)
			holdRoomsResident(t, service)
			seedServiceText(t, service, id, proseMarkdown(t, document.size))
			if err := service.warmLiveDocument(t.Context(), id); err != nil {
				t.Fatalf("open the document: %v", err)
			}
			editAndVersion(t, service, id, model.EditOp{Op: "replace", Find: "Paragraph 1 holds", With: "Paragraph 1 keeps"})
			blocks := uint64(len(service.renderingOf(service.srv.GetDoc(id)).blocks))
			renders := countRenders(t)
			counts := &service.renderPaths
			edit := func(when string, number int, wantRead uint64) (load int64) {
				t.Helper()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				reads, whole, notes := counts.treeBlockReads.Load(), readForkReads(service), counts.noteRendered.Load()
				var loaded context.Context
				load = allocated(func() {
					var err error
					if loaded, err = loadEdit(ctx, service, id); err != nil {
						t.Fatalf("load the edit: %v", err)
					}
				})
				words := []string{"Paragraph 1 keeps", "Paragraph 1 holds"}
				write := allocated(func() {
					writeAndVersion(t, loaded, service, id, model.EditOp{Op: "replace", Find: words[number%2], With: words[1-number%2]})
				})
				t.Logf("COST|%s|%s|load %d bytes|write and version %d bytes", document.name, when, load, write)
				if read := counts.treeBlockReads.Load() - reads; read != wantRead {
					t.Errorf("%s, the edit read %d blocks of the document's tree, want %d", when, read, wantRead)
				}
				if read := readForkReads(service).minus(whole).read; read != 1 {
					t.Errorf("%s, the edit read its copy %d times, want once: it read back the whole document", when, read)
				}
				if rendered := counts.noteRendered.Load() - notes; rendered != 0 || len(renders()) != 0 {
					t.Errorf("%s, the edit rendered the whole document", when)
				}
				return load
			}
			idle.Advance(keptTreeAfterUse)
			first := edit("after five minutes", 0, blocks)
			second := edit("right after that", 1, 1)
			idle.Advance(keptTreeAfterUse - time.Minute)
			third := edit("four minutes later", 2, 1)
			if more := first - second; more > document.firstMore {
				t.Errorf("the first load allocates %d bytes more than the second, want at most %d", more, document.firstMore)
			}
			if within := document.firstMore / 100; third > second+within {
				t.Error(fmt.Sprintf("the third load allocates %d bytes, and the second %d, want the same within %d", third, second, within))
			}
		})
	}
}

// TestAnEditOfAnOpenDocumentAllocatesWithinItsBound changes one block of a document that is open, from the edit's load
// to its published COMMIT. An edit allocates at most 4.2 MiB where the document has 100 KiB of Markdown, and 4 bytes
// more for each further byte of it. The bound holds for the edit in the middle of five, because what the server does
// beside an edit counts too.
//
//nolint:paralleltest // it counts the bytes that the process allocates.
func TestAnEditOfAnOpenDocumentAllocatesWithinItsBound(t *testing.T) {
	const least, atLeast, perByte = 100 << 10, 42 << 20 / 10, 4
	for _, size := range []int{least, 1 << 20} {
		t.Run(fmt.Sprintf("%d KiB", size>>10), func(t *testing.T) {
			service, _, _, id := newPreloadService(t, proseMarkdown(t, size))
			leavesOpenDocumentsUnchecked(service)
			holdRoomsResident(t, service)
			if err := service.warmLiveDocument(t.Context(), id); err != nil {
				t.Fatalf("open the document: %v", err)
			}
			words := []string{"Paragraph 1 holds", "Paragraph 1 keeps"}
			spent := make([]int64, 0, 5)
			for number := range cap(spent) + 1 {
				op := model.EditOp{Op: "replace", Find: words[number%2], With: words[1-number%2]}
				bytes := allocated(func() { editAndVersion(t, service, id, op) })
				if number > 0 {
					spent = append(spent, bytes)
				}
			}
			slices.Sort(spent)
			most := int64(atLeast + perByte*(size-least))
			t.Logf("BOUND|%d KiB|%d bytes, from %d to %d|at most %d", size>>10, spent[2], spent[0], spent[4], most)
			if spent[2] > most {
				t.Errorf("one edit allocates %d bytes, want at most %d", spent[2], most)
			}
		})
	}
}

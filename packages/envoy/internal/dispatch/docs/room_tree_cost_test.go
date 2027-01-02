//go:build !race && testhooks

package docs

import (
	"context"
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAnEditReadsTheDocumentsTreeOnceInFiveMinutes edits one block three times: after five minutes in
// which no agent used the document, right after that, and four minutes later. Only the first edit
// reads the whole tree. What that allocates more than the second edit's load is bounded, and no edit
// renders or reads back the whole document. The bytes of a whole edit are logged and not compared:
// its load still copies the document.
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
			allocated := func(run func()) int64 {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				run()
				runtime.ReadMemStats(&after)
				return int64(after.TotalAlloc - before.TotalAlloc)
			}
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

package docs

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAVersionWriteCopiesItsTextTwice holds what the process allocates to send a version of 1 MiB:
// one copy among the statement's arguments and one in the message, with the other statements of
// the write behind it. The first write of the test is small, so the large ones find their
// statements prepared.
//
//nolint:paralleltest // it reads the whole process's heap statistics (runtime.ReadMemStats, TotalAlloc) around each write, which every goroutine's allocations move.
func TestAVersionWriteCopiesItsTextTwice(t *testing.T) {
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writes: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	starts := make(map[string]int)
	for task := range 500 {
		starts[fmt.Sprintf("t-task-%05d", task)] = 1
	}
	number := 1
	allocated := func(text string) uint64 {
		t.Helper()
		number++
		_, insert, err := versionInsert(artifactID, text, []model.Actor{storedOrderBob}, number, time.Now(), false, nil, 0, RenderStamp{}, pmdoc.SchemaVersion(), starts)
		if err != nil {
			t.Fatalf("build the insert of version %d: %v", number, err)
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		err = write(ctx, tx, func(b *store.WriteBatch) error {
			if err := insert(b); err != nil {
				return err
			}
			b.Queue("a later statement of the write", `select length($1::text)`, strings.Repeat("x", 16<<10))
			return nil
		})
		runtime.ReadMemStats(&after)
		if err != nil {
			t.Fatalf("write version %d: %v", number, err)
		}
		return after.TotalAlloc - before.TotalAlloc
	}

	const line = "A line of a large document.\n"
	text := strings.Repeat(line, 1<<20/len(line))
	allocated("# Second\n")
	fixed := allocated("# Third\n")
	large := min(allocated(text), allocated(text), allocated(text))
	copies := (float64(large) - float64(fixed)) / float64(len(text))
	if copies > 2.2 {
		t.Errorf("the write of a version of %d bytes allocated %.2f bytes for each byte of its text, want at most 2.2", len(text), copies)
	}
	if copies < 1 {
		t.Errorf("the write of a version of %d bytes allocated %.2f bytes for each byte of its text, which is less than the one message that carries it", len(text), copies)
	}
	var stored string
	if err := tx.QueryRow(ctx, `select markdown from artifact_versions where artifact_id = $1 and number = $2`, artifactID, number).Scan(&stored); err != nil {
		t.Fatalf("read the large version back: %v", err)
	}
	if stored != text {
		t.Errorf("the stored text has %d bytes and differs from the %d written", len(stored), len(text))
	}
}

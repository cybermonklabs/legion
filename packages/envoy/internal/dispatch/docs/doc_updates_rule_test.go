//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

var docUpdatesCompactionOff = flag.Bool("doc-updates-compaction-off", false,
	"wrap the document store of TestACompactedDocumentKeepsOneFoldedRowAndItsYoungRows in one whose compaction does nothing, which the test must fail")

type noCompactionStore struct {
	VersionedStore
}

func (noCompactionStore) compactRoom(context.Context, string, compactRule, bool) (compactResult, error) {
	return compactResult{}, nil
}

// Once the compaction queue reaches a document that is due, doc_updates holds one folded row of it and
// the rows younger than compactTail, which is what bounds the table. Each row of this test is one due
// condition of checkCompaction. The document reads the same after the fold, and from a restore.
func TestACompactedDocumentKeepsOneFoldedRowAndItsYoungRows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		aged []time.Duration
	}{
		{"16 rows after the first past the tail", slices.Repeat([]time.Duration{5 * time.Minute}, compactMinRows)},
		{"2 rows after the first, one past the oldest age", []time.Duration{20 * time.Minute, 5 * time.Minute}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			deps := testServiceDeps(database)
			deps.Settle = time.Hour
			if *docUpdatesCompactionOff {
				deps.Persistence = noCompactionStore{NewPgVersioned(database)}
			}
			service := New(deps)
			testcleanup.Add(t, func() {
				if err := service.Shutdown(context.Background()); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			})
			steps := quickCompactionQueue(service, 20*time.Millisecond)

			artifactID := createDocument(t, database, "Row 0.\n")
			writer, history := NewPgVersioned(database), newProofHistory(t, 101)
			var markdown strings.Builder
			const young = 3
			for index := range 1 + len(row.aged) + young {
				fmt.Fprintf(&markdown, "Row %d.\n\n", index)
				appendUpdates(t, writer, artifactID, history.write(markdown.String()))
			}
			before := storedRows(t, database, artifactID)
			for index, age := range append([]time.Duration{row.aged[0]}, row.aged...) {
				ageUpdateRow(t, database, artifactID, before[index].version, age)
			}
			before = storedRows(t, database, artifactID)
			foldPoint, cursor := before[len(before)-1-young].version, settlementCursor(t, database, artifactID)
			text, replay := coldDocumentText(t, database, artifactID), replayedMarkdown(t, database, artifactID)

			service.noteStoredUpdates(artifactID, before[len(before)-1].version)
			steps.await(t, artifactID, 0, "the compaction queue to reach the document", func(compactionStepRecord) bool { return true })
			if after := storedRows(t, database, artifactID); len(after) != 1+young {
				t.Fatalf("the compaction queue reached document %s and left it %d doc_updates rows, want %d: one folded row and its %d young rows",
					artifactID, len(after), 1+young, young)
			}
			after := requireCompactedFrom(t, database, artifactID, before, foldPoint, cursor)
			requireReadsAsBefore(t, database, artifactID, "after the compaction", text, replay)

			restored := storetest.Restore(t, database)
			requireRowsAsWritten(t, storedRows(t, restored, artifactID), after)
			requireReadsAsBefore(t, restored, artifactID, "from the restore", text, replay)
		})
	}
}

func ageUpdateRow(t *testing.T, database *store.Store, artifactID string, version int64, age time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update doc_updates set created_at = now() - make_interval(secs => $3) where artifact_id = $1 and version = $2
	`, artifactID, version, age.Seconds()); err != nil {
		t.Fatalf("age document update %d: %v", version, err)
	}
}

func coldDocumentText(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour})
	defer func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown the document service of a cold read: %v", err)
		}
	}()
	text, err := service.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document %s cold: %v", artifactID, err)
	}
	return text
}

func replayedMarkdown(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	loaded := loadDocument(t, NewPgVersioned(database), artifactID)
	if loaded.Doc == nil {
		t.Fatalf("the document %s replays into nothing", artifactID)
	}
	return docMarkdown(loaded.Doc)
}

func requireReadsAsBefore(t *testing.T, database *store.Store, artifactID, stage, text, replay string) {
	t.Helper()
	if got := coldDocumentText(t, database, artifactID); got != text {
		t.Fatalf("%s: a cold load of %s reads\n%s\nwant what it read before the fold\n%s", stage, artifactID, got, text)
	}
	if got := replayedMarkdown(t, database, artifactID); got != replay {
		t.Fatalf("%s: a replay of %s reads\n%s\nwant what it read before the fold\n%s", stage, artifactID, got, replay)
	}
}

func requireRowsAsWritten(t *testing.T, got, want []updateRow) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("the restore holds versions %v, want %v", rowVersions(got), rowVersions(want))
	}
	for index := range want {
		if got[index].version != want[index].version || got[index].contentChanged != want[index].contentChanged || !bytes.Equal(got[index].update, want[index].update) {
			t.Fatalf("the restore's row %d is not version %d as written", index, want[index].version)
		}
	}
}

package docs

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// docUpdatesCompactionOff is TestACompactedDocumentKeepsOneFoldedRowAndItsYoungRows's negative
// control: the service's store compacts nothing, so the document keeps every row.
var docUpdatesCompactionOff = flag.Bool("doc-updates-compaction-off", false,
	"wrap the document store of TestACompactedDocumentKeepsOneFoldedRowAndItsYoungRows in one whose compaction does nothing, which the test must fail")

// noCompactionStore is a document store whose compaction does nothing, as shutdownCompactStore
// wraps one.
type noCompactionStore struct {
	VersionedStore
}

func (noCompactionStore) compactRoom(context.Context, string, compactRule, bool) (compactResult, error) {
	return compactResult{}, nil
}

// R4's rule of doc_updates: once its compaction queue reaches a document due a compaction, the
// document holds one folded row and the rows of the last compactTail. Each row of the table is one
// due condition of checkCompaction: compactMinRows rows after the first past compactTail, and two
// rows after the first, one past compactMaxTailAge. Each document also has 3 rows younger than
// compactTail. Once the queue has stepped through it, the document holds the folded row at the
// newest row past the tail and the 3 young rows, byte for byte (requireCompactedFrom), and a cold
// load by a service with no room open and a replay of the stored rows each read what they read
// before the fold. The database storetest.Restore makes of it holds the same rows and reads the
// same. With -doc-updates-compaction-off the queue's store compacts nothing, and the test fails,
// naming the document and its rows.
func TestACompactedDocumentKeepsOneFoldedRowAndItsYoungRows(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// aged is how long ago each row after the first was written, oldest first; the first is as
		// old as the oldest of them.
		aged []time.Duration
	}{
		{"16 rows after the first past the tail", slices.Repeat([]time.Duration{5 * time.Minute}, compactMinRows)},
		{"2 rows after the first, one past the oldest age", []time.Duration{20 * time.Minute, 5 * time.Minute}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cases := storetest.RuleCases(t, "doc_updates")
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
			// The rows are written through a store no service notes, so the queue reaches the
			// document only when the test notes it.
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
			cases.Pass("doc_updates", storetest.CaseRule)
			rows, size := storetest.MeasureTable(t, database, "doc_updates")
			storetest.LogTableSize(t, "doc-updates-rule", "doc_updates", storetest.ItemRow, rows, rows, size)
			storetest.LogTableSize(t, "doc-updates-rule", "doc_updates", storetest.ItemDocument, rows, 1, size)

			restored := storetest.Restore(t, database)
			requireRowsAsWritten(t, storedRows(t, restored, artifactID), after)
			requireReadsAsBefore(t, restored, artifactID, "from the restore", text, replay)
			cases.Pass("doc_updates", storetest.CaseRestore)
		})
	}
}

// ageUpdateRow makes the document's row version written age before the database's clock.
func ageUpdateRow(t *testing.T, database *store.Store, artifactID string, version int64, age time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update doc_updates set created_at = now() - make_interval(secs => $3) where artifact_id = $1 and version = $2
	`, artifactID, version, age.Seconds()); err != nil {
		t.Fatalf("age document update %d: %v", version, err)
	}
}

// coldDocumentText is the document's text as a service with no room open reads it from the store
// (Service.Text, whose read loads no room).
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

// replayedMarkdown is what the document's stored rows replay into (PgVersioned.LoadDocument).
func replayedMarkdown(t *testing.T, database *store.Store, artifactID string) string {
	t.Helper()
	loaded := loadDocument(t, NewPgVersioned(database), artifactID)
	if loaded.Doc == nil {
		t.Fatalf("the document %s replays into nothing", artifactID)
	}
	return docMarkdown(loaded.Doc)
}

// requireReadsAsBefore fails unless a cold load and a replay of the document read text and replay.
func requireReadsAsBefore(t *testing.T, database *store.Store, artifactID, stage, text, replay string) {
	t.Helper()
	if got := coldDocumentText(t, database, artifactID); got != text {
		t.Fatalf("%s: a cold load of %s reads\n%s\nwant what it read before the fold\n%s", stage, artifactID, got, text)
	}
	if got := replayedMarkdown(t, database, artifactID); got != replay {
		t.Fatalf("%s: a replay of %s reads\n%s\nwant what it read before the fold\n%s", stage, artifactID, got, replay)
	}
}

// requireRowsAsWritten fails unless got are want's rows, version for version and byte for byte; a
// restore writes each row again, so their transactions differ.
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

// productionDocUpdatesRowsPerDocument is doc_updates' rows a document on 2026-12-01T23:38:50Z:
// 63,178 rows for 63,029 documents, 121 of them owed a compaction
// (dispatch://INFRA-7336/comment/307436e9-27d1-4803-9a61-667a60b96698).
const productionDocUpdatesRowsPerDocument = 63178.0 / 63029

// R1's size of doc_updates a row and a document, on a fixture of production's mix: the rule test
// above keeps four rows a document. 1,000 documents with the markdown of the block-text fixture
// (blocktexttest.SizingDocument), each written through the service's Yjs path in production's
// versions a document (blocktexttest.SizingVersions) and compacted to one folded row; then 2 of
// them, the first and the middle one, get 1 and 2 rows younger than compactTail, as production's
// 121 documents of 63,029 owed a compaction. The fixture's rows a document must be within 1 % of
// production's 1.0024, and the table's bytes a row and a document are recorded through
// storetest.TableSizes. The restore storetest.Restore makes of the database holds the same rows.
func TestTheDocUpdatesFixtureIsShapedLikeProductions(t *testing.T) {
	t.Parallel()
	const documents = 1000
	sizes := storetest.TableSizes(t, storetest.FixtureDocUpdates)
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	versioned := NewPgVersioned(database)
	actor := model.Actor{Kind: "user", ID: "alice"}
	// link is a link of a slot of document, to a block of another fixture document: the fixture's
	// texts hold links at production's rate, as the documents of the block index's sizing do.
	link := func(document int) func(slot int) string {
		return func(slot int) string {
			other := (document + 1 + slot) % documents
			return fmt.Sprintf("dispatch://DOC-%d/artifact/sizing-%04d#b-%08x-0000-4000-8000-%012x", 1+other%10, other, other, slot)
		}
	}
	write := func(document int, artifactID string, version int) {
		if _, err := joinedReplaceText(service, artifactID, blocktexttest.SizingDocument(document, version, link(document)), actor); err != nil {
			t.Fatalf("write version %d of document %d: %v", version, document, err)
		}
	}
	started := time.Now()
	ids := make([]string, documents)
	for document := range documents {
		artifactID := createIssueDocument(t, database, 1+document%10, blocktexttest.SizingDocument(document, 1, link(document)))
		ids[document] = artifactID
		versions := blocktexttest.SizingVersions(document, documents)
		for version := 2; version <= versions; version++ {
			write(document, artifactID, version)
		}
		evictRoomLoadRoom(t, service, artifactID)
		ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
		// The service's queue may reach the document first, once its rows are past the tail.
		compactUnderTail(t, versioned, artifactID)
		if rows := storedUpdateCount(t, database, artifactID); rows != 1 {
			t.Fatalf("document %d holds %d rows after its compaction, want one folded row", document, rows)
		}
	}
	for young, document := range []int{0, documents / 2} {
		for extra := range young + 1 {
			write(document, ids[document], blocktexttest.SizingVersions(document, documents)+1+extra)
		}
		evictRoomLoadRoom(t, service, ids[document])
	}
	var rows, owing, databaseBytes int64
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), (select count(*) from doc_compaction_owed), pg_database_size(current_database()) from doc_updates
	`).Scan(&rows, &owing, &databaseBytes); err != nil {
		t.Fatalf("count the fixture's rows: %v", err)
	}
	t.Logf("the doc_updates fixture's %d documents took %s to write, into a database of %d bytes",
		documents, time.Since(started).Round(time.Millisecond), databaseBytes)
	perDocument := float64(rows) / documents
	t.Logf("the fixture holds %d rows for %d documents, %.4f a document, %d owed a compaction; production %.4f", rows, documents, perDocument, owing, productionDocUpdatesRowsPerDocument)
	if math.Abs(perDocument-productionDocUpdatesRowsPerDocument) > 0.01*productionDocUpdatesRowsPerDocument {
		t.Errorf("the fixture holds %.4f doc_updates rows a document, want within 1 %% of production's %.4f", perDocument, productionDocUpdatesRowsPerDocument)
	}
	if owing != 2 {
		t.Errorf("%d documents of the fixture are owed a compaction, want the 2 given young rows", owing)
	}
	sizes.Measure(database, "doc_updates", storetest.ItemRow, rows)
	sizes.Measure(database, "doc_updates", storetest.ItemDocument, documents)

	restored := storetest.Restore(t, database)
	restoredRows, restoredBytes := storetest.MeasureTable(t, restored, "doc_updates")
	if restoredRows != rows {
		t.Fatalf("the restore holds %d doc_updates rows, want the source's %d", restoredRows, rows)
	}
	storetest.LogTableSize(t, storetest.FixtureDocUpdates+"-restored", "doc_updates", storetest.ItemDocument, restoredRows, documents, restoredBytes)
}

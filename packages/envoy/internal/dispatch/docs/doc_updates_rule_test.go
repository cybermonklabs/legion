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

var docUpdatesCompactionOff = flag.Bool("doc-updates-compaction-off", false,
	"wrap the document store of TestACompactedDocumentKeepsOneFoldedRowAndItsYoungRows in one whose compaction does nothing, which the test must fail")

type noCompactionStore struct {
	VersionedStore
}

func (noCompactionStore) compactRoom(context.Context, string, compactRule, bool) (compactResult, error) {
	return compactResult{}, nil
}

// The rule of doc_updates: once its compaction queue reaches a document due a compaction, the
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

const (
	productionDocUpdatesRowsPerDocument = 63178.0 / 63029
	docUpdatesWrittenEvery              = 25
)

// The size of doc_updates a row and a document, on a fixture of production's mix: the rule test
// above keeps four rows a document. 1,000 documents with the markdown of the block-text fixture
// (blocktexttest.SizingDocument), in production's versions a document
// (blocktexttest.SizingVersions), each holding one folded row: every 25th document, 40 in all, is
// written through the service's Yjs path and compacted, and each other one holds a copy of the
// folded row of the written document before it, which has its count of versions, so every row of
// the fixture is a row the service wrote (TestACopiedDocUpdatesFixtureMeasuresAsAWrittenOne holds
// such a fixture to one the service wrote whole). Then 2 written documents, the first and the
// middle one, get 1 and 2 rows younger than compactTail, as production's 121 documents of 63,029
// owed a compaction. The fixture's rows a document must be within 1 % of production's 1.0024, and
// the table's bytes a row and a document are recorded through storetest.TableSizes. The restore
// storetest.Restore makes of the database holds the same rows.
func TestTheDocUpdatesFixtureIsShapedLikeProductions(t *testing.T) {
	t.Parallel()
	const documents = 1000
	sizes := storetest.TableSizes(t, storetest.FixtureDocUpdates)
	database := storetest.Open(t)
	started := time.Now()
	fixture := newDocUpdatesFixture(t, database, documents, docUpdatesWrittenEvery)
	for young, document := range []int{0, documents / 2} {
		for extra := range young + 1 {
			fixture.write(document, blocktexttest.SizingVersions(document, documents)+1+extra)
		}
		evictRoomLoadRoom(t, fixture.service, fixture.ids[document])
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

// A doc_updates fixture whose documents hold copies of the folded rows of documents the service
// wrote (docUpdatesFixture), as TestTheDocUpdatesFixtureIsShapedLikeProductions builds it, measures
// as one the service wrote whole: of 50 documents, every 5th is written in the copied fixture and
// each one in the written fixture. Both hold one folded row a document, and the bytes their rows
// store (pg_column_size) are within 10 % of each other.
func TestACopiedDocUpdatesFixtureMeasuresAsAWrittenOne(t *testing.T) {
	t.Parallel()
	const documents = 50
	read := func(name string, every int) (rows, stored int64) {
		database := storetest.Open(t)
		newDocUpdatesFixture(t, database, documents, every)
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*), coalesce(sum(pg_column_size(update)), 0) from doc_updates
		`).Scan(&rows, &stored); err != nil {
			t.Fatalf("measure the %s fixture: %v", name, err)
		}
		t.Logf("the %s fixture of %d documents holds %d rows, %d stored bytes, %.0f a row", name, documents, rows, stored, float64(stored)/float64(rows))
		return rows, stored
	}
	writtenRows, writtenBytes := read("written", 1)
	copiedRows, copiedBytes := read("copied", 5)
	if writtenRows != documents || copiedRows != documents {
		t.Fatalf("the written fixture holds %d rows and the copied one %d, want one a document, %d", writtenRows, copiedRows, documents)
	}
	if ratio := float64(copiedBytes) / float64(writtenBytes); math.Abs(ratio-1) > 0.10 {
		t.Errorf("the copied fixture's rows store %d bytes and the written fixture's %d, %.3f times as many, want within 10 %%", copiedBytes, writtenBytes, ratio)
	}
}

type docUpdatesFixture struct {
	t         *testing.T
	service   *Service
	documents int
	ids       []string
}

func newDocUpdatesFixture(t *testing.T, database *store.Store, documents, every int) *docUpdatesFixture {
	t.Helper()
	service := New(Deps{Store: database, Events: events.NewBroker(), Origins: testOrigins, Settle: time.Hour})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	f := &docUpdatesFixture{t: t, service: service, documents: documents, ids: make([]string, documents)}
	versioned := NewPgVersioned(database)
	for document := 0; document < documents; document += every {
		artifactID := createIssueDocument(t, database, 1+document%10, blocktexttest.SizingDocument(document, 1, f.link(document)))
		f.ids[document] = artifactID
		for version := 2; version <= blocktexttest.SizingVersions(document, documents); version++ {
			f.write(document, version)
		}
		evictRoomLoadRoom(t, service, artifactID)
		ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
		compactUnderTail(t, versioned, artifactID)
		if rows := storedUpdateCount(t, database, artifactID); rows != 1 {
			t.Fatalf("document %d holds %d rows after its compaction, want one folded row", document, rows)
		}
	}
	var copies []int64
	var sources []string
	for document := range documents {
		source := document - document%every
		if source == document {
			continue
		}
		if blocktexttest.SizingVersions(source, documents) != blocktexttest.SizingVersions(document, documents) {
			t.Fatalf("document %d is written in %d versions, and document %d, whose folded row it would copy, in %d",
				document, blocktexttest.SizingVersions(document, documents), source, blocktexttest.SizingVersions(source, documents))
		}
		copies, sources = append(copies, int64(document)), append(sources, f.ids[source])
	}
	if len(copies) == 0 {
		return f
	}
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the copies of the folded rows: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select distinct 'DOC-' || (1 + document % 10), 'DOC', 1 + document % 10, 'Document', '{"kind":"user","id":"alice"}'::jsonb, 'U'
		from unnest($1::bigint[]) as c(document)
		on conflict (key) do nothing
	`, copies); err != nil {
		t.Fatalf("create the copies' issues: %v", err)
	}
	tag, err := tx.Exec(ctx, `
		with copies as (
			select document, source from unnest($1::bigint[], $2::uuid[]) as c(document, source)
		), made as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select 'DOC-' || (1 + document % 10), 'DOC', 'sizing-copy-' || document, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}'::jsonb
			from copies
			returning id, slug
		)
		insert into doc_updates (artifact_id, version, update, created_at, content_changed)
		select made.id, u.version, u.update, u.created_at, u.content_changed
		from copies
		join made on made.slug = 'sizing-copy-' || copies.document
		join doc_updates u on u.artifact_id = copies.source
	`, copies, sources)
	if err != nil {
		t.Fatalf("copy the folded rows: %v", err)
	}
	if tag.RowsAffected() != int64(len(copies)) {
		t.Fatalf("the copy wrote %d folded rows, want one for each of %d documents", tag.RowsAffected(), len(copies))
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the copies of the folded rows: %v", err)
	}
	return f
}

func (f *docUpdatesFixture) link(document int) func(slot int) string {
	return func(slot int) string {
		other := (document + 1 + slot) % f.documents
		return fmt.Sprintf("dispatch://DOC-%d/artifact/sizing-%04d#b-%08x-0000-4000-8000-%012x", 1+other%10, other, other, slot)
	}
}

func (f *docUpdatesFixture) write(document, version int) {
	f.t.Helper()
	if _, err := joinedReplaceText(f.service, f.ids[document], blocktexttest.SizingDocument(document, version, f.link(document)), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		f.t.Fatalf("write version %d of document %d: %v", version, document, err)
	}
}

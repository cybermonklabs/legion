package refs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// documentsOwedWindowsFromState is the shape DocumentsOwedWindows had before it read a marker
// of its own, kept here as the oracle the marker read is held equal to
// (TestDocumentsOwedWindowsAnswersWhatTheShapeBeforeTheMarkerAnswered) and as the negative
// control of the plan test (TestDocumentsOwedWindowsReadsThePartialIndex). It decides owedness
// from state - whether a stamp stands at the version the blocks are indexed at, and whether a
// window row exists at all - so it reads every row of document_block_versions with two index
// probes each: 112-122 ms a pass and 67,496 buffer hits over the load-test deployment's 9,881
// documents, for an answer of no rows.
const documentsOwedWindowsFromState = `
	select v.artifact_id::text from document_block_versions v
	where v.artifact_id > $1::uuid
	  and exists (select 1 from document_blocks b where b.artifact_id = v.artifact_id)
	  and (not exists (
		select 1 from embedding_window_states w
		where w.kind = '` + DocumentWindowKind + `' and w.owner_key = v.artifact_id::text
		  and w.block_state = ` + documentBlockState + `
	  ) or not exists (
		select 1 from embeddings e
		where e.kind = '` + DocumentWindowKind + `' and split_part(e.id, '#', 1) = v.artifact_id::text
	  ))
	order by v.artifact_id limit $2`

// documentWindowState is one state a document's windows can be in, as the fixture writes it:
// whether the index holds a block of it, the version its blocks are indexed at (nil: none, the
// row a version write has not reached), what the stamp of the state its windows were written
// from says (nil: no row at all), whether it holds a window row, whether its row carries the
// window arm's marker, and whether it is retired (artifact_retirements).
//
// The marker is what the read asks now, and the stamp and the window row are what the shape
// before it asked, so each state carries the marker the document would really hold in it - set
// by the version write that moved its blocks, cleared only by the write of its windows - and
// the equivalence test reads both questions over the same rows.
//
// markerOnly is a state the shape before the marker gives the wrong answer for, which is the
// defect the marker read fixes rather than a drift from it: the equivalence test writes no
// such state, and the listing and plan tests write them all.
type documentWindowState struct {
	name       string
	block      bool
	version    *int
	stamp      *string
	window     bool
	marker     bool
	retired    bool
	owed       bool
	markerOnly bool
}

// documentWindowStates is every state the window arm has to tell apart.
var documentWindowStates = []documentWindowState{{
	name:    "windowed, and the marker cleared",
	block:   true,
	version: new(2),
	stamp:   new("2"),
	window:  true,
}, {
	name:    "windowed at an older version, and marked",
	block:   true,
	version: new(2),
	stamp:   new("1"),
	window:  true,
	marker:  true,
	owed:    true,
}, {
	name:    "indexed and never windowed",
	block:   true,
	version: new(1),
	window:  false,
	marker:  true,
	owed:    true,
}, {
	name:    "stamped at its version with its window row gone",
	block:   true,
	version: new(1),
	stamp:   new("1"),
	window:  false,
	marker:  true,
	owed:    true,
}, {
	name:    "owed a block index, holding no block",
	block:   false,
	version: nil,
	marker:  true,
}, {
	name:    "owed a block index, holding the blocks of an older version",
	block:   true,
	version: nil,
	stamp:   new(""),
	window:  true,
}, {
	// A document indexed at a version that holds no block: an issue created with no spec carries a
	// spec.md whose markdown is empty. It has no row in document_blocks, so a listing that
	// semi-joins document_blocks drops it, and since the write of a document's windows is the only
	// statement that clears the marker, its row would stay marked for ever.
	name:       "indexed at a version holding no block, and marked",
	block:      false,
	version:    new(1),
	marker:     true,
	owed:       true,
	markerOnly: true,
}, {
	// A retired document that holds no block and no indexed version owes no windows, and no pass
	// indexes it, so the window arm settles its marker (SettleUnindexedDocumentWindows). A listing
	// that rejected it before its limit would read it again on every pass; the shape before the
	// marker reads no retirement and drops it.
	name:       "retired, holding no block and no indexed version, and marked",
	block:      false,
	version:    nil,
	marker:     true,
	retired:    true,
	owed:       true,
	markerOnly: true,
}}

// documentWindowStatesTheShapeBeforeAnswers is every state of documentWindowStates the shape
// before the marker (documentsOwedWindowsFromState) answers as the marker read does.
func documentWindowStatesTheShapeBeforeAnswers() []documentWindowState {
	var states []documentWindowState
	for _, state := range documentWindowStates {
		if !state.markerOnly {
			states = append(states, state)
		}
	}
	return states
}

// documentWindowFillers is how many more documents whose windows stand the plan test
// (TestDocumentsOwedWindowsReadsThePartialIndex) writes beside the states, so it reads a table
// whose marked rows are the few the arm is for. No other test writes them, since no other test
// reads a plan: no filler is a cursor, an expected id or listed.
const documentWindowFillers = 40

// owedDocumentFixture is one database holding one document in each state it was built from.
type owedDocumentFixture struct {
	database  *store.Store
	documents []owedDocumentFixtureRow
}

type owedDocumentFixtureRow struct {
	id    string
	state documentWindowState
}

func newOwedDocumentFixture(t *testing.T, states []documentWindowState) owedDocumentFixture {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document window fixture's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "DOCW")
	createReferenceIssue(t, tx, "DOCW-1", "DOCW")

	fixture := owedDocumentFixture{database: database}
	for index, state := range states {
		fixture.documents = append(fixture.documents, owedDocumentFixtureRow{
			id:    writeWindowDocuments(t, tx, []string{fmt.Sprintf("state-%02d", index)}, state)[0],
			state: state,
		})
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the document window fixture: %v", err)
	}
	return fixture
}

// writeFillers writes documentWindowFillers more documents in state, in a transaction of their
// own, and keeps none of them in f.documents: they are the plan test's population and no state
// of the fixture's.
func (f owedDocumentFixture) writeFillers(t *testing.T, state documentWindowState) {
	t.Helper()
	ctx := context.Background()
	tx, err := f.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the document fillers' transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	slugs := make([]string, documentWindowFillers)
	for index := range slugs {
		slugs[index] = fmt.Sprintf("filler-%02d", index)
	}
	writeWindowDocuments(t, tx, slugs, state)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the document fillers: %v", err)
	}
}

// writeWindowDocuments writes one document in state for each of slugs and answers their ids in
// the order of slugs: the artifact, its block row, the document_block_versions row as the
// version write and 0122's trigger leave it in that state, the stamp of the state its windows
// were written from, one window row, and its retirement. Each table is written by one statement
// however many documents there are: every row trigger fires for each row as it would for a
// document written alone, and the statement triggers on embeddings, which record search
// coverage, fire once for the statement, so the coverage delta of the window rows is one row
// counting them all.
func writeWindowDocuments(t *testing.T, tx pgx.Tx, slugs []string, state documentWindowState) []string {
	t.Helper()
	ctx := context.Background()
	what := strings.Join(slugs, ", ")
	// A project's documents rather than an issue's, each written as createReferenceArtifact
	// writes a project's: an issue holds one primary document, and this fixture writes many.
	rows, err := tx.Query(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		select 'DOCW', slug, slug, 'doc', '{"kind":"user","id":"alice"}' from unnest($1::text[]) slug
		returning slug, id::text
	`, slugs)
	if err != nil {
		t.Fatalf("create the artifacts %s: %v", what, err)
	}
	idOf := make(map[string]string, len(slugs))
	var slug, id string
	if _, err := pgx.ForEachRow(rows, []any{&slug, &id}, func() error {
		idOf[slug] = id
		return nil
	}); err != nil {
		t.Fatalf("create the artifacts %s: %v", what, err)
	}
	ids := make([]string, len(slugs))
	for index, slug := range slugs {
		ids[index] = idOf[slug]
	}
	if state.block {
		execFixture(t, tx, "write the block of "+what, `
			insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
			select id, 'b1', slug || '#b1', 'paragraph', 'sum', 'excerpt', 1, now() from unnest($1::uuid[], $2::text[]) written (id, slug)
		`, ids, slugs)
	}
	marker := "null"
	if state.marker {
		marker = "now()"
	}
	execFixture(t, tx, "write the block index row of "+what,
		`insert into document_block_versions (artifact_id, version, windows_owed_at)
		 select id, $2::integer, `+marker+` from unnest($1::uuid[]) id
		 on conflict (artifact_id) do update set version = excluded.version, windows_owed_at = excluded.windows_owed_at`,
		ids, state.version)
	if state.stamp != nil {
		execFixture(t, tx, "stamp the windows of "+what,
			`insert into embedding_window_states (kind, owner_key, block_state)
			 select $1::text, id, $3::text from unnest($2::text[]) id`,
			DocumentWindowKind, ids, *state.stamp)
	}
	if state.window {
		execFixture(t, tx, "write the window of "+what,
			`insert into embeddings (kind, id, text_snapshot, content_hash)
			 select $1::text, id || '#b1', 'window text', 'hash' from unnest($2::text[]) id`,
			DocumentWindowKind, ids)
	}
	if state.retired {
		execFixture(t, tx, "retire "+what,
			`insert into artifact_retirements (artifact_id) select unnest($1::uuid[])`, ids)
	}
	return ids
}

// owedIDs is every document the fixture wrote whose windows do not stand for its blocks, in the
// order DocumentsOwedWindows answers them.
func (f owedDocumentFixture) owedIDs() []string {
	var owed []string
	for _, document := range f.documents {
		if document.state.owed {
			owed = append(owed, document.id)
		}
	}
	slices.Sort(owed)
	return owed
}

// describe names each state the listing answered, so a red run reads as states rather than as
// uuids.
func (f owedDocumentFixture) describe(listed []string) string {
	var lines []string
	for _, document := range f.documents {
		lines = append(lines, fmt.Sprintf("  %s: %s, owed %v, listed %v",
			document.id, document.state.name, document.state.owed, slices.Contains(listed, document.id)))
	}
	return strings.Join(lines, "\n")
}

// Every document whose windows do not stand for its blocks is listed, and every one whose
// windows do stand is not.
func TestDocumentsOwedWindowsListsTheDocumentsWhoseWindowsDoNotStand(t *testing.T) {
	t.Parallel()
	fixture := newOwedDocumentFixture(t, documentWindowStates)
	listed, err := DocumentsOwedWindows(context.Background(), fixture.database.Pool, "", 1000)
	if err != nil {
		t.Fatalf("list the documents owed windows: %v", err)
	}
	if want := fixture.owedIDs(); !slices.Equal(listed, want) {
		t.Fatalf("the documents owed windows are %v, want %v:\n%s", listed, want, fixture.describe(listed))
	}
}

// The marker read answers what the shape before it answered, over every state that shape gives
// the right answer for, at every cursor and three limits. Reading a marker instead of state is
// where such a change goes wrong, so the answers are compared against the text of the reading
// this replaced rather than against what this test thinks the answer is.
//
// The states the shape before the marker gives the wrong answer for are left out of this
// fixture (markerOnly): a document indexed at a version that holds no block is owed its
// windows and that shape's semi-join drops it, which is the defect the marker read fixes, so
// holding the two equal over it would hold the fix to the bug. The listing test writes it.
func TestDocumentsOwedWindowsAnswersWhatTheShapeBeforeTheMarkerAnswered(t *testing.T) {
	t.Parallel()
	fixture := newOwedDocumentFixture(t, documentWindowStatesTheShapeBeforeAnswers())
	ctx := context.Background()
	cursors := []string{""}
	for _, document := range fixture.documents {
		cursors = append(cursors, document.id)
	}
	for _, after := range cursors {
		for _, limit := range []int{1, 2, 1000} {
			listed, err := DocumentsOwedWindows(ctx, fixture.database.Pool, after, limit)
			if err != nil {
				t.Fatalf("list the documents owed windows after %q: %v", after, err)
			}
			rows, err := fixture.database.Pool.Query(ctx, documentsOwedWindowsFromState, uuidAfter(after), limit)
			if err != nil {
				t.Fatalf("read the shape before the marker after %q: %v", after, err)
			}
			want, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the shape before the marker after %q: %v", after, err)
			}
			if !slices.Equal(listed, want) {
				t.Errorf("the documents owed windows after %q, %d at a time, are %v, where the shape this replaced answers %v:\n%s",
					after, limit, listed, want, fixture.describe(listed))
			}
		}
	}
}

// The marker is set by the version write, in the transaction that writes the blocks, and
// cleared by the statement that writes the document's windows and by nothing else. Both halves
// are read as behaviour - a version written, listed, windowed, a second version written and
// windowed again - rather than from the text of a statement.
//
// The control is the shape where the version write writes the document's windows in its own
// transaction and that statement clears the marker in the same breath; against it this test fails
// with:
//
//	--- FAIL: TestAVersionWriteOwesADocumentItsWindowsAndWritingThemClearsIt (1.49s)
//	    after the version write, document bb64e60e-d8ba-48f5-90b4-24bbf955dd75 is owed
//	    windows = false, want true
func TestAVersionWriteOwesADocumentItsWindowsAndWritingThemClearsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "marked-md")
	markdown, blocks := documentOf([]part{
		{"b1", "heading", "# Marked"},
		{"b2", "paragraph", "The first paragraph."},
	})
	if _, _, _, err := IndexBlocks(ctx, tx, artifact, 1, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index version 1: %v", err)
	}
	requireDocumentOwedWindows(t, tx, artifact, true, "the version write")
	if windows := windowRowsOf(t, tx, DocumentWindowKind, artifact); len(windows) != 0 {
		t.Fatalf("the version write wrote the windows %v; the window arm writes a document's windows", windows)
	}

	if err := WriteDocumentWindows(ctx, tx, artifact, markdown, blocks); err != nil {
		t.Fatalf("window the document: %v", err)
	}
	requireDocumentOwedWindows(t, tx, artifact, false, "the window arm's write")
	if windows := windowRowsOf(t, tx, DocumentWindowKind, artifact); len(windows) == 0 {
		t.Fatalf("the windowed document holds no window")
	}

	markdown, blocks = documentOf([]part{
		{"b1", "heading", "# Marked"},
		{"b2", "paragraph", "The first paragraph, rewritten."},
	})
	if _, _, _, err := IndexBlocks(ctx, tx, artifact, 2, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index version 2: %v", err)
	}
	requireDocumentOwedWindows(t, tx, artifact, true, "the second version write")
	if err := WriteDocumentWindows(ctx, tx, artifact, markdown, blocks); err != nil {
		t.Fatalf("window the second version: %v", err)
	}
	requireDocumentOwedWindows(t, tx, artifact, false, "the window arm's second write")
}

// A document whose version holds no block keeps no marker. An issue created with no spec carries a
// spec.md whose markdown is empty, and a version can empty a document that had blocks; either way
// the index holds no row of document_blocks for it. A listing that semi-joins document_blocks drops
// such a document while the version write goes on marking it, and WriteDocumentWindows, the only
// statement that clears the marker, runs only for a document the arm lists: the row would stay
// marked for ever, an entry in the partial index every later pass pays for and no pass can remove.
// Both halves are read here as behaviour: the arm lists it, and the write of its windows - of which
// it has none - deletes the windows left from the version that did hold blocks and clears the
// marker.
func TestADocumentWhoseVersionHoldsNoBlockIsListedAndWindowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	// Project documents rather than an issue's: an issue holds one primary document, and this
	// test writes two.
	empty, _ := createReferenceArtifact(t, tx, "", "WIND", "empty-md")
	if _, _, _, err := IndexBlocks(ctx, tx, empty, 1, time.Now(), "", nil, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index version 1 of the empty document: %v", err)
	}
	requireDocumentOwedWindows(t, tx, empty, true, "the version write of the empty document")
	requireDocumentListed(t, tx, empty, true, "the version write of the empty document")

	if err := WriteDocumentWindows(ctx, tx, empty, "", nil); err != nil {
		t.Fatalf("window the empty document: %v", err)
	}
	requireDocumentOwedWindows(t, tx, empty, false, "the window arm's write over the empty document")
	requireDocumentListed(t, tx, empty, false, "the window arm's write over the empty document")
	if windows := windowRowsOf(t, tx, DocumentWindowKind, empty); len(windows) != 0 {
		t.Fatalf("the empty document holds the windows %v, want none", windows)
	}

	// A document a version empties holds windows of text it no longer has, and the arm's
	// write over it is what deletes them (writeWindows' `dropped`).
	emptied, _ := createReferenceArtifact(t, tx, "", "WIND", "emptied-md")
	markdown, blocks := documentOf([]part{{"b1", "paragraph", "The paragraph version 2 removes."}})
	indexVersionAndWindow(t, tx, emptied, 1, markdown, blocks, "version 1")
	if windows := windowRowsOf(t, tx, DocumentWindowKind, emptied); len(windows) == 0 {
		t.Fatalf("version 1 of the emptied document left it unwindowed")
	}
	if _, _, _, err := IndexBlocks(ctx, tx, emptied, 2, time.Now(), "", nil, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index version 2 of the emptied document: %v", err)
	}
	requireDocumentOwedWindows(t, tx, emptied, true, "the version write that emptied the document")
	requireDocumentListed(t, tx, emptied, true, "the version write that emptied the document")

	if err := WriteDocumentWindows(ctx, tx, emptied, "", nil); err != nil {
		t.Fatalf("window the emptied document: %v", err)
	}
	requireDocumentOwedWindows(t, tx, emptied, false, "the window arm's write over the emptied document")
	requireDocumentListed(t, tx, emptied, false, "the window arm's write over the emptied document")
	if windows := windowRowsOf(t, tx, DocumentWindowKind, emptied); len(windows) != 0 {
		t.Fatalf("the emptied document holds the windows %v of text version 2 removed, want none", windows)
	}
}

// requireDocumentListed fails unless DocumentsOwedWindows lists the document exactly when
// listed says.
func requireDocumentListed(t *testing.T, tx pgx.Tx, artifactID string, listed bool, after string) {
	t.Helper()
	owed, err := DocumentsOwedWindows(context.Background(), tx, "", 100)
	if err != nil {
		t.Fatalf("list the documents owed windows: %v", err)
	}
	if got := slices.Contains(owed, artifactID); got != listed {
		t.Fatalf("after %s, the documents owed windows %v list %s = %v, want %v",
			after, owed, artifactID, got, listed)
	}
}

// requireDocumentOwedWindows fails unless the document's marker stands as owed says.
func requireDocumentOwedWindows(t *testing.T, tx pgx.Tx, artifactID string, owed bool, after string) {
	t.Helper()
	var marked bool
	if err := tx.QueryRow(context.Background(),
		`select windows_owed_at is not null from document_block_versions where artifact_id = $1::uuid`, artifactID,
	).Scan(&marked); err != nil {
		t.Fatalf("read the window marker of %s: %v", artifactID, err)
	}
	if marked != owed {
		t.Fatalf("after %s, document %s is owed windows = %v, want %v", after, artifactID, marked, owed)
	}
}

// The documents owed their windows, held to the partial index on windows_owed_at, over the
// states and documentWindowFillers more documents whose windows stand. The listing probes each
// marked row's retirement as it probes its blocks: through artifact_retirements_pkey's key on
// artifact_id, as documentRetired probes it, and at most once for each marked row
// (requireRetirementProbedPerMarkedRow). Its control is the listing with that probe compared as
// text, which no index of artifact_retirements keys, and the check must fail it.
func TestDocumentsOwedWindowsReadsThePartialIndex(t *testing.T) {
	t.Parallel()
	fixture := newOwedDocumentFixture(t, documentWindowStates)
	fixture.writeFillers(t, documentWindowStates[0])
	// The plan this fixture is read for is the one the planner makes over row counts it knows,
	// and a table just written has none: the relations the listing and its control read are
	// analyzed, the version rows, the blocks and the retirements, the stamps and the window rows.
	analyzeRelations(t, fixture.database, append([]string{"document_block_versions", "document_blocks", "artifact_retirements"}, windowStateRelations...)...)
	ctx := context.Background()
	connection, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	keys := explaintest.NewIndexKeys(fixture.database.Pool)

	requireOwedWindowsReadsThePartialIndex(t, connection, keys, owedWindowsRead{
		subject:      "the documents owed windows",
		statement:    documentsOwedWindowsQuery,
		control:      documentsOwedWindowsFromState,
		driving:      "document_block_versions",
		blocks:       "document_blocks",
		owedIndex:    "document_block_versions_windows_owed",
		otherIndexes: []string{"document_block_versions_pkey"},
	})

	plan := analyzedPlan(t, connection, documentsOwedWindowsQuery, uuidAfter(""), blockIndexWindowBatch)
	requireRetirementProbedPerMarkedRow(t, "the documents owed windows", plan)
	const probe = `r.artifact_id = v.artifact_id`
	if !strings.Contains(documentsOwedWindowsQuery, probe) {
		t.Fatalf("the documents owed windows hold no probe of a retirement as %q, so the control cannot replace it:\n%s", probe, documentsOwedWindowsQuery)
	}
	control := analyzedPlan(t, connection, strings.Replace(documentsOwedWindowsQuery, probe, `r.artifact_id::text = v.artifact_id::text`, 1),
		uuidAfter(""), blockIndexWindowBatch)
	explaintest.RequireControlFails(t, "the documents owed windows whose probe of a retirement reads by no key", "the control",
		"a probe of artifact_retirements_pkey for each marked row from a read of artifact_retirements with no index condition", control,
		func(tb testing.TB) { requireRetirementProbedPerMarkedRow(tb, "the control", control) })
}

// requireRetirementProbedPerMarkedRow fails the test for each read of plan, subject's listing of
// the documents owed windows, of artifact_retirements that is not a probe of its primary key on
// artifact_id (requireRetirementsReadThroughKey), and for a probe that runs more times than the
// listing's read of document_block_versions answered marked rows.
func requireRetirementProbedPerMarkedRow(t testing.TB, subject string, plan json.RawMessage) {
	t.Helper()
	requireRetirementsReadThroughKey(t, subject, plan)
	scans := explaintest.Scans(t, plan)
	marked := 0.0
	for _, scan := range scans {
		if scan.Relation == "document_block_versions" {
			marked += scan.Loops * scan.Rows
		}
	}
	for _, scan := range scans {
		if scan.Relation == "artifact_retirements" && scan.Loops > marked {
			t.Errorf("%s probe artifact_retirements %.0f times for %.0f marked rows of document_block_versions, want at most one probe per marked row:\n%s",
				subject, scan.Loops, marked, plan)
		}
	}
}

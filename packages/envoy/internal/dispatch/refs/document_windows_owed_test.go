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

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	name:       "indexed at a version holding no block, and marked",
	block:      false,
	version:    new(1),
	marker:     true,
	owed:       true,
	markerOnly: true,
}, {
	name:       "retired, holding no block and no indexed version, and marked",
	block:      false,
	version:    nil,
	marker:     true,
	retired:    true,
	owed:       true,
	markerOnly: true,
}}

func documentWindowStatesTheShapeBeforeAnswers() []documentWindowState {
	var states []documentWindowState
	for _, state := range documentWindowStates {
		if !state.markerOnly {
			states = append(states, state)
		}
	}
	return states
}

const documentWindowFillers = 40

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

func writeWindowDocuments(t *testing.T, tx pgx.Tx, slugs []string, state documentWindowState) []string {
	t.Helper()
	ctx := context.Background()
	what := strings.Join(slugs, ", ")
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

func (f owedDocumentFixture) describe(listed []string) string {
	var lines []string
	for _, document := range f.documents {
		lines = append(lines, fmt.Sprintf("  %s: %s, owed %v, listed %v",
			document.id, document.state.name, document.state.owed, slices.Contains(listed, document.id)))
	}
	return strings.Join(lines, "\n")
}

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

func TestAVersionWriteOwesADocumentItsWindowsAndWritingThemClearsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	artifact, _ := createReferenceArtifact(t, tx, "WIND-1", "WIND", "marked-md")
	markdown, blocks := documentOf([]part{
		{"b1", "heading", "# Marked"},
		{"b2", "paragraph", "The first paragraph."},
	})
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, artifact, 1, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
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
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, artifact, 2, time.Now(), markdown, blocks, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
		t.Fatalf("index version 2: %v", err)
	}
	requireDocumentOwedWindows(t, tx, artifact, true, "the second version write")
	if err := WriteDocumentWindows(ctx, tx, artifact, markdown, blocks); err != nil {
		t.Fatalf("window the second version: %v", err)
	}
	requireDocumentOwedWindows(t, tx, artifact, false, "the window arm's second write")
}

func TestADocumentWhoseVersionHoldsNoBlockIsListedAndWindowed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := windowFixture(t)
	empty, _ := createReferenceArtifact(t, tx, "", "WIND", "empty-md")
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, empty, 1, time.Now(), "", nil, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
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

	emptied, _ := createReferenceArtifact(t, tx, "", "WIND", "emptied-md")
	markdown, blocks := documentOf([]part{{"b1", "paragraph", "The paragraph version 2 removes."}})
	indexVersionAndWindow(t, tx, emptied, 1, markdown, blocks, "version 1")
	if windows := windowRowsOf(t, tx, DocumentWindowKind, emptied); len(windows) == 0 {
		t.Fatalf("version 1 of the emptied document left it unwindowed")
	}
	if _, _, _, err := IndexBlocks(ctx, tx, versions.HeadForm, emptied, 2, time.Now(), "", nil, nil, nil, text.Origins{}, TypedFacts{}); err != nil {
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

func TestDocumentsOwedWindowsReadsThePartialIndex(t *testing.T) {
	t.Parallel()
	fixture := newOwedDocumentFixture(t, documentWindowStates)
	fixture.writeFillers(t, documentWindowStates[0])
	analyzeRelations(t, fixture.database, append([]string{"document_block_versions", "document_blocks", "artifact_retirements"}, windowStateRelations...)...)
	ctx := context.Background()
	connection, err := fixture.database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	keys := explaintest.NewIndexKeys(fixture.database.Pool)

	plan := requireOwedWindowsReadsThePartialIndex(t, connection, keys, owedWindowsRead{
		subject:      "the documents owed windows",
		statement:    documentsOwedWindowsQuery,
		control:      documentsOwedWindowsFromState,
		driving:      "document_block_versions",
		probed:       []string{"document_blocks", "artifact_retirements"},
		owedIndex:    "document_block_versions_windows_owed",
		otherIndexes: []string{"document_block_versions_pkey"},
	})
	requireRetirementsReadThroughKey(t, "the documents owed windows", plan)
	const probe = `r.artifact_id = v.artifact_id`
	if !strings.Contains(documentsOwedWindowsQuery, probe) {
		t.Fatalf("the documents owed windows hold no probe of a retirement as %q, so the control cannot replace it:\n%s", probe, documentsOwedWindowsQuery)
	}
	control := analyzedPlan(t, connection, strings.Replace(documentsOwedWindowsQuery, probe, `r.artifact_id::text = v.artifact_id::text`, 1),
		uuidAfter(""), blockIndexWindowBatch)
	explaintest.RequireControlFails(t, "the documents owed windows whose probe of a retirement reads by no key", "the control",
		"a probe of artifact_retirements_pkey for each marked row from a read of artifact_retirements with no index condition", control,
		func(tb testing.TB) { requireRetirementsReadThroughKey(tb, "the control", control) })
}

func TestAWindowWriteReadsItsOwnersRowsByIndex(t *testing.T) {
	t.Parallel()
	const sections, others, windowsEach = 300, 60, 50
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	documentText := func(edited bool) (string, []pmdoc.BlockOffset) {
		parts := make([]part, 0, 2*sections)
		for section := range sections {
			id, body := fmt.Sprintf("s%03d", section), fmt.Sprintf("The text of section %d.", section)
			if edited && section%2 == 1 {
				body = fmt.Sprintf("The edited text of section %d.", section)
			}
			parts = append(parts, part{id, "heading", "## " + id}, part{id + "-text", "paragraph", body})
		}
		return documentOf(parts)
	}
	var artifact string
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		createReferenceProject(t, tx, "WIND")
		artifact, _ = createReferenceArtifact(t, tx, "", "WIND", "sections-md")
		markdown, blocks := documentText(false)
		indexVersionAndWindow(t, tx, artifact, 1, markdown, blocks, "version 1")
		if _, err := tx.Exec(ctx, `
			insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
			select $1, owner.id || '#s' || n, 'window text', 'hash', 'WIND'
			from (select gen_random_uuid()::text as id from generate_series(1, $2::int)) owner, generate_series(1, $3::int) n
		`, DocumentWindowKind, others, windowsEach); err != nil {
			return fmt.Errorf("write other owners' windows: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("write the windows: %v", err)
	}
	analyzeRelations(t, database, "embeddings", "embedding_window_states", "document_block_versions")

	markdown, blocks := documentText(true)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write whose statement is read: %v", err)
	}
	defer tx.Rollback(ctx)
	recorded := &explaintest.RecordedTx{Tx: tx}
	if err := WriteDocumentWindows(ctx, recorded, artifact, markdown, blocks); err != nil {
		t.Fatalf("write the windows of the edited text: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the write back: %v", err)
	}
	plan := json.RawMessage(explaintest.ExplainAfter(t, ctx, database.Pool,
		[]explaintest.Statement{{SQL: "set local enable_seqscan = off"}}, recorded.Holding(t, "embedding_window_states"), "force_generic_plan", "json"))
	explaintest.NewIndexKeys(database.Pool).RequireIndexKeyed(t, plan, "embeddings_window_owner", "the window write", explaintest.CondRequired)
	if unkeyed := explaintest.ScansWithoutIndexCondOf(t, plan, "embeddings"); len(unkeyed) != 0 {
		t.Errorf("the window write reads embeddings by no key: %v\n%s", unkeyed, plan)
	}
	nodes := explaintest.Nodes(t, plan)
	for _, node := range nodes {
		if strings.Contains(node.Filter, "<> ALL") {
			t.Errorf("the window write compares each row of %s with every wanted window, by the filter %q", node, node.Filter)
		}
	}
	if handled, bound := explaintest.RowsHandled(nodes), float64(50*sections); handled > bound {
		t.Errorf("the plan of the window write for %d windows handles %.0f rows, want at most %.0f, a count that grows with the windows and not with their square:\n%s",
			sections, handled, bound, plan)
	}
}

func TestTheDeleteOfDroppedQueuedWindowsDoesNotGrowWithTheirSquare(t *testing.T) {
	t.Parallel()
	const windows = 20000
	ctx := testwait.Context(t)
	database := storetest.Open(t)
	owner := uuidAfter("")
	kept := make([]string, windows-1)
	for index := range kept {
		kept[index] = fmt.Sprintf("%s#w%05d", owner, index)
	}
	dropped := owner + "#dropped"
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the delete: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into embedding_queue (kind, id, text_snapshot, content_hash)
		select $1, id, 'window text', 'hash' from unnest($2::text[] || $3::text) as window_ids (id)
	`, DocumentWindowKind, kept, dropped); err != nil {
		t.Fatalf("queue the windows: %v", err)
	}
	// Postgres takes the generic plan of a function's statement after five runs on a connection.
	if _, err := tx.Exec(ctx, `select set_config('plan_cache_mode', 'force_generic_plan', true), set_config('statement_timeout', '3s', true)`); err != nil {
		t.Fatal(err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		queueDroppedQueuedWindows(b, DocumentWindowKind, owner, kept)
		return nil
	}); err != nil {
		t.Fatalf("delete one of %d queued windows: %v", windows, err)
	}
	var left int
	var held bool
	if err := tx.QueryRow(ctx, `select count(*), coalesce(bool_or(id = $1), false) from embedding_queue`, dropped).Scan(&left, &held); err != nil {
		t.Fatal(err)
	}
	if left != len(kept) || held {
		t.Errorf("the queue holds %d windows after the delete and the dropped one %t, want the %d kept ones", left, held, len(kept))
	}
}

func requireRetirementsReadThroughKey(t testing.TB, subject string, plan json.RawMessage) {
	t.Helper()
	read := false
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Type == "Bitmap Heap Scan" || node.Relation != "artifact_retirements" && node.Index != "artifact_retirements_pkey" {
			continue
		}
		read = true
		if node.Index != "artifact_retirements_pkey" || !strings.Contains(node.IndexCond, "artifact_id") {
			t.Errorf("%s reads artifact_retirements by %s (index condition %q), not a probe of artifact_retirements_pkey's key on artifact_id:\n%s",
				subject, node, node.IndexCond, explaintest.Outline(t, plan))
		}
	}
	if !read {
		t.Errorf("%s reads no artifact_retirements, so the check proves nothing:\n%s", subject, explaintest.Outline(t, plan))
	}
}

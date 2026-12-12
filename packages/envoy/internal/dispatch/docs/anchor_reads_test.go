package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// anchorRead is one statement this package runs to find a document's anchored asks or comments:
// the function that owns it, its text, its anchor targets, and whether its rows come back in an
// order the statement itself fixes. Both tests below walk this list, holding every read to its
// keyed RLS reads, owner lookup indexes and main's rows.
type anchorRead struct {
	name    string
	query   string
	oracle  string
	targets []anchorTarget
	ordered bool
}

// mainOpenAnchoredAsksQuery and the five oracles below it are the statements main runs, copied
// from main as literals rather than built from this package's own helpers: built from the
// helpers, an edit to a helper would move the oracle and the read together and the comparison
// would pass whatever either said. Each is the read before this change added the uuid
// comparison that its table's anchor index carries. The last two keep main's `for share` and
// their own names: this change dropped that lock from them, the caller holding the document
// owner's lock instead (checkTableAnchorRows), and a row lock changes no row a read returns,
// so each of them still returns exactly main's rows.
const (
	mainOpenAnchoredAsksQuery = `
		select id::text, anchor, 'dispatchAsk'
		from asks
		where anchor is not null and anchor->>'artifact_id' = $1 and state = 'open'
		order by created_at, id
	`
	mainOpenAnchoredCommentsQuery = `
		select id::text, anchor, case when suggestion is null then 'proofComment' else 'proofSuggestion' end
		from comments
		where anchor is not null and anchor->>'artifact_id' = $1 and not resolved
		order by created_at, id
	`
	mainTableAnchorRecordsQuery = `
		select anchor->>'mark_id' from asks
		where anchor->>'artifact_id' = $1 and anchor->>'mark_id' = any($2::text[])
		union
		select anchor->>'mark_id' from comments
		where anchor->>'artifact_id' = $1 and anchor->>'mark_id' = any($2::text[])
	`
	mainActiveTableAnchorsQuery = `
		select 'ask', id::text, anchor->>'mark_id'
		from asks
		where anchor->>'artifact_id' = $1 and state = 'open' and anchor->>'mark_id' = any($2::text[])
		union all
		select 'comment', id::text, anchor->>'mark_id'
		from comments
		where anchor->>'artifact_id' = $1 and not resolved and anchor->>'mark_id' = any($2::text[])
		order by 1, 2
	`
	mainLockTableAskAnchorsQuery = `
		select id::text, anchor->>'mark_id', state
		from asks
		where anchor->>'artifact_id' = $1 and anchor->>'mark_id' = any($2::text[])
		for share
	`
	mainLockTableCommentAnchorsQuery = `
		select id::text, anchor->>'mark_id', resolved
		from comments
		where anchor->>'artifact_id' = $1 and anchor->>'mark_id' = any($2::text[])
		for share
	`
)

// anchorReads is every read of this package that finds a document's rows by its anchor, with the
// statement main ran for each. recordedMarksQuery is left out: it already compared the uuid
// expression before this change, and TestRecordedMarkRefsReadsThroughTheAnchorIndexes holds it
// to its indexes.
func anchorReads() []anchorRead {
	return []anchorRead{
		{
			name:    "openAnchoredMarks asks",
			query:   OpenAnchoredAsksStatement,
			oracle:  mainOpenAnchoredAsksQuery,
			targets: []anchorTarget{asksAnchorTarget},
			ordered: true,
		},
		{
			name:    "openAnchoredMarks comments",
			query:   OpenAnchoredCommentsStatement,
			oracle:  mainOpenAnchoredCommentsQuery,
			targets: []anchorTarget{commentsAnchorTarget},
			ordered: true,
		},
		{
			name:    "rejectUnindexedTableMarks",
			query:   TableAnchorRecordsStatement,
			oracle:  mainTableAnchorRecordsQuery,
			targets: anchorTargets,
		},
		{
			name:    "rejectLiveTableAnchors",
			query:   ActiveTableAnchorsStatement,
			oracle:  mainActiveTableAnchorsQuery,
			targets: anchorTargets,
			ordered: true,
		},
		{
			name:    "checkTableAnchorRows asks",
			query:   TableAskAnchorsStatement,
			oracle:  mainLockTableAskAnchorsQuery,
			targets: []anchorTarget{asksAnchorTarget},
		},
		{
			name:    "checkTableAnchorRows comments",
			query:   TableCommentAnchorsStatement,
			oracle:  mainLockTableCommentAnchorsQuery,
			targets: []anchorTarget{commentsAnchorTarget},
		},
	}
}

// anchorReadParameters are the parameters every read above takes: the document, and, for the
// four that name marks, the mark ids. A read that takes one is prepared and executed with the
// first alone.
var anchorReadParameters = []string{"text", "text[]"}

// Every generic plan calls its owner lookup and re-reads the original table by primary key
// under dispatch_app. The lookup's body is independently planned as owner, also generically,
// and must search the exact expression index under an Index Cond.
func TestAnchorReadsSearchTheirTablesAnchorIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedAnchorReadPlanRows(t, database)
	for number, read := range anchorReads() {
		t.Run(read.name, func(t *testing.T) {
			requireAnchorReadIndexes(t, database, fmt.Sprintf("anchor_read_%d", number), read.query, read.targets)
		})
	}
}

// seedAnchorReadPlanRows gives the plan assertions production-sized, analyzed tables.
// On empty tables, reading a whole partial index can look as cheap as a primary-key
// probe. All asks stay open so asks_open is populated too; each anchor names a
// document other than the one the generic plans bind.
func seedAnchorReadPlanRows(t *testing.T, database *store.Store) {
	t.Helper()
	const rows = 2000
	ctx := context.Background()
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('PLAN', 'Anchor read plans', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
			values ('PLAN-1', 'PLAN', 1, 'Anchor read plans', '{"kind":"user","id":"alice"}', 'U')`,
		fmt.Sprintf(`insert into asks (issue_key, author, question, anchor, state)
			select 'PLAN-1', '{"kind":"user","id":"alice"}', 'Question ' || n,
				jsonb_build_object(
					'artifact_id', '00000000-0000-4000-b000-' || lpad(n::text, 12, '0'),
					'mark_id', 'mark-ask-' || n, 'version', 1, 'quote', 'First'),
				'open'
			from generate_series(1, %d) n`, rows),
		fmt.Sprintf(`insert into comments (issue_key, author, body, anchor, resolved)
			select 'PLAN-1', '{"kind":"user","id":"alice"}', 'Remark ' || n,
				jsonb_build_object(
					'artifact_id', '00000000-0000-4000-b000-' || lpad(n::text, 12, '0'),
					'mark_id', 'mark-comment-' || n, 'version', 1, 'quote', 'First'),
				false
			from generate_series(1, %d) n`, rows),
		`analyze projects, issues, asks, comments`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed anchor read plans: %v", err)
		}
	}
}

func requireAnchorReadIndexes(t *testing.T, database *store.Store, name, statement string, targets []anchorTarget) {
	t.Helper()
	ctx := context.Background()
	tx, err := storetest.Request(t, database).Pool.Begin(store.WithViewer(ctx, model.Viewer{Open: true}))
	if err != nil {
		t.Fatalf("begin the anchor plans' request transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	parameters, literals := anchorReadArguments(statement)
	settings := []string{"set local enable_seqscan = off", "set local enable_hashjoin = off", "set local enable_mergejoin = off"}
	plan := explaintest.GenericPlan(t, ctx, tx, name, statement, parameters, literals, settings...)
	requireAnchorPlanIndexes(t, plan, targets, false)
	for _, target := range targets {
		if !strings.Contains(string(plan), `"Function Name": "`+target.lookup+`"`) {
			t.Errorf("%s calls no %s:\n%s", name, target.lookup, plan)
		}
	}
	if _, err := tx.Exec(ctx, "set local role none"); err != nil {
		t.Fatalf("take the lookup owner's role: %v", err)
	}
	for _, target := range targets {
		var body string
		if err := tx.QueryRow(ctx, `select prosrc from pg_proc where pronamespace = 'public'::regnamespace and proname = $1`, target.lookup).Scan(&body); err != nil {
			t.Fatalf("read %s's body: %v", target.lookup, err)
		}
		lookup := explaintest.GenericPlan(t, ctx, tx, name+"_"+target.table, body, []string{"uuid"}, literals[:1], settings...)
		requireAnchorPlanIndexes(t, lookup, []anchorTarget{target}, true)
	}
}

// anchorLookupIndexes is the expression index each target's owner lookup searches, by its table.
var anchorLookupIndexes = map[string]string{"asks": "asks_anchor_artifact_id", "comments": "comments_anchor_artifact"}

func requireAnchorPlanIndexes(t testing.TB, plan []byte, targets []anchorTarget, owner bool) {
	t.Helper()
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("anchor read has unkeyed scans %s:\n%s", strings.Join(unkeyed, ", "), plan)
	}
	for _, target := range targets {
		index := target.table + "_pkey"
		if owner {
			index = anchorLookupIndexes[target.table]
		}
		searched := false
		for _, scan := range explaintest.IndexScans(t, plan) {
			if scan.Index == index && scan.Cond != "" {
				searched = true
			}
		}
		if !searched {
			t.Errorf("anchor read searches no %s under an Index Cond:\n%s", index, plan)
		}
	}
}

// anchorReadArguments are the parameter types a read is prepared with and the literals it is
// executed with: the document alone, or the document and a list of mark ids for a read that
// names marks. A read's own text says which it is, so no case of the list above declares it
// twice.
func anchorReadArguments(statement string) (parameters, literals []string) {
	document := "'00000000-0000-4000-8000-00000000000a'"
	if !strings.Contains(statement, "$2") {
		return anchorReadParameters[:1], []string{document}
	}
	return anchorReadParameters, []string{document, "'{a-mark,another-mark}'"}
}

// anchorFixture is one document with every anchored row shape the reads must tell apart, and
// the mark ids and document they are read by.
type anchorFixture struct {
	database *store.Store
	document string
	markIDs  []string
}

// newAnchorFixture writes the rows as SQL rather than through this package's writers: the reads
// under test are a reading of the stored anchor, and rows written through a writer would say
// what that writer stores today. Three of them are what makes the comparison able to fail. Two
// asks and one comment carry an anchor that names the document in a spelling the server never
// writes - an upper-case uuid, and, on asks alone, a value that is no uuid at all - under a
// mark id the reads ask for, so a uuid comparison added without the text comparison beside it
// would return them and a correct one leaves them out. (A comment whose artifact_id is no uuid
// cannot be stored at all: comments_anchor_artifact casts every row, which is why migration
// 0148 guards the cast on asks.) Both uncastable rows also name an ask block on another
// document, the shape asks_anchor_artifact's coalesce (0032) never cast.
func newAnchorFixture(t *testing.T) anchorFixture {
	t.Helper()
	database := storetest.Open(t)
	document := createDocument(t, database, "# First")
	other := createIssueDocument(t, database, 2, "# Second")
	fixture := anchorFixture{
		database: database,
		document: document,
		markIDs:  []string{"mark-ask", "mark-comment", "mark-unanchored"},
	}
	anchor := func(artifactID, markID string) string {
		return fmt.Sprintf(`{"artifact_id":%q,"mark_id":%q,"version":1,"quote":"First"}`, artifactID, markID)
	}
	ctx := context.Background()
	for _, row := range []struct {
		what      string
		statement string
		args      []any
	}{
		{"the open anchored ask", `
			insert into asks (id, issue_key, author, question, anchor, state)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Open ask', $2::jsonb, 'open')
		`, []any{"00000000-0000-4000-8000-0000000000a1", anchor(document, "mark-ask")}},
		{"the answered anchored ask", `
			insert into asks (id, issue_key, author, question, anchor, state, answer)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Answered ask', $2::jsonb, 'answered',
				'{"text":"Yes."}')
		`, []any{"00000000-0000-4000-8000-0000000000a2", anchor(document, "mark-comment")}},
		{"the ask anchored on another document", `
			insert into asks (id, issue_key, author, question, anchor, state)
			values ($1, 'DOC-2', '{"kind":"user","id":"alice"}', 'Other document ask', $2::jsonb, 'open')
		`, []any{"00000000-0000-4000-8000-0000000000a3", anchor(other, "mark-ask")}},
		{"the ask whose anchor spells the document in upper case", `
			insert into asks (id, issue_key, author, question, anchor, state, block_artifact_id)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Upper-case ask', $2::jsonb, 'open', $3)
		`, []any{"00000000-0000-4000-8000-0000000000a4", anchor(strings.ToUpper(document), "mark-ask"), other}},
		{"the ask whose anchor names no document id", `
			insert into asks (id, issue_key, author, question, anchor, state, block_artifact_id)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Uncastable ask', $2::jsonb, 'open', $3)
		`, []any{"00000000-0000-4000-8000-0000000000a5", anchor("not-a-uuid", "mark-comment"), other}},
		{"the unresolved anchored comment", `
			insert into comments (id, issue_key, author, body, anchor, resolved)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Open comment', $2::jsonb, false)
		`, []any{"00000000-0000-4000-8000-0000000000c1", anchor(document, "mark-comment")}},
		{"the resolved anchored comment", `
			insert into comments (id, issue_key, author, body, anchor, resolved)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Resolved comment', $2::jsonb, true)
		`, []any{"00000000-0000-4000-8000-0000000000c2", anchor(document, "mark-ask")}},
		{"the comment whose anchor spells the document in upper case", `
			insert into comments (id, issue_key, author, body, anchor, resolved)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Upper-case comment', $2::jsonb, false)
		`, []any{"00000000-0000-4000-8000-0000000000c3", anchor(strings.ToUpper(document), "mark-comment")}},
		{"the comment with no anchor", `
			insert into comments (id, issue_key, author, body)
			values ($1, 'DOC-1', '{"kind":"user","id":"alice"}', 'Unanchored comment')
		`, []any{"00000000-0000-4000-8000-0000000000c4"}},
	} {
		if _, err := database.Pool.Exec(ctx, row.statement, row.args...); err != nil {
			t.Fatalf("insert %s: %v", row.what, err)
		}
	}
	return fixture
}

// Every anchor read returns exactly the rows main's own statement returns over the same rows,
// the upper-case and uncastable anchors of newAnchorFixture among them.
func TestAnchorReadsReturnTheRowsMainsStatementsDo(t *testing.T) {
	t.Parallel()
	fixture := newAnchorFixture(t)
	ctx := context.Background()
	for _, read := range anchorReads() {
		t.Run(read.name, func(t *testing.T) {
			got := anchorReadRows(t, ctx, fixture, read.query, read.ordered)
			want := anchorReadRows(t, ctx, fixture, read.oracle, read.ordered)
			if !slices.Equal(got, want) {
				t.Fatalf("%s returned\n%v\nwant main's rows\n%v", read.name, got, want)
			}
			if len(want) == 0 {
				t.Fatalf("%s and main's statement both returned nothing, so the comparison decides nothing", read.name)
			}
		})
	}
}

// anchorReadRows runs statement over the fixture and returns one string per row. Rows of a
// statement whose own order the plan does not fix are sorted, so two plans over the same rows
// are compared by the rows alone.
func anchorReadRows(t *testing.T, ctx context.Context, fixture anchorFixture, statement string, ordered bool) []string {
	t.Helper()
	arguments := []any{fixture.document}
	if strings.Contains(statement, "$2") {
		arguments = append(arguments, fixture.markIDs)
	}
	rows, err := fixture.database.Pool.Query(ctx, statement, arguments...)
	if err != nil {
		t.Fatalf("run %q: %v", statement, err)
	}
	defer rows.Close()
	read := []string{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("read a row of %q: %v", statement, err)
		}
		read = append(read, fmt.Sprint(values...))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %q: %v", statement, err)
	}
	if !ordered {
		slices.Sort(read)
	}
	return read
}

// The fixture holds an anchor that names the document in a spelling the server never writes.
// Both statements of every pair above leave such a row out, so it is what tells a correct added
// uuid comparison - one joined by `and` to the text comparison - from one written on its own,
// which would return it: take these rows out of the fixture and the comparison above passes
// either way.
func TestTheAnchorFixtureHoldsAnAnchorOutsideTheCanonicalForm(t *testing.T) {
	t.Parallel()
	fixture := newAnchorFixture(t)
	var outside int
	if err := fixture.database.Pool.QueryRow(context.Background(), `
		select count(*) from (
			select anchor->>'artifact_id' as artifact_id from asks
			union all
			select anchor->>'artifact_id' from comments
		) anchored
		where artifact_id is not null and artifact_id <> $1 and upper(artifact_id) = upper($1)
	`, fixture.document).Scan(&outside); err != nil {
		t.Fatalf("count the anchors naming the document outside the canonical form: %v", err)
	}
	if outside < 2 {
		t.Fatalf("anchors naming the document outside the canonical form = %d, want the two upper-case ones", outside)
	}
	var uncastable int
	if err := fixture.database.Pool.QueryRow(context.Background(), `
		select count(*) from asks where `+store.CanonicalUUID(`anchor->>'artifact_id'`)+` is null and anchor is not null
	`).Scan(&uncastable); err != nil {
		t.Fatalf("count the anchors naming no document id: %v", err)
	}
	if uncastable < 1 {
		t.Fatalf("asks whose anchor names no document id = %d, want the uncastable one", uncastable)
	}
}

// Owner lookups can return an id owned by a hidden issue even when its anchor names a visible
// document. Every shared reader must still return only the rows its caller can read.
func TestAnchorReadsKeepTheCallersVisibility(t *testing.T) {
	t.Parallel()
	fixture := newAnchorFixture(t)
	fixture.markIDs = append(fixture.markIDs, "hidden-mark")
	ctx := context.Background()
	want := map[string][]string{}
	for _, read := range anchorReads() {
		want[read.name] = anchorReadRows(t, ctx, fixture, read.oracle, read.ordered)
	}
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility) values ('HIDDEN', 'Hidden', 'alice', 'private')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('HIDDEN-1', 'HIDDEN', 1, 'Hidden', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into asks (issue_key, author, question, anchor)
		 values ('HIDDEN-1', '{"kind":"user","id":"alice"}', 'Hidden ask',
		         jsonb_build_object('artifact_id', '` + fixture.document + `', 'mark_id', 'hidden-mark', 'version', 1, 'quote', 'First'))`,
		`insert into comments (issue_key, author, body, anchor)
		 values ('HIDDEN-1', '{"kind":"user","id":"alice"}', 'Hidden comment',
		         jsonb_build_object('artifact_id', '` + fixture.document + `', 'mark_id', 'hidden-mark', 'version', 1, 'quote', 'First'))`,
	} {
		if _, err := fixture.database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("write the hidden anchor fixture: %v", err)
		}
	}
	fixture.database = storetest.Request(t, fixture.database)
	ctx = store.WithViewer(ctx, model.Viewer{Sees: []string{"DOC"}, AnyPrivate: true})
	for _, read := range anchorReads() {
		t.Run(read.name, func(t *testing.T) {
			got := anchorReadRows(t, ctx, fixture, read.query, read.ordered)
			if !slices.Equal(got, want[read.name]) {
				t.Errorf("request read = %v, want the visible rows %v", got, want[read.name])
			}
		})
	}
}

package docs

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type anchorRead struct {
	name    string
	query   string
	oracle  string
	indexes []string
	ordered bool
}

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

func anchorReads() []anchorRead {
	return []anchorRead{
		{
			name:    "openAnchoredMarks asks",
			query:   openAnchoredMarksQuery(asksAnchorTarget),
			oracle:  mainOpenAnchoredAsksQuery,
			indexes: []string{asksAnchorTarget.index},
			ordered: true,
		},
		{
			name:    "openAnchoredMarks comments",
			query:   openAnchoredMarksQuery(commentsAnchorTarget),
			oracle:  mainOpenAnchoredCommentsQuery,
			indexes: []string{commentsAnchorTarget.index},
			ordered: true,
		},
		{
			name:    "rejectUnindexedTableMarks",
			query:   tableAnchorRecordsQuery,
			oracle:  mainTableAnchorRecordsQuery,
			indexes: []string{asksAnchorTarget.index, commentsAnchorTarget.index},
		},
		{
			name:    "rejectLiveTableAnchors",
			query:   activeTableAnchorsQuery,
			oracle:  mainActiveTableAnchorsQuery,
			indexes: []string{asksAnchorTarget.index, commentsAnchorTarget.index},
			ordered: true,
		},
		{
			name:    "checkTableAnchorRows asks",
			query:   tableAskAnchorsQuery,
			oracle:  mainLockTableAskAnchorsQuery,
			indexes: []string{asksAnchorTarget.index},
		},
		{
			name:    "checkTableAnchorRows comments",
			query:   tableCommentAnchorsQuery,
			oracle:  mainLockTableCommentAnchorsQuery,
			indexes: []string{commentsAnchorTarget.index},
		},
	}
}

var anchorReadParameters = []string{"text", "text[]"}

// Every anchor read reaches its table through that table's anchor index, naming the index, and
// no scan of one reads a relation an index condition does not key. Each read sends the document
// as a bind parameter, so its prepared statement can settle on a generic plan, which this test
// forces: with sequential scans off a generic plan still falls back to a Seq Scan when no index
// matches the predicate's expression, or, for asks, to a scan of all of asks_anchor_artifact_id,
// whose partial predicate the read's `anchor is not null` implies. So the test fails exactly
// when a read's uuid comparison stops matching its index's expression, or when the clause that
// makes the partial index eligible is dropped.
func TestAnchorReadsSearchTheirTablesAnchorIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedAnchoredRows(t, database)
	ctx := context.Background()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plans: %v", err)
	}
	defer connection.Release()
	for number, read := range anchorReads() {
		t.Run(read.name, func(t *testing.T) {
			parameters, literals := anchorReadArguments(read.query)
			plan := explaintest.GenericPlan(t, ctx, connection, fmt.Sprintf("anchor_read_%d", number),
				read.query, parameters, literals, "set local enable_seqscan = off")
			if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
				t.Errorf("%s reads %s, which no index condition keys:\n%s",
					read.name, strings.Join(unkeyed, ", "), plan)
			}
			searched := map[string]bool{}
			for _, scan := range explaintest.IndexScans(t, plan) {
				if scan.Cond != "" {
					searched[scan.Index] = true
				}
			}
			for _, index := range read.indexes {
				if !searched[index] {
					t.Errorf("%s searches no %s under an index condition:\n%s", read.name, index, plan)
				}
			}
		})
	}
}

func seedAnchoredRows(t *testing.T, database *store.Store) {
	t.Helper()
	createDocument(t, database, "# Seed")
	anchor := `jsonb_build_object('artifact_id', gen_random_uuid()::text, 'mark_id', 'seed-' || n, 'version', 1, 'quote', 'Seed')`
	for _, statement := range []string{
		`insert into asks (id, issue_key, author, question, anchor, state)
			select gen_random_uuid(), 'DOC-1', '{"kind":"user","id":"alice"}', 'Seeded ask', ` + anchor + `, 'open'
			from generate_series(1, 500) n`,
		`insert into comments (id, issue_key, author, body, anchor, resolved)
			select gen_random_uuid(), 'DOC-1', '{"kind":"user","id":"alice"}', 'Seeded comment', ` + anchor + `, false
			from generate_series(1, 500) n`,
		"analyze asks, comments",
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed the anchored rows: %v", err)
		}
	}
}

func anchorReadArguments(statement string) (parameters, literals []string) {
	document := "'00000000-0000-4000-8000-00000000000a'"
	if !strings.Contains(statement, "$2") {
		return anchorReadParameters[:1], []string{document}
	}
	return anchorReadParameters, []string{document, "'{a-mark,another-mark}'"}
}

type anchorFixture struct {
	database *store.Store
	document string
	markIDs  []string
}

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

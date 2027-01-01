package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type anchorRead struct {
	name    string
	query   string
	oracle  string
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
		select id::text, anchor->>'mark_id', state = 'open'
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
			name:    "anchoredMarks open asks",
			query:   openAnchoredMarksQuery(asksAnchorTarget),
			oracle:  mainOpenAnchoredAsksQuery,
			ordered: true,
		},
		{
			name:    "anchoredMarks open comments",
			query:   openAnchoredMarksQuery(commentsAnchorTarget),
			oracle:  mainOpenAnchoredCommentsQuery,
			ordered: true,
		},
		{
			name:   "rejectUnindexedTableMarks",
			query:  tableAnchorRecordsQuery,
			oracle: mainTableAnchorRecordsQuery,
		},
		{
			name:    "rejectLiveTableAnchors",
			query:   activeTableAnchorsQuery,
			oracle:  mainActiveTableAnchorsQuery,
			ordered: true,
		},
		{
			name:   "checkTableAnchorRows asks",
			query:  tableAskAnchorsQuery,
			oracle: mainLockTableAskAnchorsQuery,
		},
		{
			name:   "checkTableAnchorRows comments",
			query:  tableCommentAnchorsQuery,
			oracle: mainLockTableCommentAnchorsQuery,
		},
	}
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
	facts.LetRowsDiffer(t, database.Pool)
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
// If this test fails because it is brittle, delete it.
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

// The closed read runs on every write of every document, so each table's branch must reach its
// rows through that table's block id index. The test forces the generic plan a prepared statement
// can settle on: with sequential scans off, a generic plan still reads every row of a small table
// when no index matches the read's expression.
func TestTheClearOfClosedAnchorsReadsTheirBlockIDIndexes(t *testing.T) {
	t.Parallel()
	plan := genericAnchorReadPlan(t, "closed_anchor_read", closedAnchoredRowsQuery,
		[]string{"text", "uuid[]", "uuid[]"}, []string{anchorReadDocument, "'{}'", "'{}'"})
	requireEachAnchorTableSearched(t, "the closed read", plan, func(target anchorTarget) string { return target.blockIndex })
}

// A settlement reads the closed rows a clear left with no block id, by the marks its tree still
// holds; each table's branch must reach its rows through that table's index of the anchors that
// name no block and record a clear, whose key the read's uuid comparison matches and whose predicate
// the read's clauses imply, rather than through its anchor index, which holds every row anchored on
// the document.
func TestTheReadOfUnplacedClosedAnchorsSearchesTheirClearedAnchorIndexes(t *testing.T) {
	t.Parallel()
	plan := genericAnchorReadPlan(t, "unplaced_closed_anchor_read", clearedClosedRowsQuery,
		[]string{"text", "text[]"}, []string{anchorReadDocument, "'{a-mark,another-mark}'"})
	requireEachAnchorTableSearched(t, "the read of unplaced closed anchors", plan, func(target anchorTarget) string { return target.clearedIndex })
}

const anchorReadDocument = "'00000000-0000-4000-8000-00000000000a'"

func genericAnchorReadPlan(t *testing.T, name, statement string, parameters, literals []string) json.RawMessage {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection for the plan: %v", err)
	}
	defer connection.Release()
	return explaintest.GenericPlan(t, ctx, connection, name, statement, parameters, literals, "set local enable_seqscan = off")
}

func requireEachAnchorTableSearched(t *testing.T, read string, plan json.RawMessage, index func(anchorTarget) string) {
	t.Helper()
	if unkeyed := explaintest.ScansWithoutIndexCond(t, plan); len(unkeyed) > 0 {
		t.Errorf("%s reads %s, which no index condition keys:\n%s", read, strings.Join(unkeyed, ", "), plan)
	}
	searched := map[string]bool{}
	for _, scan := range explaintest.IndexScans(t, plan) {
		if scan.Cond != "" {
			searched[scan.Index] = true
		}
	}
	for _, target := range anchorTargets {
		if !searched[index(target)] {
			t.Errorf("%s searches no %s under an index condition:\n%s", read, index(target), plan)
		}
	}
}

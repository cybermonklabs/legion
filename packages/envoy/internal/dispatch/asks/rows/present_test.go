package rows

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// A read at a past time finds what the tables held then under their names. A select that Now returns
// reads the present all the same, so binding it to the past leaves its plan as it was.
func TestNowReadsThePresentForEveryColumn(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cut := asof.CutAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	plan := func(statement string) string {
		t.Helper()
		lines, err := database.Pool.Query(t.Context(), `explain (costs off) `+statement)
		if err != nil {
			t.Fatal(err)
		}
		read, err := pgx.CollectRows(lines, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("explain %s: %v", statement, err)
		}
		return strings.Join(read, "\n")
	}
	changed := func(selected string) bool {
		t.Helper()
		statement := `select * from ` + selected + ` a`
		bound, err := asof.Bind(statement, cut)
		if err != nil {
			t.Fatal(err)
		}
		return plan(bound) != plan(statement)
	}
	for column := range definitions {
		if changed(Now(Judged(column))) {
			t.Errorf("Now leaves a table of %s to the past", column)
		}
		if !changed(Judged(column)) {
			t.Errorf("%s reads the present without Now", column)
		}
	}
}

// At a past time the document of a question's block or mark, or of its approval request, is a value in the payload of an
// event, and under a row policy PostgreSQL searches a table by such a value only where it is computed first (documentLookup).
func TestAPastAskFindsItsDocumentsThroughTheirIndex(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, seed := range []string{
		`insert into projects (key, name, default_assignee) values ('PAST', 'PAST', 'alice')`,
		`insert into issues (key, project_key, number, title, rank, created_by, created_at, updated_at)
		 select 'PAST-' || n, 'PAST', n, 'Issue ' || n, lpad(n::text, 4, '0'), '{"kind":"user","id":"alice"}', '2026-11-01Z', '2026-11-01Z'
		 from generate_series(1, 40) n`,
		`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
		 select md5('notes-' || n)::uuid, 'PAST-' || n, 'PAST', 'notes', 'notes.md', 'doc', '{"kind":"user","id":"alice"}', '2026-11-01Z'
		 from generate_series(1, 40) n`,
		`insert into asks (id, issue_key, author, question, options, created_at)
		 select md5('ask-' || n)::uuid, 'PAST-' || n, '{"kind":"user","id":"alice"}', 'Ship it?', '[]', '2026-11-01Z'
		 from generate_series(1, 40) n`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		 select 'PAST-' || n, 1, 'ask.opened', '{"kind":"user","id":"alice"}', jsonb_build_object('id', md5('ask-' || n)::uuid,
			'block_artifact', jsonb_build_object('id', md5('notes-' || n)::uuid), 'anchor', jsonb_build_object('artifact_id', md5('notes-' || n)::uuid),
			'approval', jsonb_build_object('artifact_id', md5('notes-' || n)::uuid)), false, '2026-11-01Z'
		 from generate_series(1, 40) n`,
		`analyze issues, artifacts, asks, events`,
	} {
		if _, err := database.Pool.Exec(t.Context(), seed); err != nil {
			t.Fatalf("seed the questions: %v", err)
		}
	}
	cut := asof.CutAt(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	asCaller, sent := storetest.WithOwnRequestStatements(store.WithViewer(asof.WithCut(t.Context(), cut), store.Viewer{Open: true}))
	request := storetest.Request(t, database).Pool
	keys := explaintest.NewIndexKeys(database.Pool)
	planned, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer planned.Rollback(t.Context())
	if _, err := planned.Exec(t.Context(), `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	for _, document := range []struct {
		of   string
		slug Column
	}{{"block", BlockDocumentSlug}, {"mark", AnchorDocumentSlug}, {"approval request", RequestDocumentSlug}} {
		statement := `select a.slug from ` + Judged(ID, document.slug) + ` a(id, slug) where a.id = md5('ask-7')::uuid`
		var slug *string
		if err := request.QueryRow(asCaller, statement).Scan(&slug); err != nil {
			t.Fatalf("read the document of a past question's %s: %v", document.of, err)
		}
		if slug == nil || *slug != "notes" {
			t.Errorf("the past question's %s has the document %v, want notes", document.of, slug)
		}
		bound, err := asof.Bind(statement, cut)
		if err != nil {
			t.Fatal(err)
		}
		var plan []byte
		if err := planned.QueryRow(t.Context(), `explain (format json) `+bound).Scan(&plan); err != nil {
			t.Fatalf("explain the read of a past question's %s: %v", document.of, err)
		}
		keys.RequireIndexKeyed(t, explaintest.OnePlan(t, plan), "artifacts_pkey", "the document of a past question's "+document.of, explaintest.CondRequired)
	}
	for _, fault := range sent.LostIndexes(t) {
		if provedByTheCatalogue := fault.Function != ""; !provedByTheCatalogue {
			t.Errorf("a caller's read of a past question: %s", fault)
		}
	}
}

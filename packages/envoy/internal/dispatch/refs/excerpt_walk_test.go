package refs

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

const lastDocument = "ffffffff-ffff-ffff-ffff-ffffffffffff"

func TestTheWalkForStaleExcerptsPassesABoundedNumberOfDocumentsInEachStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	createMarkingProject(t, database)
	const walkRows = 10
	behind := []int{1, walkRows, walkRows + 1, 2 * walkRows}
	for _, step := range []struct {
		what, sql string
		args      []any
	}{
		{"the documents", `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
			select ('00000000-0000-4000-8000-' || lpad(to_hex(n), 12, '0'))::uuid, 'CORE-50', 'CORE', 'walked-' || n, 'walked-' || n, 'doc',
			       '{"kind":"user","id":"alice"}'
			from generate_series(1, $1::int) n`, []any{2 * walkRows}},
		{"a version and a stale excerpt of each document that is behind", `
			with behind as (
				select ('00000000-0000-4000-8000-' || lpad(to_hex(n), 12, '0'))::uuid as id from unnest($1::int[]) n
			), versions as (
				insert into artifact_versions (artifact_id, number, markdown, authors)
				select id, number, 'Version ' || number, '[{"kind":"user","id":"alice"}]' from behind cross join generate_series(1, 2) number
			)
			insert into refs (from_kind, from_id, to_kind, to_id, kind, excerpt_version)
			select 'artifact', id::text, 'issue', 'CORE-50', 'mentions', 1 from behind`, []any{behind}},
	} {
		if _, err := database.Pool.Exec(ctx, step.sql, step.args...); err != nil {
			t.Fatalf("seed %s: %v", step.what, err)
		}
	}

	statements := &storetest.StatementRecorder{}
	marked, err := markStaleExcerpts(ctx, storetest.TracedStore(t, database, statements).Pool, walkRows)
	if err != nil || marked != int64(len(behind)) {
		t.Fatalf("marked %d stale excerpts, %v; want %d", marked, err, len(behind))
	}
	lists := 0
	for _, sql := range statements.Statements() {
		if strings.Contains(sql, "cross join lateral (select 1 from refs r") {
			lists++
		}
	}
	if lists != 2 {
		t.Errorf("the walk over %d documents listed them in %d statements, want 2 of %d", 2*walkRows, lists, walkRows)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `select count(*) from refs where excerpt_version is not null`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d stale excerpts are left unmarked, %v; want none", left, err)
	}
}

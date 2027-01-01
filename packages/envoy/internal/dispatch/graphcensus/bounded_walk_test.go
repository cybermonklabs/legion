package graphcensus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func statementsWith(recorder *storetest.StatementRecorder, part string) int {
	return len(slices.DeleteFunc(recorder.Statements(), func(sql string) bool { return !strings.Contains(sql, part) }))
}

func seedWalkedIssues(t *testing.T, database *store.Store, issues int, withoutNode []int) {
	t.Helper()
	for _, step := range []struct {
		what, sql string
		args      []any
	}{
		{"the project", `insert into projects (key, name, default_assignee) values ('WALK', 'Walked', 'alice')`, nil},
		{"the issues' nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			select 'issue', 'WALK-' || n, 'issue', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'WALK'
			from generate_series(10001, 10000 + $1::int) n where n - 10000 <> all($2::int[])`, []any{issues, withoutNode}},
		{"the issues", `
			insert into issues (key, project_key, number, title, created_by, rank)
			select 'WALK-' || n, 'WALK', n, 'Issue ' || n, '{"kind":"user","id":"alice"}', 'U'
			from generate_series(10001, 10000 + $1::int) n`, []any{issues}},
	} {
		if _, err := database.Pool.Exec(context.Background(), step.sql, step.args...); err != nil {
			t.Fatalf("seed %s: %v", step.what, err)
		}
	}
}

func TestTheWalkForRowsThatOweANodePassesABoundedNumberInEachStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const walkRows, rows = 10, 30
	owing := []int{1, walkRows, walkRows + 1, 2 * walkRows}
	seedWalkedIssues(t, database, rows, owing)
	for what, sql := range map[string]string{
		"the documents": `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			select 'WALK-10001', 'WALK', n::text, n::text, 'file', '{"kind":"user","id":"alice"}'
			from generate_series(10001, 10000 + $1::int) n where $2::int[] is not null`,
		"the documents' nodes": `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			select 'artifact', 'WALK-10001/' || n, 'artifact', 'project', 'live', '{}', now(), '{"kind":"user","id":"alice"}', 0, 'WALK'
			from generate_series(10001, 10000 + $1::int) n where n - 10000 <> all($2::int[])`,
	} {
		if _, err := database.Pool.Exec(ctx, sql, rows, owing); err != nil {
			t.Fatalf("seed %s: %v", what, err)
		}
	}

	for _, walk := range []struct{ kind, id, read string }{
		{graphstore.KindIssue, "WALK-%d", "from issues i"},
		{graphstore.KindArtifact, "WALK-10001/%d", "from artifacts a"},
	} {
		kind := objectKinds[slices.IndexFunc(objectKinds, func(kind objectKind) bool { return kind.kind == walk.kind })]
		kind.walkRows = walkRows
		var want []string
		for _, number := range owing {
			want = append(want, fmt.Sprintf(walk.id, 10000+number))
		}
		for _, limit := range []int{1, 2, 3, backfillBatch} {
			statements := &storetest.StatementRecorder{}
			traced := storetest.TracedStore(t, database, statements)
			var got []string
			for after := kind.start; ; {
				nodes, err := readObjectNodes(ctx, traced, kind, after, limit)
				if err != nil {
					t.Fatalf("read the rows of kind %s with no node, %d at a time: %v", walk.kind, limit, err)
				}
				for _, node := range nodes {
					got = append(got, node.ID)
				}
				if len(nodes) < limit {
					break
				}
				after = nodes[len(nodes)-1].ID
			}
			if !slices.Equal(got, want) {
				t.Errorf("%d at a time, the walk of kind %s found %v with no node, want %v", limit, walk.kind, got, want)
			}
			if reads := statementsWith(statements, walk.read); limit == backfillBatch && reads != rows/walkRows {
				t.Errorf("the walk over %d rows of kind %s read them in %d statements, want one for each %d", rows, walk.kind, reads, walkRows)
			}
		}
		if remaining, err := countUnmarked(ctx, database, kind); err != nil || remaining != int64(len(owing)) {
			t.Errorf("counted %d rows of kind %s with no node, %v; want %d", remaining, walk.kind, err, len(owing))
		}
	}
}

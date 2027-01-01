package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/searchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/facts"
)

func TestTextPastTheSearchVectorLimitIsWrittenAndIndexedFromItsOpening(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	facts.LoadHandWrittenRows(t, store.Pool)
	seedSearchDocument(t, ctx, store)
	text := searchtest.DistinctWords(100_000, "\n")

	if _, err := store.Pool.Exec(ctx, `select to_tsvector('english', $1)`, text); !ReadSQLState(err).Is(pgerrcode.ProgramLimitExceeded) {
		t.Fatalf("to_tsvector of the text = %v, want %s string is too long for tsvector: the text must pass the limit", err, pgerrcode.ProgramLimitExceeded)
	}

	for _, row := range []struct{ table, insert, vector string }{
		{"artifact_versions",
			`insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, $1, '[]' from artifacts`,
			`select search from artifact_versions where number = 1`},
		{"issues",
			`insert into issues (key, project_key, number, title, created_by, rank) values ('CORE-2', 'CORE', 2, $1, '{"kind":"user","id":"alice"}', 'B')`,
			`select search from issues where key = 'CORE-2'`},
		{"comments",
			`insert into comments (issue_key, author, body) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)`,
			`select search from comments`},
		{"asks",
			`insert into asks (issue_key, author, question) values ('CORE-1', '{"kind":"user","id":"alice"}', $1)`,
			`select search from asks`},
		{"messages",
			`insert into messages (issue_key, author, body) values ('CORE-1', '{"kind":"session","id":"s1"}', $1)`,
			`select search from messages`},
	} {
		if _, err := store.Pool.Exec(ctx, row.insert, text); err != nil {
			t.Errorf("%s: write text past the search vector limit: %v", row.table, err)
			continue
		}
		var opening bool
		if err := store.Pool.QueryRow(ctx, `select (`+row.vector+`) @@ to_tsquery('english', 'w000001')`).Scan(&opening); err != nil {
			t.Fatalf("%s: read the vector: %v", row.table, err)
		}
		if !opening {
			t.Errorf("%s: the vector does not hold w000001, the text's first word", row.table)
		}
	}

	var key bool
	if err := store.Pool.QueryRow(ctx, `select search @@ to_tsquery('english', 'core') from issues where key = 'CORE-2'`).Scan(&key); err != nil {
		t.Fatalf("read the issue's vector: %v", err)
	}
	if !key {
		t.Error("the issue's vector does not hold its key")
	}
}

func TestATextCutToFitIsIndexedByWholeWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	var fragments []string
	var opening bool
	if err := store.Pool.QueryRow(ctx, `
		select coalesce(array_agg(lexeme) filter (where lexeme <> 'intro' and lexeme !~ '^w[0-9]{6}$'), '{}'),
		       bool_or(lexeme = 'w000001')
		  from unnest(tsvector_to_array(search_vector('', $1))) as lexeme`,
		"intro "+searchtest.DistinctWords(100_000, "\n")).Scan(&fragments, &opening); err != nil {
		t.Fatalf("index the text: %v", err)
	}
	if len(fragments) != 0 {
		t.Errorf("the vector holds %q, which are not words of the text", fragments)
	}
	if !opening {
		t.Error("the vector does not hold w000001, the text's first numbered word")
	}
}

func TestSearchVectorRunsInAQueryPostgresWouldRunInParallel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchDocument(t, ctx, store)
	tx, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "set local debug_parallel_query = on"); err != nil {
		t.Fatalf("plan every query in parallel: %v", err)
	}
	var titles int
	if err := tx.QueryRow(ctx, `select count(*) from issues where search_vector('', search_text(title)) @@ to_tsquery('english', 'search')`).Scan(&titles); err != nil {
		t.Fatalf("read titles through search_vector under a parallel plan: %v", err)
	}
	if titles != 1 {
		t.Fatalf("%d titles hold 'search', want the seeded issue's", titles)
	}
}

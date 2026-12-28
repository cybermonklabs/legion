package docs

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestASearchByAnchorUsesItsIndexOnlyAsTheOwner(t *testing.T) {
	t.Parallel()
	fixture := newAnchorFixture(t)
	for _, statement := range []string{
		`insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select 'DOC-2', 'DOC', 'other-' || n, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from generate_series(1, 200) n`,
		`insert into comments (id, issue_key, author, body, anchor)
			select gen_random_uuid(), 'DOC-2', '{"kind":"user","id":"alice"}'::jsonb, 'Comment on ' || slug,
				jsonb_build_object('artifact_id', id, 'mark_id', slug, 'version', 1, 'quote', 'Second')
			from artifacts where slug like 'other-%'`,
		`insert into asks (id, issue_key, author, question, anchor)
			select gen_random_uuid(), 'DOC-2', '{"kind":"user","id":"alice"}'::jsonb, 'Question on ' || slug,
				jsonb_build_object('artifact_id', id, 'mark_id', slug, 'version', 1, 'quote', 'Second')
			from artifacts where slug like 'other-%'`,
		`analyze comments`,
		`analyze asks`,
	} {
		if _, err := fixture.database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the anchors of other documents: %v", err)
		}
	}
	for _, statement := range []struct {
		name, sql string
		want      []string
	}{
		{"openAnchoredMarks asks", openAnchoredMarksQuery(asksAnchorTarget), []string{"asks by anchor"}},
		{"openAnchoredMarks comments", openAnchoredMarksQuery(commentsAnchorTarget), []string{"comments by anchor"}},
		{"rejectUnindexedTableMarks", tableAnchorRecordsQuery, []string{"asks by anchor", "comments by anchor"}},
		{"rejectLiveTableAnchors", activeTableAnchorsQuery, []string{"asks by anchor", "comments by anchor"}},
		{"checkTableAnchorRows asks", tableAskAnchorsQuery, []string{"asks by anchor"}},
		{"checkTableAnchorRows comments", tableCommentAnchorsQuery, []string{"comments by anchor"}},
	} {
		t.Run(statement.name, func(t *testing.T) {
			if owner := anchorSearches(t, fixture.database, false, statement.sql); !slices.Equal(owner, statement.want) {
				t.Errorf("the owner searches %v, want %v", owner, statement.want)
			}
			if writer := anchorSearches(t, fixture.database, true, statement.sql); slices.Equal(writer, statement.want) {
				t.Errorf("%s searches %v too, so the statement needs no owner rule", store.RequestRole, writer)
			}
		})
	}
}

var (
	indexCondLiteral = regexp.MustCompile(`'(?:[^']|'')*'`)
	indexCondWord    = regexp.MustCompile(`[a-z_][a-z0-9_]*`)
)

func anchorSearches(t *testing.T, database *store.Store, asWriter bool, statement string) []string {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	columns := make(map[string][]string, len(anchorTargets))
	for _, target := range anchorTargets {
		rows, err := tx.Query(ctx, `
			select attname::text from pg_attribute where attrelid = $1::text::regclass and attnum > 0 and not attisdropped
		`, target.table)
		if err != nil {
			t.Fatalf("list the columns of %s: %v", target.table, err)
		}
		if columns[target.table], err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			t.Fatalf("list the columns of %s: %v", target.table, err)
		}
	}
	settings := []string{
		`select pg_restore_relation_stats('schemaname', 'public', 'relname', 'asks', 'relpages', 1, 'reltuples', 1000000::real)`,
		`select pg_restore_relation_stats('schemaname', 'public', 'relname', 'comments', 'relpages', 1, 'reltuples', 1000000::real)`,
	}
	for _, method := range []string{"seqscan", "hashjoin", "mergejoin", "material", "memoize", "bitmapscan"} {
		settings = append(settings, "set local enable_"+method+" = off")
	}
	if asWriter {
		settings = append(settings,
			`select set_config('dispatch.viewer_sees', 'DOC', true), set_config('dispatch.viewer_open', 'true', true)`,
			"set local role "+store.RequestRole)
	}
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	results, err := tx.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+statement).ReadAll()
	if err != nil {
		t.Fatalf("explain the statement: %v\n%s", err, statement)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("explain answered %d results, want one plan", len(results))
	}
	var searches []string
	for _, node := range explaintest.Nodes(t, explaintest.OnePlan(t, results[0].Rows[0][0])) {
		if columns[node.Relation] == nil {
			continue
		}
		var searched []string
		for _, word := range indexCondWord.FindAllString(indexCondLiteral.ReplaceAllString(node.IndexCond, ""), -1) {
			if slices.Contains(columns[node.Relation], word) && !slices.Contains(searched, word) {
				searched = append(searched, word)
			}
		}
		slices.Sort(searched)
		searches = append(searches, fmt.Sprintf("%s by %s", node.Relation, strings.Join(searched, "+")))
	}
	slices.Sort(searches)
	return searches
}

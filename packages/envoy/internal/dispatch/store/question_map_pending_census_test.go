package store_test

import (
	"context"
	"fmt"
	"go/ast"
	goparser "go/parser"
	"go/token"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func questionMapPendingWatchedTables(ctx context.Context, q store.Queryer) (map[string]bool, error) {
	var manifest string
	if err := q.QueryRow(ctx, store.ScopeCacheManifestSQL).Scan(&manifest); err != nil {
		return nil, err
	}
	watched := map[string]bool{}
	if manifest != store.ScopeCacheManifest {
		return watched, nil
	}
	// The build manifest authenticates UPDATE predicates and the functions that append facts.
	var relations, names []string
	for _, trigger := range store.ScopeCacheTriggers {
		relations = append(relations, trigger.Table)
		names = append(names, trigger.Name)
	}
	rows, err := q.Query(ctx, `
		select c.relname::text
		from pg_trigger t
		join pg_class c on c.oid=t.tgrelid
		join unnest(array[`+store.QuoteLiterals(relations)+`], array[`+store.QuoteLiterals(names)+`]) inventory(relation,name)
			on t.tgrelid=to_regclass('public.'||inventory.relation) and t.tgname=inventory.name::name
		where not t.tgisinternal and t.tgenabled='A' and t.tgattr=''::int2vector
			and (t.tgtype::integer & 66)=0
			and ((t.tgfoid in ('public.scope_cache_access_written()'::regprocedure,
				'public.scope_cache_source_written()'::regprocedure) and (t.tgtype::integer & 1)=1)
			or (t.tgfoid='public.scope_cache_truncated()'::regprocedure
				and (t.tgtype::integer & 33)=32))
		group by c.relname
		having bit_or(t.tgtype::integer & 60)=60`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			return nil, err
		}
		watched[table] = true
	}
	return watched, rows.Err()
}

func questionMapUnwatchedTables(read, revisions, pending map[string]bool) []string {
	var missing []string
	for _, table := range slices.Sorted(maps.Keys(read)) {
		if !slices.Contains(questionMapRevisionTables, table) && !revisions[table] && !pending[table] {
			missing = append(missing, table)
		}
	}
	return missing
}

func questionMapPendingValidationSource() error {
	files := token.NewFileSet()
	read := func(path, name string) (*ast.FuncDecl, error) {
		file, err := goparser.ParseFile(files, path, nil, 0)
		if err != nil {
			return nil, err
		}
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Name.Name == name {
				return function, nil
			}
		}
		return nil, fmt.Errorf("%s has no function %s", path, name)
	}
	uses := func(node ast.Node, name string) bool {
		found := false
		ast.Inspect(node, func(node ast.Node) bool {
			switch value := node.(type) {
			case *ast.Ident:
				found = found || value.Name == name
			case *ast.SelectorExpr:
				found = found || value.Sel.Name == name
			}
			return !found
		})
		return found
	}
	for _, link := range []struct {
		path, function string
		dependencies   []string
	}{
		{"../api/scope_cache_snapshot.go", "scopeCacheReadWith", []string{"ScopeCacheReadCTE", "cacheViewerSQL", "ScopeReaderSQL"}},
		{"../api/scope_cache_snapshot.go", "questionSourceEvidenceSQL", []string{"ScopeAccessEvidence", "ScopePendingEvidence"}},
		{"../refs/scope_cache.go", "ScopeAccessEvidence", []string{"ScopeCacheSourceDirtySQL"}},
		{"../refs/scope_cache.go", "ScopePendingEvidence", []string{"ScopeCacheSourceDirtySQL", "ScopeColumnByKind"}},
	} {
		function, err := read(link.path, link.function)
		if err != nil {
			return err
		}
		for _, dependency := range link.dependencies {
			if !uses(function.Body, dependency) {
				return fmt.Errorf("%s no longer consumes %s", link.function, dependency)
			}
		}
	}
	validator, err := read("../api/question_map_etag.go", "checkQuestionMapNotModified")
	if err != nil {
		return err
	}
	composed, scanned, compared := false, false, false
	ast.Inspect(validator.Body, func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.AssignStmt:
			if len(value.Lhs) == 1 && uses(value.Lhs[0], "statement") && len(value.Rhs) == 1 {
				composed = composed || uses(value.Rhs[0], "scopeCacheReadWith") && uses(value.Rhs[0], "questionSourceEvidenceSQL") && uses(value.Rhs[0], "ScopeCacheReadySQL")
			}
		case *ast.CallExpr:
			if call, ok := value.Fun.(*ast.SelectorExpr); ok && call.Sel.Name == "Scan" && len(value.Args) == 4 {
				scanned = scanned || uses(call.X, "QueryRow") && uses(call.X, "statement") && uses(value.Args[2], "currentEvidence") && uses(value.Args[3], "stored")
			}
		case *ast.IfStmt:
			if uses(value.Cond, "SourceKind") && uses(value.Cond, "SourceAccess") && uses(value.Cond, "currentEvidence") && uses(value.Cond, "stored") {
				ast.Inspect(value.Cond, func(node ast.Node) bool {
					if comparison, ok := node.(*ast.BinaryExpr); ok && comparison.Op == token.NEQ && uses(comparison.X, "currentEvidence") && uses(comparison.Y, "SourceAccess") {
						for _, statement := range value.Body.List {
							if branch, ok := statement.(*ast.BranchStmt); ok && branch.Tok == token.CONTINUE {
								compared = true
							}
						}
					}
					return true
				})
			}
		}
		return true
	})
	if !composed || !scanned || !compared {
		return fmt.Errorf("question-map validator does not bind pending evidence before304: composed=%t scanned=%t compared=%t", composed, scanned, compared)
	}
	return nil
}

func TestTheQuestionMapCensusRefusesAMissingPendingTrigger(t *testing.T) {
	t.Parallel()
	if err := questionMapPendingValidationSource(); err != nil {
		t.Fatal(err)
	}
	database := store.OpenLatestMigratedTestStore(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	before, err := questionMapPendingWatchedTables(ctx, tx)
	if err != nil || !before["access_group_members"] {
		t.Fatalf("the authentic census does not watch membership: watched=%v error=%v", before, err)
	}
	if _, err := tx.Exec(ctx, `drop trigger scope_cache_access_group_members on public.access_group_members`); err != nil {
		t.Fatal(err)
	}
	after, err := questionMapPendingWatchedTables(ctx, tx)
	if err != nil {
		t.Fatal(err)
	}
	missing := questionMapUnwatchedTables(map[string]bool{"access_group_members": true}, nil, after)
	if !slices.Equal(missing, []string{"access_group_members"}) {
		t.Fatalf("census accepted membership without its pending trigger: missing=%v", missing)
	}
	t.Logf("removed pending trigger: census refuses %v", missing)
}


package contractstore

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/catalogstore"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type Use struct {
	Source string
	Change Change
}

var psqlParameter = regexp.MustCompile(`:'[A-Za-z_][A-Za-z0-9_]*'`)
var sqlStart = regexp.MustCompile(`(?i)\b(select|values|table|with|insert|update|delete|merge|copy|truncate)\b`)

func Uses(sql string, change Change) (bool, error) {
	sql = psqlParameter.ReplaceAllString(sql, "'contract_value'")
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return false, err
	}
	for _, statement := range parsed.Stmts {
		used, err := usesTree(statement.Stmt.ProtoReflect(), change)
		if err != nil || used {
			return used, err
		}
	}
	return false, nil
}

func usesTree(tree protoreflect.Message, change Change) (bool, error) {
	aliases := map[string]bool{}
	tableUsed := false
	err := sqltree.Walk(tree, func(node protoreflect.Message) error {
		if relation, ok := node.Interface().(*pg.RangeVar); ok && relation.Relname == change.Table && (relation.Schemaname == "" || relation.Schemaname == "public") {
			tableUsed = true
			aliases[relation.Relname] = true
			if relation.Alias != nil {
				aliases[relation.Alias.Aliasname] = true
			}
		}
		return nil
	})
	if err != nil || !tableUsed {
		return false, err
	}
	if change.Column == "" {
		return true, nil
	}
	columnUsed := false
	err = sqltree.Walk(tree, func(node protoreflect.Message) error {
		switch n := node.Interface().(type) {
		case *pg.ColumnRef:
			fields := n.Fields
			if len(fields) == 0 {
				return nil
			}
			last := fields[len(fields)-1]
			if last.GetAStar() != nil {
				columnUsed = columnUsed || len(fields) == 1 || aliases[fields[len(fields)-2].GetString_().GetSval()]
			} else if last.GetString_().GetSval() == change.Column {
				columnUsed = columnUsed || len(fields) == 1 || aliases[fields[len(fields)-2].GetString_().GetSval()]
			}
		case *pg.InsertStmt:
			if n.Relation != nil && n.Relation.Relname == change.Table {
				if len(n.Cols) == 0 {
					columnUsed = true
				}
				for _, col := range n.Cols {
					if target := col.GetResTarget(); target != nil && target.Name == change.Column {
						columnUsed = true
					}
				}
			}
		case *pg.UpdateStmt:
			if n.Relation != nil && n.Relation.Relname == change.Table {
				for _, col := range n.TargetList {
					if target := col.GetResTarget(); target != nil && target.Name == change.Column {
						columnUsed = true
					}
				}
			}
		case *pg.MergeWhenClause:
			for _, col := range n.TargetList {
				if target := col.GetResTarget(); target != nil && target.Name == change.Column {
					columnUsed = true
				}
			}
		case *pg.IndexElem:
			columnUsed = columnUsed || n.Name == change.Column
		case *pg.JoinExpr:
			for _, item := range n.UsingClause {
				if item.GetString_().GetSval() == change.Column {
					columnUsed = true
				}
			}
		case *pg.CopyStmt:
			if n.Relation != nil && n.Relation.Relname == change.Table {
				if len(n.Attlist) == 0 {
					columnUsed = true
				}
				for _, item := range n.Attlist {
					if item.GetString_().GetSval() == change.Column {
						columnUsed = true
					}
				}
			}
		}
		return nil
	})
	return columnUsed, err
}

func SnapshotUses(snapshot Snapshot, changes []Change) ([]Use, error) {
	var uses []Use
	for name, sql := range snapshot.Views {
		for _, change := range changes {
			used, err := Uses(sql, change)
			if err != nil {
				return nil, fmt.Errorf("view %s: %w", name, err)
			}
			if used {
				uses = append(uses, Use{Source: "view " + name, Change: change})
			}
		}
	}
	for name, definition := range snapshot.Functions {
		parsed, err := pgquery.Parse(definition)
		if err != nil || len(parsed.Stmts) != 1 {
			return nil, fmt.Errorf("function %s: cannot parse definition: %v", name, err)
		}
		visit := func(sql string) error {
			for _, change := range changes {
				used, err := Uses(sql, change)
				if err != nil {
					return err
				}
				if used {
					uses = append(uses, Use{Source: "function " + name, Change: change})
				}
			}
			return nil
		}
		err = catalogstore.WalkBody(parsed.Stmts[0].Stmt, definition, visit, func(tree protoreflect.Message) error {
			for _, change := range changes {
				used, err := usesTree(tree, change)
				if err != nil {
					return err
				}
				if used {
					uses = append(uses, Use{Source: "function " + name, Change: change})
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("function %s: %w", name, err)
		}
	}
	sortUses(uses)
	return uses, nil
}

type parsedGo struct {
	name string
	file *ast.File
}

func SourceUses(repo fs.FS, changes []Change) ([]Use, error) {
	if len(changes) == 0 {
		return nil, nil
	}
	var uses []Use
	byDir := map[string][]parsedGo{}
	var dirs []string
	err := fs.WalkDir(repo, "packages/envoy", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || strings.HasSuffix(entry.Name(), "test") || entry.Name() == "migrations" || name == "packages/envoy/infra" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || tables.IsTestSupport(path.Dir(name)) {
			return nil
		}
		data, err := fs.ReadFile(repo, name)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, data, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		dir := path.Dir(name)
		if _, ok := byDir[dir]; !ok {
			dirs = append(dirs, dir)
		}
		byDir[dir] = append(byDir[dir], parsedGo{name: name, file: file})
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(dirs)
	check := func(source, sql string) {
		if !sqlStart.MatchString(sql) {
			return
		}
		for _, change := range changes {
			used, err := Uses(sql, change)
			if err != nil {
				continue
			}
			if used && !seedMark(source, sql, change) {
				uses = append(uses, Use{Source: source, Change: change})
			}
		}
	}
	for _, dir := range dirs {
		files := byDir[dir]
		consts := packageStringConsts(files)
		for _, parsed := range files {
			ast.Inspect(parsed.file, func(node ast.Node) bool {
				if expr, ok := node.(ast.Expr); ok {
					if sql, ok := stringConstant(expr, consts, 0); ok {
						check(parsed.name, sql)
						return false
					}
				}
				return true
			})
			for _, comments := range parsed.file.Comments {
				for _, comment := range comments.List {
					patterns, ok := strings.CutPrefix(comment.Text, "//go:embed ")
					if !ok {
						continue
					}
					for _, pattern := range strings.Fields(patterns) {
						pattern = strings.TrimPrefix(strings.Trim(pattern, "\"`"), "all:")
						if isSchemaEmbed(pattern) {
							continue
						}
						matches, err := fs.Glob(repo, path.Join(dir, pattern))
						if err != nil {
							return nil, err
						}
						for _, match := range matches {
							if err := walkEmbeddedSQL(repo, match, check); err != nil {
								return nil, err
							}
						}
					}
				}
			}
		}
	}
	sortUses(uses)
	return slices.Compact(uses), nil
}

func isSchemaEmbed(pattern string) bool {
	cleaned := path.Clean(pattern)
	return cleaned == "migrations" || strings.HasPrefix(cleaned, "migrations/") ||
		strings.Contains(cleaned, "/migrations") || cleaned == "schema" || strings.HasPrefix(cleaned, "schema/")
}

func walkEmbeddedSQL(repo fs.FS, target string, check func(source, sql string)) error {
	info, err := fs.Stat(repo, target)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		if !strings.HasSuffix(target, ".sql") || strings.HasSuffix(target, ".up.sql") || strings.HasSuffix(target, ".down.sql") {
			return nil
		}
		data, err := fs.ReadFile(repo, target)
		if err != nil {
			return err
		}
		check(target, string(data))
		return nil
	}
	return fs.WalkDir(repo, target, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if entry.Name() == "migrations" || entry.Name() == "schema" || entry.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".sql") || strings.HasSuffix(name, ".up.sql") || strings.HasSuffix(name, ".down.sql") {
			return nil
		}
		data, err := fs.ReadFile(repo, name)
		if err != nil {
			return err
		}
		check(name, string(data))
		return nil
	})
}

func packageStringConsts(files []parsedGo) map[string]ast.Expr {
	consts := map[string]ast.Expr{}
	for _, parsed := range files {
		for _, decl := range parsed.file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.CONST {
				continue
			}
			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, name := range value.Names {
					if i < len(value.Values) {
						consts[name.Name] = value.Values[i]
					}
				}
			}
		}
	}
	return consts
}

func stringConstant(expr ast.Expr, consts map[string]ast.Expr, depth int) (string, bool) {
	if depth > 16 {
		return "", false
	}
	switch n := expr.(type) {
	case *ast.BasicLit:
		if n.Kind == token.STRING {
			s, err := strconv.Unquote(n.Value)
			return s, err == nil
		}
	case *ast.Ident:
		if rhs, ok := consts[n.Name]; ok {
			return stringConstant(rhs, consts, depth+1)
		}
	case *ast.BinaryExpr:
		if n.Op == token.ADD {
			a, ok := stringConstant(n.X, consts, depth+1)
			b, other := stringConstant(n.Y, consts, depth+1)
			return a + b, ok && other
		}
	case *ast.ParenExpr:
		return stringConstant(n.X, consts, depth+1)
	}
	return "", false
}

func seedMark(source, sql string, change Change) bool {
	if !strings.HasPrefix(source, "packages/envoy/cmd/dispatch-seed/") {
		return false
	}
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return false
	}
	for _, statement := range parsed.Stmts {
		insert := statement.Stmt.GetInsertStmt()
		if insert == nil || insert.Relation == nil || insert.Relation.Relname != change.Table {
			return false
		}
	}
	return len(parsed.Stmts) > 0 && (strings.HasSuffix(change.Table, "_fill") || strings.HasSuffix(change.Table, "_filled") || strings.HasSuffix(change.Table, "_backfill"))
}

func sortUses(uses []Use) {
	slices.SortFunc(uses, func(a, b Use) int {
		if n := strings.Compare(a.Source, b.Source); n != 0 {
			return n
		}
		if n := strings.Compare(a.Change.Table, b.Change.Table); n != 0 {
			return n
		}
		return strings.Compare(a.Change.Column, b.Change.Column)
	})
}

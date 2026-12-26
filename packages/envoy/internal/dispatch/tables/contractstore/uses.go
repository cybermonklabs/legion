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
var sqlFormat = regexp.MustCompile(`%(?:\[[0-9]+\])?[-+# 0-9.]*[a-zA-Z]`)
var sqlFragmentToken = regexp.MustCompile(`(?s)--[^\n]*|/\*.*?(?:\*/|$)|'(?:[^']|'')*(?:'|$)|"(?:[^"]|"")*(?:"|$)|[A-Za-z_][A-Za-z_0-9$]*|[^\s]`)
var sqlIdentifier = regexp.MustCompile(`^(?:"(?:[^"]|"")*"|[a-z_][a-z_0-9$]*)$`)

const dynamicSQL = "__dispatch_contract_dynamic__"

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
			} else if len(fields) == 1 && aliases[last.GetString_().GetSval()] {
				columnUsed = true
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
				for _, col := range n.OnConflictClause.GetTargetList() {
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
	var readErr error
	check := func(source, sql string) {
		if !sqlStart.MatchString(sql) {
			return
		}
		var fragments []string
		fragmented := false
		for _, change := range changes {
			used, err := Uses(sql, change)
			if used && seedMark(source, sql, change) {
				continue
			}
			if err != nil || strings.Contains(sql, dynamicSQL) {
				if !fragmented {
					fragments = sourceSQLTokens(sqlFormat.ReplaceAllString(sql, dynamicSQL))
					fragmented = true
				}
				if unreadableQueryUses(fragments, change) && readErr == nil {
					readErr = fmt.Errorf("%s: cannot verify %s because an operational query is incomplete or dynamic. Make the full query statically readable before contracting this target", source, change.Target())
				}
				continue
			}
			if used {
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
					if sql, complete := stringConstant(expr, consts, 0); complete || sqlStart.MatchString(sql) {
						check(parsed.name, sql)
						return false
					}
				}
				return true
			})
			if readErr != nil {
				return nil, readErr
			}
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
			if readErr != nil {
				return nil, readErr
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
		return dynamicSQL, false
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
	case *ast.CallExpr:
		if called, ok := n.Fun.(*ast.SelectorExpr); ok && called.Sel.Name == "Sprintf" && len(n.Args) > 0 {
			if format, ok := stringConstant(n.Args[0], consts, depth+1); ok {
				return sqlFormat.ReplaceAllString(format, dynamicSQL), false
			}
		}
	}
	return dynamicSQL, false
}

func sourceSQLTokens(sql string) []string {
	var tokens []string
	scan, err := pgquery.Scan(sql)
	if err == nil {
		for _, token := range scan.Tokens {
			switch token.Token {
			case pg.Token_SCONST, pg.Token_USCONST, pg.Token_BCONST, pg.Token_XCONST,
				pg.Token_C_COMMENT, pg.Token_SQL_COMMENT:
				continue
			}
			tokens = append(tokens, sql[token.Start:token.End])
		}
	} else {
		for _, token := range sqlFragmentToken.FindAllString(sql, -1) {
			if strings.HasPrefix(token, "'") || strings.HasPrefix(token, "--") || strings.HasPrefix(token, "/*") {
				continue
			}
			tokens = append(tokens, token)
		}
	}
	for i, token := range tokens {
		if !strings.HasPrefix(token, `"`) {
			tokens[i] = strings.ToLower(token)
		}
	}
	return tokens
}

func unreadableQueryUses(tokens []string, change Change) bool {
	start := 0
	for start < len(tokens) && tokens[start] == "(" {
		start++
	}
	if start == len(tokens) {
		return false
	}
	switch tokens[start] {
	case "select", "values", "table", "with", "insert", "update", "delete", "merge", "copy", "truncate":
	default:
		return false
	}
	name := func(token string) string {
		if len(token) > 1 && strings.HasPrefix(token, `"`) && strings.HasSuffix(token, `"`) {
			return strings.ReplaceAll(token[1:len(token)-1], `""`, `"`)
		}
		return token
	}
	tableUsed, dynamicTable := false, false
	columnUsed, star, dynamic := change.Column == "", false, false
	fromList := false
	relationEnd := -1
	for i, token := range tokens {
		if i <= relationEnd {
			continue
		}
		columnUsed = columnUsed || name(token) == change.Column
		dynamic = dynamic || strings.Contains(token, dynamicSQL)
		if token == "*" && i > 0 {
			switch tokens[i-1] {
			case "select", "distinct", "all", ",", ".":
				star = true
			}
		}
		relation := false
		switch token {
		case "from", "join":
			relation, fromList = true, true
		case "update", "into", "copy", "truncate", "table":
			relation, fromList = true, false
		case ",":
			relation = fromList
		case "where", "on", "using", "group", "having", "order", "limit", "offset", "returning", "union", "intersect", "except", ";":
			fromList = false
		}
		if !relation {
			continue
		}
		at := i + 1
		for at < len(tokens) && (tokens[at] == "only" || tokens[at] == "lateral") {
			at++
		}
		if at == len(tokens) || !sqlIdentifier.MatchString(tokens[at]) {
			continue
		}
		schema, table := "", name(tokens[at])
		for at+2 < len(tokens) && tokens[at+1] == "." && sqlIdentifier.MatchString(tokens[at+2]) {
			schema, table = table, name(tokens[at+2])
			at += 2
		}
		relationEnd = at
		if schema != "" && schema != "public" && !strings.Contains(schema, dynamicSQL) {
			continue
		}
		if strings.Contains(table, dynamicSQL) {
			dynamicTable = true
		} else if table == change.Table {
			tableUsed = true
		}
	}
	return (tableUsed || dynamicTable) && (columnUsed || star || dynamic)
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

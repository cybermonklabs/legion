package rankorder

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestOnlyTheAllocatorAllocatesARank(t *testing.T) {
	const (
		allocatorDir = "internal/dispatch/store/rankorder"
		rankLockDir  = "internal/dispatch/store/advisorystore"
		rankImport   = "github.com/sjawhar/envoy/internal/dispatch/rank"
		lockImport   = "github.com/sjawhar/envoy/" + rankLockDir
	)
	neighbourRead := rankNeighbourRead()

	positions, files, packages, qualified := rankInventorySources(t)

	for _, src := range files {
		rankQualifier, lockQualifier := "", ""
		for _, spec := range src.file.Imports {
			path, _ := strconv.Unquote(spec.Path.Value)
			qualifier := filepath.Base(path)
			if spec.Name != nil {
				qualifier = spec.Name.Name
			}
			switch path {
			case rankImport:
				rankQualifier = qualifier
			case lockImport:
				lockQualifier = qualifier
			}
		}
		for _, decl := range src.file.Decls {
			where := src.path
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where += " (" + fn.Name.Name + ")"
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					if src.dir != allocatorDir && src.dir != "cmd/dispatch-seed" && qualifiedFunction(node.Fun, rankQualifier) == "Between" {
						t.Errorf("%s:%d: calls rank.Between outside the rank allocator", where, positions.Position(node.Pos()).Line)
					}
				case *ast.SelectorExpr, *ast.Ident:
					if src.dir != allocatorDir && src.dir != rankLockDir {
						switch qualifiedFunction(node.(ast.Expr), lockQualifier) {
						case "LockIssueRank", "LockIssueRanks", "TryLockIssueRanks", "LockPriorityRank":
							t.Errorf("%s:%d: references a rank lock constructor outside the allocator", where, positions.Position(node.Pos()).Line)
						}
					}
				case *ast.BasicLit:
					if src.dir != rankLockDir && node.Kind == token.STRING {
						text, _ := strconv.Unquote(node.Value)
						if strings.Contains(text, "issue-rank:") || strings.Contains(text, "priority-rank") {
							t.Errorf("%s:%d: rank lock key outside its package: %q", where, positions.Position(node.Pos()).Line, text)
						}
					}
				}
				return true
			})
			if src.dir == allocatorDir {
				continue
			}
			constants := packages[rankSourcePackage{src.dir, src.file.Name.Name}]
			ast.Inspect(decl, func(node ast.Node) bool {
				expr, ok := node.(ast.Expr)
				if !ok {
					return true
				}
				text, ok := foldString(expr, constants, qualified)
				if !ok {
					return true
				}
				if clause := neighbourRead.FindString(text); clause != "" {
					t.Errorf("%s:%d: rank neighbour read outside the allocator: %q", where, positions.Position(expr.Pos()).Line, strings.Join(strings.Fields(clause), " "))
				}
				// A folded concatenation is one statement; its parts are not separate reads.
				return false
			})
		}
	}
}

func rankNeighbourRead() *regexp.Regexp {
	const column = `(?:\w+\s*\.\s*)?`
	const collate = `(?:\s+collate\s+"c")?`
	return regexp.MustCompile(`(?i)(?:\brank` + collate + `|'rank'\s+collate\s+"c")\s*(?:<=?|>=?)\s*\$\d+\b` +
		`|\border\s+by\s+(?:\w+\.)?(?:\brank` + collate + `|\w+\s*->>\s*'rank'\s+collate\s+"c")\s+desc\s+limit\s+1\b` +
		`|\(\s*` + column + `rank` + collate + `\s*,\s*` + column + `created_at` + collate +
		`\s*,\s*` + column + `key` + collate + `\s*\)\s*(?:<=?|>=?|=|<>|!=)\s*\(`)
}

func TestRankNeighbourReadRecognizesRows(t *testing.T) {
	for _, row := range []struct {
		text string
		want bool
	}{
		{`(rank, created_at, key) > ($1, $2, $3)`, true},
		{`( i . rank collate "C" , i.created_at, i . key ) <= ( $1, $2, $3 )`, true},
		{"(n.rank,\n n.created_at,\n n.key) >= (a.rank, a.created_at, a.key)", true},
		{`(rank collate "C", created_at collate "C", key collate "C") <> ($1, $2, $3)`, true},
		{`(rank, created_at, key) = ($1, $2, $3)`, true},
		{`(rank, created_at, key) != ($1, $2, $3)`, true},
		{`(attributes->>'rank', created_at, key) > ($1, $2, $3)`, false},
		{`(other_rank, created_at, key) > ($1, $2, $3)`, false},
		{`(rank, key) > ($1, $2)`, false},
	} {
		if got := rankNeighbourRead().MatchString(row.text); got != row.want {
			t.Errorf("neighbour read %q = %t, want %t", row.text, got, row.want)
		}
	}
}

type rankSourceFile struct {
	path, dir string
	file      *ast.File
}

type rankSourcePackage struct{ dir, name string }

func rankInventorySources(t *testing.T) (*token.FileSet, []rankSourceFile, map[rankSourcePackage]map[string]*stringConstant, map[string]*stringConstant) {
	t.Helper()
	const moduleRoot = "../../../.."
	positions := token.NewFileSet()
	var files []rankSourceFile
	packages := map[rankSourcePackage]map[string]*stringConstant{}
	if err := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(moduleRoot, path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(positions, path, nil, 0)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(relative))
		files = append(files, rankSourceFile{filepath.ToSlash(relative), dir, file})
		key := rankSourcePackage{dir, file.Name.Name}
		if packages[key] == nil {
			packages[key] = map[string]*stringConstant{}
		}
		collectStringConstants(packages[key], file)
		return nil
	}); err != nil {
		t.Fatalf("parse non-test Go sources: %v", err)
	}
	// Resolve exported constants only when the package name is unambiguous.
	qualified := map[string]*stringConstant{}
	for pkg, constants := range packages {
		for name, value := range constants {
			if !ast.IsExported(name) {
				continue
			}
			key := pkg.name + "." + name
			if _, exists := qualified[key]; exists {
				qualified[key] = nil
			} else {
				qualified[key] = value
			}
		}
	}
	return positions, files, packages, qualified
}

// The scan retains unknown expressions as separators: issueStatusCase is computed by a
// function, but that must not hide the rank terms spliced after it. Each resolved fragment
// retains its source position, so a constant used by many statements is one inventory member.
type rankSQLPart struct {
	text string
	pos  token.Pos
}

func rankSQLParts(expr ast.Expr, constants, qualified map[string]*stringConstant, visiting map[*stringConstant]bool) []rankSQLPart {
	valueParts := func(value *stringConstant) []rankSQLPart {
		if value == nil || visiting[value] {
			return []rankSQLPart{{text: "?"}}
		}
		visiting[value] = true
		parts := rankSQLParts(value.expr, value.scope, qualified, visiting)
		delete(visiting, value)
		return parts
	}
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			text, err := strconv.Unquote(expr.Value)
			if err == nil {
				return []rankSQLPart{{text, expr.Pos()}}
			}
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			return append(rankSQLParts(expr.X, constants, qualified, visiting), rankSQLParts(expr.Y, constants, qualified, visiting)...)
		}
	case *ast.ParenExpr:
		return rankSQLParts(expr.X, constants, qualified, visiting)
	case *ast.Ident:
		if value := constants[expr.Name]; value != nil && (expr.Obj == nil || expr.Obj.Decl == value.decl) {
			return valueParts(value)
		}
	case *ast.SelectorExpr:
		if pkg, ok := expr.X.(*ast.Ident); ok && pkg.Obj == nil {
			return valueParts(qualified[pkg.Name+"."+expr.Sel.Name])
		}
	}
	return []rankSQLPart{{text: "?"}}
}

var boardOrderStart = regexp.MustCompile(`(?i)\border\s+by\b`)
var boardOrderEnd = regexp.MustCompile(`(?i)[()]|\b(?:limit|offset|fetch|for|union)\b|;`)
var boardOrderColumn = regexp.MustCompile(`(?i)^\s*(?:\w+\s*\.\s*)?(rank|created_at|key)(?:\s+collate\s+"c")?(?:\s+(asc|desc))?\s*$`)

func boardRankOrders(text string, visit func(offset int, clause string, valid bool)) {
	for _, start := range boardOrderStart.FindAllStringIndex(text, -1) {
		clause := text[start[1]:]
		depth := 0
		for _, mark := range boardOrderEnd.FindAllStringIndex(clause, -1) {
			switch clause[mark[0]] {
			case '(':
				depth++
				continue
			case ')':
				if depth > 0 {
					depth--
					continue
				}
			default:
				if depth > 0 {
					continue
				}
			}
			clause = clause[:mark[0]]
			break
		}
		terms := strings.Split(clause, ",")
		offset := start[1]
		for index, term := range terms {
			column := boardOrderColumn.FindStringSubmatch(term)
			if len(column) > 0 && strings.EqualFold(column[1], "rank") {
				direction := func(column []string) string {
					if len(column) > 2 && strings.EqualFold(column[2], "desc") {
						return "desc"
					}
					return "asc"
				}
				valid := index+2 < len(terms)
				for next, name := range []string{"created_at", "key"} {
					if !valid {
						break
					}
					tie := boardOrderColumn.FindStringSubmatch(terms[index+next+1])
					valid = len(tie) > 0 && strings.EqualFold(tie[1], name) && direction(tie) == direction(column)
				}
				visit(offset+strings.Index(strings.ToLower(term), "rank"), strings.Join(strings.Fields(clause), " "), valid)
			}
			offset += len(term) + 1
		}
	}
}

func TestEveryBoardOrderIsTheOneOrder(t *testing.T) {
	positions, files, packages, qualified := rankInventorySources(t)
	seen := map[string]bool{}
	check := func(text string, locate func(int) (string, int)) {
		boardRankOrders(text, func(offset int, clause string, valid bool) {
			path, line := locate(offset)
			member := path + ":" + strconv.Itoa(line)
			if seen[member] {
				return
			}
			seen[member] = true
			t.Logf("board order %s: %s", member, clause)
			if !valid {
				t.Errorf("%s: board rank must be followed by created_at and key in the same direction: %s", member, clause)
			}
		})
	}
	for _, src := range files {
		constants := packages[rankSourcePackage{src.dir, src.file.Name.Name}]
		ast.Inspect(src.file, func(node ast.Node) bool {
			// newKeySource builds SQL from a collection's fields and local variables. Inspect
			// its actual board statements, not the priority instance's JSON rank attribute.
			if fn, ok := node.(*ast.FuncDecl); ok && src.dir == "internal/dispatch/store/rankorder" && fn.Name.Name == "newKeySource" {
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if assignment, ok := node.(*ast.AssignStmt); ok {
						for _, lhs := range assignment.Lhs {
							if field, ok := lhs.(*ast.SelectorExpr); ok {
								value := reflect.ValueOf(boardSource).FieldByName(field.Sel.Name)
								if value.IsValid() && value.Kind() == reflect.String {
									check(value.String(), func(int) (string, int) { return src.path, positions.Position(lhs.Pos()).Line })
								}
							}
						}
					}
					return true
				})
				return false
			}
			expr, ok := node.(ast.Expr)
			if !ok {
				return true
			}
			parts := rankSQLParts(expr, constants, qualified, map[*stringConstant]bool{})
			var text strings.Builder
			for _, part := range parts {
				text.WriteString(part.text)
			}
			check(text.String(), func(offset int) (string, int) {
				for _, part := range parts {
					if offset < len(part.text) {
						position := positions.Position(part.pos)
						path, _ := filepath.Rel("../../../..", position.Filename)
						return filepath.ToSlash(path), position.Line + strings.Count(part.text[:offset], "\n")
					}
					offset -= len(part.text)
				}
				t.Fatal("rank term has no source position")
				return "", 0
			})
			return true
		})
	}
	if len(seen) == 0 {
		t.Fatal("no board orders found")
	}
}

func qualifiedFunction(expr ast.Expr, qualifier string) string {
	if qualifier == "" {
		return ""
	}
	switch fn := ast.Unparen(expr).(type) {
	case *ast.SelectorExpr:
		if pkg, ok := fn.X.(*ast.Ident); ok && pkg.Obj == nil && pkg.Name == qualifier {
			return fn.Sel.Name
		}
	case *ast.Ident:
		if qualifier == "." && fn.Obj == nil {
			return fn.Name
		}
	}
	return ""
}

type stringConstant struct {
	decl    *ast.ValueSpec
	expr    ast.Expr
	scope   map[string]*stringConstant
	text    string
	known   bool
	folding bool
}

func collectStringConstants(constants map[string]*stringConstant, file *ast.File) {
	for _, decl := range file.Decls {
		group, ok := decl.(*ast.GenDecl)
		if !ok || (group.Tok != token.CONST && group.Tok != token.VAR) {
			continue
		}
		var values []ast.Expr
		for _, spec := range group.Specs {
			value := spec.(*ast.ValueSpec)
			if group.Tok == token.VAR && len(value.Values) == 0 {
				continue
			}
			if len(value.Values) != 0 {
				values = value.Values
			}
			if len(value.Names) == len(values) {
				for i, name := range value.Names {
					constants[name.Name] = &stringConstant{decl: value, expr: values[i], scope: constants}
				}
			}
		}
	}
}

func foldString(expr ast.Expr, constants, qualified map[string]*stringConstant) (string, bool) {
	switch expr := expr.(type) {
	case *ast.BasicLit:
		if expr.Kind == token.STRING {
			text, err := strconv.Unquote(expr.Value)
			return text, err == nil
		}
	case *ast.Ident:
		value := constants[expr.Name]
		if value != nil && (expr.Obj == nil || expr.Obj.Decl == value.decl) {
			return value.fold(qualified)
		}
	case *ast.SelectorExpr:
		if pkg, ok := expr.X.(*ast.Ident); ok && pkg.Obj == nil {
			if value := qualified[pkg.Name+"."+expr.Sel.Name]; value != nil {
				return value.fold(qualified)
			}
		}
	case *ast.BinaryExpr:
		if expr.Op == token.ADD {
			left, leftOK := foldString(expr.X, constants, qualified)
			right, rightOK := foldString(expr.Y, constants, qualified)
			if leftOK && rightOK {
				return left + right, true
			}
		}
	case *ast.ParenExpr:
		return foldString(expr.X, constants, qualified)
	}
	return "", false
}

func (value *stringConstant) fold(qualified map[string]*stringConstant) (string, bool) {
	if value.expr != nil && !value.folding && !value.known {
		value.folding = true
		value.text, value.known = foldString(value.expr, value.scope, qualified)
		value.folding = false
	}
	return value.text, value.known
}

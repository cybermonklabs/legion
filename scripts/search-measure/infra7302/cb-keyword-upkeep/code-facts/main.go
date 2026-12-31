// Command code-facts reads, from the Go and SQL sources of packages/envoy at a checkout, the code
// facts cb-keyword-upkeep names, and prints them as JSON lines: each writer of search_items with the
// function that holds it and whether that function takes the search_items lock; each reference to
// search_term_stats and search_term_totals; each call of the related-terms refresh; each call of a
// function that leads to a write of search_items, and each setting of SearchItemsWorkerRuns; each
// statement that writes a column that decides an item's project; the declarations
// the check names; and the lines of packages/envoy/ARCHITECTURE.md that name the counts and their
// lock. It reads no database and parses no type.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	writesSearchItems = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from|merge\s+into)\s+(only\s+)?(public\.)?search_items\b`)
	lockText          = "hashtext('dispatch-search-items')"
	termTables        = regexp.MustCompile(`\bsearch_term_(stats|totals)\b`)
	writesTermTables  = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from)\s+(public\.)?search_term_(stats|totals)\b`)
	architectureLines = regexp.MustCompile(`(?i)search_word_counts|search_word_projects|word count|dispatch-search-items|advisory|repack|search_items|counts? trigger`)
)

// named are the declarations the check names, printed whole where they are SQL constants.
var named = []string{
	"lockSearchItemsQuery", "searchTermItemsSQL", "searchTermStatsStep", "searchTermQueueSweep", "searchTermStatsRebuild",
	"RunSearchTermStatsRefresh", "RefreshEverySearchTermStats", "refreshEverySearchTermStats", "refreshSearchTermStats",
	"ensureSearchTermStats", "buildSearchKeywordLegs", "duplicateScoreQuery", "relatedKeywordCoordination",
	"newSearchItemSources", "searchItemSources",
}

// refreshCalls are the functions of the related-terms refresh whose callers are listed.
var refreshCalls = []string{"RunSearchTermStatsRefresh", "RefreshEverySearchTermStats", "refreshEverySearchTermStats", "refreshSearchTermStats", "ensureSearchTermStats"}

// writerCalls are the functions between a write of search_items and what starts it, whose callers are
// listed: the worker's loop, the seed's command, and a search's own drain where no worker runs.
var writerCalls = []string{"upsertSearchItems", "DrainSearchItemsQueueIn", "drainSearchItemsQueueBatch", "DrainSearchItemsQueue",
	"drainSearchItemsBeforeSearch", "RunSearchItemsWorker"}

type file struct {
	path string
	set  *token.FileSet
	ast  *ast.File
	dir  string
}

func main() {
	root := flag.String("root", "", "the checkout whose packages/envoy is read")
	flag.Parse()
	if *root == "" {
		fmt.Fprintln(os.Stderr, "code-facts: -root names no checkout")
		os.Exit(2)
	}
	module := filepath.Join(*root, "packages", "envoy")
	files, sqlFiles, err := sources(module)
	if err != nil {
		fmt.Fprintln(os.Stderr, "code-facts:", err)
		os.Exit(1)
	}
	out := json.NewEncoder(os.Stdout)
	emit := func(line map[string]any) {
		if err := out.Encode(line); err != nil {
			fmt.Fprintln(os.Stderr, "code-facts:", err)
			os.Exit(1)
		}
	}
	emit(map[string]any{"fact": "sources", "go_files": len(files), "sql_files": len(sqlFiles), "root": *root})
	searchItemsWriters(files, emit, module)
	termTableReferences(files, emit, module)
	callers(files, emit, module, "related-terms refresh called", refreshCalls)
	callers(files, emit, module, "a function that writes search_items, or leads to one, called", writerCalls)
	workerSettings(files, emit, module)
	projectWriters(files, emit, module)
	declarations(files, emit, module)
	sqlWriters(sqlFiles, emit, module)
	architecture(filepath.Join(module, "ARCHITECTURE.md"), emit, module)
}

// sources parses every Go file of the module but tests and testdata, and lists its SQL files.
func sources(module string) ([]file, []string, error) {
	var files []file
	var sqlFiles []string
	err := filepath.WalkDir(module, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if name == "testdata" || name == "node_modules" || strings.HasPrefix(name, ".") && path != module {
				return filepath.SkipDir
			}
			return nil
		}
		switch {
		case strings.HasSuffix(name, ".sql"):
			sqlFiles = append(sqlFiles, path)
		case strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go"):
			set := token.NewFileSet()
			parsed, err := parser.ParseFile(set, path, nil, parser.SkipObjectResolution)
			if err != nil {
				return fmt.Errorf("parse %s: %w", path, err)
			}
			files = append(files, file{path: path, set: set, ast: parsed, dir: filepath.Dir(path)})
		}
		return nil
	})
	return files, sqlFiles, err
}

func relative(module, path string) string {
	if rel, err := filepath.Rel(filepath.Dir(filepath.Dir(module)), path); err == nil {
		return rel
	}
	return path
}

// literal is one string literal and where it stands: in a function (fn), or in a top-level const or
// var spec of the name decl.
type literal struct {
	value    string
	position token.Position
	fn       *ast.FuncDecl
	decl     string
}

func literals(f file) []literal {
	var found []literal
	add := func(node ast.Node, fn *ast.FuncDecl, decl string) {
		ast.Inspect(node, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, err := strconv.Unquote(lit.Value)
			if err != nil {
				value = lit.Value
			}
			found = append(found, literal{value: value, position: f.set.Position(lit.Pos()), fn: fn, decl: decl})
			return true
		})
	}
	for _, decl := range f.ast.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			add(d, d, "")
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				names := make([]string, len(value.Names))
				for at, name := range value.Names {
					names[at] = name.Name
				}
				add(value, nil, strings.Join(names, ", "))
			}
		}
	}
	return found
}

func funcName(fn *ast.FuncDecl) string {
	if fn.Recv != nil && len(fn.Recv.List) == 1 {
		var receiver string
		switch t := fn.Recv.List[0].Type.(type) {
		case *ast.StarExpr:
			if ident, ok := t.X.(*ast.Ident); ok {
				receiver = "*" + ident.Name
			}
		case *ast.Ident:
			receiver = t.Name
		}
		return "(" + receiver + ")." + fn.Name.Name
	}
	return fn.Name.Name
}

// takesLock is whether fn names lockSearchItemsQuery or holds the lock's text, or calls a function
// whose name says it locks search_items.
func takesLock(fn *ast.FuncDecl) bool {
	locks := false
	ast.Inspect(fn, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.Ident:
			if node.Name == "lockSearchItemsQuery" || strings.Contains(strings.ToLower(node.Name), "locksearchitems") {
				locks = true
			}
		case *ast.BasicLit:
			if strings.Contains(node.Value, lockText) {
				locks = true
			}
		}
		return !locks
	})
	return locks
}

// user is a function that names an identifier, and where it is declared.
type user struct {
	fn *ast.FuncDecl
	at token.Position
}

// users are the functions of the same package directory that name ident.
func users(files []file, dir, ident string) []user {
	var found []user
	for _, f := range files {
		if f.dir != dir {
			continue
		}
		for _, decl := range f.ast.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			uses := false
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && id.Name == ident {
					uses = true
				}
				return !uses
			})
			if uses {
				found = append(found, user{fn: fn, at: f.set.Position(fn.Pos())})
			}
		}
	}
	return found
}

func snippet(sql string) string {
	text := strings.Join(strings.Fields(sql), " ")
	if len(text) > 400 {
		return text[:400] + "…"
	}
	return text
}

// holder is a function that holds a write of search_items, whether it takes the search_items lock
// itself, and, where it does not, the functions of its package that call it, each read the same way
// to three calls deep.
type holder struct {
	Function string   `json:"function"`
	At       string   `json:"at"`
	Locks    bool     `json:"takes_the_search_items_lock"`
	CalledBy []holder `json:"called_by,omitempty"`
}

func holderOf(files []file, dir string, use user, module string, depth int) holder {
	held := holder{Function: funcName(use.fn), At: fmt.Sprintf("%s:%d", relative(module, use.at.Filename), use.at.Line), Locks: takesLock(use.fn)}
	if held.Locks || depth == 3 {
		return held
	}
	for _, caller := range users(files, dir, use.fn.Name.Name) {
		if caller.fn != use.fn {
			held.CalledBy = append(held.CalledBy, holderOf(files, dir, caller, module, depth+1))
		}
	}
	return held
}

func searchItemsWriters(files []file, emit func(map[string]any), module string) {
	for _, f := range files {
		for _, lit := range literals(f) {
			match := writesSearchItems.FindString(lit.value)
			if match == "" {
				continue
			}
			line := map[string]any{"fact": "search_items writer", "at": fmt.Sprintf("%s:%d", relative(module, lit.position.Filename), lit.position.Line),
				"statement": snippet(lit.value), "write": strings.Join(strings.Fields(match), " ")}
			var holders []holder
			if lit.fn != nil {
				holders = append(holders, holderOf(files, f.dir, user{fn: lit.fn, at: f.set.Position(lit.fn.Pos())}, module, 0))
			} else {
				line["declared_as"] = lit.decl
				for _, name := range strings.Split(lit.decl, ", ") {
					for _, use := range users(files, f.dir, name) {
						holders = append(holders, holderOf(files, f.dir, use, module, 0))
					}
				}
			}
			line["held_by"] = holders
			emit(line)
		}
	}
}

func termTableReferences(files []file, emit func(map[string]any), module string) {
	for _, f := range files {
		for _, lit := range literals(f) {
			tables := termTables.FindAllString(lit.value, -1)
			if len(tables) == 0 {
				continue
			}
			slices.Sort(tables)
			where := lit.decl
			if lit.fn != nil {
				where = funcName(lit.fn)
			}
			emit(map[string]any{"fact": "search_term_stats or search_term_totals named", "at": fmt.Sprintf("%s:%d", relative(module, lit.position.Filename), lit.position.Line),
				"in": where, "tables": slices.Compact(tables), "writes": writesTermTables.MatchString(lit.value), "statement": snippet(lit.value)})
		}
	}
}

// workerSettings lists each place that sets SearchItemsWorkerRuns, with the value: a search drains
// the queue itself, which writes search_items, only where it is false.
func workerSettings(files []file, emit func(map[string]any), module string) {
	line := func(f file, at token.Pos, value ast.Expr) {
		position := f.set.Position(at)
		source, err := os.ReadFile(position.Filename)
		from, to := f.set.Position(value.Pos()).Offset, f.set.Position(value.End()).Offset
		text := "unread"
		if err == nil && to <= len(source) {
			text = string(source[from:to])
		}
		emit(map[string]any{"fact": "SearchItemsWorkerRuns set", "to": text, "at": fmt.Sprintf("%s:%d", relative(module, position.Filename), position.Line)})
	}
	for _, f := range files {
		ast.Inspect(f.ast, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.KeyValueExpr:
				if key, ok := node.Key.(*ast.Ident); ok && key.Name == "SearchItemsWorkerRuns" {
					line(f, node.Pos(), node.Value)
				}
			case *ast.AssignStmt:
				for at, left := range node.Lhs {
					if field, ok := left.(*ast.SelectorExpr); ok && field.Sel.Name == "SearchItemsWorkerRuns" && at < len(node.Rhs) {
						line(f, node.Pos(), node.Rhs[at])
					}
				}
			}
			return true
		})
	}
}

// projectColumns are the columns that decide the project of an item of search_items, by table, as
// cb-keyword-upkeep names them.
var projectColumns = map[string][]string{
	"issues":    {"project_key", "key"},
	"artifacts": {"project_key", "session_id"},
	"comments":  {"issue_key", "artifact_id"},
	"asks":      {"issue_key", "artifact_id", "block_artifact_id"},
	"messages":  {"issue_key"},
	"projects":  {"key"},
}

const (
	projectTables = `(issues|artifacts|comments|asks|messages|projects)`
	// builtPart stands in a joined statement for a part that is no string literal.
	builtPart = "‹built›"
)

var (
	updatesProjectTable = regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?(?:public\.)?` + projectTables + `\b(?:\s+(?:as\s+)?\w+)?\s+set\b`)
	updatesBuiltTable   = regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?(?:` + builtPart + `|%s)(?:\s+(?:as\s+)?\w+)?\s+set\b`)
	insertsProjectTable = regexp.MustCompile(`(?is)\b(?:insert\s+into|merge\s+into)\s+(?:public\.)?` + projectTables + `\b`)
	conflictUpdate      = regexp.MustCompile(`(?is)\bdo\s+update\s+set\b`)
	setListEnd          = regexp.MustCompile(`(?i)\b(?:where|from|returning)\b|;`)
	builtInSet          = regexp.MustCompile(builtPart + `|%[a-z]`)
)

// joined are the string expressions of a file, each concatenation as one text in which builtPart
// stands for a part that is no literal, with where each stands.
func joined(f file) []literal {
	var found []literal
	var flat func(ast.Expr) (string, bool)
	flat = func(e ast.Expr) (string, bool) {
		switch x := e.(type) {
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if value, err := strconv.Unquote(x.Value); err == nil {
					return value, true
				}
			}
		case *ast.ParenExpr:
			return flat(x.X)
		case *ast.BinaryExpr:
			if x.Op == token.ADD {
				left, l := flat(x.X)
				right, r := flat(x.Y)
				return left + right, l || r
			}
		}
		return builtPart, false
	}
	for _, decl := range f.ast.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		ast.Inspect(decl, func(n ast.Node) bool {
			e, ok := n.(ast.Expr)
			if !ok {
				return true
			}
			switch e.(type) {
			case *ast.BasicLit, *ast.BinaryExpr:
			default:
				return true
			}
			text, literalPart := flat(e)
			if !literalPart {
				return true
			}
			found = append(found, literal{value: text, position: f.set.Position(e.Pos()), fn: fn})
			return false
		})
	}
	return found
}

// setColumns are the columns of table that decide a project and that the set list at the head of
// rest assigns, and whether a part of that list is built at run time, so that no text here shows it.
func setColumns(table, rest string) (columns []string, built bool) {
	list := rest
	if end := setListEnd.FindStringIndex(list); end != nil {
		list = list[:end[0]]
	}
	for _, column := range projectColumns[table] {
		if regexp.MustCompile(`(?is)(?:^|[,(])\s*(?:\w+\.)?` + column + `\s*(?:=|,[^=]*\)\s*=|\)\s*=)`).MatchString(list) {
			columns = append(columns, column)
		}
	}
	return columns, builtInSet.MatchString(list) || strings.TrimSpace(list) == ""
}

// projectWriters lists each statement that writes a column of projectColumns: an update or an upsert
// that assigns one, which could move an item; an update whose set list or table is built at run time,
// which must be read; and an insert, which makes a new row and moves none. It also lists each call of a
// function named set, or with a name that ends in Set or Column, whose first string names such a column.
func projectWriters(files []file, emit func(map[string]any), module string) {
	for _, f := range files {
		in := func(lit literal) string {
			if lit.fn == nil {
				return "a declaration"
			}
			return funcName(lit.fn)
		}
		line := func(lit literal, how, table string, columns []string) {
			emit(map[string]any{"fact": "a column that decides an item's project written", "how": how, "table": table, "columns": columns,
				"at": fmt.Sprintf("%s:%d", relative(module, lit.position.Filename), lit.position.Line), "in": in(lit), "statement": snippet(lit.value)})
		}
		for _, lit := range joined(f) {
			for _, at := range updatesProjectTable.FindAllStringSubmatchIndex(lit.value, -1) {
				table := strings.ToLower(lit.value[at[2]:at[3]])
				if columns, built := setColumns(table, lit.value[at[1]:]); len(columns) > 0 {
					line(lit, "update", table, columns)
				} else if built {
					line(lit, "update whose set list is built at run time", table, nil)
				}
			}
			for _, at := range updatesBuiltTable.FindAllStringIndex(lit.value, -1) {
				var writes []string
				built := false
				for _, table := range slices.Sorted(maps.Keys(projectColumns)) {
					columns, listBuilt := setColumns(table, lit.value[at[1]:])
					writes, built = append(writes, columns...), listBuilt
				}
				slices.Sort(writes)
				how := "update of a table named at run time"
				if built {
					how += ", part of its set list too"
				}
				line(lit, how, "", slices.Compact(writes))
			}
			for _, at := range insertsProjectTable.FindAllStringSubmatchIndex(lit.value, -1) {
				table, rest := strings.ToLower(lit.value[at[2]:at[3]]), lit.value[at[1]:]
				line(lit, "insert of a new row", table, nil)
				if conflict := conflictUpdate.FindStringIndex(rest); conflict != nil {
					if columns, built := setColumns(table, rest[conflict[1]:]); len(columns) > 0 {
						line(lit, "upsert", table, columns)
					} else if built {
						line(lit, "upsert whose set list is built at run time", table, nil)
					}
				}
			}
		}
		for _, decl := range f.ast.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				var name string
				switch callee := call.Fun.(type) {
				case *ast.Ident:
					name = callee.Name
				case *ast.SelectorExpr:
					name = callee.Sel.Name
				}
				if name != "set" && !strings.HasSuffix(name, "Set") && !strings.HasSuffix(name, "Column") {
					return true
				}
				if first, ok := call.Args[0].(*ast.BasicLit); ok && first.Kind == token.STRING {
					value, _ := strconv.Unquote(first.Value)
					column := strings.Fields(value + " ")
					for _, table := range slices.Sorted(maps.Keys(projectColumns)) {
						if len(column) > 0 && slices.Contains(projectColumns[table], strings.TrimSuffix(column[0], "=")) {
							line(literal{value: value, position: f.set.Position(call.Pos()), fn: fn}, "a call of "+name, table, column[:1])
						}
					}
				}
				return true
			})
		}
	}
}

func callers(files []file, emit func(map[string]any), module, fact string, names []string) {
	for _, f := range files {
		for _, decl := range f.ast.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var name string
				switch callee := call.Fun.(type) {
				case *ast.Ident:
					name = callee.Name
				case *ast.SelectorExpr:
					name = callee.Sel.Name
				}
				if slices.Contains(names, name) {
					position := f.set.Position(call.Pos())
					emit(map[string]any{"fact": fact, "calls": name,
						"at": fmt.Sprintf("%s:%d", relative(module, position.Filename), position.Line), "in": funcName(fn)})
				}
				return true
			})
		}
	}
}

func declarations(files []file, emit func(map[string]any), module string) {
	found := map[string]bool{}
	for _, f := range files {
		for _, decl := range f.ast.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if slices.Contains(named, d.Name.Name) {
					found[d.Name.Name] = true
					position := f.set.Position(d.Pos())
					emit(map[string]any{"fact": "declaration", "name": funcName(d), "kind": "func",
						"at":                      fmt.Sprintf("%s:%d-%d", relative(module, position.Filename), position.Line, f.set.Position(d.End()).Line),
						"keyword_trigger_columns": triggerColumns(position, f.set.Position(d.End()))})
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for at, name := range value.Names {
						if !slices.Contains(named, name.Name) {
							continue
						}
						found[name.Name] = true
						position := f.set.Position(name.Pos())
						line := map[string]any{"fact": "declaration", "name": name.Name, "kind": d.Tok.String(),
							"at":                      fmt.Sprintf("%s:%d-%d", relative(module, position.Filename), position.Line, f.set.Position(value.End()).Line),
							"keyword_trigger_columns": triggerColumns(position, f.set.Position(value.End()))}
						if at < len(value.Values) {
							if lit, ok := value.Values[at].(*ast.BasicLit); ok && lit.Kind == token.STRING {
								if text, err := strconv.Unquote(lit.Value); err == nil {
									line["text"] = text
								}
							}
						}
						emit(line)
					}
				}
			}
		}
	}
	for _, name := range named {
		if !found[name] {
			emit(map[string]any{"fact": "declaration", "name": name, "kind": "none", "at": "declared in no Go file of the module but tests"})
		}
	}
}

var triggerColumn = regexp.MustCompile(`\b(issues|i|comments|c|asks|k|messages|m|document_search|ds|d)\.search\b|\btitle_lexemes\b|\bdocument_search\b`)

// triggerColumns are the names of the keyword triggers' columns and tables that a declaration's source holds.
func triggerColumns(from, to token.Position) []string {
	source, err := os.ReadFile(from.Filename)
	if err != nil || to.Offset > len(source) {
		return []string{"unread"}
	}
	found := triggerColumn.FindAllString(string(source[from.Offset:to.Offset]), -1)
	slices.Sort(found)
	return slices.Compact(found)
}

func sqlWriters(paths []string, emit func(map[string]any), module string) {
	for _, path := range paths {
		body, err := os.ReadFile(path)
		if err != nil {
			emit(map[string]any{"fact": "sql file unread", "at": relative(module, path), "error": err.Error()})
			continue
		}
		text := string(body)
		for _, at := range writesSearchItems.FindAllStringIndex(text, -1) {
			line := 1 + strings.Count(text[:at[0]], "\n")
			emit(map[string]any{"fact": "search_items writer in SQL", "at": fmt.Sprintf("%s:%d", relative(module, path), line),
				"write": strings.Join(strings.Fields(text[at[0]:at[1]]), " "), "file_holds_the_lock_text": strings.Contains(text, lockText)})
		}
	}
}

func architecture(path string, emit func(map[string]any), module string) {
	handle, err := os.Open(path)
	if err != nil {
		emit(map[string]any{"fact": "ARCHITECTURE.md unread", "error": err.Error()})
		return
	}
	defer handle.Close()
	scanner := bufio.NewScanner(handle)
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	number := 0
	for scanner.Scan() {
		number++
		if architectureLines.MatchString(scanner.Text()) {
			emit(map[string]any{"fact": "ARCHITECTURE.md line", "at": fmt.Sprintf("%s:%d", relative(module, path), number), "text": scanner.Text()})
		}
	}
	if err := scanner.Err(); err != nil {
		emit(map[string]any{"fact": "ARCHITECTURE.md unread", "error": err.Error()})
	}
}

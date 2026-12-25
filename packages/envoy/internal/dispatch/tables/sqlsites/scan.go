// Package sqlsites finds the SQL that Dispatch's Go code runs and the rules of SQL placement and table
// ownership that each site breaks.
package sqlsites

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const envoyDir = "packages/envoy"

const (
	placeRule   = "place"
	dynamicRule = "dynamic"
	ownerRule   = "owner"
)

type recordLoader func(fs.FS) (*tables.Set, error)

// Scanner inspects type-checked files using the repository's table records and
// module claims. It is shared by the analyzer and the baseline command.
type Scanner struct {
	root      string
	tables    *tables.Set
	functions map[string][]string
}

func NewScanner(root string) (*Scanner, error) { return newScanner(root, tables.Load) }

func newScanner(root string, load recordLoader) (*Scanner, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	set, err := load(os.DirFS(root))
	if err != nil {
		return nil, fmt.Errorf("load table records and module claims from %s: %w", root, err)
	}
	return &Scanner{root: root, tables: set, functions: set.FunctionWrites()}, nil
}

// FunctionBaseline reports schema functions that write another owner's table.
func (s *Scanner) FunctionBaseline() tables.Baseline {
	b := make(tables.Baseline)
	for name, writes := range s.functions {
		for _, table := range writes {
			if s.tables.Records[table].Owner != s.tables.FunctionOwners[name] {
				key := tables.BaselineKey{Rule: ownerRule, Holder: tables.Holder{Kind: "function", Name: name}}
				a := b[key]
				a.Writes = append(a.Writes, table)
				b[key] = a
			}
		}
	}
	return b
}

// Statement is one constant PostgreSQL statement at a source location.
type Statement struct {
	Position token.Position
	Holder   tables.Holder
	SQL      string
}

type finding struct {
	pos    token.Pos
	key    tables.BaselineKey
	writes []string
	detail string
}

// ScanResult groups a package's violations and, if requested, its SQL text.
// Package is relative to packages/envoy and empty if no file was in scope.
type ScanResult struct {
	Package    string
	Statements []Statement
	findings   []finding
}

// Baseline counts violating sites per holder and rule and lists their writes.
func (r ScanResult) Baseline() tables.Baseline {
	b := make(tables.Baseline)
	for _, f := range r.findings {
		a := b[f.key]
		a.Sites++
		for _, name := range f.writes {
			a.Writes = addName(a.Writes, name)
		}
		b[f.key] = a
	}
	for _, a := range b {
		slices.Sort(a.Writes)
	}
	return b
}

type scopedFile struct {
	file       *ast.File
	owner, dir string
	store      bool
}

func (s *Scanner) scope(fset *token.FileSet, files []*ast.File) ([]scopedFile, error) {
	var scoped []scopedFile
	for _, file := range files {
		name, err := fsRel(s.root, fset.PositionFor(file.Pos(), false).Filename)
		if err != nil {
			return nil, err
		}
		if !strings.HasPrefix(name, envoyDir+"/") || strings.HasSuffix(name, "_test.go") || tables.IsTestSupport(path.Dir(name)) {
			continue
		}
		owner, err := s.tables.ModuleOf(name)
		if err != nil {
			return nil, fmt.Errorf("module of %s: %w", name, err)
		}
		if owner != "" {
			scoped = append(scoped, scopedFile{file: file, owner: owner, dir: path.Dir(name), store: tables.IsStoreFile(name)})
		}
	}
	return scoped, nil
}

func fsRel(root, file string) (string, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	name, err := filepath.Rel(root, abs)
	return filepath.ToSlash(name), err
}

// Scan inspects only files held by a module, excluding tests and test support.
func (s *Scanner) Scan(fset *token.FileSet, files []*ast.File, info *types.Info, list bool) (ScanResult, error) {
	var result ScanResult
	scoped, err := s.scope(fset, files)
	if err != nil || len(scoped) == 0 {
		return result, err
	}
	result.Package = strings.TrimPrefix(scoped[0].dir, envoyDir+"/")
	if result.Package == envoyDir {
		result.Package = "."
	}
	cache := map[string]*sqlDetails{}
	for _, file := range scoped {
		if file.dir != scoped[0].dir {
			return result, fmt.Errorf("package spans directories %s and %s", scoped[0].dir, file.dir)
		}
		for _, decl := range file.file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				holder := methodHolder(decl, info)
				s.walk(fset, info, decl.Body, file, holder, cache, list, &result)
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					if val, ok := spec.(*ast.ValueSpec); ok {
						for i, expr := range val.Values {
							holder := tables.Holder{Kind: "decl", Name: val.Names[i].Name}
							s.walk(fset, info, expr, file, holder, cache, list, &result)
						}
					}
				}
			}
		}
	}
	return result, nil
}

func methodHolder(decl *ast.FuncDecl, info *types.Info) tables.Holder {
	name := decl.Name.Name
	if fn, ok := info.Defs[decl.Name].(*types.Func); ok && fn.Signature().Recv() != nil {
		name = qualifiedType(fn.Signature().Recv().Type()).name + "." + name
	}
	return tables.Holder{Kind: "func", Name: name}
}

func constantText(info *types.Info, expr ast.Expr) (string, bool) {
	val := info.Types[expr].Value
	if val != nil && val.Kind() == constant.String {
		return constant.StringVal(val), true
	}
	return "", false
}

func identifierName(info *types.Info, expr ast.Expr) (string, bool) {
	expr = ast.Unparen(expr)
	// A conversion from a slice literal has the same constant elements as an
	// Identifier literal. A slice variable is not constant, even if initialized
	// from such a literal: its elements can be changed before CopyFrom.
	if conversion, ok := expr.(*ast.CallExpr); ok && len(conversion.Args) == 1 && info.Types[conversion.Fun].IsType() {
		expr = ast.Unparen(conversion.Args[0])
	}
	literal, ok := expr.(*ast.CompositeLit)
	if !ok || len(literal.Elts) < 1 || len(literal.Elts) > 3 {
		return "", false
	}
	var parts [3]string
	for i, element := range literal.Elts {
		// PostgreSQL names are ordered parts; keyed slice initializers can
		// leave holes and aren't a constant identifier we interpret here.
		s, ok := constantText(info, element)
		if !ok || s == "" {
			return "", false
		}
		parts[i] = s
	}
	return tableName(parts[:len(literal.Elts)]), true
}

func (s *Scanner) walk(fset *token.FileSet, info *types.Info, root ast.Node, file scopedFile, holder tables.Holder, cache map[string]*sqlDetails, list bool, result *ScanResult) {
	parse := func(text string) *sqlDetails {
		d := cache[text]
		if d == nil {
			d = parseSQL(text, s.functions, list)
			cache[text] = d
		}
		return d
	}
	var inspect func(ast.Node) bool
	visit := func(pos token.Pos, d *sqlDetails) {
		if list {
			position := fset.PositionFor(pos, false)
			for _, text := range d.statements {
				result.Statements = append(result.Statements, Statement{position, holder, text})
			}
		}
		s.check(file, holder, pos, d, result)
	}
	inspect = func(n ast.Node) bool {
		if n == nil {
			return true
		}
		if call, ok := n.(*ast.CallExpr); ok {
			if arg, ok := watchedCall(info, call); ok && arg.index < len(call.Args) {
				expr := call.Args[arg.index]
				var consumed ast.Expr
				switch arg.kind {
				case batchArg:
					// Queue/QueueBuilt are checked where they put SQL into the batch.
					visit(call.Pos(), &sqlDetails{})
				case identifierArg:
					if table, ok := identifierName(info, expr); ok {
						consumed = expr
						visit(call.Pos(), &sqlDetails{firstTable: table, writes: []string{table}})
					} else {
						visit(call.Pos(), &sqlDetails{unreadable: "CopyFrom needs a constant pgx.Identifier"})
					}
				case statementArg:
					if text, ok := constantText(info, expr); ok {
						consumed = expr
						visit(call.Pos(), parse(text))
					} else {
						visit(call.Pos(), &sqlDetails{unreadable: "SQL argument is not a compile-time string constant"})
					}
				}
				// Don't count a SQL argument as both a constant and a call.
				// The receiver and other arguments may contain SQL of their own.
				if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
					ast.Inspect(sel.X, inspect)
				}
				for _, expr := range call.Args {
					if expr != consumed {
						ast.Inspect(expr, inspect)
					}
				}
				return false
			}
		}
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if _, watched := watchedSelection(info.Selections[sel]); watched {
				detail := fmt.Sprintf("module %q: SQL method %s taken as a value", file.owner, sel.Sel.Name)
				key := tables.BaselineKey{Rule: dynamicRule, Holder: holder}
				result.findings = append(result.findings, finding{pos: sel.Pos(), key: key, detail: detail})
			}
		}
		if expr, ok := n.(ast.Expr); ok {
			if text, ok := constantText(info, expr); ok {
				if standaloneKeyword.MatchString(text) {
					if d := parse(text); d.standalone {
						visit(expr.Pos(), d)
					}
				}
				return false // The whole constant counts, not its concatenated parts.
			}
		}
		return true
	}
	ast.Inspect(root, inspect)
}

func (s *Scanner) check(file scopedFile, holder tables.Holder, pos token.Pos, d *sqlDetails, result *ScanResult) {
	add := func(rule, detail string, writes []string) {
		result.findings = append(result.findings, finding{pos, tables.BaselineKey{Rule: rule, Holder: holder}, writes, detail})
	}
	unreadable := d.unreadable
	if d.parseErr != nil {
		unreadable = fmt.Sprintf("cannot parse SQL argument: %v", d.parseErr)
	}
	writes := d.writes
	var foreign []string
	for _, table := range d.writes {
		if !baselineTable(table) {
			unreadable = fmt.Sprintf("table %q cannot be represented in the SQL baseline", table)
			if len(writes) == len(d.writes) {
				writes = slices.DeleteFunc(slices.Clone(d.writes), func(name string) bool { return !baselineTable(name) })
			}
		} else if record, ok := s.tables.Records[table]; !ok {
			unreadable = fmt.Sprintf("write target %q has no table record", table)
		} else if record.Owner != file.owner {
			foreign = append(foreign, fmt.Sprintf("table %q (owner %q)", table, record.Owner))
		}
	}
	if !file.store && !s.readerAllowed(file.dir, d) {
		owner := file.owner
		var table string
		if d.firstTable != "" {
			if record, ok := s.tables.Records[d.firstTable]; ok {
				owner = record.Owner
				table = fmt.Sprintf(" on table %q (owner %q)", d.firstTable, owner)
			} else {
				table = fmt.Sprintf(" on table %q", d.firstTable)
			}
		}
		place := strings.Join(s.tables.StorePackages(owner), ", ")
		if place == "" {
			store, note := tables.StorePlace(owner)
			place = store + " (claim it in " + note + ")"
		}
		add(placeRule, fmt.Sprintf("module %q uses SQL%s outside a store; move it to %s", file.owner, table, place), writes)
	}
	if unreadable != "" {
		add(dynamicRule, fmt.Sprintf("module %q: %s", file.owner, unreadable), writes)
	}
	if len(foreign) > 0 {
		add(ownerRule, fmt.Sprintf("module %q writes %s", file.owner, strings.Join(foreign, ", ")), writes)
	}
}

func baselineTable(name string) bool {
	return !strings.ContainsRune(name, ',') && !strings.ContainsFunc(name, unicode.IsSpace)
}

func (s *Scanner) readerAllowed(dir string, d *sqlDetails) bool {
	if !d.readOnly || d.unreadable != "" || len(d.writes) != 0 || len(d.reads) == 0 {
		return false
	}
	for _, table := range d.reads {
		if !slices.ContainsFunc(s.tables.Records[table].Readers, func(r tables.Reader) bool { return r.Package == dir }) {
			return false
		}
	}
	return true
}

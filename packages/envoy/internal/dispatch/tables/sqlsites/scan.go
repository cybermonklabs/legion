// Package sqlsites reads SQL sites from type-checked Dispatch Go files.
package sqlsites

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const (
	envoyDir      = "packages/envoy"
	clickHouseDir = envoyDir + "/internal/dispatch/telemetry"
)

const (
	placeRule   = "place"
	importRule  = "import"
	dynamicRule = "dynamic"
	ownerRule   = "owner"
)

type Scanner struct {
	root      string
	set       *tables.Set
	functions map[string][]string
}

func New(root string, set *tables.Set) *Scanner {
	return &Scanner{root: root, set: set, functions: set.FunctionWrites()}
}

func (s *Scanner) FunctionBaseline() tables.Baseline {
	b := tables.Baseline{}
	for name, writes := range s.functions {
		for _, table := range writes {
			if s.set.Records[table].Owner != s.set.FunctionOwners[name] {
				key := tables.BaselineKey{Rule: ownerRule, Holder: tables.Holder{Kind: "function", Name: name}}
				a := b[key]
				a.Writes = append(a.Writes, table)
				b[key] = a
			}
		}
	}
	return b
}

type Site struct {
	Position token.Position
	Key      tables.BaselineKey
	Writes   []string
	Detail   string
}

type ScanResult struct {
	Dir      string
	Files    []string
	Sites    []Site
	SQLSites int
}

func (r ScanResult) Baseline() tables.Baseline {
	b := tables.Baseline{}
	for _, site := range r.Sites {
		a := b[site.Key]
		a.Sites++
		for _, table := range site.Writes {
			a.Writes = addName(a.Writes, table)
		}
		b[site.Key] = a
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
		name, err := filepath.Rel(s.root, fset.PositionFor(file.Pos(), false).Filename)
		if err != nil {
			return nil, err
		}
		name = filepath.ToSlash(name)
		if !strings.HasPrefix(name, envoyDir+"/") || strings.HasSuffix(name, "_test.go") || tables.IsTestSupport(path.Dir(name)) {
			continue
		}
		owner, err := s.set.ModuleOf(name)
		if err != nil {
			return nil, fmt.Errorf("module of %s: %w", name, err)
		}
		if owner != "" {
			scoped = append(scoped, scopedFile{file, owner, path.Dir(name), tables.IsStoreFile(name)})
		}
	}
	return scoped, nil
}

func (s *Scanner) Scan(fset *token.FileSet, files []*ast.File, info *types.Info) (ScanResult, error) {
	var result ScanResult
	scoped, err := s.scope(fset, files)
	if err != nil || len(scoped) == 0 {
		return result, err
	}
	result.Dir = scoped[0].dir
	cache := map[string]*sqlDetails{}
	for _, file := range scoped {
		if file.dir != result.Dir {
			return result, fmt.Errorf("package spans directories %s and %s", result.Dir, file.dir)
		}
		position := fset.PositionFor(file.file.Pos(), false)
		name, err := filepath.Rel(s.root, position.Filename)
		if err != nil {
			return result, err
		}
		result.Files = append(result.Files, filepath.ToSlash(name))
		if !file.store && file.owner != "platform" {
			for _, spec := range file.file.Imports {
				name, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return result, err
				}
				if name == pgxPath || strings.HasPrefix(name, pgxPath+"/") {
					s.add(fset, &result, spec.Pos(), tables.BaselineKey{Rule: importRule, Holder: tables.Holder{Kind: "package", Name: "."}}, nil,
						fmt.Sprintf("module %q imports pgx outside a store; move the database code to %s", file.owner, s.store(file.owner)))
					break
				}
			}
		}
		for _, decl := range file.file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Body != nil {
					s.walk(fset, info, decl.Body, file, methodHolder(decl, info), cache, &result)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					if val, ok := spec.(*ast.ValueSpec); ok {
						for i, expr := range val.Values {
							name := val.Names[min(i, len(val.Names)-1)].Name
							s.walk(fset, info, expr, file, tables.Holder{Kind: "decl", Name: name}, cache, &result)
						}
					}
				}
			}
		}
	}
	return result, nil
}

func (s *Scanner) add(fset *token.FileSet, result *ScanResult, pos token.Pos, key tables.BaselineKey, writes []string, detail string) {
	position := fset.PositionFor(pos, false)
	name, err := filepath.Rel(s.root, position.Filename)
	if err == nil {
		position.Filename = filepath.ToSlash(name)
	}
	result.Sites = append(result.Sites, Site{position, key, writes, detail})
}

func methodHolder(decl *ast.FuncDecl, info *types.Info) tables.Holder {
	name := decl.Name.Name
	if fn, ok := info.Defs[decl.Name].(*types.Func); ok && fn.Signature().Recv() != nil {
		if recv := qualifiedType(fn.Signature().Recv().Type()).name; recv != "" {
			name = recv + "." + name
		}
	}
	return tables.Holder{Kind: "func", Name: name}
}

func constantText(info *types.Info, expr ast.Expr) (string, bool) {
	value := info.Types[expr].Value
	if value != nil && value.Kind() == constant.String {
		return constant.StringVal(value), true
	}
	return "", false
}

func identifierName(info *types.Info, expr ast.Expr) (string, bool) {
	expr = ast.Unparen(expr)
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 && info.Types[call.Fun].IsType() {
		expr = ast.Unparen(call.Args[0])
	}
	literal, ok := expr.(*ast.CompositeLit)
	if !ok || len(literal.Elts) < 1 || len(literal.Elts) > 3 {
		return "", false
	}
	var parts [3]string
	for i, element := range literal.Elts {
		text, ok := constantText(info, element)
		if !ok || text == "" {
			return "", false
		}
		parts[i] = text
	}
	return tableName(parts[:len(literal.Elts)]), true
}

func (s *Scanner) walk(fset *token.FileSet, info *types.Info, root ast.Node, file scopedFile, holder tables.Holder, cache map[string]*sqlDetails, result *ScanResult) {
	parse := func(text string) *sqlDetails {
		if cached := cache[text]; cached != nil {
			return cached
		}
		d := parseSQL(text, s.functions)
		cache[text] = d
		return d
	}
	visit := func(pos token.Pos, d *sqlDetails) { result.SQLSites++; s.check(fset, file, holder, pos, d, result) }
	judgedOpen := 0
	var inspect func(ast.Node) bool
	inspect = func(node ast.Node) bool {
		if node == nil {
			return true
		}
		if call, ok := node.(*ast.CallExpr); ok {
			if arg, ok := watchedCall(info, call); ok && arg.Index < len(call.Args) {
				expr := call.Args[arg.Index]
				var consumed, open ast.Expr
				switch arg.Kind {
				case PreparedNameArgument, PreparedStatementArgument:
					consumed = expr
				case BatchArgument:
					visit(call.Pos(), &sqlDetails{})
				case IdentifierArgument:
					if table, ok := identifierName(info, expr); ok {
						consumed = expr
						visit(call.Pos(), &sqlDetails{firstTable: table, writes: []string{table}})
					} else {
						visit(call.Pos(), &sqlDetails{unreadable: "CopyFrom needs a constant pgx.Identifier"})
					}
				case StatementArgument:
					if text, ok := constantText(info, expr); ok {
						consumed = expr
						visit(call.Pos(), parse(text))
					} else {
						open = expr
						visit(call.Pos(), &sqlDetails{unreadable: "SQL argument is not a compile-time string constant"})
					}
				}
				if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok {
					ast.Inspect(sel.X, inspect)
				}
				for _, other := range call.Args {
					switch other {
					case consumed:
					case open:
						judgedOpen++
						ast.Inspect(other, inspect)
						judgedOpen--
					default:
						ast.Inspect(other, inspect)
					}
				}
				return false
			}
		}
		if sel, ok := node.(*ast.SelectorExpr); ok {
			if argument, watched := watchedSelection(info.Selections[sel]); watched &&
				argument.Kind != PreparedNameArgument && argument.Kind != PreparedStatementArgument {
				result.SQLSites++
				s.add(fset, result, sel.Pos(), tables.BaselineKey{Rule: dynamicRule, Holder: holder}, nil,
					fmt.Sprintf("module %q: SQL method %s taken as a value; call it with constant SQL", file.owner, sel.Sel.Name))
			}
		}
		if expr, ok := node.(ast.Expr); ok {
			if text, ok := constantText(info, expr); ok {
				if file.dir != clickHouseDir && standaloneKeyword.MatchString(text) {
					if d := parse(text); d.standalone {
						visit(expr.Pos(), d)
					} else if judgedOpen == 0 && d.parseErr != nil && opensStatement(text) {
						visit(expr.Pos(), &sqlDetails{firstTable: s.firstTable(text), firstOffset: -1, unreadable: "the text holds only a part of its statement"})
					}
				}
				return false
			}
		}
		return true
	}
	ast.Inspect(root, inspect)
}

func (s *Scanner) firstTable(text string) string {
	for _, match := range relationName.FindAllStringSubmatch(text, -1) {
		if name := strings.ToLower(match[1]); s.set.Records[name].Owner != "" {
			return name
		}
	}
	return ""
}

func (s *Scanner) store(owner string) string {
	if stores := s.set.StorePackages(owner); len(stores) > 0 {
		return strings.Join(stores, ", ")
	}
	store, note := tables.StorePlace(owner)
	return store + " (claim it in " + note + ")"
}

func (s *Scanner) check(fset *token.FileSet, file scopedFile, holder tables.Holder, pos token.Pos, d *sqlDetails, result *ScanResult) {
	add := func(rule, detail string, writes []string) {
		s.add(fset, result, pos, tables.BaselineKey{Rule: rule, Holder: holder}, writes, detail)
	}
	unreadable := d.unreadable
	if d.parseErr != nil {
		unreadable = fmt.Sprintf("cannot parse SQL argument: %v", d.parseErr)
	}
	writes := d.writes
	var foreign, owners []string
	for _, table := range d.writes {
		if strings.ContainsRune(table, ',') || strings.ContainsFunc(table, unicode.IsSpace) {
			unreadable = fmt.Sprintf("table %q cannot be represented in the SQL baseline", table)
			writes = slices.DeleteFunc(slices.Clone(writes), func(name string) bool { return name == table })
		} else if record, ok := s.set.Records[table]; !ok {
			unreadable = fmt.Sprintf("write target %q has no table record", table)
		} else if record.Owner != file.owner {
			foreign = append(foreign, table)
			owners = append(owners, fmt.Sprintf("table %q (owner %q; store %s)", table, record.Owner, s.store(record.Owner)))
		}
	}
	if !file.store && !s.readerAllowed(file.dir, d) {
		owner := file.owner
		target := ""
		if d.firstTable != "" {
			target = fmt.Sprintf(" on table %q", d.firstTable)
			if record, ok := s.set.Records[d.firstTable]; ok {
				owner = record.Owner
				target += fmt.Sprintf(" (owner %q)", owner)
			}
		}
		add(placeRule, fmt.Sprintf("module %q uses SQL%s outside a store; move it to %s", file.owner, target, s.store(owner)), writes)
	}
	if unreadable != "" {
		add(dynamicRule, fmt.Sprintf("module %q: %s; use SQL whose text and write targets are constant", file.owner, unreadable), writes)
	}
	if len(foreign) > 0 {
		add(ownerRule, fmt.Sprintf("module %q writes %s; move each write to its owner's store", file.owner, strings.Join(owners, ", ")), foreign)
	}
}

func (s *Scanner) readerAllowed(dir string, d *sqlDetails) bool {
	if !d.readOnly || d.unreadable != "" || d.parseErr != nil || len(d.writes) != 0 || len(d.reads) == 0 {
		return false
	}
	for _, table := range d.reads {
		if !slices.ContainsFunc(s.set.Records[table].Readers, func(r tables.Reader) bool { return r.Package == dir }) {
			return false
		}
	}
	return true
}

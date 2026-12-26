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
	"golang.org/x/tools/go/types/typeutil"
)

const envoyDir = "packages/envoy"

const (
	placeRule   = "place"
	importRule  = "import"
	dynamicRule = "dynamic"
	ownerRule   = "owner"
)

type Scanner struct {
	root            string
	set             *tables.Set
	functions       map[string][]string
	untypedRule     bool
	modules         []string
	pieceFacts      []pieceFact
	executedSQL     []string
	pieceCandidates map[token.Position]pieceSpan
}

func New(root string, set *tables.Set, rules ...string) *Scanner {
	return &Scanner{root: root, set: set, functions: set.FunctionWrites(), untypedRule: slices.Contains(rules, "untyped")}
}

// SelectModules limits scanned files to the named owners; no names selects all modules.
func (s *Scanner) SelectModules(modules ...string) {
	s.modules = slices.Clone(modules)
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
	Dir       string
	Files     []string
	Sites     []Site
	Inventory []StatementSite
	SQLSites  int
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
		if owner != "" && (len(s.modules) == 0 || slices.Contains(s.modules, owner)) {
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
	declarations := tables.ReadDeclarations(files, info)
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
					fn, _ := info.Defs[decl.Name].(*types.Func)
					s.walk(fset, info, declarations, decl.Body, fn, false, false, file, methodHolder(decl, info), cache, &result)
				}
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					if val, ok := spec.(*ast.ValueSpec); ok {
						for i, expr := range val.Values {
							name := val.Names[min(i, len(val.Names)-1)].Name
							holder := tables.Holder{Kind: "decl", Name: name}
							if _, typed := declarations.Resolve(expr); typed {
								s.typedStatement(fset, info, declarations, &result, file, holder, expr, expr.Pos(), "declaration")
							} else {
								obj := info.Defs[val.Names[min(i, len(val.Names)-1)]]
								incomplete := declarations.UsedByTypedDeclaration(obj) && !declarations.ConstantIsCompleteStatement(obj) || declarations.IsSQLPiece(obj)
								s.walk(fset, info, declarations, expr, nil, declarations.UsedByTypedDeclaration(obj), incomplete, file, holder, cache, &result)
							}
						}
					}
				}
			}
		}
	}
	s.collectPieceFacts(fset, declarations)
	s.FinishInventory(result.Inventory)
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

func (s *Scanner) walk(fset *token.FileSet, info *types.Info, declarations *tables.Declarations, root ast.Node, enclosing *types.Func, consumedConst, incompleteConst bool, file scopedFile, holder tables.Holder, cache map[string]*sqlDetails, result *ScanResult) {
	parse := func(text string) *sqlDetails {
		if cached := cache[text]; cached != nil {
			return cached
		}
		d := parseSQL(text, s.functions)
		cache[text] = d
		return d
	}
	visit := func(pos token.Pos, d *sqlDetails) {
		result.SQLSites++
		s.check(fset, file, holder, pos, d, result)
	}
	inventoryParts := map[ast.Expr]bool{}
	claimInventoryExpression := func(expression ast.Expr) {
		ast.Inspect(expression, func(node ast.Node) bool {
			if part, ok := node.(ast.Expr); ok {
				inventoryParts[part] = true
			}
			return true
		})
	}
	var inspect func(ast.Node) bool
	inspect = func(node ast.Node) bool {
		if node == nil {
			return true
		}
		if call, ok := node.(*ast.CallExpr); ok {
			if fn, ok := typeutil.Callee(info, call).(*types.Func); ok && fn.Pkg() != nil && fn.Pkg().Path() == storePath &&
				fn.Name() == "NewGenerated" && fn.Signature().Recv() == nil {
				for _, statement := range call.Args[1:] {
					s.typedStatement(fset, info, declarations, result, file, holder, statement, statement.Pos(), "execution")
					if _, nested := ast.Unparen(statement).(*ast.CallExpr); !nested {
						ast.Inspect(statement, inspect)
					}
				}
				if len(call.Args) > 0 {
					ast.Inspect(call.Args[0], inspect)
				}
				return false
			}
			if typedConstructor(info, call) {
				kind := "execution"
				if holder.Kind == "decl" && root == call {
					kind = "declaration"
				}
				s.typedStatement(fset, info, declarations, result, file, holder, call, call.Pos(), kind)
				return false
			}
			if argument, binding := generatedBinding(info, call); binding && qualifiedType(info.TypeOf(argument)) != (typeName{storePath, "Generated"}) {
				if s.untypedRule {
					s.add(fset, result, call.Pos(), tables.BaselineKey{Rule: "untyped", Holder: holder}, nil,
						fmt.Sprintf("module %q: generated Queries construction and WithTx require store.Generated, not a raw or classed transaction", file.owner))
				}
			}
			if arg, ok := watchedCall(info, call); ok && arg.Index >= 0 && arg.Index < len(call.Args) {
				expr := call.Args[arg.Index]
				var consumed ast.Expr
				if forwarded, ok := typedForwarding(info, root, enclosing, call, arg); ok {
					if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && sel.X != forwarded {
						ast.Inspect(sel.X, inspect)
					}
					for _, other := range call.Args {
						if other != forwarded {
							ast.Inspect(other, inspect)
						}
					}
					return false
				}
				switch arg.Kind {
				case ReceiverStatementArgument:
					receiver := executionReceiver(info, call)
					if receiver != nil {
						s.typedStatement(fset, info, declarations, result, file, holder, receiver, call.Pos(), "execution")
						consumed = receiver
					}
				case TypedStatementArgument:
					s.typedStatement(fset, info, declarations, result, file, holder, expr, call.Pos(), "execution")
					consumed = expr
				case ReceiverBatchArgument:
					visit(call.Pos(), &sqlDetails{})
				case PreparedNameArgument, PreparedStatementArgument:
					consumed = expr
					s.inventory(fset, result, file, holder, call.Pos(), "execution", "", "unsupported", "prepared execution refers to SQL declared elsewhere")
					s.untyped(fset, result, file, holder, call.Pos(), "prepared execution is not a declared store.Statement")
				case BatchArgument:
					visit(call.Pos(), &sqlDetails{})
					s.inventory(fset, result, file, holder, call.Pos(), "execution", "", "unsupported", "raw batch contents are inventoried at their queue sites")
					s.untyped(fset, result, file, holder, call.Pos(), "raw batch execution requires store.Batch")
				case IdentifierArgument:
					s.inventory(fset, result, file, holder, call.Pos(), "execution", "", "unsupported", "CopyFrom names a table rather than complete SQL")
					s.untyped(fset, result, file, holder, call.Pos(), "raw CopyFrom execution requires a declared store.Statement")
					if table, ok := identifierName(info, expr); ok {
						consumed = expr
						visit(call.Pos(), &sqlDetails{firstTable: table, writes: []string{table}})
					} else {
						visit(call.Pos(), &sqlDetails{unreadable: "CopyFrom needs a constant pgx.Identifier"})
					}
				case StatementArgument:
					s.untyped(fset, result, file, holder, call.Pos(), "raw SQL execution requires a package-level store.Statement")
					if text, ok := constantText(info, expr); ok {
						consumed = expr
						s.inventory(fset, result, file, holder, call.Pos(), inlineSQLKind(expr), text, "static", "")
						visit(call.Pos(), parse(text))
					} else {
						s.inventory(fset, result, file, holder, call.Pos(), "execution", sqlExpressionText(info, expr), "unresolved", "SQL argument is not a compile-time string constant: "+types.ExprString(expr))
						claimInventoryExpression(expr)
						s.executedSQL = append(s.executedSQL, declarations.SQLSymbols(expr)...)
						visit(call.Pos(), &sqlDetails{unreadable: "SQL argument is not a compile-time string constant"})
					}
				}
				if sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && sel.X != consumed {
					ast.Inspect(sel.X, inspect)
				}
				for _, other := range call.Args {
					if other != consumed {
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
				s.inventory(fset, result, file, holder, sel.Pos(), "execution", "", "unresolved", "SQL method is taken as a value")
				s.add(fset, result, sel.Pos(), tables.BaselineKey{Rule: dynamicRule, Holder: holder}, nil,
					fmt.Sprintf("module %q: SQL method %s taken as a value; call it with constant SQL", file.owner, sel.Sel.Name))
				s.untyped(fset, result, file, holder, sel.Pos(), "SQL method value must execute a declared store.Statement")
			}
		}
		if expr, ok := node.(ast.Expr); ok {
			if !inventoryParts[expr] {
				if text, builder := sqlBuilderExpression(info, expr, func(text string) bool {
					return standaloneKeyword.MatchString(text) && parse(text).standalone
				}); builder {
					kind := "inline"
					if holder.Kind == "decl" {
						kind = "declaration"
					}
					s.inventory(fset, result, file, holder, expr.Pos(), kind, text, "unresolved", "SQL is assembled by a nonconstant enclosing expression: "+types.ExprString(expr))
					claimInventoryExpression(expr)
				}
			}
			if text, ok := constantText(info, expr); ok {
				if standaloneKeyword.MatchString(text) {
					if d := parse(text); d.standalone {
						kind := "inline"
						if holder.Kind == "decl" {
							kind = "declaration"
						}
						status, detail := "static", ""
						if incompleteConst && consumedConst {
							status, detail = "unsupported", "constant supplies part of a declared statement rather than complete SQL"
						}
						if !inventoryParts[expr] {
							s.inventory(fset, result, file, holder, expr.Pos(), kind, text, status, detail)
							if status == "static" {
								if s.pieceCandidates == nil {
									s.pieceCandidates = map[token.Position]pieceSpan{}
								}
								s.pieceCandidates[s.position(fset, expr.Pos())] = pieceSpan{
									start: s.position(fset, expr.Pos()), end: s.position(fset, expr.End()).Offset,
								}
							}
						}
						if !consumedConst {
							s.untyped(fset, result, file, holder, expr.Pos(), "bare SQL string requires a package-level store.Statement")
						}
						if !consumedConst || !file.store {
							visit(expr.Pos(), d)
						}
					}
				}
				return false
			}
		}
		return true
	}
	ast.Inspect(root, inspect)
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

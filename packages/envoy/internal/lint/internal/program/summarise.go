package program

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/objectpath"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

const (
	AdvisoryPackage      = report.ModulePath + "/internal/dispatch/store/advisorystore"
	CopyLockTake         = "LockProjectCopies"
	registryStatement    = "Statement"
	registryTake         = "Take"
	registryRow          = "Row"
	graphstorePackage    = report.ModulePath + "/internal/dispatch/graphstore"
	DecisionBlockRefusal = "api.blockBoundError"
	DecisionBlockCheck   = "itemblocks.Check"
)

var takeSends = []string{"Exec", "PollTry", "Query", "Scan", "Try", "TryInExecMode"}

var (
	pendingRowWrite      = regexp.MustCompile(`\b(?:insert\s+into|delete\s+from|update)\s+doc_settlements_pending\b`)
	EventInsertStatement = regexp.MustCompile(`\binsert\s+into\s+events\b(?:[^.]|$)`)
)

var rawQueryReads = []string{"net/url.Query", "net/url.RawQuery", "net/http.FormValue", "net/http.Form", "net/http.ParseForm"}

var poolStatementMethods = []string{"Begin", "BeginFunc", "BeginTx", "CopyFrom", "Exec", "Query", "QueryRow", "SendBatch"}

var storeWriters = graphstoretest.WriteFunctions()

type builder struct {
	pass     *analysis.Pass
	fold     *sqltext.Result
	pkg      *Package
	sources  []*ast.File
	live     map[Ref]bool
	carriers map[Ref][]int
	nodes    []*node
	declared map[*types.Func]*node
	literals map[*ast.FuncLit]*node
	files    map[string]int
	places   map[*token.File]int
	refs     map[Ref]int
	strs     map[string]int
	ifaces   map[string]int
	encoder  *objectpath.Encoder
	fields   map[*types.Package]map[*types.Var]string
	writers  map[*types.TypeName]bool
}

func (b *builder) writer(typeName *types.TypeName) bool {
	if is, ok := b.writers[typeName]; ok {
		return is
	}
	set := types.NewMethodSet(types.NewPointer(typeName.Type()))
	is := true
	for _, method := range []string{"Header", "Write", "WriteHeader"} {
		if set.Lookup(nil, method) == nil {
			is = false
		}
	}
	b.writers[typeName] = is
	return is
}

type node struct {
	object                                  *types.Func
	body                                    *ast.BlockStmt
	at                                      token.Pos
	name                                    string
	receiver                                string
	declaring                               *node
	calls                                   []*call
	assigned                                map[int]bool
	uses                                    []parameterUse
	carries                                 map[int]bool
	interfaceMethods                        []string
	effects, handler, check, live, recorded bool
	index                                   int
	function                                Function
}

type call struct {
	expr       *ast.CallExpr
	flags      Flags
	first      int
	after      bitset
	names      target
	variable   *types.Var
	passed     []target
	passedAt   []int
	handed     []*types.Var
	handedAt   []int
	field      *types.Var
	live       bool
	unlockSend bool
	index      int
}

type target struct {
	node  *node
	fn    *types.Func
	iface *types.Func
	via   types.Type
}

func summarise(pass *analysis.Pass, closure map[string]*Package) *Package {
	b := &builder{
		pass:     pass,
		fold:     pass.ResultOf[sqltext.Analyzer].(*sqltext.Result),
		pkg:      &Package{Path: pass.Pkg.Path(), Name: pass.Pkg.Name()},
		live:     map[Ref]bool{},
		carriers: map[Ref][]int{},
		declared: map[*types.Func]*node{},
		literals: map[*ast.FuncLit]*node{},
		files:    map[string]int{},
		places:   map[*token.File]int{},
		refs:     map[Ref]int{},
		strs:     map[string]int{},
		ifaces:   map[string]int{},
		encoder:  new(objectpath.Encoder),
		fields:   map[*types.Package]map[*types.Var]string{},
		writers:  map[*types.TypeName]bool{},
	}
	for _, file := range pass.Files {
		name := pass.Fset.File(file.Pos()).Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if _, ok := report.SiteOf(pass, file.Package); ok {
			b.sources = append(b.sources, file)
		}
	}
	if len(b.sources) == 0 {
		return nil
	}
	for _, pkg := range closure {
		for index := range pkg.Functions {
			fn := &pkg.Functions[index]
			if fn.Name == "" {
				continue
			}
			ref := Ref{Path: pkg.Path, Name: fn.Name}
			b.live[ref] = holds(fn)
			if len(fn.Carries) > 0 {
				b.carriers[ref] = fn.Carries
			}
		}
	}
	b.declare()
	b.pkg.Declared = len(b.nodes)
	first := slices.MinFunc(b.sources, func(x, y *ast.File) int {
		return strings.Compare(pass.Fset.File(x.Pos()).Name(), pass.Fset.File(y.Pos()).Name())
	})
	b.pkg.Clause = b.pos(first.Package)
	for _, n := range b.nodes {
		n.assigned = b.assignedParameters(n)
	}
	for _, n := range b.nodes {
		b.collectCalls(n)
		b.readEffects(n)
		n.uses = b.parameterUses(n)
	}
	b.markCarriers()
	b.markHandlers()
	b.keep()
	b.record()
	b.recordBodies()
	return b.pkg
}

func holds(fn *Function) bool {
	return len(fn.Calls) > 0 || len(fn.Statements) > 0 || len(fn.Pools) > 0 || len(fn.Interfaces) > 0 || len(fn.Embeds) > 0 ||
		len(fn.RawQueries) > 0 || len(fn.Builds) > 0 || len(fn.Projections) > 0 || len(fn.RuntimeWrites) > 0 ||
		len(fn.StoreWrites) > 0 || len(fn.DecisionChecks) > 0
}

func (b *builder) declare() {
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			switch decl := declared.(type) {
			case *ast.GenDecl:
				b.addLiterals(decl, nil)
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				object, ok := b.pass.TypesInfo.Defs[decl.Name].(*types.Func)
				if !ok {
					continue
				}
				n := &node{object: object, body: decl.Body, at: decl.Pos(), name: functionName(object), receiver: receiverOf(decl)}
				b.nodes = append(b.nodes, n)
				b.declared[object] = n
				b.addLiterals(decl.Body, n)
			}
		}
	}
}

func (b *builder) addLiterals(root ast.Node, declaring *node) {
	ast.Inspect(root, func(visited ast.Node) bool {
		if lit, ok := visited.(*ast.FuncLit); ok {
			n := &node{body: lit.Body, at: lit.Pos(), declaring: declaring}
			b.nodes = append(b.nodes, n)
			b.literals[lit] = n
		}
		return true
	})
}

func functionName(fn *types.Func) string {
	if receiver := fn.Signature().Recv(); receiver != nil {
		recv := receiver.Type()
		if pointer, ok := recv.(*types.Pointer); ok {
			recv = pointer.Elem()
		}
		if named, ok := recv.(*types.Named); ok {
			return named.Obj().Name() + "." + fn.Name()
		}
	}
	return fn.Name()
}

func guardName(fn *types.Func) string {
	if fn.Pkg() == nil {
		return functionName(fn)
	}
	return fn.Pkg().Name() + "." + functionName(fn)
}

func receiverOf(decl *ast.FuncDecl) string {
	name, pointer, ok := astread.Receiver(decl)
	if ok && pointer {
		return "*" + name
	}
	return name
}

func (b *builder) collectCalls(n *node) {
	var visit func(root ast.Node, flags Flags)
	visit = func(root ast.Node, flags Flags) {
		ast.Inspect(root, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.GoStmt:
				visit(x.Call, flags|InGo)
				return false
			case *ast.DeferStmt:
				visit(x.Call, flags|InDefer)
				return false
			case *ast.CallExpr:
				c := &call{expr: x, flags: flags, first: -1}
				b.resolveCall(c)
				n.calls = append(n.calls, c)
			}
			return true
		})
	}
	visit(n.body, 0)
}

func (b *builder) resolveCall(c *call) {
	info := b.pass.TypesInfo
	fun := withoutInstance(c.expr.Fun)
	var object types.Object
	var selection *types.Selection
	switch f := fun.(type) {
	case *ast.FuncLit:
		if lit := b.literals[f]; lit != nil {
			c.names = target{node: lit}
		}
	case *ast.Ident:
		object = info.Uses[f]
	case *ast.SelectorExpr:
		if selected, ok := info.Selections[f]; ok {
			object, selection = selected.Obj(), selected
			if selected.Kind() == types.MethodVal {
				c.field = b.fieldOf(f.X)
			}
		} else {
			object = info.Uses[f.Sel]
		}
	}
	switch object := object.(type) {
	case *types.Func:
		c.names = b.selected(object, selection)
	case *types.Var:
		c.variable = object.Origin()
	}
	for at, argument := range c.expr.Args {
		for _, passed := range b.functionValue(argument) {
			c.passed = append(c.passed, passed)
			c.passedAt = append(c.passedAt, at)
		}
		if variable := b.functionVariable(argument); variable != nil {
			c.handed = append(c.handed, variable)
			c.handedAt = append(c.handedAt, at)
		}
	}
}

func withoutInstance(expression ast.Expr) ast.Expr {
	expression = ast.Unparen(expression)
	switch generic := expression.(type) {
	case *ast.IndexExpr:
		return ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		return ast.Unparen(generic.X)
	}
	return expression
}

func (b *builder) fieldOf(expression ast.Expr) *types.Var {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() != types.FieldVal {
		return nil
	}
	field, _ := selection.Obj().(*types.Var)
	return field
}

func (b *builder) functionVariable(value ast.Expr) *types.Var {
	info := b.pass.TypesInfo
	var object types.Object
	switch v := withoutInstance(value).(type) {
	case *ast.Ident:
		object = info.Uses[v]
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[v]; ok {
			object = selection.Obj()
		} else {
			object = info.Uses[v.Sel]
		}
	}
	variable, ok := object.(*types.Var)
	if !ok {
		return nil
	}
	if _, isFunction := variable.Type().Underlying().(*types.Signature); !isFunction {
		return nil
	}
	return variable.Origin()
}

func (b *builder) targetOf(fn *types.Func) target {
	fn = fn.Origin()
	if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
		return target{iface: fn}
	}
	if n := b.declared[fn]; n != nil {
		return target{node: n}
	}
	return target{fn: fn}
}

func (b *builder) selected(fn *types.Func, selection *types.Selection) target {
	t := b.targetOf(fn)
	if t.iface == nil || selection == nil {
		return t
	}
	recv := selection.Recv()
	if _, parameter := recv.(*types.TypeParam); parameter || !types.IsInterface(recv) || types.Identical(recv, t.iface.Signature().Recv().Type()) {
		return t
	}
	t.via = recv
	return t
}

func (b *builder) functionValue(value ast.Expr) []target {
	info := b.pass.TypesInfo
	switch v := withoutInstance(value).(type) {
	case *ast.FuncLit:
		if lit := b.literals[v]; lit != nil {
			return []target{{node: lit}}
		}
	case *ast.Ident:
		if fn, ok := info.Uses[v].(*types.Func); ok {
			return []target{b.targetOf(fn)}
		}
	case *ast.SelectorExpr:
		if selection, ok := info.Selections[v]; ok {
			if fn, ok := selection.Obj().(*types.Func); ok && selection.Kind() != types.FieldVal {
				return []target{b.selected(fn, selection)}
			}
		} else if fn, ok := info.Uses[v.Sel].(*types.Func); ok {
			return []target{b.targetOf(fn)}
		}
	}
	return nil
}

func (b *builder) calledFunction(c *ast.CallExpr) *types.Func {
	var object types.Object
	switch fun := ast.Unparen(c.Fun).(type) {
	case *ast.Ident:
		object = b.pass.TypesInfo.Uses[fun]
	case *ast.SelectorExpr:
		if selection, ok := b.pass.TypesInfo.Selections[fun]; ok {
			object = selection.Obj()
		} else {
			object = b.pass.TypesInfo.Uses[fun.Sel]
		}
	}
	fn, _ := object.(*types.Func)
	return fn
}

func (b *builder) calledName(c *ast.CallExpr) string {
	if fn := b.calledFunction(c); fn != nil && fn.Pkg() != nil {
		return guardName(fn)
	}
	return ""
}

func (b *builder) readEffects(n *node) {
	fn := &n.function
	if n.object != nil && n.object.Signature().Recv() == nil && n.object.Name() == CopyLockTake &&
		n.object.Pkg() != nil && n.object.Pkg().Path() == AdvisoryPackage {
		fn.Statements = append(fn.Statements, Statement{At: b.pos(n.at), Kinds: CopyLock})
	}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		if _, ok := visited.(*ast.FuncLit); ok {
			return false
		}
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := b.fold.Text(expression)
		if !ok {
			return true
		}
		statement := sqltext.Collapse(text)
		var kinds StatementKind
		if pendingRowWrite.MatchString(statement) {
			kinds |= PendingRow
		}
		if EventInsertStatement.MatchString(statement) {
			kinds |= EventInsert
		}
		if kinds != 0 {
			fn.Statements = append(fn.Statements, Statement{At: b.pos(expression.Pos()), Kinds: kinds})
		}
		return false
	})
	b.readEmbeds(n)
	projections := n.object != nil || n.declaring != nil
	inner := map[*ast.BinaryExpr]bool{}
	cleared := map[*ast.SelectorExpr]bool{}
	ast.Inspect(n.body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			if x.Tok == token.ASSIGN && len(x.Lhs) == len(x.Rhs) {
				for index, left := range x.Lhs {
					selector, isSelector := left.(*ast.SelectorExpr)
					value, isName := ast.Unparen(x.Rhs[index]).(*ast.Ident)
					if isSelector && isName && b.pass.TypesInfo.Uses[value] == types.Universe.Lookup("nil") {
						cleared[selector] = true
					}
				}
			}
		case *ast.SelectorExpr:
			if selection, ok := b.pass.TypesInfo.Selections[x]; ok && !cleared[x] && selection.Obj().Pkg() != nil &&
				slices.Contains(rawQueryReads, selection.Obj().Pkg().Path()+"."+selection.Obj().Name()) {
				fn.RawQueries = append(fn.RawQueries, Selector{At: b.pos(x.Pos()), Name: x.Sel.Name})
			}
		case *ast.CompositeLit:
			if name, ok := x.Type.(*ast.Ident); ok {
				if typeName, ok := b.pass.TypesInfo.Uses[name].(*types.TypeName); ok && typeName.Pkg() == b.pass.Pkg &&
					b.writer(typeName) {
					fn.Builds = append(fn.Builds, Selector{At: b.pos(x.Pos()), Name: typeName.Name()})
				}
			}
		case *ast.BasicLit:
			if projections {
				if _, text, ok := stringLiteral(x); ok && ProjectionWriteHead.MatchString(text) {
					fn.Projections = append(fn.Projections, Literal{At: b.pos(x.Pos()), Text: text, Raw: strings.HasPrefix(x.Value, "`")})
				}
			}
		case *ast.BinaryExpr:
			if projections && x.Op == token.ADD && !inner[x] {
				fn.RuntimeWrites = append(fn.RuntimeWrites, b.concatenatedTableWrites(concatenation(x, inner))...)
			}
		}
		return true
	})
	for _, c := range n.calls {
		b.readCall(n, c, projections)
	}
	n.effects = holds(fn)
	if n.object != nil {
		switch guardName(n.object) {
		case DecisionBlockRefusal, DecisionBlockCheck:
			n.check = true
		}
	}
}

const embedMethod = "advisorystore.Take.Embed"

func (b *builder) readEmbeds(n *node) {
	fn := &n.function
	sent := map[*ast.CallExpr]bool{}
	for _, c := range n.calls {
		method, ok := b.registryTakeMethod(c.expr)
		if !ok || !slices.Contains(takeSends, method) || len(c.expr.Args) < 2 {
			continue
		}
		embed, ok := ast.Unparen(ast.Unparen(c.expr.Fun).(*ast.SelectorExpr).X).(*ast.CallExpr)
		if name, isTake := b.registryTakeMethod(embed); !ok || !isTake || name != "Embed" || len(embed.Args) == 0 {
			continue
		}
		sent[embed] = true
		value := c.expr.Args[1]
		if typ := b.staticType(value); typ != nil && runsInside(typ) {
			continue
		}
		statement := InterfaceStatement{At: b.pos(c.expr.Pos()), Receiver: -1, SQL: *b.sql(n, embed.Args[0])}
		if index, ok := b.parameter(n, value); ok && !n.assigned[index] {
			statement.Receiver = index
		}
		fn.Embeds = append(fn.Embeds, statement)
	}
	for _, c := range n.calls {
		if method, ok := b.registryTakeMethod(c.expr); ok && method == "Embed" && len(c.expr.Args) > 0 && !sent[c.expr] {
			fn.Embeds = append(fn.Embeds, InterfaceStatement{At: b.pos(c.expr.Pos()), Receiver: -1, SQL: *b.sql(n, c.expr.Args[0])})
		}
	}
}

func (b *builder) registryTakeMethod(call *ast.CallExpr) (string, bool) {
	if call == nil {
		return "", false
	}
	method := b.calledFunction(call)
	if method == nil || method.Signature().Recv() == nil {
		return "", false
	}
	if !isRegistryType(method.Signature().Recv().Type(), registryTake) {
		return "", false
	}
	return method.Name(), true
}

func isRegistryType(t types.Type, name string) bool {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := t.(*types.Named)
	return ok && named.Obj().Name() == name && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == AdvisoryPackage
}
func (b *builder) readCall(n *node, c *call, projections bool) {
	fn := &n.function
	if pool, ok := b.poolCall(n, c.expr); ok {
		fn.Pools = append(fn.Pools, pool)
	}
	if statement, ok := b.interfaceStatement(n, c.expr); ok {
		fn.Interfaces = append(fn.Interfaces, statement)
		c.unlockSend = len(c.passed) == 0 && len(c.handed) == 0 && b.singleStatementSend(c.expr)
	}
	called := b.calledFunction(c.expr)
	if called == nil || called.Pkg() == nil {
		return
	}
	if called.Signature().Recv() == nil {
		switch {
		case called.Pkg().Path() == graphstorePackage && slices.Contains(storeWriters, called.Name()):
			fn.StoreWrites = append(fn.StoreWrites, Selector{At: b.pos(c.expr.Pos()), Name: called.Name()})
		case projections && called.Pkg().Path() == "fmt" && called.Name() == "Sprintf":
			fn.RuntimeWrites = append(fn.RuntimeWrites, b.formattedTableWrites(c.expr)...)
		}
	}
	if guardName(called) == DecisionBlockRefusal {
		checked := false
		for _, argument := range c.expr.Args {
			ast.Inspect(argument, func(visited ast.Node) bool {
				inner, ok := visited.(*ast.CallExpr)
				if !ok || b.calledName(inner) != DecisionBlockCheck {
					return !checked
				}
				checked = true
				return false
			})
		}
		if checked {
			fn.DecisionChecks = append(fn.DecisionChecks, b.pos(c.expr.Pos()))
		}
	}
}

func (b *builder) poolCall(n *node, c *ast.CallExpr) (Pool, bool) {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return Pool{}, false
	}
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok {
		return Pool{}, false
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || method.Signature().Recv() == nil || !slices.Contains(poolStatementMethods, method.Name()) {
		return Pool{}, false
	}
	if params := method.Signature().Params(); params.Len() == 0 || types.TypeString(params.At(0).Type(), nil) != "context.Context" {
		return Pool{}, false
	}
	recv := method.Signature().Recv().Type()
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok || named.Obj().Pkg() == nil || types.IsInterface(named) {
		return Pool{}, false
	}
	pool := Pool{At: b.pos(c.Pos()), Receiver: named.Obj().Pkg().Path() + "." + named.Obj().Name(), Method: method.Name()}
	switch method.Name() {
	case "Begin", "BeginTx", "BeginFunc":
		pool.ReadOnly = readOnly(c)
	case "Exec", "Query", "QueryRow":
		if len(c.Args) >= 2 {
			pool.SQL = b.sql(n, c.Args[1])
		}
	}
	return pool, true
}

func (b *builder) sql(n *node, expression ast.Expr) *SQL {
	if index, ok := b.parameter(n, expression); ok && !n.assigned[index] {
		return &SQL{Param: index}
	}
	if origin := b.registrySQL(expression); origin != 0 {
		return &SQL{Param: -1, Registry: origin}
	}
	text, known := b.fold.Text(expression)
	return &SQL{Param: -1, Text: sqltext.Collapse(text), Known: known}
}

func (b *builder) registrySQL(expression ast.Expr) RegistrySQL {
	selector, ok := ast.Unparen(expression).(*ast.SelectorExpr)
	if !ok {
		return 0
	}
	selection, ok := b.pass.TypesInfo.Selections[selector]
	if !ok || selection.Kind() != types.FieldVal {
		return 0
	}
	switch {
	case selection.Obj().Name() == "sql" && isRegistryType(selection.Recv(), registryStatement):
		return RegistryTake
	case isRowUnlock(selection.Obj()):
		return RegistryUnlock
	}
	return 0
}

func isUnlockField(object types.Object) bool {
	field, ok := object.(*types.Var)
	return ok && field.IsField() && field.Name() == "unlockSQL" && field.Pkg() != nil && field.Pkg().Path() == AdvisoryPackage
}

func isRowUnlock(field types.Object) bool {
	if !isUnlockField(field) {
		return false
	}
	row := field.Pkg().Scope().Lookup(registryRow)
	return row != nil && fieldIndex(row.Type(), func(declared *types.Var) bool { return declared == field }) >= 0
}

func fieldIndex(t types.Type, is func(*types.Var) bool) int {
	if t == nil {
		return -1
	}
	if pointer, ok := t.Underlying().(*types.Pointer); ok {
		t = pointer.Elem()
	}
	if row, ok := t.Underlying().(*types.Struct); ok {
		for index := range row.NumFields() {
			if is(row.Field(index)) {
				return index
			}
		}
	}
	return -1
}

func readOnly(c *ast.CallExpr) bool {
	read := false
	for _, argument := range c.Args {
		ast.Inspect(argument, func(visited ast.Node) bool {
			if selector, ok := visited.(*ast.SelectorExpr); ok && selector.Sel.Name == "ReadOnly" {
				read = true
			}
			return !read
		})
	}
	return read
}

func (b *builder) markHandlers() {
	read, ok := b.pass.ResultOf[routes.Analyzer].(*routes.Result)
	if !ok {
		return
	}
	for _, declared := range read.Declared {
		var n *node
		switch {
		case declared.Literal != nil:
			n = b.literals[declared.Literal]
		case declared.Handler != nil:
			n = b.declared[declared.Handler.Origin()]
		}
		if n != nil {
			n.handler = true
		}
	}
}

func (b *builder) keep() {
	for _, n := range b.nodes {
		n.live = n.effects
	}
	for _, n := range b.nodes {
		for _, c := range n.calls {
			c.live = b.callLive(c)
		}
	}
	for changed := true; changed; {
		changed = false
		for _, n := range b.nodes {
			for _, c := range n.calls {
				if !c.live && bodyLive(c) {
					c.live = true
				}
			}
			if !n.live && slices.ContainsFunc(n.calls, func(c *call) bool { return c.live }) {
				n.live, changed = true, true
			}
		}
	}
	for _, n := range b.nodes {
		n.recorded = n.live || n.handler || n.check
	}
	for _, n := range b.nodes {
		if n.recorded && n.declaring != nil {
			n.declaring.recorded = true
		}
	}
}

func bodyLive(c *call) bool {
	return c.names.node != nil && c.names.node.live ||
		slices.ContainsFunc(c.passed, func(t target) bool { return t.node != nil && t.node.live })
}

func (b *builder) callLive(c *call) bool {
	return c.variable != nil || len(c.handed) > 0 || b.targetLive(c.names) || slices.ContainsFunc(c.passed, b.targetLive)
}

func (b *builder) targetLive(t target) bool {
	switch {
	case t.iface != nil:
		return true
	case t.node != nil:
		return t.node.live
	case t.fn != nil && t.fn.Pkg() != nil:
		return b.live[Ref{Path: t.fn.Pkg().Path(), Name: functionName(t.fn)}]
	}
	return false
}

func (b *builder) record() {
	for _, n := range b.nodes {
		if n.recorded {
			n.index = len(b.pkg.Functions)
			b.pkg.Functions = append(b.pkg.Functions, Function{})
		}
	}
	for _, n := range b.nodes {
		if !n.recorded {
			continue
		}
		fn := n.function
		fn.Name, fn.Receiver, fn.At = n.name, n.receiver, b.pos(n.at)
		if n.declaring != nil {
			fn.Declaring = n.declaring.index + 1
		}
		walkPaths(n)
		fn.Calls = b.recordCalls(n)
		for index := range fn.Interfaces {
			fn.Interfaces[index].Method = b.str(n.interfaceMethods[index])
		}
		for index := range fn.Embeds {
			fn.Embeds[index].Method = b.str(embedMethod)
		}
		fn.Assigned = slices.Sorted(maps.Keys(n.assigned))
		fn.Carries = slices.Sorted(maps.Keys(n.carries))
		fn.Uses = recordUses(n.uses)
		b.pkg.Functions[n.index] = fn
	}
	b.recordTypes()
	b.recordStores()
	for _, file := range b.sources {
		for _, spec := range file.Imports {
			if path, err := strconv.Unquote(spec.Path.Value); err == nil && report.InModule(path) {
				b.pkg.Imports = append(b.pkg.Imports, Import{Path: path, At: b.pos(spec.Pos())})
			}
		}
	}
	if b.pass.Pkg.Path() == AdvisoryPackage {
		b.recordRegistryStatements()
	}
}

func (b *builder) recordRegistryStatements() {
	unread := func(targets ...ast.Expr) {
		for _, target := range targets {
			selector, ok := ast.Unparen(target).(*ast.SelectorExpr)
			if !ok {
				continue
			}
			if selection := b.pass.TypesInfo.Selections[selector]; selection != nil && isUnlockField(selection.Obj()) {
				b.pkg.RegistryUnlocks = append(b.pkg.RegistryUnlocks, RegistryStatement{At: b.pos(target.Pos())})
			}
		}
	}
	for _, file := range b.sources {
		ast.Inspect(file, func(visited ast.Node) bool {
			switch visited := visited.(type) {
			case *ast.AssignStmt:
				unread(visited.Lhs...)
			case *ast.RangeStmt:
				unread(visited.Key, visited.Value)
			case *ast.UnaryExpr:
				if visited.Op == token.AND {
					unread(visited.X)
				}
			case *ast.CompositeLit:
				b.recordRegistryLiteral(visited)
			}
			return true
		})
	}
}

func (b *builder) recordRegistryLiteral(literal *ast.CompositeLit) {
	if isRegistryType(b.pass.TypesInfo.TypeOf(literal), registryStatement) {
		b.recordRegistryValue(literal, RegistryTake)
	}
	b.recordRegistryValue(literal, RegistryUnlock)
}

func (b *builder) recordRegistryValue(literal *ast.CompositeLit, origin RegistrySQL) {
	t := b.pass.TypesInfo.TypeOf(literal)
	field, position, statements := "sql", 2, &b.pkg.RegistryStatements
	unlock := origin == RegistryUnlock
	if unlock {
		field, statements = "unlockSQL", &b.pkg.RegistryUnlocks
		position = fieldIndex(t, func(declared *types.Var) bool { return isUnlockField(declared) })
		if position < 0 && t != nil && len(literal.Elts) > 0 {
			typ := types.Unalias(t)
			if pointer, ok := typ.Underlying().(*types.Pointer); ok {
				typ = types.Unalias(pointer.Elem())
			}
			if _, generic := typ.(*types.TypeParam); generic {
				if _, keyed := literal.Elts[0].(*ast.KeyValueExpr); !keyed {
					*statements = append(*statements, RegistryStatement{At: b.pos(literal.Pos())})
					return
				}
			}
		}
	}
	var sql ast.Expr
	for index, element := range literal.Elts {
		if keyed, isKeyed := element.(*ast.KeyValueExpr); isKeyed {
			if key, isIdent := keyed.Key.(*ast.Ident); isIdent {
				if !unlock && key.Name == field || unlock && isUnlockField(b.pass.TypesInfo.Uses[key]) {
					sql = keyed.Value
				}
			}
		} else if index == position {
			sql = element
		}
	}
	if sql != nil {
		var text string
		var known bool
		if unlock {
			if value := b.pass.TypesInfo.Types[sql].Value; value != nil && value.Kind() == constant.String {
				text, known = constant.StringVal(value), true
			}
		} else {
			text, known = b.fold.Text(sql)
		}
		*statements = append(*statements, RegistryStatement{At: b.pos(literal.Pos()), Text: sqltext.Collapse(text), Known: known})
	}
}

func (b *builder) recordCalls(n *node) []Call {
	var kept []*call
	for _, c := range n.calls {
		c.index = -1
		if c.live {
			kept = append(kept, c)
		}
	}
	slices.SortStableFunc(kept, func(x, y *call) int {
		switch {
		case x.first >= 0 && y.first >= 0:
			return x.first - y.first
		case x.first >= 0:
			return -1
		case y.first >= 0:
			return 1
		}
		return 0
	})
	byFirst := map[int]int{}
	for index, c := range kept {
		c.index = index
		if c.first >= 0 {
			byFirst[c.first] = index
		}
	}
	calls := make([]Call, len(kept))
	for index, c := range kept {
		record := Call{At: b.pos(c.expr.Pos()), Flags: c.flags, Arity: len(c.expr.Args)}
		if c.first < 0 {
			record.Flags |= Unordered
		}
		record.Names, _ = b.value(c.names)
		if c.variable != nil {
			record.Var = b.str(b.varKey(c.variable)) + 1
		}
		if c.field != nil {
			record.Field = b.str(b.varKey(c.field.Origin())) + 1
		}
		if record.Names.Func == 0 && record.Names.Interface == 0 {
			record.Expr = types.ExprString(c.expr.Fun)
		}
		for at, passed := range c.passed {
			if b.targetLive(passed) {
				if value, ok := b.value(passed); ok {
					record.Passed = append(record.Passed, value)
					record.PassedAt = append(record.PassedAt, c.passedAt[at])
				}
			}
		}
		for at, handed := range c.handed {
			record.Handed = append(record.Handed, b.str(b.varKey(handed))+1)
			record.HandedAt = append(record.HandedAt, c.handedAt[at])
		}
		var before []int
		for first := range c.after.all() {
			if at, ok := byFirst[first]; ok {
				before = append(before, at)
			}
		}
		slices.Sort(before)
		record.After = runs(before)
		if b.readsArguments(c) {
			record.Flags |= ReadArgs
			for at, argument := range c.expr.Args {
				if !isString(b.pass.TypesInfo.TypeOf(argument)) {
					continue
				}
				text, known := b.fold.Text(argument)
				param := -1
				if index, ok := b.parameter(n, argument); ok && !n.assigned[index] {
					param = index
				}
				registry := b.registrySQL(argument)
				if registry == RegistryUnlock && (at != 1 || !c.unlockSend) {
					registry = 0
				}
				record.Args = append(record.Args, Arg{Index: at, Text: sqltext.Collapse(text), Known: known, Registry: registry, Param: param})
			}
		}
		for at, argument := range c.expr.Args {
			typ := b.staticType(argument)
			switch {
			case typ == nil:
			case runsInside(typ):
				record.Inside = append(record.Inside, at)
			case mayHoldPool(typ):
				if index, ok := b.parameter(n, argument); ok && !n.assigned[index] {
					record.Holds = append(record.Holds, Held{Arg: at, Param: index})
				}
			}
		}
		calls[index] = record
	}
	return calls
}

func (b *builder) readsArguments(c *call) bool {
	return c.variable != nil || b.moduleInterface(c.names) || len(b.carried(c.names)) > 0 ||
		slices.ContainsFunc(c.passed, func(t target) bool { return len(b.carried(t)) > 0 })
}

func (b *builder) singleStatementSend(call *ast.CallExpr) bool {
	method := b.calledFunction(call)
	if method == nil {
		return false
	}
	signature := method.Signature()
	params := signature.Params()
	return signature.Variadic() && params.Len() == 3 &&
		types.TypeString(params.At(0).Type(), nil) == "context.Context" &&
		types.Identical(params.At(1).Type(), types.Typ[types.String]) &&
		types.Identical(params.At(2).Type(), types.NewSlice(types.Universe.Lookup("any").Type()))
}

func isString(t types.Type) bool {
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

func runs(indices []int) []int {
	var out []int
	for _, index := range indices {
		if len(out) > 0 && out[len(out)-1] == index {
			out[len(out)-1]++
			continue
		}
		out = append(out, index, index+1)
	}
	return out
}

func (b *builder) value(t target) (Value, bool) {
	switch {
	case t.node != nil && t.node.recorded:
		return Value{Func: t.node.index + 1}, true
	case t.node != nil && t.node.object != nil:
		return Value{Func: -(b.ref(Ref{Path: b.pkg.Path, Name: t.node.name}) + 1)}, true
	case t.fn != nil && t.fn.Pkg() != nil:
		return Value{Func: -(b.ref(Ref{Path: t.fn.Pkg().Path(), Name: functionName(t.fn)}) + 1)}, true
	case t.iface != nil:
		return b.interfaceMethod(t), true
	}
	return Value{}, false
}

func (b *builder) ref(ref Ref) int {
	if index, ok := b.refs[ref]; ok {
		return index
	}
	b.refs[ref] = len(b.pkg.Refs)
	b.pkg.Refs = append(b.pkg.Refs, ref)
	return b.refs[ref]
}

func (b *builder) str(s string) int {
	if index, ok := b.strs[s]; ok {
		return index
	}
	b.strs[s] = len(b.pkg.Strings)
	b.pkg.Strings = append(b.pkg.Strings, s)
	return b.strs[s]
}

func (b *builder) pos(p token.Pos) Pos {
	file := b.pass.Fset.File(p)
	if file == nil {
		return Pos{File: -1}
	}
	index, seen := b.places[file]
	if !seen {
		index = -1
		if site, ok := report.SiteOf(b.pass, p); ok {
			if known, ok := b.files[site.Path]; ok {
				index = known
			} else {
				index = len(b.pkg.Files)
				b.files[site.Path] = index
				b.pkg.Files = append(b.pkg.Files, site.Path)
			}
		}
		b.places[file] = index
	}
	if index < 0 {
		return Pos{File: -1}
	}
	position := file.PositionFor(p, false)
	return Pos{File: index, Line: position.Line, Column: position.Column}
}

func (b *builder) inSource(p token.Pos) bool {
	file := b.pass.Fset.File(p)
	return file != nil && strings.HasSuffix(file.Name(), ".go") && !strings.HasSuffix(file.Name(), "_test.go")
}

func (b *builder) interfaceMethod(t target) Value {
	fn, recv := t.iface, t.via
	if recv == nil {
		recv = fn.Signature().Recv().Type()
	}
	key := types.TypeString(recv, nil)
	index, ok := b.ifaces[key]
	if !ok {
		iface := Interface{Key: key}
		if named, isNamed := recv.(*types.Named); isNamed {
			iface.Name = named.Obj().Name()
			if named.Obj().Pkg() != nil {
				iface.Name = named.Obj().Pkg().Name() + "." + iface.Name
			}
		}
		if underlying, isInterface := recv.Underlying().(*types.Interface); isInterface {
			for i := range underlying.NumMethods() {
				method := underlying.Method(i)
				iface.Methods = append(iface.Methods, Method{ID: method.Id(), Sig: b.str(signature(method.Signature()))})
			}
		}
		index = len(b.pkg.Interfaces)
		b.ifaces[key] = index
		b.pkg.Interfaces = append(b.pkg.Interfaces, iface)
	}
	method := slices.IndexFunc(b.pkg.Interfaces[index].Methods, func(m Method) bool { return m.ID == fn.Id() })
	return Value{Interface: index + 1, Method: method}
}

func signature(sig *types.Signature) string {
	var text strings.Builder
	tuple := func(vars *types.Tuple, variadic bool) {
		for i := range vars.Len() {
			if i > 0 {
				text.WriteString(", ")
			}
			t := vars.At(i).Type()
			if variadic && i == vars.Len()-1 {
				if slice, ok := t.(*types.Slice); ok {
					text.WriteString("...")
					t = slice.Elem()
				}
			}
			text.WriteString(types.TypeString(t, nil))
		}
	}
	text.WriteString("func(")
	tuple(sig.Params(), sig.Variadic())
	text.WriteString(")")
	if sig.Results().Len() > 0 {
		text.WriteString(" (")
		tuple(sig.Results(), false)
		text.WriteString(")")
	}
	return text.String()
}

func (b *builder) recordTypes() {
	scope := b.pass.Pkg.Scope()
	for _, name := range scope.Names() {
		typeName, ok := scope.Lookup(name).(*types.TypeName)
		if !ok || typeName.IsAlias() || !b.inSource(typeName.Pos()) {
			continue
		}
		named, ok := typeName.Type().(*types.Named)
		if !ok || named.TypeParams().Len() > 0 || types.IsInterface(named) {
			continue
		}
		b.recordType(name, named)
	}
	byName := func(pkg *types.Package) string {
		if pkg == b.pass.Pkg {
			return ""
		}
		return pkg.Name()
	}
	for _, instance := range b.instances() {
		b.recordType(types.TypeString(instance, byName), instance)
	}
}

func (b *builder) recordType(name string, named *types.Named) {
	set := types.NewMethodSet(types.NewPointer(named))
	recorded := Type{Name: name}
	runs := false
	for selection := range set.Methods() {
		method, ok := selection.Obj().(*types.Func)
		if !ok {
			continue
		}
		if origin := method.Origin(); origin.Pkg() == b.pass.Pkg && !b.inSource(origin.Pos()) {
			continue
		}
		entry := Method{ID: method.Id(), Sig: b.str(signature(method.Signature()))}
		if t := b.targetOf(method); t.iface == nil && b.targetLive(t) {
			if value, ok := b.value(t); ok {
				entry.Func = value.Func
				runs = true
			}
		}
		recorded.Methods = append(recorded.Methods, entry)
	}
	if runs {
		b.pkg.Types = append(b.pkg.Types, recorded)
	}
}

func (b *builder) instances() []*types.Named {
	found := map[string]*types.Named{}
	for expression, held := range b.pass.TypesInfo.Types {
		if !b.inSource(expression.Pos()) {
			continue
		}
		t := held.Type
		if pointer, ok := t.(*types.Pointer); ok {
			t = pointer.Elem()
		}
		named, ok := t.(*types.Named)
		if !ok || named.TypeArgs().Len() == 0 || types.IsInterface(named) || named.Obj().Pkg() == nil || !report.InModule(named.Obj().Pkg().Path()) {
			continue
		}
		found[types.TypeString(named, nil)] = named
	}
	instances := make([]*types.Named, 0, len(found))
	for _, key := range slices.Sorted(maps.Keys(found)) {
		instances = append(instances, found[key])
	}
	return instances
}

func (b *builder) recordStores() {
	stored := map[string][]Value{}
	var keys []string
	store := func(target types.Object, value ast.Expr) {
		variable, ok := target.(*types.Var)
		if !ok {
			return
		}
		var values []Value
		for _, t := range b.functionValue(value) {
			if b.targetLive(t) {
				if v, ok := b.value(t); ok {
					values = append(values, v)
				}
			}
		}
		if len(values) == 0 {
			return
		}
		key := b.varKey(variable.Origin())
		if _, held := stored[key]; !held {
			keys = append(keys, key)
		}
		stored[key] = append(stored[key], values...)
	}
	info := b.pass.TypesInfo
	for _, file := range b.sources {
		ast.Inspect(file, func(visited ast.Node) bool {
			switch n := visited.(type) {
			case *ast.AssignStmt:
				if len(n.Lhs) != len(n.Rhs) {
					break
				}
				for index, value := range n.Rhs {
					switch target := ast.Unparen(n.Lhs[index]).(type) {
					case *ast.Ident:
						store(info.ObjectOf(target), value)
					case *ast.SelectorExpr:
						if selection, ok := info.Selections[target]; ok {
							store(selection.Obj(), value)
						} else {
							store(info.Uses[target.Sel], value)
						}
					}
				}
			case *ast.ValueSpec:
				for index, value := range n.Values {
					if index < len(n.Names) {
						store(info.Defs[n.Names[index]], value)
					}
				}
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok {
					store(info.Uses[key], n.Value)
				}
			}
			return true
		})
	}
	slices.Sort(keys)
	for _, key := range keys {
		b.pkg.Stores = append(b.pkg.Stores, Store{Var: b.str(key), Values: stored[key]})
	}
}

func (b *builder) varKey(v *types.Var) string {
	if v.Pkg() == nil {
		return v.Name()
	}
	path := v.Pkg().Path()
	if v.Parent() == v.Pkg().Scope() {
		return path + "." + v.Name()
	}
	if v.IsField() {
		if name, ok := b.fieldNames(v.Pkg())[v]; ok {
			return path + "." + name
		}
	}
	if encoded, err := b.encoder.For(v); err == nil {
		return path + "#" + string(encoded)
	}
	if p := b.pos(v.Pos()); p.File >= 0 && v.Pkg() == b.pass.Pkg {
		return fmt.Sprintf("%s@%s:%d:%d.%s", path, b.pkg.Files[p.File], p.Line, p.Column, v.Name())
	}
	return path + "@" + v.Name()
}

func (b *builder) fieldNames(pkg *types.Package) map[*types.Var]string {
	if names, ok := b.fields[pkg]; ok {
		return names
	}
	names := map[*types.Var]string{}
	var walk func(t types.Type, prefix string)
	walk = func(t types.Type, prefix string) {
		structure, ok := t.(*types.Struct)
		if !ok {
			return
		}
		for field := range structure.Fields() {
			name := prefix + "." + field.Name()
			if _, held := names[field]; !held {
				names[field] = name
			}
			walk(field.Type(), name)
		}
	}
	scope := pkg.Scope()
	for _, name := range scope.Names() {
		switch object := scope.Lookup(name).(type) {
		case *types.TypeName:
			if named, ok := object.Type().(*types.Named); ok && !object.IsAlias() {
				walk(named.Underlying(), name)
			}
		case *types.Var:
			walk(object.Type(), name)
		}
	}
	b.fields[pkg] = names
	return names
}

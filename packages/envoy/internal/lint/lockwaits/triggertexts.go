package lockwaits

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ast/edge"
	"golang.org/x/tools/go/ast/inspector"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// TriggerTexts follows each trigger function's text that takes a lock (TriggerLocks) through the
// non-test Go code that writes it for a migration to install, for lockwaits and ownerlocks. It holds
// no rule and reports nothing.
//
// Go can send a text unless every use of it only builds a string: in a chain, a composite literal, a
// variable, a strings.Builder or a bytes.Buffer, through a function of textPackages or a function of
// the same package, whose parameter is followed in turn, up to the answer of a function, whose calls
// are followed. Any other use counts as one that can send it, so a use the reader does not know
// fails closed. A fact carries an exported function or value that holds such a text to the packages
// that import it. The flow does not follow a second name for one slice, map or pointer: review holds
// a text that Go sends through such an alias to the rules.
var TriggerTexts = &analysis.Analyzer{
	Name:       "triggertexts",
	Doc:        "follows the text of each trigger function that takes a lock through the Go code that writes it, for the code rules about locks; it holds no rule and reports nothing",
	Requires:   []*analysis.Analyzer{sqltext.Analyzer},
	Run:        readTriggerTexts,
	FactTypes:  []analysis.Fact{new(triggerText)},
	ResultType: reflect.TypeFor[*Triggers](),
}

type triggerText struct {
	Site string
}

func (*triggerText) AFact() {}

func (f *triggerText) String() string { return "holds the trigger function's text of " + f.Site }

// Triggers is what TriggerTexts reads of one package.
type Triggers struct {
	// Sent is each use in this package that can send a trigger function's text of another package.
	Sent []SentTrigger

	index     func() *uses
	functions func() *functionTexts
}

// SentTrigger is a use that can send the trigger function's text of Site.
type SentTrigger struct {
	At        token.Pos
	Site, How string
}

// SentBy says which use of the text that expression spells can send it to Postgres, or nothing.
func (t *Triggers) SentBy(expression ast.Expr) string {
	f := t.follow()
	at, _ := f.root.FindNode(expression)
	f.climb(at)
	if len(f.sent) == 0 {
		return ""
	}
	return f.sent[0].How
}

func (t *Triggers) follow() *flow {
	return &flow{uses: t.index(), reached: map[types.Object]bool{}, written: map[types.Object]bool{}}
}

// AssemblyFault says why the text that expression spells is not only a part of trigger functions'
// text, or nothing. It follows the text to where it first joins text that creates a function: in one
// chain or one call of textPackages, or in a strings.Builder or a bytes.Buffer that this package
// writes both to. A text that joins none, or one of a function that does not return trigger, is at
// fault.
func (t *Triggers) AssemblyFault(expression ast.Expr) string {
	f := t.follow()
	f.functions = t.functions()
	at, _ := f.root.FindNode(expression)
	f.climb(at)
	if f.joined != inATrigger {
		return "it is not assembled into a trigger function"
	}
	return ""
}

// EnclosedFault says why the text that expression spells can be the text of a function that is no
// trigger function, or nothing: one chain or one call of textPackages puts it in such a function's
// text. A text that only shares a strings.Builder or a bytes.Buffer with one is not at fault.
func (t *Triggers) EnclosedFault(expression ast.Expr) string {
	f := t.follow()
	f.functions = t.functions()
	at, _ := f.root.FindNode(expression)
	f.climb(at)
	if f.enclosed&^inATrigger != 0 {
		return "it is in the text of a function that does not return trigger"
	}
	return ""
}

// UnlistedFault says why the text that expression spells is not only a part of the text of functions
// that LockFunctions names, or nothing. It follows the text to where AssemblyFault does.
func (t *Triggers) UnlistedFault(expression ast.Expr) string {
	f := t.follow()
	f.functions = t.functions()
	at, _ := f.root.FindNode(expression)
	f.climb(at)
	if f.joined != inALockFunction {
		return "it is not only in the text of functions that lockwaits.LockFunctions names"
	}
	return ""
}

type functionKind uint8

const (
	inATrigger functionKind = 1 << iota
	inALockFunction
	inAnotherFunction
)

type functionTexts struct {
	spelled map[ast.Node]functionKind
	written map[types.Object]functionKind
}

var (
	createsAFunction = regexp.MustCompile(`\bcreate (?:or replace )?function\b ?(?:public\.)?([^ (]*)`)
	returnsTrigger   = regexp.MustCompile(`\breturns trigger\b`)
)

func indexFunctions(u *uses, files []sqltext.File) *functionTexts {
	texts := &functionTexts{spelled: map[ast.Node]functionKind{}, written: map[types.Object]functionKind{}}
	for _, file := range files {
		if file.Test {
			continue
		}
		for _, statement := range file.Statements() {
			created := createsAFunction.FindAllStringSubmatch(statement.Text, -1)
			if len(created) == 0 {
				continue
			}
			kind := inAnotherFunction
			switch {
			case len(returnsTrigger.FindAllString(statement.Text, -1)) == len(created):
				kind = inATrigger
			case !slices.ContainsFunc(created, func(match []string) bool { return !slices.Contains(LockFunctions, match[1]) }):
				kind = inALockFunction
			}
			texts.spelled[statement.Expr] = kind
			f := &flow{uses: u, reached: map[types.Object]bool{}, written: map[types.Object]bool{}, oneStep: true}
			at, _ := f.root.FindNode(statement.Expr)
			f.climb(at)
			for object := range f.reached {
				if isBuilder(object.Type()) {
					texts.written[object] |= kind
				}
			}
		}
	}
	return texts
}

func readTriggerTexts(pass *analysis.Pass) (any, error) {
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	t := &Triggers{index: sync.OnceValue(func() *uses { return indexUses(pass, folded.Files) })}
	t.functions = sync.OnceValue(func() *functionTexts { return indexFunctions(t.index(), folded.Files) })
	held := map[types.Object]string{}
	hold := func(f *flow, site string) {
		for object := range f.reached {
			if object.Pkg() == pass.Pkg && object.Exported() && (object.Parent() == pass.Pkg.Scope() || isMethod(object)) {
				held[object] = site
			}
		}
	}
	for _, file := range folded.Files {
		if file.Test {
			continue
		}
		site, ok := report.SiteOf(pass, file.Syntax.Package)
		if !ok {
			continue
		}
		for _, statement := range file.Statements() {
			if !performs.MatchString(statement.Text) && !strings.Contains(statement.Text, " returns trigger ") && !sourceRead.MatchString(strings.TrimSpace(statement.Text)) {
				continue
			}
			text, _ := folded.Text(statement.Expr)
			if len(TriggerLocks(text)) == 0 {
				continue
			}
			f := t.follow()
			at, _ := f.root.FindNode(statement.Expr)
			f.climb(at)
			hold(f, site.Path+" "+statement.Function+statement.Value)
		}
	}
	for _, object := range importedObjects(pass, folded.Files) {
		var imported triggerText
		if !pass.ImportObjectFact(object, &imported) {
			continue
		}
		f := t.follow()
		f.hold(object)
		for _, sent := range f.sent {
			sent.Site = imported.Site
			t.Sent = append(t.Sent, sent)
		}
		hold(f, imported.Site)
	}
	for object, site := range held {
		pass.ExportObjectFact(object, &triggerText{Site: site})
	}
	return t, nil
}

func importedObjects(pass *analysis.Pass, files []sqltext.File) []types.Object {
	var objects []types.Object
	seen := map[types.Object]bool{}
	for _, file := range files {
		if file.Test {
			continue
		}
		ast.Inspect(file.Syntax, func(node ast.Node) bool {
			name, ok := node.(*ast.Ident)
			if !ok || !name.IsExported() {
				return true
			}
			object := origin(pass.TypesInfo.Uses[name])
			if object != nil && !seen[object] && object.Pkg() != nil && object.Pkg() != pass.Pkg && report.InModule(object.Pkg().Path()) {
				seen[object] = true
				objects = append(objects, object)
			}
			return true
		})
	}
	return objects
}

func isMethod(object types.Object) bool {
	function, ok := object.(*types.Func)
	return ok && function.Signature().Recv() != nil
}

type parameter struct {
	function types.Object
	index    int
}

type uses struct {
	info         *types.Info
	root         inspector.Cursor
	of           map[types.Object][]inspector.Cursor
	declared     map[*types.Func]bool
	parameters   map[types.Object]parameter
	answers      map[types.Object]*types.Func
	literals     map[types.Object]*ast.FuncLit
	literalNames map[*ast.FuncLit]types.Object
}

func indexUses(pass *analysis.Pass, files []sqltext.File) *uses {
	var syntax []*ast.File
	for _, file := range files {
		if !file.Test {
			syntax = append(syntax, file.Syntax)
		}
	}
	u := &uses{
		info: pass.TypesInfo, root: inspector.New(syntax).Root(), of: map[types.Object][]inspector.Cursor{},
		declared: map[*types.Func]bool{}, parameters: map[types.Object]parameter{}, answers: map[types.Object]*types.Func{},
		literals: map[types.Object]*ast.FuncLit{}, literalNames: map[*ast.FuncLit]types.Object{},
	}
	writes := map[types.Object]int{}
	bind := func(name ast.Expr, value ast.Expr) {
		ident, ok := name.(*ast.Ident)
		if !ok {
			return
		}
		object := u.info.ObjectOf(ident)
		writes[object]++
		if literal, ok := value.(*ast.FuncLit); ok {
			u.literals[object] = literal
		}
	}
	for at := range u.root.Preorder((*ast.Ident)(nil), (*ast.FuncDecl)(nil), (*ast.AssignStmt)(nil), (*ast.ValueSpec)(nil)) {
		switch node := at.Node().(type) {
		case *ast.Ident:
			if object := origin(u.info.Uses[node]); object != nil {
				u.of[object] = append(u.of[object], at)
			}
		case *ast.FuncDecl:
			function, ok := u.info.Defs[node.Name].(*types.Func)
			if !ok || node.Body == nil {
				continue
			}
			u.declared[function] = true
			signature := function.Signature()
			if receiver := signature.Recv(); receiver != nil {
				u.parameters[receiver] = parameter{function: function, index: -1}
			}
			for index := range signature.Params().Len() {
				u.parameters[signature.Params().At(index)] = parameter{function: function, index: index}
			}
			for index := range signature.Results().Len() {
				u.answers[signature.Results().At(index)] = function
			}
		case *ast.AssignStmt:
			for index, target := range node.Lhs {
				var value ast.Expr
				if len(node.Lhs) == len(node.Rhs) {
					value = node.Rhs[index]
				}
				bind(target, value)
			}
		case *ast.ValueSpec:
			if len(node.Names) == len(node.Values) {
				for index, target := range node.Names {
					bind(target, node.Values[index])
				}
			}
		}
	}
	for object, literal := range u.literals {
		if writes[object] != 1 {
			delete(u.literals, object)
			continue
		}
		u.literalNames[literal] = object
		signature := object.Type().Underlying().(*types.Signature)
		for index := range signature.Params().Len() {
			u.parameters[signature.Params().At(index)] = parameter{function: object, index: index}
		}
	}
	return u
}

func origin(object types.Object) types.Object {
	switch object := object.(type) {
	case *types.Func:
		return object.Origin()
	case *types.Var:
		return object.Origin()
	}
	return object
}

type flow struct {
	*uses
	reached, written map[types.Object]bool
	sent             []SentTrigger
	// functions, where it is set, ends the flow where its text joins the text of a function, whose
	// kind joined takes, and enclosed too where one expression holds both.
	functions        *functionTexts
	joined, enclosed functionKind
	// oneStep ends the flow at each object that its text is first kept in.
	oneStep bool
}

func (f *flow) climb(at inspector.Cursor) {
	for {
		parent := at.Parent()
		kind, index := at.ParentEdge()
		switch node := parent.Node().(type) {
		case *ast.ParenExpr, *ast.CompositeLit, *ast.KeyValueExpr, *ast.SelectorExpr, *ast.SliceExpr, *ast.StarExpr:
		case *ast.IndexExpr:
			if kind != edge.IndexExpr_X {
				return
			}
		case *ast.BinaryExpr:
			if node.Op != token.ADD {
				return
			}
			if f.joinsAFunction(node) {
				return
			}
		case *ast.UnaryExpr:
			if node.Op != token.AND {
				return
			}
		case *ast.CallExpr:
			if !f.called(at, node, kind, index) {
				return
			}
			if f.joinsAFunction(node) {
				return
			}
		case *ast.ReturnStmt:
			f.returned(at)
			return
		case *ast.AssignStmt:
			if kind == edge.AssignStmt_Rhs {
				f.assigned(at, node.Lhs, len(node.Rhs), index)
			}
			return
		case *ast.ValueSpec:
			names := make([]ast.Expr, len(node.Names))
			for i, name := range node.Names {
				names[i] = name
			}
			if kind == edge.ValueSpec_Names {
				f.store(at, names[index])
			} else {
				f.assigned(at, names, len(node.Values), index)
			}
			return
		case *ast.RangeStmt:
			if kind == edge.RangeStmt_X && node.Value != nil {
				f.store(at, node.Value)
			}
			return
		case *ast.ExprStmt, *ast.IfStmt, *ast.ForStmt, *ast.SwitchStmt, *ast.CaseClause:
			return
		default:
			f.refuse(at, "uses it in a way the rule does not follow")
			return
		}
		at = parent
	}
}

func (f *flow) joinsAFunction(node ast.Node) bool {
	if f.functions == nil {
		return false
	}
	var enclosed, joined functionKind
	ast.Inspect(node, func(part ast.Node) bool {
		enclosed |= f.functions.spelled[part]
		if name, ok := part.(*ast.Ident); ok {
			joined |= f.functions.written[origin(f.info.ObjectOf(name))]
		}
		return true
	})
	f.enclosed |= enclosed
	f.joined |= joined | enclosed
	return joined|enclosed != 0
}

func (f *flow) assigned(at inspector.Cursor, targets []ast.Expr, values, index int) {
	if len(targets) == values {
		f.store(at, targets[index])
		return
	}
	for _, target := range targets {
		f.store(at, target)
	}
}

func (f *flow) store(at inspector.Cursor, target ast.Expr) {
	root := target
	for {
		switch node := root.(type) {
		case *ast.SelectorExpr:
			if name, ok := ast.Unparen(node.X).(*ast.Ident); ok {
				object := f.info.ObjectOf(name)
				if object != nil && object.Pkg() != nil && object.Parent() != object.Pkg().Scope() {
					if _, isParameter := f.parameters[object]; !isParameter {
						if _, isStruct := object.Type().Underlying().(*types.Struct); isStruct {
							root = name
							continue
						}
					}
				}
			}
		case *ast.ParenExpr:
			root = node.X
			continue
		case *ast.StarExpr:
			root = node.X
			continue
		case *ast.IndexExpr:
			root = node.X
			continue
		case *ast.UnaryExpr:
			root = node.X
			continue
		}
		break
	}
	name, ok := root.(*ast.Ident)
	if !ok {
		if carries(f.info.TypeOf(target)) {
			f.refuse(at, "keeps it in "+types.ExprString(target)+", which the rule does not follow")
		}
		return
	}
	if name.Name == "_" {
		return
	}
	object := origin(f.info.ObjectOf(name))
	if f.functions != nil && f.functions.written[object] != 0 {
		f.joined |= f.functions.written[object]
		return
	}
	f.hold(object)
	held, isParameter := f.parameters[object]
	if !isParameter || f.written[object] || !shared(object.Type()) {
		return
	}
	f.written[object] = true
	for _, use := range f.of[held.function] {
		if call, ok := callOf(use); ok {
			called := call.Node().(*ast.CallExpr)
			if held.index >= 0 && held.index < len(called.Args) {
				f.store(call, called.Args[held.index])
			} else if selector, ok := ast.Unparen(called.Fun).(*ast.SelectorExpr); ok && held.index == -1 {
				f.store(call, selector.X)
			}
		}
	}
}

func (f *flow) hold(object types.Object) {
	if object == nil || f.reached[object] {
		return
	}
	_, isFunction := object.(*types.Func)
	isFunction = isFunction || f.literals[object] != nil
	if !isFunction && !carries(object.Type()) {
		return
	}
	f.reached[object] = true
	if f.oneStep {
		return
	}
	if function := f.answers[object]; function != nil {
		f.hold(function)
	}
	for _, use := range f.of[object] {
		if !isFunction {
			f.climb(use)
			continue
		}
		call, ok := callOf(use)
		if !ok {
			f.refuse(use, "uses "+object.Name()+" as a value, which the rule does not follow")
			continue
		}
		f.climb(call)
	}
}

func callOf(use inspector.Cursor) (inspector.Cursor, bool) {
	if use.ParentEdgeKind() == edge.SelectorExpr_Sel {
		use = use.Parent()
	}
	use = use.UnparenEnclosing()
	return use.Parent(), use.ParentEdgeKind() == edge.CallExpr_Fun
}

func (f *flow) returned(at inspector.Cursor) {
	for enclosing := range at.Enclosing((*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)) {
		if declared, ok := enclosing.Node().(*ast.FuncDecl); ok {
			f.hold(f.info.Defs[declared.Name])
			return
		}
		if name := f.literalNames[enclosing.Node().(*ast.FuncLit)]; name != nil {
			f.hold(name)
			return
		}
		if call, ok := enclosing.Parent().Node().(*ast.CallExpr); ok && f.inTextPackage(calleeObject(f.info, call)) {
			if carries(f.info.TypeOf(call)) {
				f.climb(enclosing.Parent())
			}
			return
		}
		f.refuse(at, "returns it from a function literal, which the rule does not follow")
		return
	}
}

var textPackages = []string{"bytes", "errors", "fmt", "maps", "regexp", "slices", "strconv", "strings"}

func (f *flow) called(at inspector.Cursor, call *ast.CallExpr, kind edge.Kind, index int) (answers bool) {
	called := f.info.Types[ast.Unparen(call.Fun)]
	if called.IsBuiltin() {
		if astread.CalledName(ast.Unparen(call.Fun)) == "copy" {
			f.store(at, call.Args[0])
		}
		return carries(f.info.TypeOf(call))
	}
	if called.IsType() {
		return carries(f.info.TypeOf(call))
	}
	function, _ := calleeObject(f.info, call).(*types.Func)
	switch {
	case f.literals[calleeObject(f.info, call)] != nil:
		signature := calleeObject(f.info, call).Type().Underlying().(*types.Signature)
		if index >= 0 && signature.Params().Len() > 0 {
			f.hold(signature.Params().At(min(index, signature.Params().Len()-1)))
		}
	case function != nil && f.declared[function] && kind == edge.CallExpr_Fun:
		f.hold(function.Signature().Recv())
	case function != nil && f.declared[function]:
		f.hold(function.Signature().Params().At(min(index, function.Signature().Params().Len()-1)))
	case f.inTextPackage(function):
		f.handToCallbacks(at, call)
		held := at.Node()
		if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && kind == edge.CallExpr_Fun {
			held = selector.X
		}
		target := writtenTo(function, call)
		switch {
		case target == nil:
			return carries(f.info.TypeOf(call))
		case held == target:
		case isBuilder(f.info.TypeOf(target)):
			f.store(at, target)
		default:
			f.refuse(at, "passes it to "+types.ExprString(call.Fun))
		}
	default:
		f.refuse(at, "passes it to "+types.ExprString(call.Fun))
	}
	return false
}

func (f *flow) inTextPackage(object types.Object) bool {
	function, ok := object.(*types.Func)
	return ok && function != nil && function.Pkg() != nil && slices.Contains(textPackages, function.Pkg().Path())
}

func (f *flow) handToCallbacks(at inspector.Cursor, call *ast.CallExpr) {
	for _, argument := range call.Args {
		typ := f.info.TypeOf(argument)
		signature, isFunction := typ.Underlying().(*types.Signature)
		if !isFunction || strings.HasPrefix(types.TypeString(typ, nil), "iter.Seq") {
			continue
		}
		_, isLiteral := ast.Unparen(argument).(*ast.FuncLit)
		var named types.Object
		switch name := ast.Unparen(argument).(type) {
		case *ast.Ident:
			named = f.info.Uses[name]
		case *ast.SelectorExpr:
			named = f.info.Uses[name.Sel]
		}
		function, _ := named.(*types.Func)
		switch {
		case f.inTextPackage(named):
		case isLiteral || f.literals[named] != nil || function != nil && f.declared[function.Origin()]:
			for index := range signature.Params().Len() {
				f.hold(origin(signature.Params().At(index)))
			}
		default:
			f.refuse(at, "passes it to "+types.ExprString(argument))
		}
	}
}

func writtenTo(function *types.Func, call *ast.CallExpr) ast.Expr {
	parameters := function.Signature().Params()
	for index := range parameters.Len() {
		if types.TypeString(parameters.At(index).Type(), nil) == "io.Writer" {
			return call.Args[index]
		}
	}
	receiver := function.Signature().Recv()
	if receiver != nil && isBuilder(receiver.Type()) && strings.HasPrefix(function.Name(), "Write") {
		return ast.Unparen(call.Fun).(*ast.SelectorExpr).X
	}
	return nil
}

func isBuilder(typ types.Type) bool {
	if pointer, ok := typ.(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	return slices.Contains([]string{"bytes.Buffer", "strings.Builder"}, types.TypeString(typ, nil))
}

func shared(typ types.Type) bool {
	switch typ.Underlying().(type) {
	case *types.Pointer, *types.Slice, *types.Map, *types.Interface:
		return true
	}
	return false
}

func carries(typ types.Type) bool {
	if typ == nil {
		return false
	}
	if answers, ok := typ.(*types.Tuple); ok {
		for index := range answers.Len() {
			if carries(answers.At(index).Type()) {
				return true
			}
		}
		return false
	}
	if basic, ok := typ.Underlying().(*types.Basic); ok {
		return basic.Info()&types.IsString != 0
	}
	return !types.Identical(typ, types.Universe.Lookup("error").Type())
}

func (f *flow) refuse(at inspector.Cursor, how string) {
	function := "a package-level value"
	for enclosing := range at.Enclosing((*ast.FuncDecl)(nil)) {
		function = enclosing.Node().(*ast.FuncDecl).Name.Name
	}
	f.sent = append(f.sent, SentTrigger{At: at.Node().Pos(), How: function + " " + how})
}

package summary

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/doc"
	"go/token"
	"go/types"
	"hash"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

// Package is one package as a test binary compiles it, parsed with comments and type-checked with
// the bodies of its functions. Language is its Go language version. Embeds maps each file it
// embeds to the hash of its bytes. Own reports whether the package of a path is one of the
// repository's own modules. Unknown, when set, says why the analysis cannot be trusted.
type Package struct {
	Path     string
	Name     string
	Language string
	Fset     *token.FileSet
	Files    []File
	Info     *types.Info
	Embeds   map[string]string
	Own      func(path string) bool
	Unknown  string
}

// Analyze summarizes p.
func Analyze(p *Package) *Summary {
	a := &analysis{p: p, s: &Summary{Format: Format, Path: p.Path, Unknown: p.Unknown}, vars: map[types.Object]string{}}
	var inits []string
	for _, f := range p.Files {
		inits = append(inits, a.file(f)...)
	}
	for _, init := range p.Info.InitOrder {
		for _, v := range init.Lhs {
			if id := a.vars[v]; id != "" {
				a.s.Order = append(a.s.Order, id)
			}
		}
	}
	a.s.Order = append(a.s.Order, inits...)
	slices.SortFunc(a.s.Decls, func(x, y Decl) int { return strings.Compare(x.ID, y.ID) })
	return a.s
}

type analysis struct {
	p    *Package
	s    *Summary
	vars map[types.Object]string
	// inits and literals are how many init functions, and function literals of variables, the files so far hold.
	inits, literals int
}

type fileScan struct {
	File
	tf       *token.File
	outside  []string
	comment  []*ast.Comment
	examples map[string]*doc.Example
}

// runtimeLinks are the functions of the Go runtime that a package may give a name of its own. They say no more than what
// runtime/pprof gives everybody: the label of a goroutine, which the program itself has set, and the stacks of all goroutines.
var runtimeLinks = []string{
	"runtime/pprof.runtime_getProfLabel",
	"runtime/pprof.runtime_setProfLabel",
	"runtime.pprof_goroutineProfileWithLabels",
}

// isRuntimeLink says whether this comment gives one of them to the function that it stands above and that has no body. What
// such a function does is the toolchain's code, which every key holds, and the hash of the function holds the comment. At
// another place the comment would be in the hash of another declaration.
func isRuntimeLink(f *ast.File, c *ast.Comment) bool {
	words := strings.Fields(c.Text)
	if len(words) != 3 || words[0] != "//go:linkname" || !slices.Contains(runtimeLinks, words[2]) {
		return false
	}
	return slices.ContainsFunc(f.Decls, func(d ast.Decl) bool {
		fn, ok := d.(*ast.FuncDecl)
		return ok && fn.Recv == nil && fn.Body == nil && fn.Name.Name == words[1] && fn.Doc != nil && slices.Contains(fn.Doc.List, c)
	})
}

func (a *analysis) file(f File) (inits []string) {
	fs := &fileScan{File: f, tf: a.p.Fset.File(f.AST.FileStart), examples: map[string]*doc.Example{}}
	if strings.HasSuffix(f.Name, "_test.go") {
		for _, e := range doc.Examples(f.AST) {
			if e.Output != "" || e.EmptyOutput {
				fs.examples["Example"+e.Name] = e
			}
		}
	}
	for _, group := range f.AST.Comments {
		for _, c := range group.List {
			if isDirective(c.Text) {
				fs.comment = append(fs.comment, c)
			}
			if strings.HasPrefix(c.Text, "//go:linkname") && !isRuntimeLink(f.AST, c) && a.s.Unknown == "" {
				a.s.Unknown = a.p.Path + " joins declarations by //go:linkname in " + f.Name + ", which testkeys does not follow"
			}
		}
	}
	first, last := f.AST.Name.End(), f.AST.Name.End()
	for _, d := range f.AST.Decls {
		switch g, ok := d.(*ast.GenDecl); {
		case !ok:
			last = d.End()
		case g.Tok == token.IMPORT:
			first, last = d.End(), d.End()
		case len(g.Specs) > 0:
			last = g.Specs[len(g.Specs)-1].End()
		}
	}
	for _, c := range fs.comment {
		if c.Pos() < first || c.Pos() >= last {
			fs.outside = append(fs.outside, c.Text)
		}
	}
	at, nInit, nBlank := first, 0, 0
	for _, d := range f.AST.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if id := a.funcDecl(fs, at, d, &nInit); id != "" {
				inits = append(inits, id)
			}
			at = d.End()
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					a.typeSpec(fs, at, spec)
				case *ast.ValueSpec:
					if d.Tok == token.CONST {
						a.constSpec(fs, at, spec)
					} else {
						a.varSpec(fs, at, spec, &nBlank)
					}
				default:
					continue
				}
				at = spec.End()
			}
		}
	}
	return inits
}

func (a *analysis) add(d Decl, h hash.Hash, m *mentions) {
	d.Local = hex.EncodeToString(h.Sum(nil))
	delete(m.refs, d.ID)
	d.Refs, d.Entry = sorted(m.refs), m.entry
	if m.unresolved != "" && a.s.Unknown == "" {
		a.s.Unknown = d.ID + " uses the name " + m.unresolved + ", which the type checker did not resolve"
	}
	a.s.Decls = append(a.s.Decls, d)
}

func (a *analysis) start(fs *fileScan, kind string, from token.Pos, node ast.Node) hash.Hash {
	h := sha256.New()
	store.WriteParts(h, kind, a.p.Name, a.p.Language, strconv.Itoa(len(fs.outside)))
	store.WriteParts(h, fs.outside...)
	for _, c := range fs.comment {
		switch {
		case c.Pos() < from:
			// A //line or /*line*/ directive earlier in the file shifts the source positions
			// this declaration reports at run time, through runtime.Caller and the like, so its
			// text joins the hash even though it is attached to an earlier declaration.
			if isLineDirective(c.Text) {
				store.WriteParts(h, "line", c.Text)
			}
		case c.Pos() < node.Pos():
			store.WriteParts(h, "directive", c.Text)
			if strings.HasPrefix(c.Text, "//go:embed") {
				for _, file := range slices.Sorted(maps.Keys(a.p.Embeds)) {
					store.WriteParts(h, "embeds", file, a.p.Embeds[file])
				}
			}
		}
	}
	return h
}

func (a *analysis) source(fs *fileScan, h hash.Hash, node ast.Node, m *mentions) {
	writeTokens(h, fs.Src, fs.tf.Offset(node.Pos()), fs.tf.Offset(node.End()), func(offset int) string { return m.names[fs.tf.Pos(offset)] })
}

// place says where a declaration stands. Number is its number among those that have no name of their own.
func (a *analysis) place(fs *fileScan, node ast.Node, number int) *Place {
	from, to := fs.tf.Offset(node.Pos()), fs.tf.Offset(node.End())
	first, last := fs.tf.Position(node.Pos()), fs.tf.Position(node.End())
	p := &Place{File: first.Filename, From: first.Line, To: last.Line}
	h := sha256.New()
	store.WriteParts(h, strconv.Itoa(number))
	eachToken(fs.Src[from:to], func(offset int, tok token.Token, _ string) {
		if tok == token.COMMENT {
			return
		}
		at := fs.tf.Position(fs.tf.Pos(from + offset))
		store.WriteParts(h, at.Filename, strconv.Itoa(at.Line))
		if at.Filename != first.Filename || at.Line < p.From || at.Line > p.To {
			p.From, p.To = 0, 0
		}
	})
	p.Lines = hex.EncodeToString(h.Sum(nil))
	return p
}

// literals counts the function literals of an expression that stand in no other one.
func literals(values []ast.Expr) (n int) {
	for _, v := range values {
		ast.Inspect(v, func(node ast.Node) bool {
			_, is := node.(*ast.FuncLit)
			if is {
				n++
			}
			return !is
		})
	}
	return n
}

func (a *analysis) funcDecl(fs *fileScan, from token.Pos, d *ast.FuncDecl, nInit *int) (initID string) {
	fn, _ := a.p.Info.Defs[d.Name].(*types.Func)
	if fn == nil || d.Name.Name == "_" {
		return ""
	}
	decl := Decl{ID: declID(fn), Kind: "func", File: fs.Name}
	number := 0
	inTest := strings.HasSuffix(fs.Name, "_test.go")
	var example *doc.Example
	switch name := d.Name.Name; {
	case d.Recv != nil:
		decl.Kind = "method"
	case name == "init":
		decl.Kind, decl.Runs = "init", true
		decl.ID = a.p.Path + ".init#" + fs.Name + "#" + strconv.Itoa(*nInit)
		initID = decl.ID
		*nInit++
		number = a.inits
		a.inits++
		decl.Task = d.Body != nil && statements(d.Body.List)
		a.s.Task = a.s.Task || decl.Task
	case inTest && (isTest(name, "Test") && hasOnlyParam(fn, "T") || isTest(name, "Fuzz") && hasOnlyParam(fn, "F")):
		a.s.Tests = append(a.s.Tests, name)
	case fs.examples[name] != nil:
		a.s.Tests = append(a.s.Tests, name)
		example = fs.examples[name]
	case inTest && name == "TestMain" && hasOnlyParam(fn, "M"):
		a.s.TestMain = decl.ID
	}
	m := a.mentions(d)
	h := a.start(fs, decl.Kind, from, d)
	a.source(fs, h, d, m)
	if example != nil {
		store.WriteParts(h, "output", example.Output, strconv.FormatBool(example.Unordered))
	}
	decl.Place = a.place(fs, d, number)
	decl.Sig, decl.SigRefs = a.signature(fs, d, m)
	a.add(decl, h, m)
	return initID
}

// signature hashes a function without its body, and names what that part mentions.
func (a *analysis) signature(fs *fileScan, d *ast.FuncDecl, whole *mentions) (string, []string) {
	head, end := a.newMentions(), d.End()
	if d.Body != nil {
		end = d.Body.Pos()
		a.mention(head, d, d.Body)
	} else {
		a.mention(head, d, nil)
	}
	delete(head.refs, declID(a.p.Info.Defs[d.Name]))
	h := sha256.New()
	store.WriteParts(h, "signature", a.p.Name, a.p.Language)
	writeTokens(h, fs.Src, fs.tf.Offset(d.Pos()), fs.tf.Offset(end), func(offset int) string { return whole.names[fs.tf.Pos(offset)] })
	return hex.EncodeToString(h.Sum(nil)), sorted(head.refs)
}

// statements reports whether a body holds a statement that the compiler writes code for. An init
// function whose body holds none is left out of the package's initialization task.
func statements(body []ast.Stmt) bool {
	for _, s := range body {
		switch s := s.(type) {
		case *ast.EmptyStmt:
		case *ast.BlockStmt:
			if statements(s.List) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

func isTest(name, kind string) bool {
	rest, ok := strings.CutPrefix(name, kind)
	r, _ := utf8.DecodeRuneInString(rest)
	return ok && (rest == "" || !unicode.IsLower(r))
}

func hasOnlyParam(fn *types.Func, typeName string) bool {
	sig := fn.Signature()
	if sig.Params().Len() != 1 || sig.Results().Len() != 0 || sig.TypeParams().Len() != 0 {
		return false
	}
	return isTesting(sig.Params().At(0).Type(), typeName)
}

func isTesting(t types.Type, name string) bool {
	ptr, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "testing" && named.Obj().Name() == name
}

func (a *analysis) typeSpec(fs *fileScan, from token.Pos, s *ast.TypeSpec) {
	obj, _ := a.p.Info.Defs[s.Name].(*types.TypeName)
	if obj == nil || s.Name.Name == "_" {
		return
	}
	m := a.mentions(s)
	if named, ok := obj.Type().(*types.Named); ok && !obj.IsAlias() {
		for fn := range named.Methods() {
			m.object(fn)
		}
	}
	h := a.start(fs, "type", from, s)
	a.source(fs, h, s, m)
	a.add(Decl{ID: declID(obj), Kind: "type", File: fs.Name}, h, m)
}

func (a *analysis) constSpec(fs *fileScan, from token.Pos, s *ast.ValueSpec) {
	for _, name := range s.Names {
		obj, _ := a.p.Info.Defs[name].(*types.Const)
		if obj == nil || name.Name == "_" {
			continue
		}
		m := a.newMentions()
		if alias, ok := obj.Type().(*types.Alias); ok {
			m.object(alias.Obj())
		}
		if named, ok := types.Unalias(obj.Type()).(*types.Named); ok {
			m.object(named.Obj())
		}
		h := a.start(fs, "const", from, s)
		store.WriteParts(h, name.Name, types.TypeString(obj.Type(), (*types.Package).Path), obj.Val().ExactString())
		a.add(Decl{ID: declID(obj), Kind: "const", File: fs.Name}, h, m)
	}
}

func (a *analysis) varSpec(fs *fileScan, from token.Pos, s *ast.ValueSpec, nBlank *int) {
	runs, reads := false, false
	blocks := map[string]bool{}
	for _, v := range s.Values {
		if !inert(a.p.Info, v) {
			runs = true
			firstValue(a.p.Info, v, blocks)
			reads = reads || readsVariable(a.p.Info, v)
		}
	}
	place := a.place(fs, s, a.literals)
	a.literals += literals(s.Values)
	for i, name := range s.Names {
		obj := a.p.Info.Defs[name]
		decl := Decl{ID: declID(obj), Kind: "var", File: fs.Name, Place: place, Runs: runs, Blocks: sorted(blocks), Reads: reads}
		decl.Task = runs || i < len(s.Values) && allocates(a.p.Info, s.Values[i])
		if name.Name == "_" {
			decl.ID = a.p.Path + "._#" + fs.Name + "#" + strconv.Itoa(*nBlank)
			*nBlank++
			if !decl.Task {
				continue
			}
		}
		a.s.Task = a.s.Task || decl.Task
		a.vars[obj] = decl.ID
		m := a.mentions(s)
		h := a.start(fs, "var", from, s)
		a.source(fs, h, s, m)
		a.add(decl, h, m)
	}
}

func inert(info *types.Info, e ast.Expr) bool {
	e = ast.Unparen(e)
	if isConstant(info, e) {
		return true
	}
	switch e := e.(type) {
	case *ast.FuncLit:
		return true
	case *ast.Ident:
		_, isFunc := info.Uses[e].(*types.Func)
		return isFunc
	case *ast.SelectorExpr:
		_, isFunc := info.Uses[e.Sel].(*types.Func)
		return isFunc && info.Selections[e] == nil
	case *ast.UnaryExpr:
		_, literal := ast.Unparen(e.X).(*ast.CompositeLit)
		return e.Op == token.AND && literal && inert(info, e.X)
	case *ast.CompositeLit:
		t := info.TypeOf(e).Underlying()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem().Underlying()
		}
		_, isStruct := t.(*types.Struct)
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				if !isStruct && !isConstant(info, kv.Key) {
					return false
				}
				elt = kv.Value
			}
			if !inert(info, elt) {
				return false
			}
		}
		return true
	case *ast.CallExpr:
		if len(e.Args) != 1 {
			return false
		}
		if info.Types[e.Fun].IsType() {
			return isConstant(info, e.Args[0])
		}
		id, ok := ast.Unparen(e.Fun).(*ast.Ident)
		if !ok {
			return false
		}
		b, ok := info.Uses[id].(*types.Builtin)
		return ok && (b.Name() == "new" || b.Name() == "make") && info.Types[e.Args[0]].IsType()
	}
	return false
}

// allocates reports whether the compiler writes initialization code for an initializer that runs
// nothing: a map literal, wherever an inert literal holds one, new or make, which allocate, and a
// constant converted to runes. Every other inert form the compiler writes into the binary's data
// (StaticAssign in cmd/compile/internal/staticinit). A test of groups builds a program with each
// form and asks it.
func allocates(info *types.Info, e ast.Expr) bool {
	switch e := ast.Unparen(e).(type) {
	case *ast.UnaryExpr:
		return e.Op == token.AND && allocates(info, e.X)
	case *ast.CompositeLit:
		t := info.TypeOf(e).Underlying()
		if p, ok := t.(*types.Pointer); ok {
			t = p.Elem().Underlying()
		}
		if _, isMap := t.(*types.Map); isMap {
			return true
		}
		for _, elt := range e.Elts {
			if kv, ok := elt.(*ast.KeyValueExpr); ok {
				elt = kv.Value
			}
			if allocates(info, elt) {
				return true
			}
		}
	case *ast.CallExpr:
		if info.Types[e.Fun].IsType() {
			s, isSlice := info.TypeOf(e).Underlying().(*types.Slice)
			return isSlice && !info.Types[e.Args[0]].IsNil() && types.Identical(s.Elem().Underlying(), types.Typ[types.Int32])
		}
		id, ok := ast.Unparen(e.Fun).(*ast.Ident)
		if !ok {
			return false
		}
		b, isBuiltin := info.Uses[id].(*types.Builtin)
		return isBuiltin && (b.Name() == "new" || b.Name() == "make")
	}
	return false
}

func isConstant(info *types.Info, e ast.Expr) bool {
	tv := info.Types[e]
	return tv.Value != nil || tv.IsNil()
}

func sorted(set map[string]bool) []string {
	return slices.Sorted(maps.Keys(set))
}

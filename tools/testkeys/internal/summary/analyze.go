package summary

import (
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Package is one package as a test binary compiles it, parsed with comments and type-checked.
// Embeds maps each file the package embeds, by its slash path from the package's directory, to
// the hash of its bytes; Others maps each non-Go source file (assembly, C, .syso) to its bytes.
// Cgo marks a package that compiles cgo files: its tests' keys take it as one unit. Unknown, when
// set, says why the analysis cannot be trusted, and the summary carries it.
type Package struct {
	Path      string
	Name      string
	Std       bool
	Cgo       bool
	Fset      *token.FileSet
	Files     []*ast.File
	FileNames []string
	Types     *types.Package
	Info      *types.Info
	Embeds    map[string]string
	Others    map[string][]byte
	Unknown   string
}

// Analyze summarizes p.
func Analyze(p *Package) *Summary {
	a := &analysis{p: p, s: &Summary{Format: Format, Path: p.Path, Name: p.Name, Std: p.Std, Files: p.FileNames, Unknown: p.Unknown},
		varIDs: map[types.Object]string{}}
	a.linknames()
	a.hasOthers = len(p.Others) > 0
	var inits []string
	for i, f := range p.Files {
		inits = append(inits, a.file(p.FileNames[i], f)...)
	}
	a.otherFiles()
	a.initOrder(inits)
	sort.Slice(a.s.Decls, func(i, j int) bool { return a.s.Decls[i].ID < a.s.Decls[j].ID })
	return a.s
}

type analysis struct {
	p         *Package
	s         *Summary
	links     map[string]string
	hasOthers bool
	varIDs    map[types.Object]string
}

func (a *analysis) id(name string) string {
	return a.p.Path + "." + name
}

func (a *analysis) linknames() {
	a.links = map[string]string{}
	for _, f := range a.p.Files {
		for _, group := range f.Comments {
			for _, c := range group.List {
				fields := strings.Fields(c.Text)
				if len(fields) > 2 && fields[0] == "//go:linkname" {
					if target := linknameID(fields[2]); target != "" {
						a.links[fields[1]] = target
					}
				}
			}
		}
	}
}

func linknameID(target string) string {
	slash := strings.LastIndex(target, "/")
	rest := target[slash+1:]
	dot := strings.Index(rest, ".")
	if dot < 0 {
		return ""
	}
	pkg, name := target[:slash+1+dot], rest[dot+1:]
	name = strings.Replace(name, "(*", "(", 1)
	return pkg + "." + name
}

func (a *analysis) otherFiles() {
	if !a.hasOthers {
		return
	}
	declared := map[string]bool{}
	var layout []string
	for _, d := range a.s.Decls {
		declared[d.ID] = true
		if d.Kind == "type" || d.Kind == "const" {
			layout = append(layout, d.ID)
		}
	}
	names := make([]string, 0, len(a.p.Others))
	for name := range a.p.Others {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := make([]string, 0, 2*len(names))
	refs := map[string]bool{}
	for _, name := range names {
		body := a.p.Others[name]
		sum := sha256.Sum256(body)
		parts = append(parts, name, hex.EncodeToString(sum[:]))
		if !strings.HasSuffix(name, ".s") {
			continue
		}
		local, foreign := asmSymbols(string(body))
		for _, sym := range local {
			if id := a.id(sym); declared[id] {
				refs[id] = true
			}
		}
		for _, id := range foreign {
			refs[id] = true
		}
		if strings.Contains(string(body), `#include "go_asm.h"`) {
			for _, id := range layout {
				refs[id] = true
			}
		}
	}
	files := Decl{ID: a.id("$files"), Kind: "files", Local: hashStrings(parts...)}
	if a.p.Cgo {
		for i := range a.s.Decls {
			refs[a.s.Decls[i].ID] = true
			a.s.Decls[i].Refs = append(a.s.Decls[i].Refs, files.ID)
			sort.Strings(a.s.Decls[i].Refs)
		}
	}
	files.Refs = sorted(refs)
	a.s.Decls = append(a.s.Decls, files)
}

func asmSymbols(src string) (local, foreign []string) {
	pathRune := func(r rune) bool {
		return unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("_∕.-~", r)
	}
	for {
		i := strings.Index(src, "·")
		if i < 0 {
			return local, foreign
		}
		start := i
		for start > 0 {
			r, size := utf8.DecodeLastRuneInString(src[:start])
			if !pathRune(r) {
				break
			}
			start -= size
		}
		pkg := strings.ReplaceAll(src[start:i], "∕", "/")
		src = src[i+len("·"):]
		end := strings.IndexFunc(src, func(r rune) bool { return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') })
		if end < 0 {
			end = len(src)
		}
		if end == 0 {
			continue
		}
		first, _, _ := strings.Cut(pkg, "/")
		switch {
		case pkg == "":
			local = append(local, src[:end])
		case strings.Contains(first, "."):
			foreign = append(foreign, pkg+"."+src[:end])
		}
	}
}

func (a *analysis) file(name string, f *ast.File) []string {
	fileDirs, dirs := directives(f)
	test := strings.HasSuffix(name, "_test.go")
	var inits []string
	nInit, nBlank := 0, 0
	prev := f.Name.End()
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if id := a.funcDecl(name, d, test, &nInit, prev, fileDirs, dirs); id != "" {
				inits = append(inits, id)
			}
		case *ast.GenDecl:
			lo := prev
			for _, spec := range d.Specs {
				switch d.Tok {
				case token.TYPE:
					a.typeSpec(name, spec.(*ast.TypeSpec), lo, fileDirs, dirs)
				case token.VAR:
					a.varSpec(name, f, spec.(*ast.ValueSpec), lo, &nBlank, fileDirs, dirs)
				case token.CONST:
					a.constSpec(name, spec.(*ast.ValueSpec), lo, fileDirs, dirs)
				}
				lo = spec.End()
			}
		}
		prev = d.End()
	}
	return inits
}

func (a *analysis) funcDecl(file string, d *ast.FuncDecl, test bool, nInit *int, window token.Pos, fileDirs []string, dirs []*ast.Comment) string {
	fn, _ := a.p.Info.Defs[d.Name].(*types.Func)
	if fn == nil {
		return ""
	}
	decl := Decl{File: file, Kind: "func"}
	isInit := d.Recv == nil && d.Name.Name == "init"
	switch {
	case d.Recv != nil:
		decl.Kind = "method"
		decl.ID = ObjectID(fn)
		if named := namedOf(fn.Signature().Recv().Type()); named != nil {
			decl.Recv = ObjectID(named.Obj())
		}
		decl.Method = MethodName(fn)
		elems := map[string]bool{}
		namedIn(fn.Signature(), func(ref string) { elems[ref] = true })
		decl.Elems = sorted(elems)
	case isInit:
		decl.Kind = "init"
		decl.ID = a.id("init#" + file + "#" + strconv.Itoa(*nInit))
		decl.Always = true
		*nInit++
	default:
		decl.ID = ObjectID(fn)
	}
	if decl.ID == "" {
		return ""
	}
	var subtests []*subtest
	if test && d.Recv == nil && isTestFunc(d.Name.Name, fn) {
		subtests = findSubtests(a.p.Info, d.Body)
	} else if test && d.Recv == nil && d.Name.Name == "TestMain" && isTestMain(fn) {
		a.s.TestMain = decl.ID
	}
	subs := map[ast.Node]*sink{}
	addSubs(subs, subtests)
	top := newSink()
	w := newWalker(a.p.Info, top, subs, writtenVars(a.p.Info, d, false))
	top.write("func")
	w.node(d.Recv)
	w.node(d.Name)
	w.node(d.Type)
	w.node(d.Body)
	writeDirectives(top, fileDirs, dirs, window, d.End())
	(&convs{w: w}).funcDecl(d, fn)
	if d.Body == nil && a.hasOthers {
		top.refs[a.id("$files")] = true
	}
	if target, ok := a.links[d.Name.Name]; ok && d.Recv == nil {
		if d.Body == nil {
			top.refs[target] = true
		} else {
			decl.Provides = []string{target}
		}
	}
	delete(top.refs, decl.ID)
	fill(&decl, top)
	if subtests == nil {
		a.s.Decls = append(a.s.Decls, decl)
		if test && isTestFunc(d.Name.Name, fn) {
			a.s.Tests = append(a.s.Tests, Test{Name: d.Name.Name, ID: decl.ID})
		}
	} else {
		a.s.Tests = append(a.s.Tests, a.testDecls(decl, d.Name.Name, subtests))
	}
	if isInit {
		return decl.ID
	}
	return ""
}

func addSubs(subs map[ast.Node]*sink, list []*subtest) {
	for _, s := range list {
		subs[s.arg] = s.sink
		addSubs(subs, s.children)
	}
}

func (a *analysis) testDecls(own Decl, name string, subtests []*subtest) Test {
	t := Test{Name: name, ID: own.ID}
	full := own
	full.Refs = append([]string(nil), own.Refs...)
	if len(subtests) > 0 {
		part := own
		part.ID += OwnSuffix
		part.Kind = "test-part"
		a.s.Decls = append(a.s.Decls, part)
	}
	for _, s := range subtests {
		child := Decl{ID: own.ID + "/" + s.name, Kind: "subtest", File: own.File}
		fill(&child, s.sink)
		t.Subtests = append(t.Subtests, a.testDecls(child, name+"/"+s.name, s.children))
		full.Refs = append(full.Refs, child.ID)
	}
	sort.Strings(full.Refs)
	a.s.Decls = append(a.s.Decls, full)
	return t
}

func fill(d *Decl, s *sink) {
	d.Local = s.sum()
	d.Refs = sorted(s.refs)
	d.Dyn = sorted(s.dyn)
	d.Iface = sorted(s.iface)
	d.Writes = sorted(s.writes)
}

func isTestFunc(name string, fn *types.Func) bool {
	rest, ok := strings.CutPrefix(name, "Test")
	if !ok {
		return false
	}
	if r, _ := utf8.DecodeRuneInString(rest); rest != "" && unicode.IsLower(r) {
		return false
	}
	return hasOnlyParam(fn, "T")
}

func isTestMain(fn *types.Func) bool {
	return hasOnlyParam(fn, "M")
}

func hasOnlyParam(fn *types.Func, typeName string) bool {
	sig := fn.Signature()
	if sig.Params().Len() != 1 || sig.Results().Len() != 0 || sig.TypeParams().Len() != 0 {
		return false
	}
	ptr, ok := sig.Params().At(0).Type().(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := ptr.Elem().(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "testing" && named.Obj().Name() == typeName
}

func (a *analysis) typeSpec(file string, s *ast.TypeSpec, window token.Pos, fileDirs []string, dirs []*ast.Comment) {
	obj, _ := a.p.Info.Defs[s.Name].(*types.TypeName)
	if obj == nil {
		return
	}
	decl := Decl{ID: ObjectID(obj), Kind: "type", File: file}
	if decl.ID == "" {
		return
	}
	top := newSink()
	w := newWalker(a.p.Info, top, nil, nil)
	top.write("type")
	w.node(s)
	writeDirectives(top, fileDirs, dirs, window, s.End())
	elems := map[string]bool{}
	if named, ok := types.Unalias(obj.Type()).(*types.Named); ok && !obj.IsAlias() {
		namedIn(named.Underlying(), func(ref string) { elems[ref] = true })
		decl.MethodSet = methodSetHash(named)
	} else {
		namedIn(types.Unalias(obj.Type()), func(ref string) { elems[ref] = true })
	}
	delete(top.refs, decl.ID)
	fill(&decl, top)
	decl.Elems = sorted(elems)
	a.s.Decls = append(a.s.Decls, decl)
}

func (a *analysis) varSpec(file string, f *ast.File, s *ast.ValueSpec, window token.Pos, nBlank *int, fileDirs []string, dirs []*ast.Comment) {
	lo := window
	embeds := a.embedded(f, window, s.Pos())
	perName := len(s.Values) == len(s.Names)
	written := writtenVars(a.p.Info, s, true)
	for i, name := range s.Names {
		obj := a.p.Info.Defs[name]
		decl := Decl{Kind: "var", File: file}
		if name.Name == "_" {
			decl.ID = a.id("_#" + file + "#" + strconv.Itoa(*nBlank))
			*nBlank++
		} else if obj != nil {
			decl.ID = ObjectID(obj)
		}
		if decl.ID == "" {
			continue
		}
		if obj != nil {
			a.varIDs[obj] = decl.ID
		}
		values := s.Values
		if perName {
			values = s.Values[i : i+1]
		}
		top := newSink()
		w := newWalker(a.p.Info, top, nil, written)
		top.write("var", strconv.Itoa(i))
		for _, n := range s.Names {
			w.node(n)
		}
		w.node(s.Type)
		for _, v := range values {
			w.node(v)
		}
		writeDirectives(top, fileDirs, dirs, lo, s.End())
		top.write(embeds...)
		value := -1
		if perName {
			value = i
		}
		(&convs{w: w}).valueSpec(s, value)
		if target, ok := a.links[name.Name]; ok && len(s.Values) == 0 {
			top.refs[target] = true
		}
		decl.Always = impure(a.p.Info, values)
		delete(top.refs, decl.ID)
		fill(&decl, top)
		a.s.Decls = append(a.s.Decls, decl)
	}
}

func (a *analysis) constSpec(file string, s *ast.ValueSpec, window token.Pos, fileDirs []string, dirs []*ast.Comment) {
	lo := window
	for _, name := range s.Names {
		obj, _ := a.p.Info.Defs[name].(*types.Const)
		if obj == nil || name.Name == "_" {
			continue
		}
		decl := Decl{ID: ObjectID(obj), Kind: "const", File: file}
		if decl.ID == "" {
			continue
		}
		top := newSink()
		top.write("const", name.Name, typeString(obj.Type()), obj.Val().ExactString())
		writeDirectives(top, fileDirs, dirs, lo, s.End())
		namedIn(obj.Type(), func(ref string) { top.refs[ref] = true })
		fill(&decl, top)
		a.s.Decls = append(a.s.Decls, decl)
	}
}

func (a *analysis) embedded(f *ast.File, lo, hi token.Pos) []string {
	var patterns []string
	for _, group := range f.Comments {
		if group.End() <= lo || group.Pos() >= hi {
			continue
		}
		for _, c := range group.List {
			if rest, ok := strings.CutPrefix(c.Text, "//go:embed"); ok && c.Pos() > lo && c.Pos() < hi && (rest == "" || rest[0] == ' ' || rest[0] == '\t') {
				patterns = append(patterns, splitEmbed(rest)...)
			}
		}
	}
	if len(patterns) == 0 {
		return nil
	}
	var files []string
	for file := range a.p.Embeds {
		if embedMatches(patterns, file) {
			files = append(files, file)
		}
	}
	sort.Strings(files)
	out := []string{"embed", strconv.Itoa(len(files))}
	for _, f := range files {
		out = append(out, f, a.p.Embeds[f])
	}
	return out
}

func embedMatches(patterns []string, file string) bool {
	for _, p := range patterns {
		p = strings.TrimPrefix(p, "all:")
		for name := file; name != "." && name != ""; name = path.Dir(name) {
			if ok, _ := path.Match(p, name); ok {
				return true
			}
		}
	}
	return false
}

func splitEmbed(s string) []string {
	var out []string
	s = strings.TrimSpace(s)
	for s != "" {
		if s[0] == '"' || s[0] == '`' {
			end := strings.IndexByte(s[1:], s[0])
			if end < 0 {
				return append(out, s)
			}
			if u, err := strconv.Unquote(s[:end+2]); err == nil {
				out = append(out, u)
			}
			s = strings.TrimSpace(s[end+2:])
			continue
		}
		i := strings.IndexAny(s, " \t")
		if i < 0 {
			return append(out, s)
		}
		out = append(out, s[:i])
		s = strings.TrimSpace(s[i:])
	}
	return out
}

func (a *analysis) initOrder(inits []string) {
	always := map[string]bool{}
	for _, d := range a.s.Decls {
		if d.Always {
			always[d.ID] = true
		}
	}
	for _, init := range a.p.Info.InitOrder {
		for _, v := range init.Lhs {
			if id := a.varIDs[v]; id != "" && always[id] {
				a.s.Init = append(a.s.Init, id)
			}
		}
	}
	a.s.Init = append(a.s.Init, inits...)
}

func isDirective(text string) bool {
	return strings.HasPrefix(text, "//go:") || strings.HasPrefix(text, "//line ") || strings.HasPrefix(text, "/*line ") ||
		strings.HasPrefix(text, "//export ") || strings.HasPrefix(text, "// +build")
}

func directives(f *ast.File) ([]string, []*ast.Comment) {
	var fileDirs []string
	var all []*ast.Comment
	for _, group := range f.Comments {
		for _, c := range group.List {
			if !isDirective(c.Text) {
				continue
			}
			if c.Pos() < f.Package {
				fileDirs = append(fileDirs, c.Text)
			} else {
				all = append(all, c)
			}
		}
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.IMPORT {
			continue
		}
		for _, spec := range g.Specs {
			imp := spec.(*ast.ImportSpec)
			if imp.Path.Value != `"C"` {
				continue
			}
			if imp.Doc != nil {
				fileDirs = append(fileDirs, "cgo:"+imp.Doc.Text())
			} else if g.Doc != nil {
				fileDirs = append(fileDirs, "cgo:"+g.Doc.Text())
			}
		}
	}
	return fileDirs, all
}

func writeDirectives(s *sink, fileDirs []string, dirs []*ast.Comment, lo, hi token.Pos) {
	s.write("directives", strconv.Itoa(len(fileDirs)))
	s.write(fileDirs...)
	for _, d := range dirs {
		if lo <= d.Pos() && d.Pos() < hi {
			s.write(d.Text)
		}
	}
}

var safeBuiltins = map[string]bool{"len": true, "cap": true, "new": true, "min": true, "max": true,
	"complex": true, "real": true, "imag": true, "append": true}

func impure(info *types.Info, values []ast.Expr) bool {
	for _, v := range values {
		if !safe(info, v) {
			return true
		}
	}
	return false
}

func safe(info *types.Info, e ast.Expr) bool {
	if tv, ok := info.Types[e]; ok && (tv.Value != nil || tv.IsType()) {
		return true
	}
	switch e := e.(type) {
	case *ast.BasicLit, *ast.Ident, *ast.FuncLit:
		return true
	case *ast.ParenExpr:
		return safe(info, e.X)
	case *ast.SelectorExpr:
		sel, ok := info.Selections[e]
		return !ok || sel.Kind() == types.MethodExpr
	case *ast.CompositeLit:
		for _, elt := range e.Elts {
			if !safe(info, elt) {
				return false
			}
		}
		return true
	case *ast.KeyValueExpr:
		return safe(info, e.Key) && safe(info, e.Value)
	case *ast.UnaryExpr:
		switch e.Op {
		case token.AND, token.ADD, token.SUB, token.NOT, token.XOR:
			return safe(info, e.X)
		}
	case *ast.BinaryExpr:
		switch e.Op {
		case token.QUO, token.REM, token.SHL, token.SHR:
			if tv, ok := info.Types[e.Y]; !ok || tv.Value == nil {
				return false
			}
		}
		return safe(info, e.X) && safe(info, e.Y)
	case *ast.CallExpr:
		return safeCall(info, e)
	}
	return false
}

func safeCall(info *types.Info, call *ast.CallExpr) bool {
	if fun := info.Types[call.Fun]; fun.IsType() {
		switch t := fun.Type.Underlying().(type) {
		case *types.Array:
			return false
		case *types.Pointer:
			if _, ok := t.Elem().Underlying().(*types.Array); ok {
				return false
			}
		}
		return len(call.Args) == 1 && safe(info, call.Args[0])
	}
	id, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok {
		return false
	}
	b, ok := info.Uses[id].(*types.Builtin)
	if !ok {
		return false
	}
	for i, arg := range call.Args {
		switch {
		case b.Name() == "make" && i == 0:
		case b.Name() == "make":
			if tv, ok := info.Types[arg]; !ok || tv.Value == nil {
				return false
			}
		case !safeBuiltins[b.Name()] || !safe(info, arg):
			return false
		}
	}
	return b.Name() == "make" || safeBuiltins[b.Name()]
}

func sorted(set map[string]bool) []string {
	if len(set) == 0 {
		return nil
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

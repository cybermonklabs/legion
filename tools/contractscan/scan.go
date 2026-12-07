package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	goscanner "go/scanner"
	"go/token"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// request is what the caller asks for: the names the name rule matches, the member lists the
// structural rule matches (a struct matches a list when its members hold each member of it), and
// the files to read, relative to the root.
type request struct {
	Names        []string   `json:"names"`
	Requirements [][]string `json:"requirements"`
	Files        []string   `json:"files"`
}

// span locates a declaration that holds another, by its symbol and its lines.
type span struct {
	Symbol    string `json:"symbol"`
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
}

// declaration is one physical declaration the scan found, in the shape the TypeScript half's
// Declaration has (packages/contracts/scripts/contracts-scan.ts).
//
// Symbol is the declared name, Type.Method for a method, and for an anonymous struct the symbol
// of the declaration that holds it, a slash, and the fields between them joined by dots, or
// `struct` where no field names it. Name is the identifier the name rule reads, the bare name of
// a method, and empty for an anonymous struct. Line is the line At is the text of: the name's,
// or the struct keyword's. Occurrence counts the file's declarations of Symbol in source order,
// and At is the trimmed text of Line, with #<n> where several of them share it. Members, set for
// every struct, are its JSON members, and Unresolved says why they are unknown. Canonical is the
// declaration as go/printer prints it with no comment and no layout of the source.
type declaration struct {
	Language   string    `json:"language"`
	Path       string    `json:"path"`
	Symbol     string    `json:"symbol"`
	Name       string    `json:"name,omitempty"`
	Category   string    `json:"category"`
	Line       int       `json:"line"`
	StartLine  int       `json:"startLine"`
	EndLine    int       `json:"endLine"`
	At         string    `json:"at"`
	Occurrence int       `json:"occurrence"`
	Enclosing  []span    `json:"enclosing"`
	Members    *[]string `json:"members,omitempty"`
	Unresolved string    `json:"unresolved,omitempty"`
	Canonical  string    `json:"canonical"`
}

// failure is a file the scan could not read, by its path and, where it has one, its line.
type failure struct {
	Language string `json:"language"`
	Path     string `json:"path"`
	Line     int    `json:"line,omitempty"`
	Message  string `json:"message"`
}

type result struct {
	Files        int           `json:"files"`
	Declarations []declaration `json:"declarations"`
	Failures     []failure     `json:"failures"`
}

// scan reads the Go files of req under root, a directory at a time, so that only one package's
// trees are held at once.
func scan(root string, req request) (result, error) {
	files := req.Files
	if files == nil {
		listed, err := listFiles(root)
		if err != nil {
			return result{}, err
		}
		files = listed
	}
	byDir := map[string][]string{}
	var dirs []string
	count := 0
	for _, file := range files {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		count++
		dir := path.Dir(file)
		if _, seen := byDir[dir]; !seen {
			dirs = append(dirs, dir)
		}
		byDir[dir] = append(byDir[dir], file)
	}
	slices.Sort(dirs)
	s := &scanner{
		root:   root,
		names:  map[string]bool{},
		reqs:   req.Requirements,
		loader: newLoader(root),
		out:    result{Files: count, Declarations: []declaration{}, Failures: []failure{}},
	}
	for _, name := range req.Names {
		s.names[name] = true
	}
	for _, dir := range dirs {
		slices.Sort(byDir[dir])
		s.scanDir(byDir[dir])
	}
	return s.out, nil
}

// listFiles is every regular file `git ls-files -z -co --exclude-standard` lists under root:
// tracked files and untracked ones git does not ignore.
func listFiles(root string) ([]string, error) {
	cmd := exec.Command("git", "ls-files", "-z", "-co", "--exclude-standard")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files -z -co --exclude-standard in %s: %w", root, err)
	}
	var files []string
	for _, file := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if info, err := os.Lstat(filepath.Join(root, file)); err == nil && info.Mode().IsRegular() {
			files = append(files, file)
		}
	}
	return files, nil
}

type scanner struct {
	root   string
	names  map[string]bool
	reqs   [][]string
	loader *loader
	out    result
}

// goFile is one parsed file of the directory being scanned.
type goFile struct {
	*fileCtx
	path string
	src  []byte
	tf   *token.File
	ast  *ast.File
}

// record is one declaration of a file while its directory is scanned: a declaration the name
// rule reads, or a struct, or both where a type declaration declares a struct.
type record struct {
	decl   declaration
	print  ast.Node
	strct  *ast.StructType
	local  *localCtx
	key    string
	named  bool
	offset int
}

func (s *scanner) scanDir(files []string) {
	fset := token.NewFileSet()
	var parsed []*goFile
	packages := map[string]*goPackage{}
	for _, rel := range files {
		src, err := os.ReadFile(filepath.Join(s.root, filepath.FromSlash(rel)))
		if err != nil {
			s.fail(rel, 0, err.Error())
			continue
		}
		file, err := parser.ParseFile(fset, rel, src, parser.SkipObjectResolution)
		if err != nil {
			line := 0
			var list goscanner.ErrorList
			if errors.As(err, &list) && len(list) > 0 {
				line = list[0].Pos.Line
			}
			s.fail(rel, line, "the Go parser refuses it: "+err.Error())
			continue
		}
		pkg := packages[file.Name.Name]
		if pkg == nil {
			pkg = &goPackage{key: path.Dir(rel) + "\x00" + file.Name.Name, types: map[string][]*typeDecl{}}
			packages[file.Name.Name] = pkg
		}
		ctx := &fileCtx{pkg: pkg, module: s.loader.module(path.Dir(rel)), imports: importsOf(file)}
		pkg.add(file, ctx)
		parsed = append(parsed, &goFile{fileCtx: ctx, path: rel, src: src, tf: fset.File(file.Pos()), ast: file})
	}
	s.loader.prefetch(parsed)
	for _, file := range parsed {
		s.scanFile(file)
	}
}

func (s *scanner) fail(path string, line int, message string) {
	s.out.Failures = append(s.out.Failures, failure{Language: "go", Path: path, Line: line, Message: message})
}

// named is a declaration that holds what the walk visits below it.
type named struct {
	node ast.Node
	span span
}

func (s *scanner) scanFile(f *goFile) {
	var records []*record
	var nodes []ast.Node
	var holders []named
	var bodies []*ast.BlockStmt
	var params []*ast.FieldList
	line := func(pos token.Pos) int { return f.tf.Line(pos) }
	enclosing := func() []span {
		out := make([]span, 0, len(holders))
		for _, holder := range holders {
			out = append(out, holder.span)
		}
		return out
	}
	add := func(r *record, nameLine int) {
		r.decl.Language = "go"
		r.decl.Path = f.path
		r.decl.Line = nameLine
		r.decl.At = f.lineText(nameLine)
		r.decl.Enclosing = enclosing()
		r.local = &localCtx{bodies: slices.Clone(bodies), params: slices.Clone(params)}
		records = append(records, r)
	}
	declare := func(id *ast.Ident, symbol, category string, start, end token.Pos, print ast.Node) *record {
		r := &record{named: true, print: print, offset: f.tf.Offset(id.Pos())}
		r.decl.Symbol = symbol
		r.decl.Name = id.Name
		r.decl.Category = category
		r.decl.StartLine = line(start)
		r.decl.EndLine = line(end)
		add(r, line(id.Pos()))
		return r
	}
	ast.Inspect(f.ast, func(n ast.Node) bool {
		if n == nil {
			done := nodes[len(nodes)-1]
			nodes = nodes[:len(nodes)-1]
			if len(holders) > 0 && holders[len(holders)-1].node == done {
				holders = holders[:len(holders)-1]
			}
			if len(bodies) > 0 && funcBody(done) == bodies[len(bodies)-1] {
				bodies = bodies[:len(bodies)-1]
			}
			if len(params) > 0 && typeParams(done) == params[len(params)-1] {
				params = params[:len(params)-1]
			}
			return true
		}
		var parent ast.Node
		if len(nodes) > 0 {
			parent = nodes[len(nodes)-1]
		}
		nodes = append(nodes, n)
		if body := funcBody(n); body != nil {
			bodies = append(bodies, body)
		}
		if list := typeParams(n); list != nil {
			params = append(params, list)
		}
		switch n := n.(type) {
		case *ast.FuncDecl:
			symbol, kind := n.Name.Name, "go-func"
			if n.Recv != nil {
				symbol, kind = receiverBase(n.Recv)+"."+n.Name.Name, "go-method"
			}
			if n.Name.Name != "_" {
				declare(n.Name, symbol, kind, n.Pos(), n.End(), n)
			}
			holders = append(holders, named{n, span{symbol, line(n.Pos()), line(n.End())}})
		case *ast.TypeSpec:
			decl, _ := parent.(*ast.GenDecl)
			start := specStart(decl, n)
			if n.Name.Name != "_" {
				r := declare(n.Name, n.Name.Name, category(nodes, "type"), start, n.End(),
					&ast.GenDecl{Tok: token.TYPE, Specs: []ast.Spec{n}})
				if st, ok := n.Type.(*ast.StructType); ok {
					r.strct, r.key = st, specKey(n)
				}
			}
			holders = append(holders, named{n, span{n.Name.Name, line(start), line(n.End())}})
		case *ast.ValueSpec:
			decl, _ := parent.(*ast.GenDecl)
			start := specStart(decl, n)
			kind := "var"
			if decl != nil && decl.Tok == token.CONST {
				kind = "const"
			}
			first := ""
			for _, id := range n.Names {
				if id.Name == "_" {
					continue
				}
				if first == "" {
					first = id.Name
				}
				declare(id, id.Name, category(nodes, kind), start, n.End(), valuePrint(decl, n))
			}
			if first != "" {
				holders = append(holders, named{n, span{first, line(start), line(n.End())}})
			}
		case *ast.StructType:
			if spec, ok := parent.(*ast.TypeSpec); ok && spec.Type == n {
				break
			}
			symbol := "/" + fieldPath(nodes, holders, "struct")
			if len(holders) > 0 {
				symbol = holders[len(holders)-1].span.Symbol + symbol
			}
			r := &record{print: n, strct: n, key: fmt.Sprintf("%p", n), offset: f.tf.Offset(n.Pos())}
			r.decl.Symbol = symbol
			r.decl.Category = "go-struct"
			r.decl.StartLine = line(n.Pos())
			r.decl.EndLine = line(n.End())
			add(r, line(n.Pos()))
		}
		return true
	})
	s.finish(f, records)
}

// funcBody is the body of a function declaration or literal: a scope its local types are
// declared in.
func funcBody(n ast.Node) *ast.BlockStmt {
	switch n := n.(type) {
	case *ast.FuncDecl:
		return n.Body
	case *ast.FuncLit:
		return n.Body
	}
	return nil
}

// typeParams is the type parameter list a generic type or function declares, which an embedded
// field can name.
func typeParams(n ast.Node) *ast.FieldList {
	switch n := n.(type) {
	case *ast.TypeSpec:
		return n.TypeParams
	case *ast.FuncDecl:
		return n.Type.TypeParams
	}
	return nil
}

// category is the name-rule category of the spec on top of nodes: a local one where its
// declaration is a statement of a function body, which a DeclStmt wraps.
func category(nodes []ast.Node, kind string) string {
	if len(nodes) >= 3 {
		if _, ok := nodes[len(nodes)-3].(*ast.DeclStmt); ok {
			return "go-local-" + kind
		}
	}
	return "go-" + kind
}

// specStart is where a spec's declaration starts: its keyword where the declaration holds it
// alone, else the spec itself.
func specStart(decl *ast.GenDecl, spec ast.Spec) token.Pos {
	if decl != nil && !decl.Lparen.IsValid() {
		return decl.Pos()
	}
	return spec.Pos()
}

// valuePrint is the node a const or var spec prints as: the spec under its keyword, or, for a
// const of a group whose value comes from its place in the group (no value of its own, or one
// that reads iota), the whole group.
func valuePrint(decl *ast.GenDecl, spec *ast.ValueSpec) ast.Node {
	if decl == nil {
		return spec
	}
	if decl.Tok == token.CONST && decl.Lparen.IsValid() && (len(spec.Values) == 0 || readsIota(spec)) {
		return decl
	}
	return &ast.GenDecl{Tok: decl.Tok, Specs: []ast.Spec{spec}}
}

func readsIota(spec *ast.ValueSpec) bool {
	found := false
	for _, value := range spec.Values {
		ast.Inspect(value, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
				found = true
			}
			return !found
		})
	}
	return found
}

// fieldPath names an anonymous struct by the fields between it and the declaration that holds
// it, outermost first, or `fallback` where no field does.
func fieldPath(nodes []ast.Node, holders []named, fallback string) string {
	from := 0
	if len(holders) > 0 {
		holder := holders[len(holders)-1].node
		for i, n := range nodes {
			if n == holder {
				from = i
			}
		}
	}
	var names []string
	for _, n := range nodes[from:] {
		field, ok := n.(*ast.Field)
		if !ok {
			continue
		}
		if len(field.Names) > 0 {
			names = append(names, field.Names[0].Name)
		} else if name := embeddedName(field.Type); name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return fallback
	}
	return strings.Join(names, ".")
}

// receiverBase is the name of the type a method's receiver is, without a pointer or type
// parameters.
func receiverBase(recv *ast.FieldList) string {
	if recv == nil || len(recv.List) == 0 {
		return ""
	}
	x := recv.List[0].Type
	if star, ok := x.(*ast.StarExpr); ok {
		x = star.X
	}
	switch g := x.(type) {
	case *ast.IndexExpr:
		x = g.X
	case *ast.IndexListExpr:
		x = g.X
	}
	if id, ok := x.(*ast.Ident); ok {
		return id.Name
	}
	return ""
}

// lineText is the trimmed text of the file's line n.
func (f *goFile) lineText(n int) string {
	start := f.tf.Offset(f.tf.LineStart(n))
	end := len(f.src)
	if n < f.tf.LineCount() {
		end = f.tf.Offset(f.tf.LineStart(n + 1))
	}
	return strings.TrimSpace(string(f.src[start:end]))
}

// finish numbers each record among the file's declarations of its symbol, reads each struct's
// members, and emits what the request asks for, printed after every position is read.
func (s *scanner) finish(f *goFile, records []*record) {
	slices.SortStableFunc(records, func(a, b *record) int { return a.offset - b.offset })
	groups := map[string][]*record{}
	for _, r := range records {
		groups[r.decl.Symbol] = append(groups[r.decl.Symbol], r)
	}
	for _, group := range groups {
		texts := map[string]int{}
		for _, r := range group {
			texts[r.decl.At]++
		}
		seen := map[string]int{}
		for i, r := range group {
			r.decl.Occurrence = i + 1
			if texts[r.decl.At] > 1 {
				seen[r.decl.At]++
				r.decl.At = fmt.Sprintf("%s#%d", r.decl.At, seen[r.decl.At])
			}
		}
	}
	var emitted []*record
	for _, r := range records {
		emit := r.named && s.names[r.decl.Name]
		if r.strct != nil {
			root := resolved{kind: kindStruct, strct: r.strct, ctx: f.fileCtx, local: r.local, key: r.key}
			names, why := s.members(root)
			if why != "" {
				r.decl.Unresolved = why
				emit = true
			} else {
				r.decl.Members = &names
				emit = emit || s.satisfies(names)
			}
		}
		if emit {
			emitted = append(emitted, r)
		}
	}
	for _, r := range emitted {
		zeroPositions(r.print)
	}
	for _, r := range emitted {
		r.decl.Canonical = canonical(r.print)
		s.out.Declarations = append(s.out.Declarations, r.decl)
	}
}

// satisfies is whether members hold every member of one of the request's requirements.
func (s *scanner) satisfies(members []string) bool {
	have := map[string]bool{}
	for _, m := range members {
		have[m] = true
	}
	for _, req := range s.reqs {
		all := true
		for _, m := range req {
			if !have[m] {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

var posType = reflect.TypeOf(token.NoPos)

// zeroPositions clears every position in the tree under n, so go/printer lays it out from its
// syntax alone: the source's line breaks between items and its blank lines are positions.
func zeroPositions(n ast.Node) {
	ast.Inspect(n, func(x ast.Node) bool {
		if x == nil {
			return false
		}
		v := reflect.ValueOf(x)
		if v.Kind() != reflect.Pointer || v.IsNil() || v.Elem().Kind() != reflect.Struct {
			return true
		}
		v = v.Elem()
		for i := range v.NumField() {
			if field := v.Field(i); field.Type() == posType && field.CanSet() {
				field.SetInt(0)
			}
		}
		return true
	})
}

var printConfig = printer.Config{Mode: printer.UseSpaces | printer.TabIndent, Tabwidth: 8}

// canonical is n as go/printer prints it with gofmt's settings. The scan parses no comment, so
// none prints.
func canonical(n ast.Node) string {
	var b bytes.Buffer
	if err := printConfig.Fprint(&b, token.NewFileSet(), n); err != nil {
		return "go/printer: " + err.Error()
	}
	return b.String()
}

// importsOf is each import of a file, by the name it gives the package ("" where it names none)
// and its path.
func importsOf(file *ast.File) []importSpec {
	var out []importSpec
	for _, spec := range file.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		name := ""
		if spec.Name != nil {
			name = spec.Name.Name
		}
		out = append(out, importSpec{name: name, path: p})
	}
	return out
}

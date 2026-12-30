// count compares the rows of the shared test lists of Dispatch's API before and after the split.
//
//	count <folder> <before.zip> <after.zip> <lifted.tsv> <owners.tsv>
//
// A row is its key and its source as tokens. On the side before, a row that a loop makes is written
// once for each turn. On the side after, a local that became a package function has its old name
// again, and each such claim of lifted.tsv is held to the two declarations.
package main

import (
	"archive/zip"
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const api = "packages/envoy/internal/dispatch/api"

func stop(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "count: "+format+"\n", args...)
	os.Exit(1)
}

type file struct {
	name string
	src  []byte
	fset *token.FileSet
	ast  *ast.File
}

func (f *file) text(n ast.Node) string {
	return string(f.src[f.fset.Position(n.Pos()).Offset:f.fset.Position(n.End()).Offset])
}

type side struct {
	folders map[string][]*file
	frozen  map[string]bool
	names   map[string][]renamed
	inline  map[string]*ast.FuncDecl
	inFile  map[*ast.FuncDecl]*file
	// values gives the text of each constant that a package declares.
	values map[string]map[string]string
}

// hooks are the closures that added rows and are now functions that return them.
var hooks = map[string]bool{"callerHook": true, "callerDocumentHook": true, "callerPlainHook": true, "callerPauseHook": true, "callerWorkerPauseHook": true}

var (
	socketMount    = regexp.MustCompile(`(?m)^var documentSocketPath = routing\.Mount\([^"\n]*, http\.MethodGet, ("[^"]+"),`)
	documentSocket string
)

var constant = regexp.MustCompile(`(?m)^(?:\t|const )(\w+)(?: string)?[ \t]+= (.+)$`)

type row struct{ list, key, text, file string }

var (
	routePattern = regexp.MustCompile(`(?m)^\s*Pattern:\s*"([^"]+)"`)
	routeMethod  = regexp.MustCompile(`(?m)^\s*Method:\s*http\.Method([A-Za-z]+),`)
	moduleFile   = regexp.MustCompile(`^module_([a-z]+?)(_test)?\.go$`)
)

func read(name string) *side {
	archive, err := zip.OpenReader(name)
	if err != nil {
		stop("%v", err)
	}
	s := &side{folders: map[string][]*file{}, frozen: map[string]bool{}, names: map[string][]renamed{}, inline: map[string]*ast.FuncDecl{}, inFile: map[*ast.FuncDecl]*file{}, values: map[string]map[string]string{}}
	for _, entry := range archive.File {
		folder, base := strings.TrimPrefix(path.Dir(entry.Name), api+"/"), path.Base(entry.Name)
		isRoute := strings.HasPrefix(base, "route_api_v1") && strings.HasPrefix(entry.Name, api+"/")
		inScope := slices.ContainsFunc(every, func(l list) bool { return l.folder == folder })
		if path.Dir(entry.Name) == path.Dir(api)+"/accesslog" {
			folder = "accesslog"
		}
		declares := folder == "core" || folder == "accesslog" || strings.HasSuffix(entry.Name, "/api/mounted_paths.go")
		if !strings.HasSuffix(base, ".go") || !isRoute && !inScope && !declares {
			continue
		}
		r, err := entry.Open()
		if err != nil {
			stop("%v", err)
		}
		src, err := io.ReadAll(r)
		if err != nil {
			stop("%v", err)
		}
		if isRoute {
			pattern, method := routePattern.FindSubmatch(src), routeMethod.FindSubmatch(src)
			if pattern != nil && method != nil && !strings.Contains(string(pattern[1]), "/_test") {
				s.frozen[strings.ToUpper(string(method[1]))+" "+string(pattern[1])] = true
			}
			continue
		}
		if s.values[folder] == nil {
			s.values[folder] = map[string]string{}
		}
		for _, declared := range constant.FindAllSubmatch(src, -1) {
			if _, first := s.values[folder][string(declared[1])]; !first {
				s.values[folder][string(declared[1])] = string(declared[2])
			}
		}
		if mounted := socketMount.FindSubmatch(src); mounted != nil {
			documentSocket = string(mounted[1])
		}
		if declares || folder != lists[0].folder {
			continue
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, base, src, parser.SkipObjectResolution)
		if err != nil {
			stop("%v", err)
		}
		f := &file{base, src, fset, parsed}
		s.folders[folder] = append(s.folders[folder], f)
		for _, d := range parsed.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok {
				s.inFile[fn] = f
			}
		}
	}
	return s
}

func (s *side) function(folder, receiver, name string) (*file, *ast.FuncDecl) {
	for _, f := range s.folders[folder] {
		for _, d := range f.ast.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name {
				continue
			}
			if receiver == "" && fn.Recv == nil || fn.Recv != nil && strings.TrimPrefix(f.text(fn.Recv.List[0].Type), "*") == receiver {
				return f, fn
			}
		}
	}
	return nil, nil
}

// adds yields the rows that each module's file of a folder adds to one variable.
func (s *side) adds(folder, name string, yield func(f *file, arg ast.Expr)) {
	for _, f := range s.folders[folder] {
		for _, d := range f.ast.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.VAR {
				continue
			}
			for _, spec := range g.Specs {
				for _, value := range spec.(*ast.ValueSpec).Values {
					call, ok := value.(*ast.CallExpr)
					if !ok {
						continue
					}
					called := strings.TrimPrefix(f.text(call.Fun), "apitest.")
					if len(call.Args) == 0 {
						continue
					}
					first, to := 0, f.text(call.Args[0])
					switch {
					case called == "AddRows":
						first = 2
					case called == "AppendRows":
						first = 3
					case strings.HasSuffix(called, ".Add"):
						first, to = 1, strings.TrimSuffix(called, ".Add")
					default:
						continue
					}
					if strings.TrimPrefix(strings.TrimPrefix(to, "&"), "apitest.") != name {
						continue
					}
					if at := f.text(call.Args[min(first, 2)-1]); at != strconv.Quote(name) {
						stop("%s: rows of %s are added under the name %s", f.name, name, at)
					}
					for _, arg := range call.Args[first:] {
						yield(f, arg)
					}
				}
			}
		}
	}
}

func (s *side) variable(folder, name string) (*file, ast.Expr) {
	for _, f := range s.folders[folder] {
		for _, d := range f.ast.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.VAR {
				continue
			}
			for _, spec := range g.Specs {
				value := spec.(*ast.ValueSpec)
				for i, id := range value.Names {
					if id.Name == name && i < len(value.Values) {
						return f, value.Values[i]
					}
				}
			}
		}
	}
	return nil, nil
}

// canon is source as tokens, with the names of env written as their texts.
func (s *side) canon(folder, text string, env map[string]string) string {
	toks := put(scan(text), env)
	return strings.Join(fold(rename(toks, s.names[folder])), " ")
}

var methodName = regexp.MustCompile(`http \. Method([A-Z][a-z]+)`)

var packages = map[string]string{"core": "core", "accesslog": "accesslog", "apitest": "apitest", "testserver": "apitest/testserver"}

// resolved is source as tokens with each constant that is a string written as that string.
func (s *side) resolved(folder, text string) []string {
	// The document socket is mounted by a call, of which this reads the method and the path.
	text = strings.Replace(text, "api . DocumentSocketPathForTest . Pattern ( )", documentSocket, 1)
	text = methodName.ReplaceAllStringFunc(text, func(name string) string {
		return strconv.Quote(strings.ToUpper(strings.TrimPrefix(name, "http . Method")))
	})
	toks := scan(text)
	var out []string
	for i := 0; i < len(toks); i++ {
		in, name := folder, toks[i]
		if other, ok := packages[name]; ok && i+2 < len(toks) && toks[i+1] == "." {
			in, name = other, toks[i+2]
			i += 2
		}
		value := []string{name}
		if token.IsIdentifier(name) {
			if declared, ok := s.values[in][name]; ok {
				value = s.resolved(in, declared)
			}
		}
		out = append(out, value...)
	}
	return fold(out)
}

// reader collects the rows of one list from the forms in which a function makes them.
type reader struct {
	s    *side
	l    list
	f    *file
	rows *[]row
	// consts are the constants that the function declares, which a key can name.
	consts map[string]string
	// in is the file that calls the builder whose text the reader reads.
	in *file
}

// postCallRead is a row that names a call of postCalls by v1PostCall, or by the index that split writes.
var postCallRead = regexp.MustCompile(`\bv1PostCall(?: \(|s \[) ("[^"]*") [)\]]`)

func (r *reader) keep(key, text string, env map[string]string) {
	if r.l.typed != "" && strings.HasPrefix(text, r.l.typed+"{") {
		text = strings.TrimPrefix(text, r.l.typed)
	}
	written := func(text string, env map[string]string) string {
		if len(r.l.names) == 0 || moduleFile.FindStringSubmatch(r.f.name) == nil {
			return r.s.canon(r.l.folder, text, env)
		}
		return strings.Join(fold(rename(strings.Fields(r.s.canon(r.l.folder, text, env)), r.l.names)), " ")
	}
	named := strings.Join(fold(put(strings.Split(written(key, env), " "), r.consts)), " ")
	in := r.f
	if r.in != nil {
		in = r.in
	}
	for _, read := range postCallRead.FindAllStringSubmatch(written(text, env), -1) {
		if f, value := r.s.variable(r.l.folder, "v1PostCalls"); value == nil || !strings.Contains(f.text(value), read[1]+":") {
			stop("%s of %s reads the call of %s, and v1PostCalls has none", named, r.l.name, read[1])
		}
	}
	*r.rows = append(*r.rows, row{r.l.name, named, postCallRead.ReplaceAllString(written(text, env), "postCalls [ $1 ]"), in.name})
}

// element is one element of a slice or a map literal. Its key is a map's key, the field that the
// list names, or the first argument of the calls that make it.
func (r *reader) element(e ast.Expr, env map[string]string) {
	if kv, ok := e.(*ast.KeyValueExpr); ok {
		text := r.f.text(kv.Value)
		if r.l.byReason {
			text = r.reason(text)
		}
		r.keep(r.f.text(kv.Key), text, env)
		return
	}
	key := e
	for {
		call, ok := key.(*ast.CallExpr)
		if !ok || len(call.Args) == 0 {
			break
		}
		key = call.Args[0]
	}
	if lit, ok := key.(*ast.CompositeLit); ok {
		for i, element := range lit.Elts {
			if kv, ok := element.(*ast.KeyValueExpr); ok {
				if r.f.text(kv.Key) == r.l.field {
					key = kv.Value
				}
			} else if i == r.l.index {
				key = element
			}
		}
	}
	r.keep(r.f.text(key), r.f.text(e), env)
}

// reason gives the words of a reason, which is a constant of the function or of the package.
func (r *reader) reason(name string) string {
	words, held := r.consts[name]
	if !held {
		words, held = r.s.values[r.l.folder][name]
	}
	if !held {
		stop("%s: a row of %s has the reason %s, which is no constant", r.f.name, r.l.name, name)
	}
	return words
}

// elements reads the rows of a literal, which can stand in the call that joins them with the modules'
// or under a name of its own that the list is a copy of.
func (r *reader) elements(e ast.Expr, env map[string]string) bool {
	if call, ok := e.(*ast.CallExpr); ok && r.f.text(call.Fun) == "maps.Clone" {
		of := *r
		of.f, e = r.s.variable(r.l.folder, r.f.text(call.Args[0]))
		return e != nil && of.elements(e, env)
	}
	if call, ok := e.(*ast.CallExpr); ok && strings.HasSuffix(r.f.text(call.Fun), "JoinRows") && len(call.Args) > 2 {
		e = call.Args[2]
	}
	lit, ok := e.(*ast.CompositeLit)
	if !ok {
		return false
	}
	for _, element := range lit.Elts {
		r.element(element, env)
	}
	return true
}

// turns gives the names of each turn of a loop over a literal, or false for another loop.
func (r *reader) turns(loop *ast.RangeStmt, env map[string]string) ([]map[string]string, bool) {
	lit, ok := loop.X.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	array, ok := lit.Type.(*ast.ArrayType)
	if !ok {
		return nil, false
	}
	var fields []string
	if structure, ok := array.Elt.(*ast.StructType); ok {
		for _, field := range structure.Fields.List {
			for _, id := range field.Names {
				fields = append(fields, id.Name)
			}
		}
	}
	var out []map[string]string
	for _, element := range lit.Elts {
		inner := maps.Clone(env)
		if inner == nil {
			inner = map[string]string{}
		}
		name := r.f.text(loop.Value)
		if fields == nil {
			inner[name] = r.f.text(element)
		} else {
			for i, field := range fields {
				inner[name+"."+field] = r.f.text(element.(*ast.CompositeLit).Elts[i])
			}
		}
		out = append(out, inner)
	}
	return out, true
}

func (r *reader) statements(list []ast.Stmt, env map[string]string) {
	for _, stmt := range list {
		switch stmt := stmt.(type) {
		case *ast.DeclStmt:
			if decl := stmt.Decl.(*ast.GenDecl); decl.Tok == token.CONST {
				if r.consts == nil {
					r.consts = map[string]string{}
				}
				for _, spec := range decl.Specs {
					value := spec.(*ast.ValueSpec)
					for i, name := range value.Names {
						r.consts[name.Name] = r.f.text(value.Values[i])
					}
				}
			}
		case *ast.ReturnStmt:
			if len(stmt.Results) != 1 || r.elements(stmt.Results[0], env) {
				continue
			}
			if call, ok := stmt.Results[0].(*ast.CallExpr); ok && r.l.builder != "" && strings.HasSuffix(r.f.text(call.Fun), "."+r.l.builder) {
				r.built(r.f.text(call.Args[0]))
			}
		case *ast.IfStmt:
			if id, ok := stmt.Cond.(*ast.Ident); ok && env[id.Name] == "true" {
				r.statements(stmt.Body.List, env)
			}
			r.change(stmt, env)
		case *ast.RangeStmt:
			turns, ok := r.turns(stmt, env)
			if ok {
				for _, turn := range turns {
					r.statements(stmt.Body.List, turn)
				}
				continue
			}
			if lit, isLit := stmt.X.(*ast.CompositeLit); isLit && r.l.pairs != "" && r.f.text(lit.Type) == r.l.pairs {
				r.elements(lit, env)
			} else if isLit && r.l.byReason {
				for _, element := range lit.Elts {
					kv := element.(*ast.KeyValueExpr)
					for _, key := range kv.Value.(*ast.CompositeLit).Elts {
						r.keep(r.f.text(key), r.reason(r.f.text(kv.Key)), env)
					}
				}
			} else if isLit {
				// A loop over a map whose turns this does not follow is one row.
				r.keep(strconv.Quote("a loop"), r.f.text(stmt), env)
			}
		case *ast.AssignStmt:
			if len(stmt.Lhs) != 1 || len(stmt.Rhs) != 1 {
				continue
			}
			left := r.f.text(stmt.Lhs[0])
			if (left == r.l.local || left == "rows") && r.elements(stmt.Rhs[0], env) {
				continue
			}
			if call, ok := stmt.Rhs[0].(*ast.CallExpr); ok && left == r.l.local && r.f.text(call.Fun) == "append" && !call.Ellipsis.IsValid() {
				for _, element := range call.Args[1:] {
					r.element(element, env)
				}
				continue
			}
			if index, ok := stmt.Lhs[0].(*ast.IndexExpr); ok && r.f.text(index.X) == "requests" && r.l.name == "callerRequests" {
				r.keep(r.f.text(index.Index), "set "+r.expand(stmt.Rhs[0], env), env)
				continue
			}
			if env != nil && r.l.env == nil {
				env[left] = r.s.canon(r.l.folder, r.f.text(stmt.Rhs[0]), env)
			}
		case *ast.ExprStmt:
			call, ok := stmt.X.(*ast.CallExpr)
			if !ok || r.l.adds == nil {
				continue
			}
			name := r.f.text(call.Fun)
			switch {
			case name == "add":
				r.keep(r.f.text(call.Args[0]), r.expand(call.Args[1], env), env)
			case slices.Contains(r.l.adds, name):
				r.keep(r.f.text(call.Args[0]), r.f.text(call), env)
			}
		}
	}
}

// built reads the rows that the list's builder makes for a version.
func (r *reader) built(version string) {
	f, fn := r.s.function(r.l.folder, r.l.receiver, r.l.builder)
	if fn == nil {
		stop("%s has no builder %s", r.l.folder, r.l.builder)
	}
	name := fn.Type.Params.List[0].Names[0].Name
	(&reader{s: r.s, l: r.l, f: f, rows: r.rows, in: r.f}).statements(fn.Body.List, map[string]string{name: version})
}

// change reads the request that wraps one that is there already.
func (r *reader) change(stmt *ast.IfStmt, env map[string]string) {
	if stmt.Init == nil || r.l.name != "callerRequests" || !strings.HasPrefix(r.f.text(stmt.Init), "build, ok := requests[") {
		return
	}
	set := stmt.Body.List[0].(*ast.AssignStmt)
	r.keep(r.f.text(set.Lhs[0].(*ast.IndexExpr).Index), "change "+r.expand(set.Rhs[0], env), env)
}

// expand writes a call of a function that makes one row's value as that value.
func (r *reader) expand(e ast.Expr, env map[string]string) string {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return r.f.text(e)
	}
	fn := r.s.inline[r.f.text(call.Fun)]
	if fn == nil {
		return r.f.text(e)
	}
	given := map[string]string{}
	i := 0
	for _, field := range fn.Type.Params.List {
		for _, id := range field.Names {
			given[id.Name] = r.f.text(call.Args[i])
			i++
		}
	}
	in := r.s.inFile[fn]
	return r.s.canon(r.l.folder, in.text(fn.Body.List[len(fn.Body.List)-1].(*ast.ReturnStmt).Results[0]), given)
}

func (s *side) rows(l list) []row {
	var rows []row
	if f, value := s.variable(l.folder, l.name); value != nil {
		r := &reader{s: s, l: l, f: f, rows: &rows}
		if !r.elements(value, nil) {
			stop("%s is no literal", l.name)
		}
	} else if l.function != "" {
		f, fn := s.function(l.folder, l.receiver, l.function)
		if fn == nil {
			stop("%s has no function %s", l.folder, l.function)
		}
		r := &reader{s: s, l: l, f: f, rows: &rows}
		if _, builder := s.function(l.folder, l.receiver, l.builder); l.builder != "" && builder != nil {
			r.built(`"v1"`)
		} else {
			r.statements(fn.Body.List, l.env)
		}
	}
	for _, name := range append([]string{l.name, l.registry}, l.more...) {
		if name == "" {
			continue
		}
		s.adds(l.folder, name, func(f *file, arg ast.Expr) {
			r := &reader{s: s, l: l, f: f, rows: &rows}
			lit, ok := arg.(*ast.CompositeLit)
			if !ok {
				call := arg.(*ast.CallExpr)
				r.keep(f.text(call.Args[0]), f.text(call), nil)
				return
			}
			for _, element := range lit.Elts {
				kv, _ := element.(*ast.KeyValueExpr)
				switch {
				case name == l.registry:
					if !r.elements(kv.Value, nil) {
						r.statements(kv.Value.(*ast.FuncLit).Body.List, l.env)
					}
				case name == "callerRequestRows":
					r.keep(f.text(kv.Key), r.expand(kv.Value, nil), nil)
				case name == "callerRequestChanges":
					r.changed(kv)
				default:
					r.element(element, nil)
				}
			}
		})
	}
	return rows
}

func (r *reader) changed(kv *ast.KeyValueExpr) {
	f, body := r.f, (*ast.BlockStmt)(nil)
	named := false
	switch value := kv.Value.(type) {
	case *ast.FuncLit:
		body, named = value.Body, len(value.Type.Params.List[0].Names) > 0
	case *ast.Ident:
		fn := r.s.inline[value.Name]
		if fn == nil {
			stop("%s is no function that a change can name", value.Name)
		}
		f, body, named = r.s.inFile[fn], fn.Body, true
	}
	made := body.List[len(body.List)-1].(*ast.ReturnStmt).Results[0]
	word := "set "
	if named {
		word = "change "
	}
	r.keep(r.f.text(kv.Key), word+(&reader{s: r.s, l: r.l, f: f}).expand(made, nil), nil)
}

func main() {
	if len(os.Args) != 7 {
		stop("want <folder> <before.zip> <after.zip> <lifted.tsv> <owners.tsv> <order.tsv>")
	}
	lists = slices.DeleteFunc(slices.Clone(every), func(l list) bool { return l.folder != os.Args[1] })
	if len(lists) == 0 {
		stop("no list stands in %s", os.Args[1])
	}
	os.Args = os.Args[1:]
	order, err := os.OpenFile(os.Args[5], os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		stop("%v", err)
	}
	defer order.Close()
	before, after := read(os.Args[1]), read(os.Args[2])
	owners := map[string]string{}
	for _, line := range lines(os.Args[4]) {
		owners[line[0]] = line[1]
	}
	failed := 0
	for _, line := range lines(os.Args[3]) {
		if line[0] != lists[0].folder {
			continue
		}
		failed += after.lifted(before, line[0], line[1], line[2], line[3])
	}
	for _, c := range claims {
		// Every name is known only now: a lifted function can read another.
		was, is := c.before.canon(c.folder, c.was, nil), c.after.canon(c.folder, c.is, nil)
		if was != is {
			if hooks[c.name] {
				fmt.Fprintf(os.Stderr, "lifted: %s adds by its return value: compare by reading\n\twas %s\n\tis  %s\n", c.name, was, is)
				continue
			}
			fmt.Fprintf(os.Stderr, "lifted: %s is not the local it was\n\twas %s\n\tis  %s\n", c.name, was, is)
			failed++
		}
	}
	for _, name := range []string{"callerGoingPlanWrite", "callerReceived", "callerPrivacyReopened"} {
		if _, fn := after.function("tests/routes", "", name); fn != nil {
			after.inline[name] = fn
		}
	}
	after.names["tests/routes"] = append(after.names["tests/routes"],
		renamed{after: scan("callerTourWrites()[reportWriteRow]"), before: []string{"reported"}})
	for i := range lists {
		if lists[i].name == "contentWriteProbes" {
			lists[i].names = after.fixture()
		}
	}
	for _, l := range lists {
		was, now := before.rows(l), after.rows(l)
		if l.mayLack && len(was)+len(now) == 0 {
			fmt.Printf("%s\tneither side has it\n", l.name)
			continue
		}
		wrong, casesBefore := doubles("before", l, was)
		again, casesAfter := doubles("after", l, now)
		failed += wrong + again
		for when, names := range map[string][]string{"before": casesBefore, "after": casesAfter} {
			for index, name := range names {
				fmt.Fprintf(order, "%s\t%s\t%d\t%s\n", l.name, when, index, name)
			}
		}
		left, literal := map[string]int{}, map[string]bool{}
		for _, r := range was {
			left[r.key+"\t"+r.text]++
			literal[r.key] = true
		}
		var added []string
		own, misplaced, resolved := 0, 0, 0
		for _, r := range now {
			module := ""
			if m := moduleFile.FindStringSubmatch(r.file); m != nil {
				module = m[1]
			} else {
				own++
			}
			if problem := after.place(owners, l, r, module); problem != "" {
				misplaced++
				fmt.Fprintf(os.Stderr, "%s: %s\n", l.name, problem)
			}
			at := r.key + "\t" + r.text
			if left[at] == 0 && l.known != nil {
				if put := l.known(r); put != "" {
					fmt.Fprintf(os.Stderr, "%s: %s differs as designed\n", l.name, r.key)
					at = r.key + "\t" + put
				}
			}
			if left[at] > 0 {
				left[at]--
				continue
			}
			if l.resolved && !literal[r.key] {
				resolved++
				continue
			}
			added = append(added, at)
		}
		var lost []string
		for at, n := range left {
			for range n {
				lost = append(lost, at)
			}
		}
		slices.Sort(lost)
		slices.Sort(added)
		for _, at := range lost {
			fmt.Fprintf(os.Stderr, "%s lost  %.700s\n", l.name, at)
		}
		for _, at := range added {
			fmt.Fprintf(os.Stderr, "%s added %.700s\n", l.name, at)
		}
		fmt.Printf("%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n", l.name, len(was), len(now), len(lost), len(added), own, len(now)-own, misplaced)
		if resolved > 0 {
			fmt.Fprintf(os.Stderr, "%s: %d rows have no literal before: the drives tool compares them\n", l.name, resolved)
		}
		if len(was) == 0 && !l.resolved {
			fmt.Fprintf(os.Stderr, "%s has no row: its form is not read\n", l.name)
			failed++
		}
		failed += len(lost) + len(added) + misplaced
	}
	if failed > 0 {
		stop("%d differences", failed)
	}
}

// serves names the route that takes a path, as the server's mux chooses it.
func serves(owners map[string]string, frozen map[string]bool, method, path string) string {
	mux := http.NewServeMux()
	for route := range frozen {
		if strings.HasPrefix(route, method+" ") {
			mux.Handle(route, http.NotFoundHandler())
		}
	}
	for route := range owners {
		if strings.HasPrefix(route, method+" /") && strings.Count(route, " ") == 1 && !frozen[route] {
			mux.Handle(route, http.NotFoundHandler())
		}
	}
	path = strings.NewReplacer("{key}", "TEST").Replace(path)
	_, route := mux.Handler(httptest.NewRequest(method, path, nil))
	return cmp.Or(route, method+" "+path)
}

// doubles says which rows of a slice have the name of another one's case.
func doubles(when string, l list, rows []row) (int, []string) {
	if l.called == nil && !l.key {
		return 0, nil
	}
	held, wrong := map[string]bool{}, 0
	var names []string
	for _, r := range rows {
		if strings.HasPrefix(r.text, "for route , through := range map") {
			// This loop makes one row for each route of its map.
			for _, route := range regexp.MustCompile(`"[A-Z]+ /api/[^"]*"`).FindAllString(r.text, -1) {
				names = append(names, "answered ( "+route+` , "issue" , http . StatusOK , ""`)
			}
			continue
		}
		name := ""
		if l.key {
			name = r.key + " "
		}
		if l.called != nil {
			found := l.called.FindStringSubmatch(r.text)
			switch {
			case found != nil:
				name += found[1]
			case !l.key:
				fmt.Fprintf(os.Stderr, "%s: %s: no case name is read from %.200s\n", l.name, when, r.text)
				wrong++
				continue
			}
		}
		names = append(names, name)
	}
	for _, name := range names {
		if held[name] {
			fmt.Fprintf(os.Stderr, "%s: %s: two rows have the case name %s\n", l.name, when, name)
			wrong++
		}
		held[name] = true
	}
	fmt.Fprintf(os.Stderr, "%s: %s: %d cases in %d rows\n", l.name, when, len(held), len(names))
	return wrong, names
}

func lines(name string) [][]string {
	src, err := os.ReadFile(name)
	if err != nil {
		stop("%v", err)
	}
	var found [][]string
	for line := range strings.Lines(string(src)) {
		found = append(found, strings.Split(strings.TrimSuffix(line, "\n"), "\t"))
	}
	return found
}

// place says what is wrong with the file of a row: a list's own file holds frozen routes only, and
// a module's file that module's routes only.
func (s *side) place(owners map[string]string, l list, r row, module string) string {
	toks := s.resolved(l.folder, r.key)
	if len(toks) > 4 && toks[3] == "{" && strings.Join(toks[:3], "") == "[]string" {
		for _, tok := range toks[4 : len(toks)-1] {
			if tok == "," {
				continue
			}
			if problem := s.place(owners, l, row{r.list, tok, r.text, r.file}, module); problem != "" {
				return problem
			}
		}
		return ""
	}
	if len(toks) != 1 || !isString(toks[0]) {
		return r.file + " holds " + r.key + ", whose route this cannot read"
	}
	key, _ := strconv.Unquote(toks[0])
	if key == "a loop" {
		return ""
	}
	if l.sent {
		method := regexp.MustCompile(`http \. Method(\w+)`).FindStringSubmatch(r.text)
		key = serves(owners, s.frozen, strings.ToUpper(method[1]), key)
	}
	if !strings.Contains(key, " /") {
		key = "GET " + key
	}
	route, _, _ := strings.Cut(key, ",")
	if fields := strings.Fields(route); len(fields) > 2 {
		route = fields[0] + " " + fields[1]
	}
	owner := owners[key]
	if owner == "" {
		owner = owners[route]
	}
	switch {
	case s.frozen[route] && module != "":
		return key + " is frozen and stands in the file of " + module
	case !s.frozen[route] && module == "":
		return key + " is not frozen and stands in " + r.file
	case module != "" && owner != module:
		return key + " belongs to " + owner + " and stands in the file of " + module
	}
	return ""
}

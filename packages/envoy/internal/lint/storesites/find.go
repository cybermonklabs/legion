package storesites

import (
	"bytes"
	"cmp"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	register "github.com/sjawhar/envoy/internal/storesites"
)

const (
	natsGo    = "github.com/nats-io/nats.go"
	jetStream = "github.com/nats-io/nats.go/jetstream"
	// streamAPI is the prefix of every subject a site sends.
	streamAPI = "$JS.API.STREAM."
	// packageLevel is the function a site outside any function names.
	packageLevel = "package-level"
)

// Entry is a request inside a function whose store, or whose whole subject, a parameter of the
// function gives: the function is a helper, its own call is no site, and each call of it is one,
// with the store its arguments give.
type Entry struct {
	// Subject marks a request whose Template is its subject; else Template is its store, and
	// Verbs what it sends.
	Subject     bool
	Template    template
	Verbs       []register.Verb
	NativeAPI   string
	NativeCalls []string
	Role        register.Role
}

type funcFact struct {
	Returns   []template
	Entries   []Entry
	Execution *executionFact
}

func (*funcFact) AFact() {}

type found struct {
	function     string
	call         string
	store        string
	folded       bool
	verbs        []register.Verb
	role         register.Role
	nativeAPI    string
	nativeCalls  []string
	unclassified string
	pos          token.Pos
	origin       token.Pos
}

// summary is what one function of the pass's package holds.
type summary struct {
	// state is 0 before the function is read, 1 while it is, and 2 after.
	state   uint8
	returns []template
	entries []Entry
	sites   []found
}

// finder reads the sites and the helpers of one package's judged files.
type finder struct {
	pass                *analysis.Pass
	methods             map[string]register.Method
	helpers             map[string]register.Helper
	decls               map[*types.Func]*ast.FuncDecl
	summaries           map[*types.Func]*summary
	results             map[resultKey]*resultValues
	execution           *ssaExecution
	callContexts        []register.Call
	executionInterfaces *executionInterfaceCache
	executionImports    map[string]*executionFunction
	importedExecution   map[string]bool
}

// resultKey names a field path of one result of a function of the package.
type resultKey struct {
	fn    *types.Func
	index int
	path  string
}

// resultValues is what resultOf answers for a resultKey, done once its read ends.
type resultValues struct {
	done   bool
	values []template
}

func newFinder(pass *analysis.Pass, list register.List, files []*ast.File, closure map[string]Package) *finder {
	f := &finder{pass: pass, methods: map[string]register.Method{}, helpers: map[string]register.Helper{}, decls: map[*types.Func]*ast.FuncDecl{}, summaries: map[*types.Func]*summary{}, results: map[resultKey]*resultValues{}, executionImports: map[string]*executionFunction{}, importedExecution: map[string]bool{}}
	for _, method := range register.Methods {
		f.methods[method.Call()] = method
	}
	for _, helper := range list.Helpers {
		f.helpers[helper.Call] = helper
	}
	for _, path := range slices.Sorted(maps.Keys(closure)) {
		pkg := closure[path]
		for i := range pkg.Execution {
			function := &pkg.Execution[i]
			if _, held := f.executionImports[function.ID]; !held {
				f.executionImports[function.ID] = function
			}
		}
	}
	for _, file := range files {
		for _, decl := range file.Decls {
			if decl, ok := decl.(*ast.FuncDecl); ok && decl.Body != nil {
				if fn, ok := pass.TypesInfo.Defs[decl.Name].(*types.Func); ok {
					f.decls[fn] = decl
				}
			}
		}
	}
	return f
}

// returnsOf is each value fn's string result takes, over its parameters, where the rule folds it.
func (f *finder) returnsOf(fn *types.Func) ([]template, bool) {
	if _, ok := f.decls[fn]; ok {
		returns := f.summarize(fn).returns
		return returns, len(returns) > 0
	}
	var fact funcFact
	if fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) && f.pass.ImportObjectFact(fn, &fact) {
		return fact.Returns, len(fact.Returns) > 0
	}
	return nil, false
}

// resultOf is each value the field path of result index of fn, a function of the package, takes
// over its parameters, read from its returns. A result a cycle of calls reaches again while it is
// read is unknown.
func (f *finder) resultOf(fn *types.Func, index int, path []string) ([]template, bool) {
	decl, ok := f.decls[fn]
	if !ok {
		return nil, false
	}
	key := resultKey{fn, index, strings.Join(path, ".")}
	if known := f.results[key]; known != nil {
		if !known.done {
			return unknownValue, true
		}
		return known.values, len(known.values) > 0
	}
	known := &resultValues{}
	f.results[key] = known
	results := fn.Signature().Results()
	s := newScope(f, decl.Body, fn.Signature())
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(n.Results) == results.Len() && index < len(n.Results) {
				known.values = union(known.values, s.foldPath(n.Results[index], path))
			} else {
				known.values = union(known.values, unknownValue)
			}
		}
		return true
	})
	known.done = true
	return known.values, len(known.values) > 0
}

// entriesOf is each request of the helper fn whose store or subject a parameter gives.
func (f *finder) entriesOf(fn *types.Func) []Entry {
	if _, ok := f.decls[fn]; ok {
		return f.summarize(fn).entries
	}
	var fact funcFact
	if fn.Pkg() != nil && report.InModule(fn.Pkg().Path()) && f.pass.ImportObjectFact(fn, &fact) {
		return fact.Entries
	}
	return nil
}

// summarize reads fn's declaration: its sites, its requests a parameter names, and its result. A
// function a cycle of calls reaches again while it is read answers what it held so far.
func (f *finder) summarize(fn *types.Func) *summary {
	sum := f.summaries[fn]
	if sum == nil {
		sum = &summary{}
		f.summaries[fn] = sum
	}
	if sum.state != 0 {
		return sum
	}
	sum.state = 1
	decl := f.decls[fn]
	s := newScope(f, decl.Body, fn.Signature())
	sum.sites, sum.entries = s.read(decl.Body, functionName(decl))
	if results := fn.Signature().Results(); results.Len() > 0 && isString(results.At(0).Type()) {
		var returns []template
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				if len(n.Results) == results.Len() {
					returns = union(returns, s.fold(n.Results[0]))
				} else {
					returns = union(returns, unknownValue)
				}
			}
			return true
		})
		if slices.ContainsFunc(returns, func(t template) bool { return len(t) != 1 || t[0].Kind != unknown }) {
			sum.returns = returns
		}
	}
	sum.state = 2
	return sum
}

// request is one request a call can send: its subject, or its store and what it sends.
type request struct {
	subject     bool
	t           template
	verbs       []register.Verb
	role        register.Role
	nativeAPI   string
	nativeCalls []string
}

// read is each site in body, the declaration of function, and each request among them whose
// store or subject a parameter gives. A site is a call, or a method of register.Methods or a
// helper that body takes as a value: the call through the value sends the request, and the value
// is where it is named, its store a handle's own or folding to no constant.
func (s *scope) read(body ast.Node, function string) ([]found, []Entry) {
	var sites []found
	var entries []Entry
	called, selectors := map[*ast.Ident]bool{}, map[*ast.Ident]*ast.SelectorExpr{}
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			switch fun := ast.Unparen(n.Fun).(type) {
			case *ast.Ident:
				called[fun] = true
			case *ast.SelectorExpr:
				called[fun.Sel] = true
			case *ast.IndexExpr:
				if id, ok := fun.X.(*ast.Ident); ok {
					called[id] = true
				}
			}
		case *ast.SelectorExpr:
			selectors[n.Sel] = n
		}
		return true
	})
	ast.Inspect(body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			callee, requests := s.requests(n)
			found := s.found(function, callee, n.Pos(), requests, &entries)
			for i := range found {
				found[i].origin = n.Lparen
			}
			sites = append(sites, found...)
		case *ast.Ident:
			if !called[n] {
				callee, requests := s.valueRequests(n, selectors[n])
				sites = append(sites, s.found(function, callee, n.Pos(), requests, &entries)...)
			}
		}
		return true
	})
	slices.SortStableFunc(sites, func(a, b found) int { return cmp.Or(cmp.Compare(a.pos, b.pos), cmp.Compare(a.store, b.store)) })
	return sites, dedupeEntries(entries)
}

func (s *scope) found(function, callee string, pos token.Pos, requests []request, entries *[]Entry) []found {
	type identity struct {
		store     string
		role      register.Role
		nativeAPI string
		folded    bool
	}
	type metadata struct {
		verbs       []register.Verb
		nativeCalls []string
	}
	stores := map[identity]metadata{}
	var sites []found
	for _, req := range requests {
		for _, store := range s.classify(req, entries) {
			if store.unclassified != "" {
				sites = append(sites, found{function: function, call: callee, unclassified: store.unclassified, pos: pos})
			} else {
				key := identity{store.name, req.role, req.nativeAPI, store.folded}
				known := stores[key]
				known.verbs = mergeVerbs(known.verbs, req.verbsOf(store))
				known.nativeCalls = mergeNativeCalls(known.nativeCalls, req.nativeCalls)
				stores[key] = known
			}
		}
	}
	for key, known := range stores {
		sites = append(sites, found{function: function, call: callee, store: key.store, role: key.role, nativeAPI: key.nativeAPI, nativeCalls: known.nativeCalls, folded: key.folded, verbs: known.verbs, pos: pos})
	}
	slices.SortStableFunc(sites, func(a, b found) int {
		rank := func(role register.Role) int {
			switch role {
			case register.RoleObjectReceiver:
				return 1
			case register.RoleObjectLink:
				return 2
			default:
				return 0
			}
		}
		return cmp.Or(cmp.Compare(a.store, b.store), cmp.Compare(rank(a.role), rank(b.role)), cmp.Compare(a.nativeAPI, b.nativeAPI))
	})
	return sites
}

// valueRequests is the full name of the function id names as a value, and the requests a call
// through the value can send, where it is a method of register.Methods or a helper whose store a
// parameter names: on the receiver's store for a handle's method, on no store for one that names
// none, and else on a store that folds to no constant. selector is the selector id ends, if any.
func (s *scope) valueRequests(id *ast.Ident, selector *ast.SelectorExpr) (string, []request) {
	fn, ok := s.info().Uses[id].(*types.Func)
	if !ok {
		return "", nil
	}
	fn = fn.Origin()
	callee := fn.FullName()
	if method, ok := s.f.methods[callee]; ok {
		switch {
		case method.Form == register.FormNone || method.Form == register.FormSubscribe:
			return callee, s.methodRequests(lit(""), method)
		case (method.Form == register.FormHandle || method.Form == register.FormObjectGet) && selector != nil:
			return callee, s.methodRequests(s.handleStores(selector.X), method)
		}
		return callee, s.methodRequests(unknownValue, method)
	}
	if helper, ok := s.f.helpers[callee]; ok {
		return callee, s.storeRequests(unknownValue, helper.Verbs)
	}
	var requests []request
	for _, entry := range s.f.entriesOf(fn) {
		if !entry.Subject {
			requests = append(requests, request{t: unknownValue[0], verbs: entry.Verbs, role: entry.Role, nativeAPI: entry.NativeAPI, nativeCalls: entry.NativeCalls})
		}
	}
	return callee, requests
}

// classified is a store a request names, and the verb it sends where its subject named it; or, with
// unclassified set, the subject of a stream-API request whose verb the rule cannot read.
type classified struct {
	name         string
	folded       bool
	verb         register.Verb
	unclassified string
}

func (r request) verbsOf(store classified) []register.Verb {
	if store.verb != "" {
		return []register.Verb{store.verb}
	}
	return r.verbs
}

// classify is each store req names that folds to a constant or to no constant; a store or a
// subject a parameter gives is an entry instead, and a stream-API subject whose verb neither folds
// to one the register knows nor comes from a parameter is unclassified.
func (s *scope) classify(req request, entries *[]Entry) []classified {
	if !req.subject {
		return storeOf(req.t, req.verbs, "", req.role, req.nativeAPI, req.nativeCalls, entries)
	}
	text, rest := req.t.leading()
	switch {
	case strings.HasPrefix(text, streamAPI):
		verb, store, ok := parseSubject(text[len(streamAPI):], rest)
		if ok {
			return storeOf(store, []register.Verb{verb}, verb, req.role, req.nativeAPI, req.nativeCalls, entries)
		}
		if !req.t.unknowable() && len(rest) > 0 {
			*entries = append(*entries, Entry{Subject: true, Template: req.t})
			return nil
		}
		return []classified{{unclassified: templateKey(req.t)}}
	case strings.HasPrefix(streamAPI, text) && len(rest) > 0 && (rest[0].Kind == param || rest[0].Kind == spread) && !req.t.unknowable():
		*entries = append(*entries, Entry{Subject: true, Template: req.t})
	}
	return nil
}

func storeOf(t template, verbs []register.Verb, verb register.Verb, role register.Role, nativeAPI string, nativeCalls []string, entries *[]Entry) []classified {
	if name, ok := t.constant(); ok {
		return []classified{{name: name, folded: true, verb: verb}}
	}
	if t.unknowable() {
		return []classified{{verb: verb}}
	}
	*entries = append(*entries, Entry{Template: t, Verbs: verbs, Role: role, NativeAPI: nativeAPI, NativeCalls: nativeCalls})
	return nil
}

// verbsLongestFirst is register.Verbs, longest first, the order parseSubject tries them in.
var verbsLongestFirst = func() []register.Verb {
	verbs := slices.Clone(register.Verbs)
	slices.SortFunc(verbs, func(a, b register.Verb) int { return cmp.Compare(len(b), len(a)) })
	return verbs
}()

// parseSubject splits what follows $JS.API.STREAM. in a subject, after and the parts after it,
// into its verb and its store. ok is false where the verb is not all text.
func parseSubject(after string, rest template) (register.Verb, template, bool) {
	for _, verb := range verbsLongestFirst {
		name := string(verb)
		switch {
		case verb == register.VerbNames || verb == register.VerbList:
			if after == name || strings.HasPrefix(after, name+".") {
				return verb, template{{Kind: literal}}, true
			}
		case strings.HasPrefix(after, name+"."):
			return verb, concat(template{{Kind: literal, Text: after[len(name)+1:]}}, rest), true
		}
	}
	return "", nil, false
}

// requests is the full name of call's callee and each request the call can send: a method of
// register.Methods on the store its arguments or its receiver name, a helper's request on the
// store or the subject its arguments give, or, for any other callee but the standard library's
// and the recorder's, each argument that is a string or a nats.Msg, as its subject.
func (s *scope) requests(call *ast.CallExpr) (string, []request) {
	info := s.info()
	if tv, ok := info.Types[call.Fun]; ok && tv.IsType() {
		return "", nil
	}
	callee := types.ExprString(call.Fun)
	switch obj := typeutil.Callee(info, call).(type) {
	case *types.Builtin:
		return "", nil
	case *types.Func:
		fn := obj.Origin()
		callee = fn.FullName()
		if method, ok := s.f.methods[callee]; ok {
			if method.Form == register.FormSubscribe && bound(info, call) {
				return callee, nil
			}
			return callee, s.methodRequests(s.stores(method.Form, method.Arg, call), method)
		}
		if helper, ok := s.f.helpers[callee]; ok {
			return callee, s.storeRequests(s.stores(helper.Names, helper.Param, call), helper.Verbs)
		}
		if fn.Pkg() != nil && (standard(fn.Pkg().Path()) || fn.Pkg().Path() == recorder) {
			return callee, nil
		}
		if entries := s.f.entriesOf(fn); len(entries) > 0 {
			var out []request
			for _, entry := range entries {
				for _, t := range s.instantiate(entry.Template, call, fn) {
					out = append(out, request{subject: entry.Subject, t: t, verbs: entry.Verbs, role: entry.Role, nativeAPI: entry.NativeAPI, nativeCalls: entry.NativeCalls})
				}
			}
			return callee, out
		}
	}
	var out []request
	for _, arg := range call.Args {
		var values []template
		switch t := info.TypeOf(arg); {
		case isString(t):
			values = s.fold(arg)
		case msgType(t):
			values = s.foldPath(arg, []string{"Subject"})
		}
		for _, value := range values {
			out = append(out, request{subject: true, t: value})
		}
	}
	return callee, out
}

var objectGetReceiverVerbs = []register.Verb{register.VerbMsgGet}

func (s *scope) methodRequests(stores []template, method register.Method) []request {
	nativeCalls := []string{method.Call()}
	if method.Form == register.FormObjectGet {
		out := make([]request, len(stores)+1)
		for index, store := range stores {
			out[index] = request{t: store, verbs: objectGetReceiverVerbs, role: register.RoleObjectReceiver, nativeAPI: method.Package, nativeCalls: nativeCalls}
		}
		out[len(stores)] = request{t: unknownValue[0], verbs: method.Verbs, role: register.RoleObjectLink, nativeAPI: method.Package, nativeCalls: nativeCalls}
		return out
	}
	out := s.storeRequests(stores, method.Verbs)
	for i := range out {
		out[i].nativeAPI = method.Package
		out[i].nativeCalls = nativeCalls
	}
	return out
}

func (s *scope) storeRequests(stores []template, verbs []register.Verb) []request {
	out := make([]request, 0, len(stores))
	for _, store := range stores {
		out = append(out, request{t: store, verbs: verbs})
	}
	return out
}

// bound is whether a subscribe call is passed nats.Bind or nats.BindStream, so it looks no stream
// up. Options passed as a slice are not read, so such a call looks its stream up.
func bound(info *types.Info, call *ast.CallExpr) bool {
	for _, arg := range call.Args {
		inner, ok := ast.Unparen(arg).(*ast.CallExpr)
		if !ok {
			continue
		}
		if fn, ok := typeutil.Callee(info, inner).(*types.Func); ok && fn.Pkg() != nil && fn.Pkg().Path() == natsGo && (fn.Name() == "Bind" || fn.Name() == "BindStream") {
			return true
		}
	}
	return false
}

// standard is whether path is a package of the standard library, which sends no request.
func standard(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

func isString(t types.Type) bool {
	if t == nil {
		return false
	}
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

func mergeVerbs(a, b []register.Verb) []register.Verb {
	out := slices.Clone(a)
	for _, verb := range b {
		if !slices.Contains(out, verb) {
			out = append(out, verb)
		}
	}
	slices.Sort(out)
	if out == nil {
		out = []register.Verb{}
	}
	return out
}

func mergeNativeCalls(a, b []string) []string {
	if len(b) == 0 {
		return a
	}
	out := slices.Clone(a)
	for _, call := range b {
		if !slices.Contains(out, call) {
			out = append(out, call)
		}
	}
	slices.Sort(out)
	return out
}

func dedupeEntries(entries []Entry) []Entry {
	var out []Entry
	for _, entry := range entries {
		index := slices.IndexFunc(out, func(e Entry) bool {
			return e.Subject == entry.Subject && e.Role == entry.Role && e.NativeAPI == entry.NativeAPI && templateKey(e.Template) == templateKey(entry.Template)
		})
		if index < 0 {
			out = append(out, entry)
			continue
		}
		out[index].Verbs = mergeVerbs(out[index].Verbs, entry.Verbs)
		out[index].NativeCalls = mergeNativeCalls(out[index].NativeCalls, entry.NativeCalls)
	}
	return out
}

// templateKey writes t as text, its parameters by their index and path.
func templateKey(t template) string {
	var b strings.Builder
	for _, p := range t {
		switch p.Kind {
		case literal:
			b.WriteString(p.Text)
		case param:
			b.WriteString("{" + string(rune('0'+p.Param)) + p.Path + "}")
		case spread:
			b.WriteString("{..." + templateKey(p.Each) + "}")
		case element:
			b.WriteString("{e}")
		default:
			b.WriteString("{?}")
		}
	}
	return b.String()
}

// functionName is the name a site gives its declared function: Name, Type.Name or (*Type).Name.
func functionName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return decl.Name.Name
	}
	receiver := decl.Recv.List[0].Type
	pointer := false
	if star, ok := receiver.(*ast.StarExpr); ok {
		pointer, receiver = true, star.X
	}
	switch generic := receiver.(type) {
	case *ast.IndexExpr:
		receiver = generic.X
	case *ast.IndexListExpr:
		receiver = generic.X
	}
	name := types.ExprString(receiver)
	if pointer {
		return "(*" + name + ")." + decl.Name.Name
	}
	return name + "." + decl.Name.Name
}

// judgedFiles is each file of the pass the rule judges: a non-test file in the module's directory
// that a build with no tag selects, so each tag set's run reads the same sites.
func judgedFiles(pass *analysis.Pass) []*ast.File {
	var files []*ast.File
	for _, file := range pass.Files {
		name := pass.Fset.File(file.Pos()).Name()
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		if _, ok := report.SiteOf(pass, file.Package); !ok {
			continue
		}
		if built, err := builtWithNoTag(pass, name); err == nil && !built {
			continue
		}
		files = append(files, file)
	}
	return files
}

// unseen is the name of each function declared in a non-test file the run's build leaves out and
// a build with no tag selects: its sites are not in this run, so the entries naming it are not
// stale.
func unseen(pass *analysis.Pass) []string {
	var names []string
	for _, name := range pass.IgnoredFiles {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		if built, err := builtWithNoTag(pass, name); err != nil || !built {
			continue
		}
		content, err := pass.ReadFile(name)
		if err != nil {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, content, parser.SkipObjectResolution)
		if err != nil {
			continue
		}
		for _, decl := range file.Decls {
			if decl, ok := decl.(*ast.FuncDecl); ok {
				names = append(names, functionName(decl))
			}
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// builtWithNoTag is whether a build with no build tag, for the GOOS and GOARCH of the run, selects
// the file named name.
func builtWithNoTag(pass *analysis.Pass, name string) (bool, error) {
	context := build.Default
	context.BuildTags = nil
	context.OpenFile = func(path string) (io.ReadCloser, error) {
		content, err := pass.ReadFile(path)
		if err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(content)), nil
	}
	return context.MatchFile(filepath.Dir(name), filepath.Base(name))
}

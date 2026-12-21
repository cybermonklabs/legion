// Package v2rawquery holds a rule of the /api/v2 decoder (internal/dispatch/api/decode_v2.go): no
// handler of a /api/v2 route the rules bind reads the raw query (r.URL.Query(), r.URL.RawQuery,
// r.FormValue, r.Form, r.ParseForm), each of which reads the URL's query as it came; it reads the
// query the decoder decoded and held to the keys its route declares (v2Query, requestSession).
//
// The rule reads the server program as package program summarises it, in each root pass (a main
// package, a test package) whose closure holds package api, and each route of api's table (package
// routes). A handler is a /api/v2 handler when a declaration that names it is mounted at a route
// the rules of /api/v2 bind (apiRoute.v2Bound): the table decides, not the file's name, so a
// handler one row serves at both versions is a /api/v2 handler. From each handler the rule follows
// everything it calls, through interfaces and variables as package program resolves them, and
// every function it hands a call; the walk from a /api/v2 handler stops at the methods of a writer
// only a /api/v1 chain builds (V1OnlyWriters). A read of the raw query in a function of package
// api's non-test files (a function literal counting as the function whose body holds it) is
// reported where a /api/v2 handler reaches it, and where no handler reaches it at all, unless
// RawQueryReaders lists the function with its reason; a read only a /api/v1 handler, a test
// hook's or a row of the INFRA-979 tree's reaches is the rule's to allow.
//
// The rule is held to what it must see, so it cannot pass by seeing nothing: a /api/v2 handler
// reaches Index, GET /api/v2's handler, and another handler reaches V1Reader, a /api/v1 handler that
// reads the raw query; each entry of RawQueryReaders still reads it; and each writer of
// V1OnlyWriters is built, by its builder alone, which no /api/v2 handler reaches. A route
// declaration whose method, pattern, handler, test-hook mark, versions or INFRA-979 mark the route
// reader cannot read is reported too, since the rule cannot tell whether its route is a /api/v2
// one or what serves it.
package v2rawquery

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports, in each root pass whose closure holds package api, each read of the raw query
// a /api/v2 handler reaches or no handler reaches, and each entry of the censuses the rule no
// longer sees as it says.
var Analyzer = newAnalyzer(Census{Readers: RawQueryReaders, V1OnlyWriters: V1OnlyWriters, Index: Index, V1Reader: V1Reader})

// Census is what the rule judges by: the module's own (RawQueryReaders, V1OnlyWriters, Index,
// V1Reader), or a test's.
type Census struct {
	Readers       []Exception
	V1OnlyWriters []V1OnlyWriter
	Index         Function
	V1Reader      Function
}

// newAnalyzer is the rule over census.
func newAnalyzer(census Census) *analysis.Analyzer {
	return &analysis.Analyzer{
		Name:     "v2rawquery",
		Doc:      "reports a read of the raw query (URL.Query, URL.RawQuery, Request.FormValue, Request.Form, Request.ParseForm) in a function of package api's non-test files that a handler of a /api/v2 route the rules bind reaches, or that no handler reaches, outside v2rawquery.RawQueryReaders, and a stale entry of the rule's censuses",
		Requires: []*analysis.Analyzer{program.Analyzer},
		Run:      func(pass *analysis.Pass) (any, error) { return nil, run(pass, census) },
	}
}

// Function is a function of the module: the file, relative to packages/envoy, whose package
// declares it, and its name there, "F" or "Recv.M".
type Function struct {
	File, Name string
}

// Exception is a function the rule treats apart, with the reason it may.
type Exception struct {
	Function
	Reason string
}

// RawQueryReaders are the functions of package api that read the raw query and may, whatever
// handler reaches them, each with the reason.
var RawQueryReaders = []Exception{
	{Function{"internal/dispatch/api/decode_v2.go", "v2Decoder.readQuery"}, "the decoder: the one reader of a /api/v2 route's query, which every handler behind it reads through v2Query"},
	{Function{"internal/dispatch/api/decode_v2.go", "requestSessionSent"}, "its fallback: the session a request names, decoded on a route the decoder reads and read off the raw query only on a route it does not read (a /api/v1 route, a test hook, a row of the INFRA-979 tree)"},
	{Function{"internal/dispatch/api/request_keys.go", "writeRequestFields"}, "the idempotency fingerprint, which holds the query whole, so a repeat with another query is another request (R4 lets it read the query whole)"},
	{Function{"internal/dispatch/api/storable_text.go", "unstorableParameter"}, "every route refuses a parameter holding U+0000 or a byte that is not UTF-8 before its handler runs, whatever the route declares"},
	{Function{"internal/dispatch/api/reference_reads.go", "referenceReadRequest"}, "the query of the single read that one read= value of the decoded query names, which it hands that read's own route unchanged, and no request's query"},
	{Function{"internal/dispatch/api/server.go", "server.asOfGate"}, "the as_of gate: it runs a route the decoder reads before it reads the query, and reads as_of off the raw query only on a route it does not read (a route of the v1 table, a test hook, a row of the INFRA-979 tree), which keeps its /api/v1 rules"},
	{Function{"internal/dispatch/api/live_socket.go", "server.serveLiveSocket"}, "GET /ws/live, no /api/v2 route: a browser sets no header on a websocket, so a page names its build in the one query parameter web_build (contracts.LiveSocketWebBuildParam), which retiredBuild reads"},
	{Function{"internal/dispatch/api/lone_cr_keyed.go", "loneCRV1UploadRule"}, "the keyed layer's lone-CR rule of the three /api/v1 multipart uploads (keyedLoneCRRules, which only v1Route reads, and TestAKeyedLoneCRRuleOfV1ReachesNoOtherVersion holds to /api/v1 routes), which reads name and actor off the raw query before the form, as those routes' handlers read them with r.FormValue; each /api/v2 upload reads its parts through loneCRV2UploadRule"},
}

// V1OnlyWriter is a response writer of package api that only a /api/v1 route's chain wraps an
// answer in: the one function that builds it, and the reason no /api/v2 answer goes through it.
type V1OnlyWriter struct {
	Writer  string
	BuiltBy Function
	Reason  string
}

// V1OnlyWriters are the writers whose methods the walk from a /api/v2 handler does not follow.
// Package program resolves a call of an http.ResponseWriter method to the method of every writer
// of the closure that implements it, so a /api/v2 handler's w.WriteHeader reaches each writer's
// WriteHeader; a writer only a /api/v1 chain builds is never the w a /api/v2 handler writes to.
// Each writer is held to its builder: one built in another function, or a builder a /api/v2
// handler reaches, is reported.
var V1OnlyWriters = []V1OnlyWriter{
	{Writer: "successorWriter", BuiltBy: Function{"internal/dispatch/api/v1_successor.go", "linkSuccessor"}, Reason: "routeHandler wraps only a /api/v1 route's chain in linkSuccessor, and no /api/v2 answer carries a successor-version Link (TestAV1AnswerLinksTheV2RouteThatAnswersForIt)"},
}

// Index is GET /api/v2's handler, which the walk from the /api/v2 handlers must reach.
var Index = Function{"internal/dispatch/api/v2_index.go", "server.getRouteIndexV2"}

// V1Reader is a /api/v1 handler that reads the raw query, which the walk from the other handlers
// must reach, so the rule can tell a /api/v1 reader from a stray one.
var V1Reader = Function{"internal/dispatch/api/issue_queries.go", "server.listIssues"}

// apiPackage is the package whose route table names the handlers, and whose functions' reads the
// rule judges.
const apiPackage = routes.APIPackage

// unreadFields are the fields of a route declaration the rule reads a route's mounts, its binding
// and its handler from.
var unreadFields = []string{routes.FieldMethod, routes.FieldPattern, routes.FieldHandler, routes.FieldTestHook, routes.FieldVersions, routes.FieldOfINFRA979}

func run(pass *analysis.Pass, census Census) error {
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	if !result.Root || result.Routes == nil {
		return nil
	}
	p := result.Program()
	api := p.Package(apiPackage)
	if api == nil {
		return nil
	}
	program.ReportUnread(pass, result.Routes, "whether the route is a /api/v2 one or what serves it", unreadFields...)
	mounts := map[*routes.Declaration][]routes.Route{}
	for _, route := range result.Routes.Routes() {
		mounts[route.Declaration] = append(mounts[route.Declaration], route)
	}
	writers := map[string]bool{}
	for _, writer := range census.V1OnlyWriters {
		writers[writer.Writer] = true
	}
	byV2 := newWalk(func(fn *program.Func) bool { return v1OnlyWriterMethod(fn, writers) })
	byOther := newWalk(func(*program.Func) bool { return false })
	v2Handlers := 0
	for index := range result.Routes.Declarations {
		declaration := &result.Routes.Declarations[index]
		mounted := mounts[declaration]
		if len(mounted) == 0 || declaration.Unknown(routes.FieldHandler) {
			continue
		}
		handler := p.Handler(declaration)
		if !slices.ContainsFunc(mounted, routes.Route.V2Bound) {
			byOther.from(handler)
			continue
		}
		if handler == nil {
			program.Report(pass, declaration.Site, "the rule cannot read the handler %s of %s, a /api/v2 route the rules bind", declaration.Handler, names(mounted))
		}
		v2Handlers++
		byV2.from(handler)
	}
	index, indexPackage := p.Declaration(census.Index.File, census.Index.Name)
	if v2Handlers == 0 || index == nil || !byV2.reached[index] {
		program.Report(pass, stale(index, indexPackage, api), "the rule reads %d /api/v2 handlers and does not reach %s, GET /api/v2's (v2rawquery.Index), so it would pass by seeing nothing",
			v2Handlers, named(index, indexPackage, api, census.Index))
		return nil
	}
	for _, writer := range slices.SortedFunc(slices.Values(census.V1OnlyWriters), func(a, b V1OnlyWriter) int { return strings.Compare(a.Writer, b.Writer) }) {
		judgeWriter(pass, p, api, writer, byV2)
	}
	readers := map[*program.Func]bool{}
	for _, reader := range census.Readers {
		if fn, _ := p.Declaration(reader.File, reader.Name); fn != nil {
			readers[fn] = true
		}
	}
	listed := map[*program.Func]bool{}
	for _, fn := range p.Functions {
		if fn.Package.Path != apiPackage || len(fn.Function.RawQueries) == 0 {
			continue
		}
		if declared := fn.Declared(); declared != nil && readers[declared] {
			listed[declared] = true
			continue
		}
		var why string
		switch {
		case byV2.reached[fn]:
			why = "and a /api/v2 handler reaches it: read the decoded query (v2Query, requestSession) instead"
		case !byOther.reached[fn]:
			why = "and no handler reaches it: list it in v2rawquery.RawQueryReaders with the reason it may"
		default:
			continue
		}
		for _, read := range fn.Function.RawQueries {
			program.Report(pass, fn.Package.Site(read.At), "%s reads the raw query (%s), %s", fn.Name, read.Name, why)
		}
	}
	for _, reader := range census.Readers {
		fn, pkg := p.Declaration(reader.File, reader.Name)
		if pkg == nil || listed[fn] {
			continue
		}
		program.Report(pass, program.Stale(fn, pkg), "v2rawquery.RawQueryReaders lists %s.%s, which reads no raw query: delete its line, or point it at the reader that replaced it", pkg.Name, reader.Name)
	}
	if reader, pkg := p.Declaration(census.V1Reader.File, census.V1Reader.Name); reader == nil || !byOther.reached[reader] {
		program.Report(pass, stale(reader, pkg, api), "the rule does not reach %s (v2rawquery.V1Reader), a /api/v1 handler that reads the raw query, from the handlers of the other routes, so it cannot tell a /api/v1 reader from a stray one",
			named(reader, pkg, api, census.V1Reader))
	}
	return nil
}

// judgeWriter holds writer to its builder: every composite literal of it in a function of api is
// in its builder (a function literal counting as the function whose body holds it), one is at
// least, and no /api/v2 handler reaches the builder.
func judgeWriter(pass *analysis.Pass, p *program.Program, api *program.Package, writer V1OnlyWriter, byV2 *walk) {
	builder, builderPackage := p.Declaration(writer.BuiltBy.File, writer.BuiltBy.Name)
	builtBy := named(builder, builderPackage, api, writer.BuiltBy)
	built := 0
	for _, fn := range p.Functions {
		if fn.Package.Path != apiPackage {
			continue
		}
		for _, build := range fn.Function.Builds {
			if build.Name != writer.Writer {
				continue
			}
			built++
			declared := fn.Declared()
			if builder != nil && declared == builder {
				continue
			}
			where := "package " + fn.Package.Name
			if declared != nil {
				where = declared.Name
			}
			site := fn.Package.Site(build.At)
			program.Report(pass, site, "%s builds a %s at %s:%d, which v2rawquery.V1OnlyWriters holds to %s (%s): a /api/v2 answer may go through it, so the rule must follow a /api/v2 handler into its methods",
				where, writer.Writer, site.Path, site.Line, builtBy, writer.Reason)
		}
	}
	if built == 0 {
		program.Report(pass, stale(builder, builderPackage, api), "v2rawquery.V1OnlyWriters names %s, which no function of package api builds: delete its line", writer.Writer)
	}
	if builder != nil && byV2.reached[builder] {
		program.Report(pass, program.Stale(builder, builderPackage), "a /api/v2 handler reaches %s, which builds %s: a /api/v2 answer may go through it, so v2rawquery.V1OnlyWriters cannot name it (%s)",
			builder.Name, writer.Writer, writer.Reason)
	}
}

// v1OnlyWriterMethod reports whether fn is a method of package api's writer one of writers names,
// or a function literal inside one.
func v1OnlyWriterMethod(fn *program.Func, writers map[string]bool) bool {
	declared := fn.Declared()
	if declared == nil || declared.Package.Path != apiPackage {
		return false
	}
	receiver, _, isMethod := strings.Cut(declared.Function.Name, ".")
	return isMethod && writers[receiver]
}

// walk is the functions some handlers reach: each function they call, through interfaces and
// variables as package program resolves a call, and each function a call is handed, whatever the
// callee does with it; skip names the functions the walk does not enter.
type walk struct {
	reached map[*program.Func]bool
	skip    func(*program.Func) bool
}

func newWalk(skip func(*program.Func) bool) *walk {
	return &walk{reached: map[*program.Func]bool{}, skip: skip}
}

// from marks fn and everything it reaches.
func (w *walk) from(fn *program.Func) {
	if fn == nil || w.reached[fn] || w.skip(fn) {
		return
	}
	w.reached[fn] = true
	for _, call := range fn.Calls {
		for callee := range call.Targets() {
			w.from(callee)
		}
	}
}

// stale is where the rule reports a function it must see: its declaration, the clause of the
// package of its file, or api's clause where the closure holds neither.
func stale(fn *program.Func, pkg, api *program.Package) report.Site {
	if pkg == nil {
		pkg = api
	}
	return program.Stale(fn, pkg)
}

// named is a function the rule must see, by the name package program gives it, or by its entry
// where the closure keeps none.
func named(fn *program.Func, pkg, api *program.Package, entry Function) string {
	if fn != nil {
		return fn.Name
	}
	if pkg == nil {
		pkg = api
	}
	return pkg.Name + "." + entry.Name
}

// names lists routes by "<method> <pattern>".
func names(mounted []routes.Route) string {
	var listed []string
	for _, route := range mounted {
		listed = append(listed, route.Name())
	}
	return fmt.Sprintf("%v", listed)
}

package floorreads

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"path"
	"reflect"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

const (
	bus           = report.ModulePath + "/internal/bus"
	outbox        = report.ModulePath + "/internal/dispatch/outbox"
	intake        = "github.com/sjawhar/legion/daemon/internal/intake"
	jetstreamPath = "github.com/nats-io/nats.go/jetstream"
	natsPath      = "github.com/nats-io/nats.go"
	rule          = report.ModulePath + "/internal/lint/floorreads"
)

var Analyzer = &analysis.Analyzer{
	Name: "floorreads",
	Doc: "reports, in a non-test file, a JetStream stored-message read by subject (a next_by_subj field, " +
		"map key or JSON string, jetstream.WithGetMsgSubject or nats.DirectGetNext) outside the one " +
		"floored reader, bus (*Client).NextStoredMessageAbove or intake readAbove in the daemon, and a " +
		"read by start_time outside bus (*Client).SequenceAt or intake sequenceAt, which name no " +
		"subject: for a read by subject the server walks every block of the stream from the read's " +
		"start to the next match under the stream's read lock, and every publish to the stream waits " +
		"behind it. Bus (*Client).NextStoredMessage and (*Client).ReadFloor read with no floor, and a " +
		"use of either outside Dispatch's outbox, whose readers of the listeners' notices still call " +
		"them, is reported too. It also reports an entry of its allowlist whose function is missing " +
		"or holds no such read, so the rule does not go blind when a reader moves.",
	Run:        run,
	ResultType: reflect.TypeFor[Visited](),
}

// Visited is what floorreads finds in one package: the reads it allows inside the readers of its
// allowlist.
type Visited struct {
	AllowedSites int
}

type kind int

const (
	bySubject kind = iota + 1
	byStartTime
)

func (k kind) String() string {
	if k == byStartTime {
		return "read by start_time"
	}
	return "read by subject"
}

type reader struct {
	pkg, receiver, name string
	reads               kind
}

func (r reader) String() string {
	if r.receiver == "" {
		return path.Base(r.pkg) + " " + r.name
	}
	return fmt.Sprintf("%s (*%s).%s", path.Base(r.pkg), r.receiver, r.name)
}

var readers = []reader{
	{bus, "Client", "NextStoredMessageAbove", bySubject},
	{bus, "Client", "SequenceAt", byStartTime},
	{bus, "CIPurgeOperator", "nextCIPurgeMessage", bySubject},
	outboxReaders[0],
	outboxReaders[1],
	{intake, "", "readAbove", bySubject},
	{intake, "", "sequenceAt", byStartTime},
}

// outboxReaders read with no floor. Dispatch's readers of the listeners' notices
// (internal/dispatch/outbox) are the only callers allowed; a use of either from any other package
// is reported.
var outboxReaders = []reader{
	{bus, "Client", "NextStoredMessage", bySubject},
	{bus, "Client", "ReadFloor", byStartTime},
}

var keys = []struct {
	name string
	kind kind
}{
	{"next_by_subj", bySubject},
	{"start_time", byStartTime},
}

var subjectOptions = []struct{ pkg, name string }{
	{jetstreamPath, "WithGetMsgSubject"},
	{natsPath, "DirectGetNext"},
}

type site struct {
	pos  token.Pos
	what string
	kind kind
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() == rule {
		return Visited{}, nil
	}
	allowed := make(map[reader]int)
	names := make(map[reader]token.Pos)
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.PositionFor(file.Package, false).Filename, "_test.go") {
			continue
		}
		tags := make(map[*ast.BasicLit]bool)
		for _, decl := range file.Decls {
			entry, inReader := readerOf(pass.Pkg.Path(), decl)
			if inReader {
				names[entry] = decl.(*ast.FuncDecl).Name.Pos()
			}
			ast.Inspect(decl, func(node ast.Node) bool {
				for _, s := range sitesAt(pass, node, tags) {
					switch {
					case inReader && s.kind == entry.reads:
						allowed[entry]++
					case s.kind == byStartTime:
						report.Reportf(pass, s.pos, "%s names a stored-message read by start_time; such a read names no subject and goes through bus (*Client).SequenceAt or intake sequenceAt in the daemon, and a read by subject through the floored reader, bus (*Client).NextStoredMessageAbove or intake readAbove", s.what)
					default:
						report.Reportf(pass, s.pos, "%s names a stored-message read by subject; such a read goes through the floored reader, bus (*Client).NextStoredMessageAbove or intake readAbove in the daemon", s.what)
					}
				}
				if id, ok := node.(*ast.Ident); ok && pass.Pkg.Path() != bus && pass.Pkg.Path() != outbox {
					if used, ok := outboxReaderOf(pass, id); ok {
						report.Reportf(pass, id.Pos(), "%s reads with no floor and is left to Dispatch's readers of the listeners' notices; a read by subject goes through the floored reader, bus (*Client).NextStoredMessageAbove, and a floor through bus (*Client).CachedReadFloor", used)
					}
				}
				return true
			})
		}
	}
	var visited Visited
	for _, entry := range readers {
		if entry.pkg != pass.Pkg.Path() {
			continue
		}
		visited.AllowedSites += allowed[entry]
		if allowed[entry] > 0 {
			continue
		}
		if at, ok := names[entry]; ok {
			report.Absence(pass, at, "allowlist entry %s holds no %s, so floorreads cannot see the read it allows: point the entry at the function that makes that read", entry, entry.reads)
		} else {
			report.Absence(pass, token.NoPos, "allowlist entry %s names no function of the package's non-test files, so floorreads cannot see the read it allows: point the entry at the function that makes that read", entry)
		}
	}
	return visited, nil
}

func readerOf(pkg string, decl ast.Decl) (reader, bool) {
	fn, ok := decl.(*ast.FuncDecl)
	if !ok {
		return reader{}, false
	}
	receiver := ""
	if fn.Recv != nil && len(fn.Recv.List) == 1 {
		receiver = baseTypeName(fn.Recv.List[0].Type)
	}
	for _, r := range readers {
		if r.pkg == pkg && r.receiver == receiver && r.name == fn.Name.Name && (r.receiver == "") == (fn.Recv == nil) {
			return r, true
		}
	}
	return reader{}, false
}

func baseTypeName(expr ast.Expr) string {
	switch x := ast.Unparen(expr).(type) {
	case *ast.StarExpr:
		return baseTypeName(x.X)
	case *ast.IndexExpr:
		return baseTypeName(x.X)
	case *ast.IndexListExpr:
		return baseTypeName(x.X)
	case *ast.Ident:
		return x.Name
	}
	return ""
}

// outboxReaderOf is the entry of outboxReaders that id uses, if any.
func outboxReaderOf(pass *analysis.Pass, id *ast.Ident) (reader, bool) {
	fn, ok := pass.TypesInfo.Uses[id].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != bus || fn.Signature().Recv() == nil {
		return reader{}, false
	}
	recv := fn.Signature().Recv().Type()
	if pointer, ok := recv.(*types.Pointer); ok {
		recv = pointer.Elem()
	}
	named, ok := recv.(*types.Named)
	if !ok {
		return reader{}, false
	}
	for _, r := range outboxReaders {
		if named.Obj().Name() == r.receiver && fn.Name() == r.name {
			return r, true
		}
	}
	return reader{}, false
}

func sitesAt(pass *analysis.Pass, node ast.Node, tags map[*ast.BasicLit]bool) []site {
	switch n := node.(type) {
	case *ast.Field:
		if n.Tag == nil {
			return nil
		}
		tags[n.Tag] = true
		tag, err := strconv.Unquote(n.Tag.Value)
		if err != nil {
			return nil
		}
		name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
		for _, key := range keys {
			if name == key.name {
				return []site{{n.Tag.Pos(), fmt.Sprintf("json tag %q", name), key.kind}}
			}
		}
	case *ast.BasicLit:
		if n.Kind != token.STRING || tags[n] {
			return nil
		}
		value, err := strconv.Unquote(n.Value)
		if err != nil {
			return nil
		}
		var sites []site
		for _, key := range keys {
			if value == key.name || strings.Contains(value, strconv.Quote(key.name)) {
				sites = append(sites, site{n.Pos(), fmt.Sprintf("string holding %q", key.name), key.kind})
			}
		}
		return sites
	case *ast.Ident:
		fn, ok := pass.TypesInfo.Uses[n].(*types.Func)
		if !ok || fn.Pkg() == nil || fn.Signature().Recv() != nil {
			return nil
		}
		for _, option := range subjectOptions {
			if fn.Pkg().Path() == option.pkg && fn.Name() == option.name {
				return []site{{n.Pos(), fn.Pkg().Name() + "." + fn.Name(), bySubject}}
			}
		}
	}
	return nil
}

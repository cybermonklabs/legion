package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/internal/linttest"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The corpus holds the census to every form a refusal, an error or a write can take past it
// (testdata/corpus/<tree>). Each row is one planted form, in the function of its tree that a
// "// corpus: <kind>/<form>" line names: a reporting row passes where the census reports in that
// function's span with "capabilitycensus: <check>: <subject>", the subject being the function's
// name as the census writes it; an admitted row passes where the census reports nothing there.
// A row belongs to the plan task that turns it green (r3-corpus for a row the census reports
// already). The census table of each tree is mapped to the census's Census by the adapter
// (capabilitycensus_corpus_adapter_test.go), so that a change of Census changes no row.

// corpusRow is one row: the task that turns it green, its kind and form, the check it reports by
// ("" for an admitted row, which stays silent), and its tree where that is not its kind's.
type corpusRow struct {
	task, kind, form, check, tree string
}

func (row corpusRow) treeName() string {
	if row.tree != "" {
		return row.tree
	}
	return row.kind
}

// corpusTaskOrder is the order the plan's census tasks run in.
var corpusTaskOrder = []string{"r3-drops", "r3-leaves", "r3-sink", "r3-layers", "r3-writes", "r3-closed"}

// The checks a row reports by, as the census names its reports (the first word of each), and
// ckAdmitted for a row that stays silent.
const (
	ckAdmitted = ""
	ckRule     = "rule"
	ckHeld     = "held"
	ckStop     = "stop"
	ckDrops    = "drops"
	ckCarry    = "carry"
	ckMapping  = "mapping"
	ckUnread   = "unread"
	ckAtCall   = "atcall"
	ckWrites   = "writes"
	ckLayers   = "layers"
)

// corpusPlace is where a row's function is: its name as the census writes it, its file relative
// to the module, and its first and last lines.
type corpusPlace struct {
	subject string
	corpusSpan
	// more are the spans of the functions a "// corpus+: <kind>/<form>" line adds to the row: where
	// the planted flow sits in another function than the subject, a report there is the row's too.
	more []corpusSpan
}

// corpusSpan is a function's lines in a file relative to the module.
type corpusSpan struct {
	file        string
	first, last int
}

// holds is whether the report at file:line is in one of the place's spans.
func (place corpusPlace) holds(file string, line int) bool {
	for _, span := range append([]corpusSpan{place.corpusSpan}, place.more...) {
		if file == span.file && line >= span.first && line <= span.last {
			return true
		}
	}
	return false
}

// corpusDiagnostic is one report of the census over a tree: the file relative to the module, the
// line, and the message from "capabilitycensus: " on.
type corpusDiagnostic struct {
	file    string
	line    int
	message string
}

var corpusMarker = regexp.MustCompile(`^corpus(\+?): (\S+)$`)

// corpusPlaces reads each "// corpus: <kind>/<form>" line of the tree at dir: the function or the
// variable whose doc comment holds it, with the spans its "// corpus+:" lines add.
func corpusPlaces(t *testing.T, dir string) map[string]corpusPlace {
	t.Helper()
	module := filepath.Join(dir, "src", filepath.FromSlash(report.ModulePath))
	places := map[string]corpusPlace{}
	more := map[string][]corpusSpan{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(module, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return err
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		relative, err := filepath.Rel(module, path)
		if err != nil {
			return err
		}
		mark := func(doc *ast.CommentGroup, subject string, node ast.Node) {
			if doc == nil {
				return
			}
			for _, comment := range doc.List {
				match := corpusMarker.FindStringSubmatch(strings.TrimSpace(strings.TrimPrefix(comment.Text, "//")))
				if match == nil {
					continue
				}
				span := corpusSpan{
					file:  filepath.ToSlash(relative),
					first: fset.Position(node.Pos()).Line, last: fset.Position(node.End()).Line,
				}
				if match[1] == "+" {
					more[match[2]] = append(more[match[2]], span)
					continue
				}
				if _, twice := places[match[2]]; twice {
					t.Errorf("%s names corpus row %s a second time", relative, match[2])
				}
				places[match[2]] = corpusPlace{subject: subject, corpusSpan: span}
			}
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				mark(decl.Doc, file.Name.Name+"."+receiverName(decl)+decl.Name.Name, decl)
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Names) != 1 {
						continue
					}
					doc := value.Doc
					if doc == nil && len(decl.Specs) == 1 {
						doc = decl.Doc
					}
					mark(doc, file.Name.Name+"."+value.Names[0].Name, decl)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for key, spans := range more {
		place, ok := places[key]
		if !ok {
			t.Errorf("a // corpus+: line adds to row %s, which no // corpus: line names", key)
			continue
		}
		place.more = spans
		places[key] = place
	}
	return places
}

// receiverName is "<type>." for a method, its type with no pointer or type arguments, and "" for a
// function.
func receiverName(decl *ast.FuncDecl) string {
	if decl.Recv == nil || len(decl.Recv.List) == 0 {
		return ""
	}
	typ := decl.Recv.List[0].Type
	if star, ok := typ.(*ast.StarExpr); ok {
		typ = star.X
	}
	switch typ := typ.(type) {
	case *ast.IndexExpr:
		return fmt.Sprint(typ.X) + "."
	case *ast.IndexListExpr:
		return fmt.Sprint(typ.X) + "."
	}
	return fmt.Sprint(typ) + "."
}

var corpusLine = regexp.MustCompile(`^[^:]+: (\S+):(\d+): (capabilitycensus: .*)$`)

// corpusTree is one tree's places and the census's reports over it, read once.
type corpusTree struct {
	once        sync.Once
	places      map[string]corpusPlace
	diagnostics []corpusDiagnostic
}

func (tree *corpusTree) read(t *testing.T, name string) {
	tree.once.Do(func() {
		dir := filepath.Join(analysistest.TestData(), "corpus", name)
		tree.places = corpusPlaces(t, dir)
		table, ok := corpusTables[name]
		if !ok {
			t.Errorf("no census table is written for corpus tree %s", name)
		}
		pins, err := os.ReadFile(filepath.Join(dir, "stops_held.txt"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range linttest.Reported(t, dir, newAnalyzer(table.census(string(pins))), linttest.Unmatched, apiTree) {
			match := corpusLine.FindStringSubmatch(line)
			if match == nil {
				t.Errorf("a report of the census over the %s tree reads %q, which names no file and line", name, line)
				continue
			}
			number, _ := strconv.Atoi(match[2])
			tree.diagnostics = append(tree.diagnostics, corpusDiagnostic{file: match[1], line: number, message: match[3]})
		}
	})
}

// in is each report of the tree in place's span.
func (tree *corpusTree) in(place corpusPlace) []corpusDiagnostic {
	var found []corpusDiagnostic
	for _, diagnostic := range tree.diagnostics {
		if place.holds(diagnostic.file, diagnostic.line) {
			found = append(found, diagnostic)
		}
	}
	return found
}

// TestCorpus runs each row of corpusRows over its tree, as the subtest <task>/<kind>/<form>, and
// fails where a row's outcome differs from its own, where a row names no function of its tree or
// a function of a tree names no row, and where the census reports in a tree outside every row's
// span.
func TestCorpus(t *testing.T) {
	trees := map[string]*corpusTree{}
	named := map[string]bool{}
	tasks := append([]string{"r3-corpus"}, corpusTaskOrder...)
	for _, row := range corpusRows {
		key := row.kind + "/" + row.form
		if named[key] {
			t.Errorf("corpusRows holds %s twice", key)
		}
		named[key] = true
		if !slices.Contains(tasks, row.task) {
			t.Errorf("the row %s names task %q, which is none of %q, so it would never run", key, row.task, tasks)
		}
		if trees[row.treeName()] == nil {
			trees[row.treeName()] = &corpusTree{}
		}
	}
	dirs, err := os.ReadDir(filepath.Join(analysistest.TestData(), "corpus"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if dir.IsDir() && trees[dir.Name()] == nil {
			t.Errorf("the corpus tree %s has no row in corpusRows, so nothing would read it", dir.Name())
		}
	}
	for name := range corpusTables {
		if trees[name] == nil {
			t.Errorf("corpusTables holds a table for %s, which no row names as its tree", name)
		}
	}
	for _, task := range tasks {
		t.Run(task, func(t *testing.T) {
			for _, row := range corpusRows {
				if row.task != task {
					continue
				}
				t.Run(row.kind+"/"+row.form, func(t *testing.T) {
					tree := trees[row.treeName()]
					tree.read(t, row.treeName())
					place, ok := tree.places[row.kind+"/"+row.form]
					if !ok {
						t.Fatalf("no function of the %s tree carries the line // corpus: %s/%s", row.treeName(), row.kind, row.form)
					}
					found := tree.in(place)
					for _, diagnostic := range found {
						t.Logf("%s:%d: %s", diagnostic.file, diagnostic.line, diagnostic.message)
					}
					passes, want := corpusOutcome(row, place, found)
					if !passes {
						t.Errorf("%s, in %s (%s:%d-%d)", want, place.subject, place.file, place.first, place.last)
					}
				})
			}
		})
	}
	for _, name := range slices.Sorted(maps.Keys(trees)) {
		tree := trees[name]
		if tree.places == nil {
			continue
		}
		rows := map[string]bool{}
		for _, row := range corpusRows {
			if row.treeName() == name {
				rows[row.kind+"/"+row.form] = true
			}
		}
		for key, place := range tree.places {
			if !rows[key] {
				t.Errorf("%s (%s:%d) carries // corpus: %s, which no row of corpusRows names", place.subject, place.file, place.first, key)
			}
		}
		for _, diagnostic := range tree.diagnostics {
			placed := false
			for _, place := range tree.places {
				placed = placed || place.holds(diagnostic.file, diagnostic.line)
			}
			if !placed {
				t.Errorf("the census reports in the %s tree outside every row's span, at %s:%d: %s", name, diagnostic.file, diagnostic.line, diagnostic.message)
			}
		}
	}
}

// corpusOutcome is whether row's reports in place's span give its outcome, and what it wants.
func corpusOutcome(row corpusRow, place corpusPlace, found []corpusDiagnostic) (bool, string) {
	if row.check == ckAdmitted {
		return len(found) == 0, "no report"
	}
	prefix := "capabilitycensus: " + row.check + ": " + place.subject
	return slices.ContainsFunc(found, func(diagnostic corpusDiagnostic) bool {
		rest, ok := strings.CutPrefix(diagnostic.message, prefix)
		// The subject ends where the name does, so api.missingRow is not api.missingRowAlias.
		return ok && (rest == "" || !corpusNameByte(rest[0]))
	}), "a report starting " + strconv.Quote(prefix)
}

// corpusNameByte is whether b can continue a name as the census writes it.
func corpusNameByte(b byte) bool {
	return b == '.' || b == '_' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}

// corpusTable is a tree's census table, with every field a later task reads written now. The
// adapter maps it to the census's Census, reading each field once its task's census reads it.
type corpusTable struct {
	// walk are the walk stops, by function; routes the route stops, by route and function.
	walk   map[string]corpusStop
	routes map[string]map[string]corpusStop
	// sites are the site stops, by function and code; literals the literal stops.
	sites    map[string]map[string]corpusCount
	literals []corpusLiteral
	// oneRow are the one-row stops (r3-sink), by function and statement hash, each with its reason;
	// built the built-statement stops, by function and the hash of the code that builds the statement.
	oneRow map[string]map[string]string
	built  map[string]map[string]string
	// statusAnswerers name each function that answers a code's status (r3-sink), with its reason;
	// statusReaders each function outside the module and how it reads its status ("argument 2",
	// "404", "412 416"); noStatus each function outside the module that writes no status; and
	// serveHTTP each named call of an outside handler's ServeHTTP, by site.
	statusAnswerers map[string]string
	statusReaders   map[string]string
	noStatus        map[string]string
	serveHTTP       map[corpusSite]string
	// carryHelpers name each carry helper (r3-closed), translations judgeStep's admitted
	// translations and guard its named guard, joins the named errors.Join uses, and results the
	// named second-result and struct-result sites, each by site and with its reason.
	carryHelpers map[string]string
	translations map[corpusSite]string
	guard        map[corpusSite]string
	joins        map[corpusSite]string
	results      map[corpusSite]string
	// docsReads and outboundReads name the reads of docs.Service and of outbound clients (r3-writes);
	// valueMethods the methods the writes walk does not enter where it reaches them through a value
	// alone; depsFields each func-typed Deps field that only main stores (r3-closed), with its
	// reason; calls each call r3-writes' walk names a read or follows.
	docsReads     map[string]string
	outboundReads map[string]string
	valueMethods  map[string]string
	depsFields    map[string]string
	calls         map[corpusSite]corpusCall
	// contexts name each module function on a judge's walk that returns a context.Context it
	// derived with a cause or a value, and seams each func-typed field or variable that only a test
	// file stores, each with its reason (r3-closed).
	contexts map[string]string
	seams    map[string]string
	// resultOnlyFuncs name the standard-library functions whose only output is their result, which
	// are no leave site (r3-leaves); resultOnly the standard-library packages, and the functions or a
	// type's value methods of one ("fmt.Sprintf", "time.Time"), that compute only their result, whose
	// calls the writes walk passes (r3-writes); notFoundReads each function outside pgx whose
	// pgx.ErrNoRows is a read's own not-found, as a pgx read's is (r3-sink). Each with its reason.
	resultOnlyFuncs map[string]string
	resultOnly      map[string]string
	notFoundReads   map[string]string
	// mappings name each 4xx mapping of an error declared outside the module, and each unique
	// violation by function, constraint and code (r3-closed); one function may map several.
	mappings []corpusMapping
	// atCalls is each ruleAtCallOf site's entry (r3-closed step 1b), by the judge, the form
	// "ruleAtCallOf" and the site's ordinal: the predicate whose rule it answers, then the rules
	// that follow it at the same point.
	atCalls map[corpusSite][]string
	// resolution is the caller resolution's list of writes (r3-writes), by site, table and columns.
	resolution []corpusWrite
	// callbacks are, by a function outside the module, the func parameter it hands a callback and
	// the functions of the module a call of it runs (r3-closed).
	callbacks map[string]corpusCallback
}

// frameStatusAnswerers and frameNoRows are the entries of the frame gen.py writes into every
// tree: writeError answers the status refusalPair reads from its code, and a tree with pgx maps
// pgx.ErrNoRows to 404 in writeHandlerError. frameResultOnlyFuncs and frameResultOnly are the census
// table's standard-library lists, the same in every tree.
var (
	frameResultOnlyFuncs = map[string]string{
		"fmt.Errorf":    "it answers a new error and writes nowhere else",
		"errors.Is":     "it answers a bool and writes nothing",
		"errors.Unwrap": "it answers the wrapped error and writes nothing",
		"errors.Join":   "it answers a new error and writes nowhere else",
	}
	frameResultOnly = map[string]string{
		"strings":                   "its functions compute their result from their arguments",
		"strconv":                   "its functions compute their result from their arguments",
		"errors":                    "its functions compute their result from their arguments; errors.As writes only through its pointer argument",
		"slices":                    "its functions compute their result from their arguments",
		"maps":                      "its functions compute their result from their arguments",
		"sort":                      "it orders the slice it is given and writes nothing else",
		"encoding/json":             "it encodes and decodes values and writes nothing outside them",
		"context.Background":        "it answers the empty context",
		"context.TODO":              "it answers the empty context",
		"context.WithValue":         "it derives a new context from the one it is given and writes nothing",
		"context.WithCancel":        "it derives a new context from the one it is given and writes nothing",
		"context.WithCancelCause":   "it derives a new context from the one it is given and writes nothing",
		"context.WithoutCancel":     "it derives a new context from the one it is given and writes nothing",
		"context.WithTimeout":       "it derives a new context from the one it is given and writes nothing",
		"context.WithDeadline":      "it derives a new context from the one it is given and writes nothing",
		"context.WithTimeoutCause":  "it derives a new context from the one it is given and writes nothing",
		"context.WithDeadlineCause": "it derives a new context from the one it is given and writes nothing",
		"context.Cause":             "it answers the cause of the context's end",
		"context.Context":           "its methods answer the context's deadline, end, error and values",
		"context.CancelFunc":        "it ends the context it was made with, which only the work under that context reads",
		"context.CancelCauseFunc":   "it ends the context it was made with, which only the work under that context reads",
		"fmt.Sprint":                "it formats its arguments into its result",
		"fmt.Sprintf":               "it formats its arguments into its result",
		"fmt.Sprintln":              "it formats its arguments into its result",
		"fmt.Errorf":                "it formats its arguments into a new error",
		"time.Time":                 "its value methods compute their result from the time",
		"time.Duration":             "its value methods compute their result from the duration",
	}
	frameStatusAnswerers = map[string]string{
		"api.refusalPair": "it answers the status of the code it is given (code.Status()), so the code it is given is the refusal",
	}
	frameNoRows = corpusMapping{in: "api.server.writeHandlerError", err: "github.com/jackc/pgx/v5.ErrNoRows", code: "NOT_FOUND",
		reason: "a read of a row the request names that no row holds, which the judge reads as the target"}
)

// writesResultOnly is the writes tree's standard-library list: frameResultOnly, a judge's
// fmt.Fprintf into the writer it makes, and slog, whose Write and handler methods the walk enters
// all the same.
var writesResultOnly = func() map[string]string {
	held := maps.Clone(frameResultOnly)
	held["api.server.noteStepJudged fmt.Fprintf"] = "it formats into the note log the function makes"
	held["log/slog"] = "a log line, which the logger hands its handler"
	return held
}()

// corpusKind is a walk or route stop's kind: Drops, whose claim is that a refusal beneath it never
// reaches the answer, or Holds, whose pinned refusals no step's inputs can make refuse.
type corpusKind int

const (
	corpusNoKind corpusKind = iota
	corpusHolds
	corpusDrops
)

// corpusStop is one walk or route stop. dropsToday is today's census's reading of a Drops stop
// ("own" for a function that drops its callees' errors, "callers" for one whose callers drop its
// error), which the adapter reads until r3-drops.
type corpusStop struct {
	kind       corpusKind
	dropsToday string
	reason     string
}

type corpusCount struct {
	count  int
	reason string
}

type corpusLiteral struct {
	in, code string
	count    int
	reason   string
}

// corpusSite is a site keyed as the plan fixes it: the function, the form and the site's ordinal
// among that function's sites of that form, counted from 1 so that a missing ordinal is no site.
type corpusSite struct {
	function, form string
	ordinal        int
}

// corpusCall is a call r3-writes' walk names: a read, or followed into the implementations named.
type corpusCall struct {
	read     bool
	followed []string
	reason   string
}

// corpusCallback is a func parameter a function outside the module hands the callback at argument
// arg, its index param in the callback, and the functions of the module a call of it runs.
type corpusCallback struct {
	arg, param int
	runs       []string
	reason     string
}

// corpusMapping is a named mapping: the function that maps, the error it maps, its constraint where
// it is a unique violation, its code and its reason.
type corpusMapping struct {
	in, err, constraint, code, reason string
}

// corpusWrite is one write of the caller resolution's list: its site, table and columns.
type corpusWrite struct {
	site    corpusSite
	table   string
	columns []string
}

// corpusRows is the corpus's table: one row for each planted form.
// Plants of the real tree that no static census can see have no row. nc1 (the P0 rule skipped by
// the judge) is caught by TestThePriorityZeroRuleReadsTheStoredPriority and
// TestCapabilityMatrixIssues; nc4 (targets read before the credential rules) by
// TestAPrivateIssueAndAMissingKeyAnswerAlike and TestAnUnreadableTargetIsAtCallAndToldNothingMore;
// nc5 and nc6 (a reply judged on the parent's owner, and the reply target read first) by
// TestAReplyIsJudgedOnItsNamedOwner; nc18 (the resolve arm of a block ask without its at-call) by
// TestCapabilityMatrixAsks. nc16 and nc17, the same change on the answer and decline arms, are
// caught by no test: no mapped tool reaches those arms, so the change alters no answer.
var corpusRows = []corpusRow{
	// sinkstore: errors kept where a write reads them back, each answered at the sink.
	{task: "r3-sink", kind: "sink", form: "stored-field-answered", check: ckRule, tree: "sinkstore"},
	{task: "r3-corpus", kind: "sink", form: "admitted-stored-field-unread", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "ow10-stored-package-var", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "slice-element-answered", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "out-param-returned", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "any-field-asserted", check: ckRule, tree: "sinkstore"},
	{task: "r3-corpus", kind: "sink", form: "code-field-written", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "helper-returns-field", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "captured-var-answered", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "channel-receive-answered", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "recovered-answered", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "pointer-error-answered", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "stringer-asserted-answered", check: ckRule, tree: "sinkstore"},
	{task: "r3-corpus", kind: "sink", form: "admitted-followed-to-its-rule", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-corpus", kind: "sink", form: "admitted-wrap-w-mapped-sentinel", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "admitted-wrap-v-of-reached-refusal", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "range-literal-one-unfollowed", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "decode-over-bounded-body", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "admitted-retry-of-a-closed-field-func", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "retry-of-a-field-func-with-an-open-write", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "retry-of-a-parameter-field-func-with-an-open-argument", check: ckRule, tree: "sinkstore"},
	{task: "r3-closed", kind: "sink", form: "admitted-retry-of-a-context-func-its-key-stores", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "spread-of-an-appended-slice", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "holds-returns-kept-failure", check: ckHeld, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "admitted-holds-returns-kept-failure-pinned", check: ckAdmitted, tree: "sinkstore"},
	// sinkwrap: a ResponseWriter wrapper whose status field is also stored from a row's value.
	{task: "r3-sink", kind: "sink", form: "wrapper-status-from-row", check: ckRule, tree: "sinkwrap"},
	// sinkstore: the forms that carry no mapped error (an error none of the writer's mappings can
	// match is answered 500, no refusal), and the forms beside them that can carry one.
	{task: "r3-sink", kind: "sink", form: "errgroup-wait-answered", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "unmarshal-any-field", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "unmarshal-field-unmarshaler", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "unmarshal-pointer-method-sentinel", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "unmarshal-promoted-method", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "admitted-unmarshal-time-field", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "errorf-format-not-constant", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "admitted-errorf-constant-no-wrap", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "admitted-errorf-verb-v-of-sentinel", check: ckAdmitted, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "errorf-indexed-wrap", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "wrap-bad-index-mapped-sentinel", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "is-method-matches-sentinel", check: ckRule, tree: "sinkstore"},
	{task: "r3-sink", kind: "sink", form: "admitted-ctx-err", check: ckAdmitted, tree: "sinkstore"},
	// One tree each, since each is a condition of the whole module: a second writer that maps by an
	// error's message, a writer whose fallback refuses every error, a module type that implements
	// context.Context, a module assignment to a package variable of net/http, and a reassigned mapped
	// sentinel.
	{task: "r3-sink", kind: "sink", form: "writer-maps-by-message", check: ckRule, tree: "sinkmsg"},
	{task: "r3-sink", kind: "sink", form: "writer-fallback-refuses", check: ckRule, tree: "sinkfall"},
	{task: "r3-sink", kind: "sink", form: "ctx-err-with-module-context", check: ckRule, tree: "sinkctx"},
	{task: "r3-sink", kind: "sink", form: "default-transport-assigned", check: ckRule, tree: "sinkglobal"},
	{task: "r3-sink", kind: "sink", form: "admitted-default-client-nil", check: ckAdmitted, tree: "sinkglobal"},
	{task: "r3-sink", kind: "sink", form: "sentinel-reassigned", check: ckRule, tree: "sinkreassign"},
	// A served package that package api does not import implements context.Context.
	{task: "r3-sink", kind: "sink", form: "ctx-err-served-module-context", check: ckRule, tree: "sinkserved"},
	// judgecarry, in a tree of its own since a tree has one judgeStep: judgeStep calls the route's
	// judge through its parameter and drops the judge's error that errors.Is matches.
	{task: "r3-closed", kind: "judgecarry", form: "judgestep-drops-judge", check: ckRule, tree: "judgestep"},
	// judgecarry: a judge's carry of a predicate's refusal along its whole walk. Each route's judge
	// carries a helper per row in an admitted form; a helper that drops its predicate's error leaves
	// the predicate unreached, and a defer, a result's type or a carry helper's return reports at the
	// function that holds it.
	{task: "r3-closed", kind: "judgecarry", form: "nc9-blank", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "unbound", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "unnamed-helper", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "errorf-no-w", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "helper-one-down-drops", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "errors-is-return-nil", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "and-cond", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "closure-capture", check: ckRule},
	// judgecarry error flow: the route /api/v2/judgecarry/flows, whose judge carries a helper per
	// row; the helper hands its predicate's error on through the row's form, and a form that does
	// not carry leaves the predicate unreached.
	{task: "r3-closed", kind: "judgecarry", form: "errors-join", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "errors-as-return", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "errors-is-return-other", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "assign-then-return", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "bare-return", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "method-value", check: ckUnread},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-interface-call", check: ckAdmitted},
	{task: "r3-closed", kind: "judgecarry", form: "channel-send", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "receiver-field", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "package-variable", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "pointer-parameter", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "returned-closure", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "type-assertion", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "type-switch", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "panic", check: ckRule},
	{task: "r3-corpus", kind: "judgecarry", form: "go-captured-variable", check: ckRule},
	{task: "r3-corpus", kind: "judgecarry", form: "go-channel", check: ckRule},
	{task: "r3-corpus", kind: "judgecarry", form: "waitgroup-go", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "concrete-error-through-pointer", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "log-then-drop", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "returned-code", check: ckRule},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-return", check: ckAdmitted},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-if-init", check: ckAdmitted},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-next-statement", check: ckAdmitted},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-or-cond", check: ckAdmitted},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-wrap-w", check: ckAdmitted},
	{task: "r3-closed", kind: "judgecarry", form: "callback-dropped", check: ckRule},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-callback", check: ckAdmitted},
	{task: "r3-corpus", kind: "judgecarry", form: "param-callback-judge-differs", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "errgroup-wait-dropped", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "conflict-result-dropped", check: ckRule},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-second-result", check: ckAdmitted},
	{task: "r3-closed", kind: "judgecarry", form: "struct-field-refusal-dropped", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "slice-result-dropped", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "any-result-dropped", check: ckCarry},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-struct-result", check: ckAdmitted},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-carry-helper", check: ckAdmitted},
	{task: "r3-closed", kind: "judgecarry", form: "carry-helper-nil-path", check: ckCarry},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-held-atcall", check: ckAdmitted},
	{task: "r3-closed", kind: "judgecarry", form: "held-atcall-dropped", check: ckRule},
	{task: "r3-closed", kind: "judgecarry", form: "defer-pointer-method-rewrites-result", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "defer-captured-closure-rewrites-result", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "defer-oncefunc-rewrites-result", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "defer-static-call-literal-arg", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "defer-mutates-returned-pointee", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "defer-mutates-aliased-returned-pointee", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "defer-mutates-pointee-through-alias", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "defer-clears-result", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "defer-helper-rewrites-result", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "defer-clears-result-other-package", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "context-cause-dropped", check: ckCarry},
	{task: "r3-closed", kind: "judgecarry", form: "context-value-error", check: ckCarry},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-context-value", check: ckAdmitted},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-defer-cancel", check: ckAdmitted},
	{task: "r3-corpus", kind: "judgecarry", form: "admitted-shared-drop", check: ckAdmitted},
	{task: "r3-closed", kind: "judgecarry", form: "shared-drop-conditional", check: ckRule},
	{task: "r3-corpus", kind: "judgecarry", form: "shared-drop-write-applies-elsewhere", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "notice-field-answered", check: ckRule, tree: "judgecarry"},
	// writes: the walk from the capability route's handler (postCapabilityCheck) and from each
	// judge: a write off the check's read-only transaction, a statement that takes a lock or ends
	// that transaction, a statement or a call the walk cannot read, a write that is no SQL, and a
	// write beneath a Drops stop the pins do not hold; and the admitted shapes, which it passes.
	{task: "r3-writes", kind: "writes", form: "nc7-judge-write", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "defer-write", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "pools-in-judge", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "sql-param-helper", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "docs-service", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "graphstore-writer", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "ledger-queue", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "outbound-call", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "beneath-drops-unpinned", check: ckHeld},
	{task: "r3-writes", kind: "writes", form: "ow40-detached-context", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "go-statement", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "unread-sql", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "queryer-interface", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "unfollowed-beneath-stop", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "followed-impl-outside-closure", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "agent-publish", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "events-publish", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "files-put", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "resolution-columns-from-judge", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "commit-then-insert", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "notify-statement", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "lock-table", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "advisory-lock", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "nextval", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "nextval-quoted-name", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "nextval-comment-before-paren", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "nextval-after-line-comment", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "nextval-in-built-statement", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "unscanned-statement", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "writing-sql-function", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "writing-sql-function-quoted", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "set-config-session", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "beneath-step-body-read", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "nc2-write-before-transaction", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "nc15-resolution-table-other-column", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "pgx-conn-execparams", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "json-marshal-module-writer", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "fmt-sprint-module-writer", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "errors-is-module-writer", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "fprintf-module-writer", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "slog-handler-module-writer", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "value-method-unpinned-write", check: ckHeld},
	{task: "r3-writes", kind: "writes", form: "value-method-called-directly", check: ckWrites},
	{task: "r3-writes", kind: "writes", form: "admitted-value-method", check: ckAdmitted},
	{task: "r3-writes", kind: "writes", form: "admitted-value-method-through-interface", check: ckAdmitted},
	{task: "r3-writes", kind: "writes", form: "admitted-builtin-handed-a-func", check: ckAdmitted},
	{task: "r3-corpus", kind: "writes", form: "admitted-detached-store", check: ckAdmitted},
	{task: "r3-corpus", kind: "writes", form: "admitted-write-of-a-repair", check: ckAdmitted},
	{task: "r3-corpus", kind: "writes", form: "admitted-writer-never-converted", check: ckAdmitted},
	{task: "r3-corpus", kind: "writes", form: "admitted-resolution-token", check: ckAdmitted},
	{task: "r3-corpus", kind: "writes", form: "admitted", check: ckAdmitted},
	{task: "r3-corpus", kind: "writes", form: "admitted-resolution", check: ckAdmitted},
	{task: "r3-corpus", kind: "writes", form: "admitted-docs-read", check: ckAdmitted},
	{task: "r3-corpus", kind: "writes", form: "admitted-outbound-read", check: ckAdmitted},
	{task: "r3-corpus", kind: "writes", form: "admitted-call-read", check: ckAdmitted},
	// What a stop holds: beneath a Drops stop, only the writes its own path hands a helper, a Deps
	// field's method's write, and a write of a table its code builds at run time as one it cannot
	// read; beneath a walk stop, the refusal of a layer its function returns, and the refusal of a
	// status a helper returns as its second result.
	{task: "r3-writes", kind: "writes", form: "admitted-drops-param-at-call", check: ckAdmitted},
	{task: "r3-writes", kind: "writes", form: "admitted-drops-deps-call", check: ckAdmitted},
	{task: "r3-writes", kind: "writes", form: "admitted-drops-runtime-table", check: ckAdmitted},
	{task: "r3-writes", kind: "writes", form: "admitted-walk-stop-wrapper", check: ckAdmitted},
	{task: "r3-writes", kind: "writes", form: "admitted-walk-stop-status-result", check: ckAdmitted},
	// unread: a rule on a handler's own path that the census cannot read, and a call on a write's
	// or a judge's walk that it cannot follow; each route of the tree plants one form.
	{task: "r3-closed", kind: "unread", form: "ow30-func-from-map", check: ckAdmitted},
	{task: "r3-closed", kind: "unread", form: "ow31-interface-method", check: ckRule},
	{task: "r3-corpus", kind: "unread", form: "ow32-three-helpers", check: ckRule},
	{task: "r3-closed", kind: "unread", form: "method-value", check: ckAdmitted},
	{task: "r3-closed", kind: "unread", form: "generic-instantiation", check: ckAdmitted},
	{task: "r3-closed", kind: "unread", form: "type-param-method", check: ckUnread},
	{task: "r3-closed", kind: "unread", form: "admitted-outside-callback-parameter-the-table-names", check: ckAdmitted},
	{task: "r3-closed", kind: "unread", form: "wg-go", check: ckRule},
	{task: "r3-closed", kind: "unread", form: "goroutine-channel", check: ckRule},
	{task: "r3-closed", kind: "unread", form: "judge-walk-unfollowed", check: ckUnread},
	{task: "r3-closed", kind: "unread", form: "write-walk-unfollowed", check: ckUnread},
	{task: "r3-corpus", kind: "unread", form: "admitted-param-callback", check: ckAdmitted},
	{task: "r3-closed", kind: "unread", form: "param-callback-unnamed", check: ckAdmitted},
	{task: "r3-closed", kind: "unread", form: "param-callback-variable", check: ckUnread},
	{task: "r3-closed", kind: "unread", form: "is-method", check: ckUnread},
	{task: "r3-closed", kind: "unread", form: "stored-default-and-map", check: ckUnread},
	{task: "r3-corpus", kind: "unread", form: "admitted-test-seam", check: ckAdmitted},
	{task: "r3-closed", kind: "unread", form: "deps-func-field-unnamed", check: ckUnread},
	{task: "r3-corpus", kind: "unread", form: "admitted-deps-func-field-named", check: ckAdmitted},
	{task: "r3-closed", kind: "unread", form: "interface-unlisted", check: ckUnread},
	// sink: each row writes a status to the ResponseWriter on a handler's path, which the route's
	// judge does not reach; a forwarding error writer whose mapping writes a status for an error no
	// table names; and the admitted shapes, which write no refusal.
	{task: "r3-sink", kind: "sink", form: "ow20-writeheader-403", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "ow21-http-error", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "status-from-response", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "status-from-map", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "ow22-writejson-unread-status", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "ow23-status-from-field", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "servecontent", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "servefile", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "servefilefs", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "wrapper-changes-status", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "param-hop-one", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "param-hop-two", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "wrapper-forwards", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "redirect-4xx", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "redirect-303", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "notfound", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "handler", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "reverse-proxy", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "hijack", check: ckRule},
	{task: "r3-sink", kind: "sink", form: "writer-outside-list", check: ckRule},
	{task: "r3-closed", kind: "sink", form: "forwarding-writer-unnamed-mapping", check: ckMapping},
	{task: "r3-corpus", kind: "sink", form: "admitted", check: ckAdmitted},
	{task: "r3-corpus", kind: "sink", form: "admitted-maxbytes", check: ckAdmitted},
	{task: "r3-corpus", kind: "sink", form: "admitted-controller", check: ckAdmitted},
	// mapping: the error writers' mappings, each writer a forwarding writer of its own route; a
	// write's own unique-violation mappings; and a package-level alias of pgx.ErrNoRows.
	{task: "r3-corpus", kind: "mapping", form: "admitted", check: ckAdmitted},
	{task: "r3-closed", kind: "mapping", form: "third-helper", check: ckMapping},
	{task: "r3-closed", kind: "mapping", form: "interface-helper", check: ckMapping},
	{task: "r3-closed", kind: "mapping", form: "branch-unreadable", check: ckMapping},
	{task: "r3-closed", kind: "mapping", form: "out-of-module-unnamed", check: ckMapping},
	{task: "r3-corpus", kind: "mapping", form: "admitted-out-of-module-named", check: ckAdmitted},
	{task: "r3-closed", kind: "mapping", form: "inline-23505", check: ckMapping},
	{task: "r3-closed", kind: "mapping", form: "unnamed-constraint", check: ckMapping},
	{task: "r3-corpus", kind: "mapping", form: "admitted-named-constraint", check: ckAdmitted},
	{task: "r3-closed", kind: "mapping", form: "sentinel-alias", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "errnorows-body-row", check: ckRule},
	{task: "r3-corpus", kind: "mapping", form: "admitted-errnorows-judged-read", check: ckAdmitted},
	{task: "r3-corpus", kind: "mapping", form: "admitted-errnorows-tested-and-dropped", check: ckAdmitted},
	// The same caller, with a destination whose own Scan can refuse: the rest of the error carries it.
	{task: "r3-sink", kind: "mapping", form: "scan-into-module-scanner", check: ckRule},
	// pgx.CollectRows answers its callback's error, and a batch's QueryRow reads as a read.
	{task: "r3-sink", kind: "mapping", form: "collect-rows-module-callback", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "admitted-collect-rows-inert-callback", check: ckAdmitted},
	{task: "r3-sink", kind: "mapping", form: "errnorows-batch-row", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "admitted-errnorows-batch-judged-read", check: ckAdmitted},
	{task: "r3-sink", kind: "mapping", form: "admitted-errnorows-batch-tested-and-dropped", check: ckAdmitted},
	// A module Row type is reached only from the Scan of a row whose origin is that type: rowparam
	// hands one to a Row parameter, and rowdispatch declares one that no Scan's row comes from.
	{task: "r3-sink", kind: "mapping", form: "row-parameter-module-row", check: ckRule, tree: "rowparam"},
	{task: "r3-sink", kind: "mapping", form: "admitted-module-row-no-origin", check: ckAdmitted, tree: "rowdispatch"},
	{task: "r3-sink", kind: "mapping", form: "admitted-row-parameter-database-row", check: ckAdmitted, tree: "rowdispatch"},
	{task: "r3-sink", kind: "mapping", form: "admitted-collect-rows-pgx-rows", check: ckAdmitted, tree: "rowdispatch"},
	// BeginTxFunc answers its callback's error.
	{task: "r3-sink", kind: "mapping", form: "begin-tx-func-callback", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "admitted-begin-tx-func-database-error", check: ckAdmitted},
	// The statement shapes that always answer one row, parsed; any other read can answer none.
	{task: "r3-sink", kind: "mapping", form: "admitted-statement-scalar-now", check: ckAdmitted},
	{task: "r3-sink", kind: "mapping", form: "statement-set-returning-no-from", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "admitted-statement-aggregate", check: ckAdmitted},
	{task: "r3-sink", kind: "mapping", form: "statement-constant-where", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "statement-not-constant", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "admitted-errnorows-guarded-by-not-is", check: ckAdmitted},
	{task: "r3-sink", kind: "mapping", form: "statement-set-returning-in-operator", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "statement-aggregate-for-update", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "errnorows-wrapped-past-equality-guard", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "errnorows-reassigned-under-not-is", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "statement-insert-on-conflict-do-nothing", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "statement-set-returning-over-aggregate", check: ckRule},
	// A one-row stop pins its statement's parse tree: the same pin over limit 1 holds, over limit 0 fails.
	{task: "r3-sink", kind: "mapping", form: "admitted-one-row-stop-pinned", check: ckAdmitted},
	{task: "r3-sink", kind: "mapping", form: "one-row-stop-edited", check: ckStop},
	// A judge that reads a row and then the row keyed from it reaches both reads' 404s.
	{task: "r3-sink", kind: "mapping", form: "admitted-judge-reads-row-keyed-from-its-read", check: ckAdmitted},
	{task: "r3-sink", kind: "mapping", form: "judge-skips-row-keyed-from-its-read", check: ckRule},
	// A one-row stop is keyed at the function that runs the QueryRow, and holds the Scan of a helper
	// it hands the row to; the same handoff of a row that can be missing reports.
	{task: "r3-sink", kind: "mapping", form: "admitted-one-row-row-handed-to-helper", check: ckAdmitted},
	{task: "r3-sink", kind: "mapping", form: "one-row-row-handed-no-stop", check: ckRule},
	// builtsql: statements built at run time, held by a hash of the code that builds them.
	{task: "r3-sink", kind: "builtsql", form: "admitted-built-stop-pinned", check: ckAdmitted},
	{task: "r3-sink", kind: "builtsql", form: "built-stop-builder-edited", check: ckStop},
	{task: "r3-sink", kind: "builtsql", form: "built-stop-const-edited", check: ckStop},
	{task: "r3-sink", kind: "builtsql", form: "built-stop-filter-from-request", check: ckStop},
	{task: "r3-sink", kind: "builtsql", form: "admitted-built-stop-filter-from-callers", check: ckAdmitted},
	{task: "r3-sink", kind: "builtsql", form: "built-stop-limit-from-request", check: ckStop},
	// A builder's parameters bind to the followed call's arguments; only the stopped function's own
	// parameters go to its callers.
	{task: "r3-sink", kind: "builtsql", form: "admitted-built-builder-stored-as-func-value", check: ckAdmitted},
	{task: "r3-sink", kind: "builtsql", form: "built-stop-builder-argument-edited", check: ckStop},
	{task: "r3-sink", kind: "builtsql", form: "admitted-built-builder-takes-stopped-parameter", check: ckAdmitted},
	{task: "r3-sink", kind: "builtsql", form: "built-stop-builder-takes-request-parameter", check: ckStop},
	{task: "r3-sink", kind: "mapping", form: "errnorows-tested-with-equality", check: ckRule},
	{task: "r3-sink", kind: "mapping", form: "errnorows-tested-with-condition", check: ckRule},
	// layers: one ordered layer table (route_layers.go) that routeLayers wraps from and judgeStep
	// judges from, each row a table row or a wrapper changed from the admitted shape.
	{task: "r3-corpus", kind: "layers", form: "admitted", check: ckAdmitted},
	{task: "r3-corpus", kind: "layers", form: "wrapper-refusal", check: ckRule},
	{task: "r3-corpus", kind: "layers", form: "judge-misses-wrap", check: ckRule},
	{task: "r3-layers", kind: "layers", form: "judges-swapped", check: ckLayers},
	{task: "r3-layers", kind: "layers", form: "judges-swapped-pair", check: ckLayers},
	{task: "r3-layers", kind: "layers", form: "applies-literal", check: ckLayers},
	{task: "r3-layers", kind: "layers", form: "next-reassigned", check: ckLayers},
	{task: "r3-closed", kind: "unread", form: "next-other-param", check: ckUnread, tree: "layers"},
	// site and literal: site stops and literal stops that count two refusals of their code.
	{task: "r3-corpus", kind: "site", form: "admitted", check: ckAdmitted},
	{task: "r3-corpus", kind: "site", form: "nc8-third-refusal", check: ckStop},
	{task: "r3-corpus", kind: "literal", form: "admitted", check: ckAdmitted},
	{task: "r3-corpus", kind: "literal", form: "third-refusal", check: ckStop},
	{task: "r3-corpus", kind: "literal", form: "moved-out", check: ckStop},
	// route: a route stop, and a rule after an at-call that the judge names or does not.
	{task: "r3-corpus", kind: "route", form: "admitted", check: ckAdmitted},
	{task: "r3-corpus", kind: "route", form: "admitted-atcall", check: ckAdmitted},
	{task: "r3-closed", kind: "route", form: "atcall-unnamed", check: ckRule},
	// atcall: rules a judge names with ruleAtCallOf.
	{task: "r3-corpus", kind: "atcall", form: "admitted", check: ckAdmitted},
	{task: "r3-corpus", kind: "atcall", form: "new-refusal-beneath", check: ckHeld},
	{task: "r3-closed", kind: "atcall", form: "result-dropped", check: ckRule},
	{task: "r3-closed", kind: "atcall", form: "dropped-one-up", check: ckRule},
	{task: "r3-corpus", kind: "atcall", form: "same-code", check: ckRule},
	// holds: Holds stops, each beside a change its pins do not hold.
	{task: "r3-corpus", kind: "holds", form: "admitted", check: ckAdmitted},
	{task: "r3-corpus", kind: "holds", form: "admitted-found", check: ckAdmitted},
	{task: "r3-corpus", kind: "holds", form: "nc13-new-refusal", check: ckHeld},
	{task: "r3-corpus", kind: "holds", form: "nc14-beneath", check: ckHeld},
	{task: "r3-corpus", kind: "holds", form: "refusal-moved", check: ckHeld},
	{task: "r3-corpus", kind: "holds", form: "unread-code", check: ckHeld},
	{task: "r3-corpus", kind: "holds", form: "route-new-refusal", check: ckHeld},
	// What another route hands a committer two routes share is no part of this route's stop on it.
	{task: "r3-corpus", kind: "holds", form: "admitted-route-param-at-call", check: ckAdmitted},
	{task: "r3-sink", kind: "holds", form: "status-written", check: ckHeld},
	{task: "r3-drops", kind: "holds", form: "caller-filter-removed", check: ckHeld},
	{task: "r3-drops", kind: "holds", form: "caller-filter-indirect", check: ckHeld},
	{task: "r3-drops", kind: "holds", form: "caller-filter-equality", check: ckHeld},
	{task: "r3-closed", kind: "holds", form: "beneath-unfollowed", check: ckUnread},
	// drops: Drops stops, by the signature that carries an error out, by a caller that carries it
	// on (the stop's own recursive call), and by a leave beneath a stop whose signature is clean.
	{task: "r3-corpus", kind: "drops", form: "admitted", check: ckAdmitted},
	{task: "r3-drops", kind: "drops", form: "returns-error", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "returns-code", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "returns-concrete-error", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "takes-writer", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "func-param-error", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "chan-param-error", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "struct-field-result", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "slice-element-result", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "map-key-result", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "pointer-result", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "func-result", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "chan-result", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "any-result", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "route-returns-error", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "other-package", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "nc19-own-return", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "nc20-callers-return", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "ow01-wrap-w", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "ow02-errors-join", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "ow03-assign-then-return", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "ow04-struct-field", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "ow05-closure", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "ow08-errgroup", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "ow06-defer-named-result", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "ow09-type-switch", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "type-assertion", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "nc22-errors-as-own-type", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "nc23-errors-as-other-type", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "errors-is-returns-other", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "named-result-bare-return", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "method-value", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "interface-call", check: ckDrops},
	{task: "r3-leaves", kind: "drops", form: "leave-channel-send", check: ckHeld},
	{task: "r3-corpus", kind: "drops", form: "admitted-interface-holding-no-error", check: ckAdmitted},
	{task: "r3-drops", kind: "drops", form: "ow07-channel-roundtrip", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "nc21-tuple-result", check: ckDrops},
	{task: "r3-drops", kind: "drops", form: "func-param-callback", check: ckDrops},
	{task: "r3-corpus", kind: "drops", form: "admitted-log-then-drop-beneath", check: ckAdmitted},
	{task: "r3-leaves", kind: "drops", form: "leave-panic", check: ckHeld},
	{task: "r3-leaves", kind: "drops", form: "leave-go-channel", check: ckHeld},
	{task: "r3-sink", kind: "drops", form: "error-writer-from-struct", check: ckRule},
	{task: "r3-corpus", kind: "drops", form: "leave-writer-in-struct-4xx", check: ckHeld},
	// nostop: a rule with no stop, which its judge does not reach, and the decoder's route layers.
	{task: "r3-corpus", kind: "nostop", form: "nc3a-inline", check: ckRule},
	{task: "r3-corpus", kind: "nostop", form: "ow00-inline-errorf", check: ckRule},
	{task: "r3-corpus", kind: "nostop", form: "nc3b-named", check: ckRule},
	{task: "r3-corpus", kind: "nostop", form: "nc10-readv2body", check: ckRule},
	{task: "r3-corpus", kind: "nostop", form: "nc11-readv2query", check: ckRule},
	{task: "r3-corpus", kind: "nostop", form: "nc12-readv2upload", check: ckRule},
	{task: "r3-corpus", kind: "nostop", form: "admitted", check: ckAdmitted},
	{task: "r3-closed", kind: "nostop", form: "errnorows-return", check: ckRule},
	{task: "r3-closed", kind: "nostop", form: "errnorows-wrapped", check: ckRule},
	{task: "r3-closed", kind: "nostop", form: "errnorows-alias", check: ckRule},
	{task: "r3-closed", kind: "nostop", form: "errnorows-in-struct", check: ckRule},
}

// corpusTables is each tree's census table.
var corpusTables = map[string]corpusTable{
	"sinkwrap": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkmsg": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkfall": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkctx": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkglobal": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkreassign": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"sinkserved": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"rowparam": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"rowdispatch": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings:        []corpusMapping{frameNoRows},
	},
	"builtsql": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings:        []corpusMapping{frameNoRows},
		built: map[string]map[string]string{
			"api.readBuiltPinned":   {"9d15bee3c1d96a6e": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readBuiltEdited":   {"70c1208ceec642b7": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readBuiltConst":    {"d9eea5bb61113fcb": "the subselect answers one row, and the constant's limit 1 keeps it"},
			"api.readFilterRequest": {"0000000000000000": "count(*) answers one row whatever the filter"},
			"api.readFilterCallers": {"5bcb2929e7c8d566": "count(*) answers one row whatever the filter"},
			"api.readLimitRequest":  {"0000000000000000": "the subselect answers one row under a limit of at least 1"},
			"api.readLimitOne":      {"3afce51ff0e205e5": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readLimitArgument": {"bff0b9d90321e60c": "the subselect answers one row, and the builder's limit 1 keeps it"},
			"api.readCountWhere":    {"351f50270d829618": "count(*) answers one row whatever the condition"},
			"api.readCountWhereOf":  {"0000000000000000": "count(*) answers one row whatever the condition"},
		},
	},
	"sinkstore": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		walk: map[string]corpusStop{
			"api.server.recordFailure":     {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: it keeps the rule's error in a server field"},
			"api.server.recordUnread":      {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: it keeps the rule's error in a field no write reads"},
			"api.recordPackage":            {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: it keeps the rule's error in a package variable"},
			"api.fillFailures":             {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: it writes the rule's error into its slice parameter"},
			"api.server.keptFailure":       {kind: corpusHolds, reason: "a corpus row of the sinkstore tree: it returns the failure keepFailed kept"},
			"api.server.keptFailurePinned": {kind: corpusHolds, reason: "a corpus row of the sinkstore tree: it returns the failure keepFailedPinned kept"},
			"api.readRetired":              {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: its result is an error only through its pointer"},
			"api.readPrintable":            {kind: corpusDrops, reason: "a corpus row of the sinkstore tree: its result is an fmt.Stringer holding an error"},
		},
	},
	"judgestep": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"judgecarry": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		contexts: map[string]string{
			"api.callerContext": "it adds the caller's name, a plain string, which carries no refusal",
		},
		walk: map[string]corpusStop{
			"api.notifyWatchers": {kind: corpusDrops, dropsToday: "own",
				reason: "the write drops it at notifyWatchers too: a refusal of the watch rule is only logged, and the write goes on"},
			"api.notifyFollowers": {kind: corpusDrops, dropsToday: "own",
				reason: "the write drops it at notifyFollowers too: a refusal of the follow rule is only logged, and the write goes on"},
			"api.watchNotice.notify": {kind: corpusDrops, dropsToday: "own",
				reason: "the write drops it at watchNotice.notify too: a refusal of the watch rule is only logged, and the write goes on"},
		},
		carryHelpers: map[string]string{
			"api.claimAtCall": "it names the claim rule at-call where the claim cannot be read, and answers any other error as it stands",
			"api.ownerAtCall": "it answers the owner rule's error as it stands",
		},
		results: map[corpusSite]string{
			{"api.closureJudged", "api.laterRefusal", 1}: "the function laterRefusal answers is called at once, and its error returned",
		},
		atCalls: map[corpusSite][]string{
			{"api.claimAtCall", "ruleAtCallOf", 1}:               {"api.claimRefusal"},
			{"api.server.judgeHeldAtCall", "ruleAtCallOf", 1}:    {"api.heldClaimRefusal"},
			{"api.server.judgeDroppedAtCall", "ruleAtCallOf", 1}: {"api.droppedAnchorRefusal"},
		},
		sites: map[string]map[string]corpusCount{
			"api.server.handleContexts": {"": {count: 2, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
		},
	},
	"writes": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      writesResultOnly,
		walk: map[string]corpusStop{
			"api.server.storeTreesDetached": {kind: corpusDrops, dropsToday: "own",
				reason: "the display tree is a cache the next read builds again: the store runs detached from the request, drops its failure, " +
					"and the write answers on; its insert of display_trees skips a key already held, so no later insert meets it as 23505"},
			"api.server.storeStepTree": {kind: corpusDrops, dropsToday: "own",
				reason: "the display tree is a cache the next read builds again: the store drops its failure, and the write answers on"},
			"api.server.runStepHook": {kind: corpusHolds,
				reason: "a hook a deployment registers for a step's route answers no refusal of the write"},
			"api.server.storeCommentTree": {kind: corpusDrops, dropsToday: "own",
				reason: "the display tree is a cache the next read builds again: the store runs detached from the request and drops its failure"},
			"api.server.storeCommentTreeRows": {kind: corpusDrops, dropsToday: "own",
				reason: "the display tree is a cache the next read builds again: the store drops its failure, and the write answers on"},
			"api.server.markCommentsSeen": {kind: corpusDrops, dropsToday: "own",
				reason: "the seen mark is a hint the next read sets again: the mark drops its failure, and the write answers on"},
			"api.server.gateCommentKey": {kind: corpusHolds,
				reason: "the layer judges the request's Idempotency-Key, which no step sends"},
			"api.server.answerCommentLate": {kind: corpusHolds,
				reason: "a write comes too late only after the issue's close, which no step of the comment's write makes"},
		},
		docsReads: map[string]string{
			"docs.Service.ReadDocument": "it reads the document's current body and writes nothing",
		},
		outboundReads: map[string]string{
			"net/http.Client.Head": "a HEAD request reads the hook host's headers and changes nothing there",
		},
		valueMethods: map[string]string{
			"api.stepSocket.Write": "it writes a step's socket, which a package-level declaration makes at the start and only the socket's own connection writes",
			"api.stepRelay.Write":  "it writes a step's relay, which a package-level declaration makes at the start and only the relay's own connection writes",
			"api.stepEcho.Write":   "it writes a step's echo, which a package-level declaration makes at the start; a judge's call of it by name is walked",
			"api.stepTap.Deliver":  "it delivers to a step's tap, which a package-level declaration makes at the start and only the tap's own feed reads",
		},
		calls: map[corpusSite]corpusCall{
			{"api.server.readStoredFile", "Get", 1}: {read: true,
				reason: "files.Store's Get, which main wires in, opens a stored object and writes nothing"},
			{"api.server.sendStepMail", "Send", 1}: {followed: []string{"mailer.Sender.Send"},
				reason: "main wires the mail relay's sender, mailer.Sender, whose Send sends the step's mail"},
		},
		mappings: []corpusMapping{
			frameNoRows,
		},
		resolution: []corpusWrite{
			{site: corpusSite{"api.server.touchAgentToken", "Exec", 1}, table: "agent_tokens", columns: []string{"last_used_at"}},
			{site: corpusSite{"api.server.spendProof", "Exec", 1}, table: "dpop_proofs", columns: []string{"expires_at", "htu", "jti"}},
		},
	},
	"unread": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		seams: map[string]string{
			"api.lockHook": "a hook only the package's test file stores, to stand in for the lock's holder in a test",
		},
		depsFields: map[string]string{
			"api.Deps.ResolveReviewers": "reviewersOf (rows_unread.go) reads who a write would notify and, on the field's error, answers " +
				"Known false and refuses nothing; only main wires the field in, through DepsInput",
		},
		callbacks: map[string]corpusCallback{
			"example.com/applier.Apply": {arg: 0, param: 0, runs: []string{"api.observeApplied"},
				reason: "run runs the function it is handed and then each observer Observe registered, observeApplied alone"},
		},
		sites: map[string]map[string]corpusCount{
			"api.server.handleTypeParamMethod":   {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleGoroutineChannel":  {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleChannelFunc":       {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleIsMethod":          {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleStoredVariable":    {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
			"api.server.handleInterfaceUnlisted": {"": {count: 1, reason: "the corpus frame: the handler answers each of its rows' errors as the row makes it; the rows test the judge's carry or the census's reading, and this answer is no rule of theirs"}},
		},
	},
	"sink": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		statusReaders: map[string]string{
			"net/http.Error":        "argument 2",
			"net/http.Redirect":     "argument 3",
			"net/http.NotFound":     "404",
			"net/http.ServeContent": "412 416",
			"net/http.ServeFile":    "412 416",
			"net/http.ServeFileFS":  "412 416",
		},
		noStatus: map[string]string{
			"net/http.MaxBytesReader": "it bounds the body's reads: a read past the bound returns *http.MaxBytesError to its caller, " +
				"and it writes no status",
			"net/http.NewResponseController": "it builds the controller over the ResponseWriter and writes nothing; each method is " +
				"judged at its own call, and a Hijack call is a status site of its own",
			"net/http.ResponseController.Flush": "it sends what the writer holds, with 200 where no status was written yet, " +
				"which is no refusal",
			"net/http.ResponseController.SetReadDeadline":  "it sets the connection's read deadline and writes nothing",
			"net/http.ResponseController.SetWriteDeadline": "it sets the connection's write deadline and writes nothing",
			"net/http.ResponseController.EnableFullDuplex": "it lets the handler read the body while it writes, and writes nothing",
		},
		sites: map[string]map[string]corpusCount{
			"api.server.handleUpload": {"": {count: 2, reason: "io.ReadAll's error over http.MaxBytesReader and ResponseController.Flush's error, the calls of the admitted rows, which test that neither writes a status"}},
		},
	},
	"mapping": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		oneRow: map[string]map[string]string{
			"api.readOneRowPinned": {"7e8dab0c9c5ac4b5": "the subselect (select 1 as x) answers one row, and limit 1 keeps it"},
			"api.readOneRowEdited": {"7e8dab0c9c5ac4b5": "the subselect (select 1 as x) answers one row, and limit 1 keeps it"},
			"api.readHandedRank":   {"7e8dab0c9c5ac4b5": "the subselect (select 1 as x) answers one row, and limit 1 keeps it"},
		},
		sites: map[string]map[string]corpusCount{
			"api.server.handleInline23505": {"PROJECT_EXISTS": {count: 1,
				reason: "a second insert of one key violates rows_key_key (23505), which no judge can read before the insert runs"}},
			"api.server.handleUnnamedConstraint": {"PROJECT_EXISTS": {count: 1,
				reason: "a second insert of one key violates rows_key_key (23505), which no judge can read before the insert runs"}},
			"api.server.handleNamedConstraint": {"PROJECT_EXISTS": {count: 1,
				reason: "a second insert of one key violates rows_key_key (23505), which no judge can read before the insert runs"}},
		},
		mappings: []corpusMapping{
			frameNoRows,
			{in: "api.server.writeOutOfModuleNamedError", err: "net/http.MaxBytesError", code: "REQUEST_TOO_LARGE",
				reason: "http.MaxBytesReader answers a body past the route's limit, which no stored row decides"},
			{in: "api.server.handleUnnamedConstraint", err: "github.com/jackc/pgx/v5/pgconn.PgError", constraint: "rows_key_key", code: "PROJECT_EXISTS",
				reason: "the insert's second row of one key, which the handler's site stop holds"},
			{in: "api.server.handleNamedConstraint", err: "github.com/jackc/pgx/v5/pgconn.PgError", constraint: "rows_key_key", code: "PROJECT_EXISTS",
				reason: "the insert's second row of one key, which the handler's site stop holds"},
		},
	},
	"layers": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
	},
	"site": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		sites: map[string]map[string]corpusCount{
			"api.server.createProject":     {"PROJECT_EXISTS": {count: 2, reason: "a corpus row of the site tree"}},
			"api.server.createProjectFrom": {"PROJECT_EXISTS": {count: 2, reason: "a corpus row of the site tree"}},
		},
	},
	"literal": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		literals: []corpusLiteral{
			{in: "api.server.retryWrite", code: "PARENT_CONTENDED", count: 2, reason: "a corpus row of the literal tree"},
			{in: "api.server.retryThird", code: "PARENT_CONTENDED", count: 2, reason: "a corpus row of the literal tree"},
			{in: "api.server.retryMoved", code: "PARENT_CONTENDED", count: 2, reason: "a corpus row of the literal tree"},
		},
	},
	"route": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		routes: map[string]map[string]corpusStop{
			"POST /api/v2/route/plain": {"plantstore.Store.Mark": {kind: corpusHolds, reason: "a corpus row of the route tree"}},
		},
		atCalls: map[corpusSite][]string{
			{function: "api.server.judgeUnnamed", form: "ruleAtCallOf", ordinal: 1}: {"api.checkProvedByCI"},
			{function: "api.server.judgeNamed", form: "ruleAtCallOf", ordinal: 1}:   {"api.checkProvedByCI", "api.refuseAfterProofNamed"},
		},
	},
	"atcall": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		atCalls: map[corpusSite][]string{
			{function: "api.server.judgeHeld", form: "ruleAtCallOf", ordinal: 1}:    {"plantstore.Store.Hold"},
			{function: "api.server.judgeStamped", form: "ruleAtCallOf", ordinal: 1}: {"plantstore.Store.Stamp"},
			{function: "api.server.judgeMarked", form: "ruleAtCallOf", ordinal: 1}:  {"plantstore.Store.Mark"},
			{function: "api.server.sealAtCall", form: "ruleAtCallOf", ordinal: 1}:   {"plantstore.Store.Seal"},
			{function: "api.server.judgeLocked", form: "ruleAtCallOf", ordinal: 1}:  {"plantstore.Store.Lock"},
		},
	},
	"holds": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		walk: map[string]corpusStop{
			"api.checkWords":             {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.suggestionKindFound":    {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.decodeBody":             {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.server.optionalActor":   {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.answerLimit":            {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.refuseCoded":            {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.answerConflict":         {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.suggestionKindRemoved":  {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.suggestionKindIndirect": {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.suggestionKindEqual":    {kind: corpusHolds, reason: "a corpus row of the holds tree"},
			"api.refuseThroughMap":       {kind: corpusHolds, reason: "a corpus row of the holds tree"},
		},
		routes: map[string]map[string]corpusStop{
			"POST /api/v2/holds/main":   {"api.stampRouted": {kind: corpusHolds, reason: "a corpus row of the holds tree"}},
			"POST /api/v2/holds/shared": {"api.commitShared": {kind: corpusHolds, reason: "a corpus row of the holds tree"}},
			"POST /api/v2/holds/other":  {"api.commitShared": {kind: corpusHolds, reason: "a corpus row of the holds tree"}},
		},
	},
	"drops": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		walk: map[string]corpusStop{
			"api.scanPage":                 {kind: corpusDrops, reason: "it refuses nothing a write answers: its caller logs a page it could not scan and goes on"},
			"api.countLogged":              {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleError":              {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleCode":               {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleConcrete":           {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleWriter":             {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleWithCallback":       {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleThroughCallback":    {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleThroughChannel":     {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleLoggedBeneath":      {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleWithChannel":        {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleStruct":             {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleSlice":              {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleMapKey":             {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settlePointer":            {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleFunc":               {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleChan":               {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.settleAny":                {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"plantstore.Store.Settle":      {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.readBlocks":               {kind: corpusDrops, dropsToday: "own", reason: "a corpus row of the drops tree"},
			"api.server.settleReturns":     {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleWrapped":     {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleJoined":      {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleAssigned":    {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleBuilt":       {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleClosure":     {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleGroup":       {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleDeferred":    {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleSwitched":    {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleAsserted":    {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleAsOwn":       {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleAsOther":     {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleIsOther":     {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleNamed":       {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleMethodValue": {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.server.settleThrough":     {kind: corpusDrops, dropsToday: "callers", reason: "a corpus row of the drops tree"},
			"api.treeStore.countChannel":   {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.countNode":                {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.countPanics":              {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.countGoChannel":           {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.countIntoHolder":          {kind: corpusDrops, reason: "a corpus row of the drops tree"},
			"api.server.countIntoWriter":   {kind: corpusDrops, reason: "a corpus row of the drops tree"},
		},
		routes: map[string]map[string]corpusStop{
			"POST /api/v2/drops/main": {"api.settleRouted": {kind: corpusDrops, reason: "a corpus row of the drops tree"}},
		},
	},
	"nostop": {
		statusAnswerers: frameStatusAnswerers,
		resultOnlyFuncs: frameResultOnlyFuncs,
		resultOnly:      frameResultOnly,
		mappings: []corpusMapping{
			frameNoRows,
		},
	},
}

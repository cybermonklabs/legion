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
// The census table of each tree is mapped to the census's Census by the adapter
// (capabilitycensus_corpus_adapter_test.go), so that a change of Census changes no row.

// corpusRow is one row: its kind and form, the check it reports by ("" for an admitted row, which
// stays silent), its tree where that is not its kind's, and each name its report must hold besides
// its subject (naming).
type corpusRow struct {
	kind, form, check, tree string
	naming                  []string
}

func (row corpusRow) treeName() string {
	if row.tree != "" {
		return row.tree
	}
	return row.kind
}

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
		census := table.census(string(pins))
		// A tree's migrations give its views and the functions it proves, as the store's give the
		// census's (viewCalls, readOnlyFunctions).
		if _, err := os.Stat(filepath.Join(dir, "migrations")); err == nil {
			read := readMigrations(t, filepath.Join(dir, "migrations"))
			census.Views, census.ReadFunctions = read.views, read.functions
			for _, fault := range read.faults {
				t.Errorf("the %s tree's migrations: %s", name, fault)
			}
		}
		for _, line := range linttest.Reported(t, dir, newAnalyzer(census), linttest.Unmatched, apiTree) {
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

// TestCorpus runs each row of corpusRows over its tree, as the subtest <kind>/<form>, and
// fails where a row's outcome differs from its own, where a row names no function of its tree or
// a function of a tree names no row, and where the census reports in a tree outside every row's
// span.
func TestCorpus(t *testing.T) {
	trees := map[string]*corpusTree{}
	named := map[string]bool{}
	for _, row := range corpusRows {
		key := row.kind + "/" + row.form
		if named[key] {
			t.Errorf("corpusRows holds %s twice", key)
		}
		named[key] = true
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
	for _, row := range corpusRows {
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
	want := "a report starting " + strconv.Quote(prefix)
	if len(row.naming) > 0 {
		want += " that names " + strings.Join(row.naming, " and ")
	}
	return slices.ContainsFunc(found, func(diagnostic corpusDiagnostic) bool {
		rest, ok := strings.CutPrefix(diagnostic.message, prefix)
		// The subject ends where the name does, so api.missingRow is not api.missingRowAlias.
		return ok && (rest == "" || !corpusNameByte(rest[0])) && !slices.ContainsFunc(row.naming, func(name string) bool { return !strings.Contains(rest, name) })
	}), want
}

// corpusNameByte is whether b can continue a name as the census writes it.
func corpusNameByte(b byte) bool {
	return b == '.' || b == '_' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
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
	{kind: "sink", form: "stored-field-answered", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "admitted-stored-field-unread", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "ow10-stored-package-var", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "slice-element-answered", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "out-param-returned", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "any-field-asserted", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "code-field-written", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "helper-returns-field", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "captured-var-answered", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "channel-receive-answered", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "recovered-answered", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "pointer-error-answered", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "stringer-asserted-answered", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "admitted-followed-to-its-rule", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "admitted-wrap-w-mapped-sentinel", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "admitted-wrap-v-of-reached-refusal", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "range-literal-one-unfollowed", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "decode-over-bounded-body", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "admitted-retry-of-a-closed-field-func", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "retry-of-a-field-func-with-an-open-write", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "retry-of-a-parameter-field-func-with-an-open-argument", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "admitted-retry-of-a-context-func-its-key-stores", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "spread-of-an-appended-slice", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "holds-returns-kept-failure", check: ckHeld, tree: "sinkstore"},
	{kind: "sink", form: "admitted-holds-returns-kept-failure-pinned", check: ckAdmitted, tree: "sinkstore"},
	// sinkwrap: a ResponseWriter wrapper whose status field is also stored from a row's value.
	{kind: "sink", form: "wrapper-status-from-row", check: ckRule, tree: "sinkwrap"},
	// sinkstore: the forms that carry no mapped error (an error none of the writer's mappings can
	// match is answered 500, no refusal), and the forms beside them that can carry one.
	{kind: "sink", form: "errgroup-wait-answered", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "unmarshal-any-field", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "unmarshal-field-unmarshaler", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "unmarshal-pointer-method-sentinel", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "unmarshal-promoted-method", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "admitted-unmarshal-time-field", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "errorf-format-not-constant", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "admitted-errorf-constant-no-wrap", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "admitted-errorf-verb-v-of-sentinel", check: ckAdmitted, tree: "sinkstore"},
	{kind: "sink", form: "errorf-indexed-wrap", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "wrap-bad-index-mapped-sentinel", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "is-method-matches-sentinel", check: ckRule, tree: "sinkstore"},
	{kind: "sink", form: "admitted-ctx-err", check: ckAdmitted, tree: "sinkstore"},
	// One tree each, since each is a condition of the whole module: a second writer that maps by an
	// error's message, a writer whose fallback refuses every error, a module type that implements
	// context.Context, a module assignment to a package variable of net/http, and a reassigned mapped
	// sentinel.
	{kind: "sink", form: "writer-maps-by-message", check: ckRule, tree: "sinkmsg"},
	{kind: "sink", form: "writer-fallback-refuses", check: ckRule, tree: "sinkfall"},
	{kind: "sink", form: "ctx-err-with-module-context", check: ckRule, tree: "sinkctx"},
	{kind: "sink", form: "default-transport-assigned", check: ckRule, tree: "sinkglobal"},
	{kind: "sink", form: "admitted-default-client-nil", check: ckAdmitted, tree: "sinkglobal"},
	{kind: "sink", form: "sentinel-reassigned", check: ckRule, tree: "sinkreassign"},
	// A served package that package api does not import implements context.Context.
	{kind: "sink", form: "ctx-err-served-module-context", check: ckRule, tree: "sinkserved"},
	// judgecarry, in a tree of its own since a tree has one judgeStep: judgeStep calls the route's
	// judge through its parameter and drops the judge's error that errors.Is matches.
	{kind: "judgecarry", form: "judgestep-drops-judge", check: ckRule, tree: "judgestep"},
	// judgecarry: a judge's carry of a predicate's refusal along its whole walk. Each route's judge
	// carries a helper per row in an admitted form; a helper that drops its predicate's error leaves
	// the predicate unreached, also where another call of the judge reaches it, and a defer, a
	// result's type, a carry helper's return or a translation whose later call the judge does not
	// make next as its entry says (Translation.Later) reports at the function that holds it, as
	// does an entry whose function's code, or one of whose Holds, no longer hashes to its pin. A
	// later call's answer the judge holds to a check further on is carried as program's heldError
	// reads it. Holds pins each function a write hands, between its two calls, a value that can
	// share memory with the later call's operands, by their types, and each function that answers
	// the later call at call time; and where the write sends between them a statement that writes
	// a table the later call reads, through a view too, or one the census cannot read, or makes a
	// call the walk of the writes would report, every stop entered, the judge answers the later call
	// at call time instead of holding it (laterAtCall).
	{kind: "judgecarry", form: "nc9-blank", check: ckRule},
	{kind: "judgecarry", form: "shared-mapper-dropped", check: ckRule},
	{kind: "judgecarry", form: "later-call-missing", check: ckCarry, naming: []string{"it makes no call after that call"}},
	{kind: "judgecarry", form: "later-call-missing-labels", check: ckCarry, naming: []string{"which takes that call's result, runs next"}},
	{kind: "judgecarry", form: "later-call-under-other-condition", check: ckCarry, naming: []string{"is not in a later statement of a block that holds that call"}},
	{kind: "judgecarry", form: "later-call-other-argument", check: ckCarry, naming: []string{"passes (other), not (state)"}},
	{kind: "judgecarry", form: "later-call-argument-assigned", check: ckCarry, naming: []string{"it writes state at"}},
	{kind: "judgecarry", form: "later-call-after-allowed-return", check: ckCarry, naming: []string{"it can return no error or jump past that call"}},
	{kind: "judgecarry", form: "later-call-after-continue", check: ckCarry, naming: []string{"it can return no error or jump past that call"}},
	{kind: "judgecarry", form: "later-call-result-dropped", check: ckCarry, naming: []string{"it is bound to _"}},
	{kind: "judgecarry", form: "later-call-one-call-between", check: ckCarry, naming: []string{"the next call it makes after that call is heldNote"}},
	{kind: "judgecarry", form: "later-call-argument-addressed", check: ckCarry, naming: []string{"it writes state at"}},
	{kind: "judgecarry", form: "later-call-operand-field-written", check: ckCarry, naming: []string{"it writes move at"}},
	{kind: "judgecarry", form: "later-held-reassigned", check: ckCarry, naming: []string{"it is used or assigned before the check that returns it"}},
	{kind: "judgecarry", form: "later-held-unreturned", check: ckCarry, naming: []string{"no check `if held != nil` that returns it follows it"}},
	{kind: "judgecarry", form: "later-held-check-in-branch", check: ckCarry, naming: []string{"its check sits in a branch"}},
	{kind: "judgecarry", form: "later-held-allowed-return", check: ckCarry, naming: []string{"it needs Translations to name its site"}},
	{kind: "judgecarry", form: "later-held-check-earlier", check: ckCarry, naming: []string{"pins the code of api.heldEarlyJudged as 54bde6d1d5d2bd0d in Holds"}},
	{kind: "judgecarry", form: "later-held-write-pin-moved", check: ckCarry, naming: []string{"pins the code of api.pinnedRefusal as 0123456789abcdef in Holds"}},
	{kind: "judgecarry", form: "later-held-write-deeper-pin-moved", check: ckCarry, naming: []string{"pins the code of api.pinnedDeeper as 0123456789abcdef in Holds"}},
	{kind: "judgecarry", form: "later-call-held-over-a-write", check: ckCarry, naming: []string{"api.tablesWrite at", "writes moves, which api.tablesRead at"}},
	{kind: "judgecarry", form: "later-call-held-over-an-unread-statement", check: ckCarry,
		naming: []string{"api.tablesSettled at", "sends a statement whose SQL the census cannot read"}},
	{kind: "judgecarry", form: "later-call-held-over-two-statements", check: ckCarry, naming: []string{"api.tablesSettled at",
		"sends a statement whose SQL the census cannot read", "; api.tablesTwoWrite at", "writes moves, which api.tablesRead at"}},
	{kind: "judgecarry", form: "later-call-held-over-a-docs-settlement", check: ckCarry,
		naming: []string{"docs.Service.SettleMove at", "writes moves, which api.tablesRead at"}},
	{kind: "judgecarry", form: "later-call-held-over-an-unread-call", check: ckCarry,
		naming: []string{"api.tablesPausedWrite at", "is where the walk of the writes reports that it calls time.Sleep"}},
	{kind: "judgecarry", form: "later-call-held-over-a-quoted-write", check: ckCarry,
		naming: []string{"api.tablesQuotedWrite at", "writes moves, which api.tablesRead at"}},
	{kind: "judgecarry", form: "later-call-held-reading-a-view", check: ckCarry,
		naming: []string{"api.tablesViewWrite at", "writes moves, and api.tablesViewRead at", "reads the view moves_view"}},
	{kind: "judgecarry", form: "copy-from-between-a-pair", check: ckCarry, naming: []string{"api.tablesCopyWrite at", "writes moves, which api.tablesRead at"}},
	{kind: "judgecarry", form: "select-into-between-a-pair", check: ckCarry, naming: []string{"api.tablesIntoWrite at", "writes moves, which api.tablesRead at"}},
	{kind: "judgecarry", form: "cte-named-as-a-table-read-outside-it", check: ckCarry,
		naming: []string{"api.tablesShadowWrite at", "writes moves, which api.tablesShadowRead at"}},
	{kind: "judgecarry", form: "admitted-later-call-held-over-a-read-of-nested-queries", check: ckAdmitted},
	{kind: "judgecarry", form: "later-call-held-over-an-unscannable-statement", check: ckCarry,
		naming: []string{"api.tablesUnscannedWrite at", "sends a statement which Postgres's scanner does not read"}},
	{kind: "judgecarry", form: "later-call-held-over-a-report-whose-fault-holds-a-colon", check: ckCarry,
		naming: []string{"api.tablesKeyedWrite at", `is where the walk of the writes reports that it calls tablesKeyed["settle: moves"]`,
			"nor Census.DepsFields a field main wires in, and api.tablesRead at"}},
	{kind: "judgecarry", form: "later-call-held-over-an-unlisted-interface-call", check: ckCarry,
		naming: []string{"api.tablesOracleWrite at", "whose implementations the program cannot list, so the walk cannot tell what it runs, and api.tablesRead at"}},
	{kind: "judgecarry", form: "later-held-at-call-code-moved", check: ckCarry,
		naming: []string{"pins the code of api.tablesNeverAtCall as 0123456789abcdef in Holds"}},
	{kind: "judgecarry", form: "admitted-later-call-held-handing-its-arguments", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-later-call", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-later-call-held", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-later-call-held-failure-at-once", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-later-call-held-pins", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-later-call-at-call", check: ckAdmitted},
	{kind: "judgecarry", form: "translation-code-moved", check: ckCarry},
	{kind: "judgecarry", form: "result-code-moved", check: ckCarry},
	{kind: "judgecarry", form: "carry-helper-code-moved", check: ckCarry},
	{kind: "judgecarry", form: "join-code-moved", check: ckCarry},
	{kind: "judgecarry", form: "context-code-moved", check: ckCarry},
	{kind: "judgecarry", form: "rewrite-code-moved", check: ckCarry},
	{kind: "judgecarry", form: "unbound", check: ckRule},
	{kind: "judgecarry", form: "unnamed-helper", check: ckRule},
	{kind: "judgecarry", form: "errorf-no-w", check: ckRule},
	{kind: "judgecarry", form: "helper-one-down-drops", check: ckRule},
	{kind: "judgecarry", form: "errors-is-return-nil", check: ckRule},
	{kind: "judgecarry", form: "and-cond", check: ckRule},
	{kind: "judgecarry", form: "closure-capture", check: ckRule},
	// judgecarry error flow: the route /api/v2/judgecarry/flows, whose judge carries a helper per
	// row; the helper hands its predicate's error on through the row's form, and a form that does
	// not carry leaves the predicate unreached.
	{kind: "judgecarry", form: "errors-join", check: ckRule},
	{kind: "judgecarry", form: "errors-as-return", check: ckRule},
	{kind: "judgecarry", form: "errors-is-return-other", check: ckRule},
	{kind: "judgecarry", form: "assign-then-return", check: ckRule},
	{kind: "judgecarry", form: "bare-return", check: ckRule},
	{kind: "judgecarry", form: "method-value", check: ckUnread},
	{kind: "judgecarry", form: "admitted-interface-call", check: ckAdmitted},
	{kind: "judgecarry", form: "channel-send", check: ckRule},
	{kind: "judgecarry", form: "receiver-field", check: ckRule},
	{kind: "judgecarry", form: "package-variable", check: ckRule},
	{kind: "judgecarry", form: "pointer-parameter", check: ckRule},
	{kind: "judgecarry", form: "returned-closure", check: ckRule},
	{kind: "judgecarry", form: "type-assertion", check: ckRule},
	{kind: "judgecarry", form: "type-switch", check: ckRule},
	{kind: "judgecarry", form: "panic", check: ckRule},
	{kind: "judgecarry", form: "go-captured-variable", check: ckRule},
	{kind: "judgecarry", form: "go-channel", check: ckRule},
	{kind: "judgecarry", form: "waitgroup-go", check: ckRule},
	{kind: "judgecarry", form: "concrete-error-through-pointer", check: ckRule},
	{kind: "judgecarry", form: "log-then-drop", check: ckRule},
	{kind: "judgecarry", form: "returned-code", check: ckRule},
	{kind: "judgecarry", form: "admitted-return", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-if-init", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-next-statement", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-or-cond", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-wrap-w", check: ckAdmitted},
	{kind: "judgecarry", form: "callback-dropped", check: ckRule},
	{kind: "judgecarry", form: "admitted-callback", check: ckAdmitted},
	{kind: "judgecarry", form: "callback-passed-beneath-dropped", check: ckRule},
	{kind: "judgecarry", form: "admitted-nested-drop", check: ckAdmitted},
	{kind: "judgecarry", form: "param-callback-judge-differs", check: ckRule},
	{kind: "judgecarry", form: "errgroup-wait-dropped", check: ckRule},
	{kind: "judgecarry", form: "conflict-result-dropped", check: ckRule},
	{kind: "judgecarry", form: "admitted-second-result", check: ckAdmitted},
	{kind: "judgecarry", form: "struct-field-refusal-dropped", check: ckCarry},
	{kind: "judgecarry", form: "slice-result-dropped", check: ckCarry},
	{kind: "judgecarry", form: "any-result-dropped", check: ckCarry},
	{kind: "judgecarry", form: "admitted-struct-result", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-carry-helper", check: ckAdmitted},
	{kind: "judgecarry", form: "carry-helper-nil-path", check: ckCarry},
	{kind: "judgecarry", form: "admitted-held-atcall", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-ranged-or-test-atcall", check: ckAdmitted},
	{kind: "judgecarry", form: "held-atcall-dropped", check: ckRule},
	{kind: "judgecarry", form: "defer-pointer-method-rewrites-result", check: ckCarry},
	{kind: "judgecarry", form: "defer-captured-closure-rewrites-result", check: ckCarry},
	{kind: "judgecarry", form: "defer-oncefunc-rewrites-result", check: ckCarry},
	{kind: "judgecarry", form: "defer-static-call-literal-arg", check: ckCarry},
	{kind: "judgecarry", form: "defer-mutates-returned-pointee", check: ckCarry},
	{kind: "judgecarry", form: "defer-mutates-aliased-returned-pointee", check: ckCarry},
	{kind: "judgecarry", form: "defer-mutates-pointee-through-alias", check: ckCarry},
	{kind: "judgecarry", form: "defer-clears-result", check: ckCarry},
	{kind: "judgecarry", form: "defer-helper-rewrites-result", check: ckCarry},
	{kind: "judgecarry", form: "defer-clears-result-other-package", check: ckCarry},
	// A function of another package than api on a judge's walk that answers the plain error of a
	// function of a third package as a refusal of its own at its check, or binds it to _, each
	// where Census.Translations names that site: the call is kept as a call of the function's own
	// package would be, so the entry is needed and holds.
	{kind: "judgecarry", form: "imported-plain-translation", check: ckAdmitted},
	{kind: "judgecarry", form: "imported-plain-drop", check: ckAdmitted},
	// A function of another package than api on a judge's walk that loses the coded refusal of a
	// function of a third package, which the route's handler answers: it binds the refusal to _, or
	// answers it as a refusal of another code at a check Census.Translations does not name. The
	// rule reports as its same-package forms do (helper-one-down-drops, errors-is-return-other),
	// naming the call that does not carry it.
	{kind: "judgecarry", form: "imported-refusal-dropped", check: ckRule,
		naming: []string{"carrystore.DropClaim calls carryunits.DroppedClaim: it is bound to _"}},
	{kind: "judgecarry", form: "imported-refusal-turned", check: ckRule,
		naming: []string{`carrystore.TurnClaim calls carryunits.TurnedClaim: it needs Translations to name its site "err != nil" #1`}},
	{kind: "judgecarry", form: "context-cause-dropped", check: ckCarry},
	{kind: "judgecarry", form: "context-value-error", check: ckCarry},
	{kind: "judgecarry", form: "admitted-context-value", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-defer-cancel", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-shared-drop", check: ckAdmitted},
	{kind: "judgecarry", form: "shared-drop-conditional", check: ckRule},
	{kind: "judgecarry", form: "shared-drop-write-applies-elsewhere", check: ckRule},
	{kind: "sink", form: "notice-field-answered", check: ckRule, tree: "judgecarry"},
	// writes: the walk from the capability route's handler (postCapabilityCheck) and from each
	// judge: a write off the check's read-only transaction, a statement that takes a lock or ends
	// that transaction, a statement or a call the walk cannot read, a write that is no SQL, and a
	// write beneath a Drops stop the pins do not hold; and the admitted shapes, which it passes.
	{kind: "writes", form: "nc7-judge-write", check: ckWrites},
	{kind: "writes", form: "defer-write", check: ckWrites},
	{kind: "writes", form: "pools-in-judge", check: ckWrites},
	{kind: "writes", form: "sql-param-helper", check: ckWrites},
	{kind: "writes", form: "docs-service", check: ckWrites},
	{kind: "writes", form: "graphstore-writer", check: ckWrites},
	{kind: "writes", form: "ledger-queue", check: ckWrites},
	{kind: "writes", form: "outbound-call", check: ckWrites},
	{kind: "writes", form: "beneath-drops-unpinned", check: ckHeld},
	{kind: "writes", form: "beneath-drops-quoted-unpinned", check: ckHeld, naming: []string{"api.server.storeStepTreeQuoted writes display_trees"}},
	{kind: "writes", form: "ow40-detached-context", check: ckWrites},
	{kind: "writes", form: "go-statement", check: ckWrites},
	{kind: "writes", form: "unread-sql", check: ckWrites},
	{kind: "writes", form: "queryer-interface", check: ckWrites},
	{kind: "writes", form: "unfollowed-beneath-stop", check: ckWrites},
	{kind: "writes", form: "followed-impl-outside-closure", check: ckWrites},
	{kind: "writes", form: "agent-publish", check: ckWrites},
	{kind: "writes", form: "events-publish", check: ckWrites},
	{kind: "writes", form: "files-put", check: ckWrites},
	{kind: "writes", form: "resolution-columns-from-judge", check: ckWrites},
	{kind: "writes", form: "commit-then-insert", check: ckWrites},
	{kind: "writes", form: "notify-statement", check: ckWrites},
	{kind: "writes", form: "lock-table", check: ckWrites},
	{kind: "writes", form: "advisory-lock", check: ckWrites},
	{kind: "writes", form: "nextval", check: ckWrites},
	{kind: "writes", form: "nextval-quoted-name", check: ckWrites},
	{kind: "writes", form: "nextval-comment-before-paren", check: ckWrites},
	{kind: "writes", form: "nextval-after-line-comment", check: ckWrites},
	{kind: "writes", form: "nextval-in-built-statement", check: ckWrites},
	{kind: "writes", form: "unscanned-statement", check: ckWrites},
	{kind: "writes", form: "writing-sql-function", check: ckWrites},
	{kind: "writes", form: "writing-sql-function-quoted", check: ckWrites},
	{kind: "writes", form: "set-config-session", check: ckWrites},
	{kind: "writes", form: "set-statement", check: ckWrites},
	{kind: "writes", form: "setseed-read", check: ckWrites},
	{kind: "writes", form: "logical-message-read", check: ckWrites},
	{kind: "writes", form: "reset-statement", check: ckWrites},
	{kind: "writes", form: "prepare-statement", check: ckWrites},
	{kind: "writes", form: "listen-statement", check: ckWrites},
	{kind: "writes", form: "temp-table-insert", check: ckWrites},
	{kind: "writes", form: "copy-to-statement", check: ckWrites},
	{kind: "writes", form: "copy-rows-on-check-transaction", check: ckWrites},
	{kind: "writes", form: "admitted-ddl-on-check-transaction", check: ckAdmitted},
	{kind: "writes", form: "unqualified-insert-on-check-transaction", check: ckWrites},
	{kind: "writes", form: "write-within-read-on-check-transaction", check: ckWrites},
	{kind: "writes", form: "writing-sql-function-on-check-transaction", check: ckWrites},
	{kind: "writes", form: "select-into-off-transaction", check: ckWrites},
	{kind: "writes", form: "create-table-as-off-transaction", check: ckWrites},
	{kind: "writes", form: "nextval-unicode-escaped-name", check: ckWrites},
	{kind: "writes", form: "admitted-read-semicolon-literal", check: ckAdmitted},
	{kind: "writes", form: "writing-sql-function-after-line-comment", check: ckWrites},
	{kind: "writes", form: "admitted-read-comment-before-paren", check: ckAdmitted},
	{kind: "writes", form: "unscanned-write-at-resolution-site", check: ckWrites},
	{kind: "writes", form: "quoted-write-at-a-resolution-site-of-no-table", check: ckWrites},
	{kind: "writes", form: "delete-at-a-resolution-site-of-no-table", check: ckWrites},
	{kind: "writes", form: "for-share-with-comment-off-transaction", check: ckWrites},
	{kind: "writes", form: "admitted-read-holding-commit-literal", check: ckAdmitted},
	{kind: "writes", form: "pg-current-xact-id-on-transaction", check: ckWrites},
	{kind: "writes", form: "unlisted-builtin-on-transaction", check: ckWrites},
	{kind: "writes", form: "migration-function-on-transaction", check: ckWrites},
	{kind: "writes", form: "listed-builtin-in-another-schema-on-transaction", check: ckWrites},
	{kind: "writes", form: "admitted-listed-builtins-on-transaction", check: ckAdmitted},
	{kind: "writes", form: "unlisted-builtin-off-transaction", check: ckWrites},
	{kind: "writes", form: "setseed-off-transaction", check: ckWrites},
	{kind: "writes", form: "built-statement-lock-piece", check: ckWrites},
	{kind: "writes", form: "built-read-piece-setseed", check: ckWrites},
	{kind: "writes", form: "built-read-split-for-update", check: ckWrites},
	{kind: "writes", form: "admitted-built-read-texts", check: ckAdmitted},
	{kind: "writes", form: "admitted-built-read-refuted-branch", check: ckAdmitted},
	{kind: "writes", form: "built-read-guarded-branch-taken", check: ckWrites},
	{kind: "writes", form: "built-read-texts-call-two-unlisted", check: ckWrites, naming: []string{"md5", "sha256"}},
	{kind: "writes", form: "built-read-texts-lock-and-call-two-unlisted", check: ckWrites, naming: []string{"md5", "sha256"}},
	{kind: "writes", form: "built-read-past-the-cap-calls-two-unlisted", check: ckWrites, naming: []string{"md5", "sha256"}},
	{kind: "writes", form: "built-read-past-the-cap-call-split-across-literals", check: ckWrites, naming: []string{"call setseed"}},
	{kind: "writes", form: "built-read-past-the-cap-call-name-across-three-literals", check: ckWrites, naming: []string{"md5"}},
	{kind: "writes", form: "built-read-past-the-cap-spaced-qualified-call", check: ckWrites, naming: []string{"call now,"}},
	{kind: "writes", form: "built-read-past-the-cap-quoted-call-punctuation", check: ckWrites, naming: []string{"call clock:time,"}},
	{kind: "writes", form: "built-read-past-the-cap-quoted-schema-punctuation", check: ckWrites, naming: []string{"call now,"}},
	{kind: "writes", form: "quoted-uppercase-now", check: ckWrites},
	{kind: "writes", form: "admitted-quoted-lowercase-now", check: ckAdmitted},
	{kind: "writes", form: "view-calls-setseed", check: ckWrites},
	{kind: "writes", form: "admitted-view-listed-calls", check: ckAdmitted},
	{kind: "writes", form: "admitted-migration-function-read", check: ckAdmitted},
	{kind: "writes", form: "migration-function-calls-setseed", check: ckWrites},
	{kind: "writes", form: "migration-function-writes", check: ckWrites},
	{kind: "writes", form: "admitted-cte-column-list-after-comma", check: ckAdmitted},
	{kind: "writes", form: "from-list-call-with-column-definitions", check: ckWrites},
	{kind: "writes", form: "beneath-step-body-read", check: ckWrites},
	{kind: "writes", form: "nc2-write-before-transaction", check: ckWrites},
	{kind: "writes", form: "nc15-resolution-table-other-column", check: ckWrites},
	{kind: "writes", form: "pgx-conn-execparams", check: ckWrites},
	// What pgx runs on what a judge hands it: a scan's module destination, through its Scan and its
	// UnmarshalJSON, a statement's module argument, through its Value, and the pool's tracer at every
	// statement; and a module context's Value, which context.WithCancel runs on the context it
	// derives from.
	{kind: "writes", form: "pgx-scan-module-scanner", check: ckWrites},
	{kind: "writes", form: "pgx-argument-module-valuer", check: ckWrites},
	{kind: "writes", form: "pgx-json-destination-module-unmarshaler", check: ckWrites},
	{kind: "writes", form: "pgx-tracer-module-writer", check: ckWrites},
	{kind: "writes", form: "module-context-value-writes", check: ckWrites},
	// A call of the standard library that runs a module method, each in a tree where no other call
	// runs a method of that name, so each row fails where its own entry of methodsRun drops the
	// method: in the writes tree, the HEAD request's client hands net/http's code a value that holds
	// an any, so its call runs every exported method of each type the tree converts, and a statement
	// with arguments runs String and MarshalJSON.
	{kind: "writes", form: "json-marshal-module-writer", check: ckWrites, tree: "writesformat"},
	{kind: "writes", form: "fmt-sprint-module-writer", check: ckWrites, tree: "writesformat"},
	{kind: "writes", form: "fprintf-module-writer", check: ckWrites, tree: "writesformat"},
	{kind: "writes", form: "tee-writer-under-readall", check: ckWrites, tree: "writestee"},
	// A call of a context's method enters the method of the module context a judge converts, as a
	// call of a reader's Read does (implementations), in a tree where no function of context runs it.
	{kind: "writes", form: "context-method-module-writes", check: ckWrites, tree: "writestee"},
	// A call outside the module the walk passes runs every exported method of a value of the module
	// it is handed, or what methodsRun narrows it to, in a tree where no other call runs a method of
	// that name: base64.NewEncoder, which no entry narrows, runs its writer's Write;
	// context.WithCancel runs its parent's AfterFunc, through context's unexported afterFuncer;
	// binary.Read the Uint16 of its ByteOrder; errors.Is the Is of its error; and, in a tree of its
	// own since a logger runs a writer's Write too, a slog.Logger its handler's Handle.
	{kind: "writes", form: "base64-encoder-module-writer", check: ckWrites, tree: "writeshanded"},
	{kind: "writes", form: "context-afterfunc-module-parent", check: ckWrites, tree: "writeshanded"},
	{kind: "writes", form: "binary-read-module-byteorder", check: ckWrites, tree: "writeshanded"},
	{kind: "writes", form: "errors-is-module-writer", check: ckWrites, tree: "writeshanded"},
	{kind: "writes", form: "slog-handler-module-writer", check: ckWrites, tree: "writeslog"},
	// A value of the module reaches such a call through any field, element, key or pointee of a
	// value of another module's type it is handed, also one converted to any alone, and a value of
	// the standard library built over one, made where the walk does not run, carries it to each
	// later call of its methods, each in a tree of its own: http.Request's Body, which
	// httputil.DumpRequest reads; the slice of writers a gob encoder writes into; the writer a
	// bufio.Writer flushes into; and a value of a map[string]any a gob encoder encodes.
	{kind: "writes", form: "request-body-module-reader", check: ckWrites, tree: "writesrequest"},
	{kind: "writes", form: "slice-of-module-writers", check: ckWrites, tree: "writesslice"},
	{kind: "writes", form: "bufio-writer-made-earlier", check: ckWrites, tree: "writeskept"},
	{kind: "writes", form: "map-of-any-module-value", check: ckWrites, tree: "writesboxed"},
	// A func a call outside the module is handed hands what its parameters and results can hold, in
	// a tree where no other call runs a method of a value of the module: the writer
	// zip.RegisterCompressor's compressor returns, which an archive writes into; the value of the
	// module a func sync.OnceValue is handed returns, which takes nothing; and the value of the
	// module a sequence iter.Pull is handed passes to the func Pull passes it, which returns nothing
	// of the module. A func of a rune that answers a bool hands nothing, though a type of the tree
	// converted on the walk has an exported method that writes. A sync.Pool's Get runs the func its
	// New holds, which no argument hands it: each func the module stores in a pool's New, so a
	// write there reports, and a New that writes nothing passes; and, in a tree of its own since Get
	// runs every such func, a Get where a store there is one the census cannot follow reports.
	{kind: "writes", form: "func-result-module-writer", check: ckWrites, tree: "writesfunc"},
	{kind: "writes", form: "func-result-module-value", check: ckWrites, tree: "writesfunc"},
	{kind: "writes", form: "func-parameter-module-value", check: ckWrites, tree: "writesfunc"},
	{kind: "writes", form: "admitted-func-of-no-module-value", check: ckAdmitted, tree: "writesfunc"},
	{kind: "writes", form: "pool-new-writes", check: ckWrites, tree: "writesfunc"},
	{kind: "writes", form: "admitted-pool-new-writes-nothing", check: ckAdmitted, tree: "writesfunc"},
	{kind: "writes", form: "pool-new-unread", check: ckWrites, tree: "writespool"},
	// A method expression's first argument is its receiver, so the second is what its first
	// parameter is handed: a module reader given bufio.Writer.ReadFrom's reader runs its Read, and a
	// module buffer given as the receiver of the ReadFrom it takes from bufio.Writer is no reader.
	{kind: "writes", form: "method-expression-module-reader", check: ckWrites, tree: "writesmethodexpr"},
	{kind: "writes", form: "admitted-method-expression-receiver", check: ckAdmitted, tree: "writesmethodexpr"},
	{kind: "writes", form: "value-method-unpinned-write", check: ckHeld},
	{kind: "writes", form: "value-method-called-directly", check: ckWrites},
	{kind: "writes", form: "admitted-value-method", check: ckAdmitted},
	{kind: "writes", form: "admitted-value-method-through-interface", check: ckAdmitted},
	{kind: "writes", form: "admitted-builtin-handed-a-func", check: ckAdmitted},
	{kind: "writes", form: "admitted-detached-store", check: ckAdmitted},
	{kind: "writes", form: "admitted-write-of-a-repair", check: ckAdmitted},
	{kind: "writes", form: "admitted-writer-never-converted", check: ckAdmitted},
	{kind: "writes", form: "admitted-resolution-token", check: ckAdmitted},
	{kind: "writes", form: "admitted-resolution-schema-qualified", check: ckAdmitted},
	{kind: "writes", form: "admitted", check: ckAdmitted},
	{kind: "writes", form: "admitted-resolution", check: ckAdmitted},
	{kind: "writes", form: "admitted-docs-read", check: ckAdmitted},
	{kind: "writes", form: "admitted-outbound-read", check: ckAdmitted},
	{kind: "writes", form: "admitted-call-read", check: ckAdmitted},
	// What a stop holds: beneath a Drops stop, only the writes its own path hands a helper, a Deps
	// field's method's write, a write of a table its code builds at run time as one it cannot read,
	// and a text Postgres's scanner does not read as one too; beneath a walk stop, the refusal of a
	// layer its function returns, and the refusal of a status a helper returns as its second result.
	// A Drops stop whose reason names its writes pins the code of each function beneath it that
	// writes what the census cannot read (UnreadWrites).
	{kind: "writes", form: "admitted-drops-param-at-call", check: ckAdmitted},
	{kind: "writes", form: "admitted-drops-deps-call", check: ckAdmitted},
	{kind: "writes", form: "admitted-drops-runtime-table", check: ckAdmitted},
	{kind: "writes", form: "unscannable-text-beneath-a-stop", check: ckHeld, naming: []string{"api.server.markStepsSeen writes unread"}},
	{kind: "writes", form: "admitted-unread-writer-pinned", check: ckAdmitted},
	{kind: "writes", form: "unread-writer-code-moved", check: ckStop,
		naming: []string{"pins the code of api.server.markStepsMoved as 0123456789abcdef in UnreadWrites"}},
	{kind: "writes", form: "admitted-unread-writer-of-no-text-pinned", check: ckAdmitted},
	{kind: "writes", form: "admitted-walk-stop-wrapper", check: ckAdmitted},
	{kind: "writes", form: "admitted-walk-stop-status-result", check: ckAdmitted},
	// unread: a rule on a handler's own path that the census cannot read, and a call on a write's
	// or a judge's walk that it cannot follow; each route of the tree plants one form.
	{kind: "unread", form: "ow30-func-from-map", check: ckAdmitted},
	{kind: "unread", form: "ow31-interface-method", check: ckRule},
	{kind: "unread", form: "ow32-three-helpers", check: ckRule},
	{kind: "unread", form: "method-value", check: ckAdmitted},
	{kind: "unread", form: "generic-instantiation", check: ckAdmitted},
	{kind: "unread", form: "type-param-method", check: ckUnread},
	{kind: "unread", form: "admitted-outside-callback-parameter-the-table-names", check: ckAdmitted},
	// Two literals an entry of Census.Callbacks runs, which swapped places after it pinned their code.
	{kind: "unread", form: "callback-literals-swapped", check: ckUnread},
	{kind: "unread", form: "wg-go", check: ckRule},
	{kind: "unread", form: "goroutine-channel", check: ckRule},
	{kind: "unread", form: "judge-walk-unfollowed", check: ckUnread},
	{kind: "unread", form: "write-walk-unfollowed", check: ckUnread},
	{kind: "unread", form: "admitted-param-callback", check: ckAdmitted},
	{kind: "unread", form: "param-callback-unnamed", check: ckAdmitted},
	{kind: "unread", form: "param-callback-variable", check: ckUnread},
	{kind: "unread", form: "is-method", check: ckUnread},
	{kind: "unread", form: "stored-default-and-map", check: ckUnread},
	{kind: "unread", form: "admitted-test-seam", check: ckAdmitted},
	{kind: "unread", form: "deps-func-field-unnamed", check: ckUnread},
	{kind: "unread", form: "admitted-deps-func-field-named", check: ckAdmitted},
	{kind: "unread", form: "interface-unlisted", check: ckUnread},
	// sink: each row writes a status to the ResponseWriter on a handler's path, which the route's
	// judge does not reach; a forwarding error writer whose mapping writes a status for an error no
	// table names; and the admitted shapes, which write no refusal.
	{kind: "sink", form: "ow20-writeheader-403", check: ckRule},
	{kind: "sink", form: "ow21-http-error", check: ckRule},
	{kind: "sink", form: "status-from-response", check: ckRule},
	{kind: "sink", form: "status-from-map", check: ckRule},
	{kind: "sink", form: "ow22-writejson-unread-status", check: ckRule},
	{kind: "sink", form: "ow23-status-from-field", check: ckRule},
	{kind: "sink", form: "servecontent", check: ckRule},
	{kind: "sink", form: "servefile", check: ckRule},
	{kind: "sink", form: "servefilefs", check: ckRule},
	{kind: "sink", form: "wrapper-changes-status", check: ckRule},
	{kind: "sink", form: "param-hop-one", check: ckRule},
	{kind: "sink", form: "param-hop-two", check: ckRule},
	{kind: "sink", form: "wrapper-forwards", check: ckRule},
	{kind: "sink", form: "redirect-4xx", check: ckRule},
	{kind: "sink", form: "redirect-303", check: ckRule},
	{kind: "sink", form: "notfound", check: ckRule},
	{kind: "sink", form: "handler", check: ckRule},
	{kind: "sink", form: "reverse-proxy", check: ckRule},
	{kind: "sink", form: "hijack", check: ckRule},
	{kind: "sink", form: "writer-outside-list", check: ckRule},
	{kind: "sink", form: "forwarding-writer-unnamed-mapping", check: ckMapping},
	{kind: "sink", form: "admitted", check: ckAdmitted},
	{kind: "sink", form: "admitted-maxbytes", check: ckAdmitted},
	{kind: "sink", form: "admitted-controller", check: ckAdmitted},
	// mapping: the error writers' mappings, each writer a forwarding writer of its own route; a
	// write's own unique-violation mappings; and a package-level alias of pgx.ErrNoRows.
	{kind: "mapping", form: "admitted", check: ckAdmitted},
	{kind: "mapping", form: "third-helper", check: ckMapping},
	{kind: "mapping", form: "interface-helper", check: ckMapping},
	{kind: "mapping", form: "branch-unreadable", check: ckMapping},
	{kind: "mapping", form: "out-of-module-unnamed", check: ckMapping},
	{kind: "mapping", form: "admitted-out-of-module-named", check: ckAdmitted},
	{kind: "mapping", form: "inline-23505", check: ckMapping},
	{kind: "mapping", form: "unnamed-constraint", check: ckMapping},
	{kind: "mapping", form: "admitted-named-constraint", check: ckAdmitted},
	{kind: "mapping", form: "sentinel-alias", check: ckRule},
	{kind: "mapping", form: "errnorows-body-row", check: ckRule},
	{kind: "mapping", form: "admitted-errnorows-judged-read", check: ckAdmitted},
	{kind: "mapping", form: "admitted-errnorows-tested-and-dropped", check: ckAdmitted},
	// The same caller, with a destination whose own Scan can refuse: the rest of the error carries it.
	{kind: "mapping", form: "scan-into-module-scanner", check: ckRule},
	// pgx.CollectRows answers its callback's error, and a batch's QueryRow reads as a read.
	{kind: "mapping", form: "collect-rows-module-callback", check: ckRule},
	{kind: "mapping", form: "admitted-collect-rows-inert-callback", check: ckAdmitted},
	{kind: "mapping", form: "errnorows-batch-row", check: ckRule},
	{kind: "mapping", form: "admitted-errnorows-batch-judged-read", check: ckAdmitted},
	{kind: "mapping", form: "admitted-errnorows-batch-tested-and-dropped", check: ckAdmitted},
	// A module Row type is reached only from the Scan of a row whose origin is that type: rowparam
	// hands one to a Row parameter, and rowdispatch declares one that no Scan's row comes from.
	{kind: "mapping", form: "row-parameter-module-row", check: ckRule, tree: "rowparam"},
	{kind: "mapping", form: "admitted-module-row-no-origin", check: ckAdmitted, tree: "rowdispatch"},
	{kind: "mapping", form: "admitted-row-parameter-database-row", check: ckAdmitted, tree: "rowdispatch"},
	{kind: "mapping", form: "admitted-collect-rows-pgx-rows", check: ckAdmitted, tree: "rowdispatch"},
	// BeginTxFunc answers its callback's error.
	{kind: "mapping", form: "begin-tx-func-callback", check: ckRule},
	{kind: "mapping", form: "admitted-begin-tx-func-database-error", check: ckAdmitted},
	// The statement shapes that always answer one row, parsed; any other read can answer none.
	{kind: "mapping", form: "admitted-statement-scalar-now", check: ckAdmitted},
	{kind: "mapping", form: "statement-set-returning-no-from", check: ckRule},
	{kind: "mapping", form: "admitted-statement-aggregate", check: ckAdmitted},
	{kind: "mapping", form: "statement-constant-where", check: ckRule},
	{kind: "mapping", form: "statement-not-constant", check: ckRule},
	{kind: "mapping", form: "admitted-errnorows-guarded-by-not-is", check: ckAdmitted},
	{kind: "mapping", form: "statement-set-returning-in-operator", check: ckRule},
	{kind: "mapping", form: "statement-aggregate-for-update", check: ckRule},
	{kind: "mapping", form: "errnorows-wrapped-past-equality-guard", check: ckRule},
	{kind: "mapping", form: "errnorows-reassigned-under-not-is", check: ckRule},
	{kind: "mapping", form: "statement-insert-on-conflict-do-nothing", check: ckRule},
	{kind: "mapping", form: "statement-set-returning-over-aggregate", check: ckRule},
	// A one-row stop pins its statement's parse tree: the same pin over limit 1 holds, over limit 0 fails.
	{kind: "mapping", form: "admitted-one-row-stop-pinned", check: ckAdmitted},
	{kind: "mapping", form: "one-row-stop-edited", check: ckStop},
	// A judge that reads a row and then the row keyed from it reaches both reads' 404s.
	{kind: "mapping", form: "admitted-judge-reads-row-keyed-from-its-read", check: ckAdmitted},
	{kind: "mapping", form: "judge-skips-row-keyed-from-its-read", check: ckRule},
	// A one-row stop is keyed at the function that runs the QueryRow, and holds the Scan of a helper
	// it hands the row to; the same handoff of a row that can be missing reports.
	{kind: "mapping", form: "admitted-one-row-row-handed-to-helper", check: ckAdmitted},
	{kind: "mapping", form: "one-row-row-handed-no-stop", check: ckRule},
	// builtsql: statements built at run time, held by a hash of the code that builds them.
	{kind: "builtsql", form: "admitted-built-stop-pinned", check: ckAdmitted},
	{kind: "builtsql", form: "built-stop-builder-edited", check: ckStop},
	{kind: "builtsql", form: "built-stop-const-edited", check: ckStop},
	{kind: "builtsql", form: "built-stop-filter-from-request", check: ckStop},
	{kind: "builtsql", form: "admitted-built-stop-filter-from-callers", check: ckAdmitted},
	{kind: "builtsql", form: "built-stop-limit-from-request", check: ckStop},
	// A builder's parameters bind to the followed call's arguments; only the stopped function's own
	// parameters go to its callers.
	{kind: "builtsql", form: "admitted-built-builder-stored-as-func-value", check: ckAdmitted},
	{kind: "builtsql", form: "built-stop-builder-argument-edited", check: ckStop},
	{kind: "builtsql", form: "admitted-built-builder-takes-stopped-parameter", check: ckAdmitted},
	{kind: "builtsql", form: "built-stop-builder-takes-request-parameter", check: ckStop},
	{kind: "mapping", form: "errnorows-tested-with-equality", check: ckRule},
	{kind: "mapping", form: "errnorows-tested-with-condition", check: ckRule},
	// layers: one ordered layer table (route_layers.go) that routeLayers wraps from and judgeStep
	// judges from, each row a table row or a wrapper changed from the admitted shape.
	{kind: "layers", form: "admitted", check: ckAdmitted},
	{kind: "layers", form: "wrapper-refusal", check: ckRule},
	{kind: "layers", form: "judge-misses-wrap", check: ckRule},
	{kind: "layers", form: "judges-swapped", check: ckLayers},
	{kind: "layers", form: "judges-swapped-pair", check: ckLayers},
	{kind: "layers", form: "applies-literal", check: ckLayers},
	{kind: "layers", form: "next-reassigned", check: ckLayers},
	{kind: "unread", form: "next-other-param", check: ckUnread, tree: "layers"},
	// site and literal: site stops of functions and of literals that count two refusals of their code.
	{kind: "site", form: "admitted", check: ckAdmitted},
	{kind: "site", form: "nc8-third-refusal", check: ckStop},
	{kind: "literal", form: "admitted", check: ckAdmitted},
	{kind: "literal", form: "third-refusal", check: ckStop},
	{kind: "literal", form: "moved-out", check: ckStop},
	// A literal's stop pins the literal's code: two literals of equal counts that swapped places, a
	// site stop and a same-read stop that pin none, and a walk stop, which has no pin of it.
	{kind: "literal", form: "swapped", check: ckStop},
	{kind: "literal", form: "unpinned", check: ckStop},
	{kind: "literal", form: "walk-stop", check: ckStop},
	{kind: "literal", form: "same-read-pinned", check: ckAdmitted},
	{kind: "literal", form: "same-read-unpinned", check: ckStop},
	// route: a route stop, and a rule after an at-call that the judge names or does not.
	{kind: "route", form: "admitted", check: ckAdmitted},
	{kind: "route", form: "admitted-atcall", check: ckAdmitted},
	{kind: "route", form: "atcall-unnamed", check: ckRule},
	// atcall: rules a judge names with ruleAtCallOf.
	{kind: "atcall", form: "admitted", check: ckAdmitted},
	{kind: "atcall", form: "new-refusal-beneath", check: ckHeld},
	{kind: "atcall", form: "result-dropped", check: ckRule},
	{kind: "atcall", form: "dropped-one-up", check: ckRule},
	{kind: "atcall", form: "same-code", check: ckRule},
	// holds: Holds stops, each beside a change its pins do not hold.
	{kind: "holds", form: "admitted", check: ckAdmitted},
	{kind: "holds", form: "admitted-found", check: ckAdmitted},
	{kind: "holds", form: "nc13-new-refusal", check: ckHeld},
	{kind: "holds", form: "nc14-beneath", check: ckHeld},
	{kind: "holds", form: "refusal-moved", check: ckHeld},
	{kind: "holds", form: "unread-code", check: ckHeld},
	{kind: "holds", form: "route-new-refusal", check: ckHeld},
	// What another route hands a committer two routes share is no part of this route's stop on it.
	{kind: "holds", form: "admitted-route-param-at-call", check: ckAdmitted},
	{kind: "holds", form: "status-written", check: ckHeld},
	{kind: "holds", form: "caller-filter-removed", check: ckHeld},
	{kind: "holds", form: "caller-filter-indirect", check: ckHeld},
	{kind: "holds", form: "caller-filter-equality", check: ckHeld},
	{kind: "holds", form: "beneath-unfollowed", check: ckUnread},
	// drops: Drops stops, by the signature that carries an error out, by a caller that carries it
	// on (the stop's own recursive call), and by a leave beneath a stop whose signature is clean.
	{kind: "drops", form: "admitted", check: ckAdmitted},
	{kind: "drops", form: "returns-error", check: ckDrops},
	{kind: "drops", form: "returns-code", check: ckDrops},
	{kind: "drops", form: "returns-concrete-error", check: ckDrops},
	{kind: "drops", form: "takes-writer", check: ckDrops},
	{kind: "drops", form: "func-param-error", check: ckDrops},
	{kind: "drops", form: "chan-param-error", check: ckDrops},
	{kind: "drops", form: "struct-field-result", check: ckDrops},
	{kind: "drops", form: "slice-element-result", check: ckDrops},
	{kind: "drops", form: "map-key-result", check: ckDrops},
	{kind: "drops", form: "pointer-result", check: ckDrops},
	{kind: "drops", form: "func-result", check: ckDrops},
	{kind: "drops", form: "chan-result", check: ckDrops},
	{kind: "drops", form: "any-result", check: ckDrops},
	{kind: "drops", form: "route-returns-error", check: ckDrops},
	{kind: "drops", form: "other-package", check: ckDrops},
	{kind: "drops", form: "nc19-own-return", check: ckDrops},
	{kind: "drops", form: "nc20-callers-return", check: ckDrops},
	{kind: "drops", form: "ow01-wrap-w", check: ckDrops},
	{kind: "drops", form: "ow02-errors-join", check: ckDrops},
	{kind: "drops", form: "ow03-assign-then-return", check: ckDrops},
	{kind: "drops", form: "ow04-struct-field", check: ckDrops},
	{kind: "drops", form: "ow05-closure", check: ckDrops},
	{kind: "drops", form: "ow08-errgroup", check: ckDrops},
	{kind: "drops", form: "ow06-defer-named-result", check: ckDrops},
	{kind: "drops", form: "ow09-type-switch", check: ckDrops},
	{kind: "drops", form: "type-assertion", check: ckDrops},
	{kind: "drops", form: "nc22-errors-as-own-type", check: ckDrops},
	{kind: "drops", form: "nc23-errors-as-other-type", check: ckDrops},
	{kind: "drops", form: "errors-is-returns-other", check: ckDrops},
	{kind: "drops", form: "named-result-bare-return", check: ckDrops},
	{kind: "drops", form: "method-value", check: ckDrops},
	{kind: "drops", form: "interface-call", check: ckDrops},
	{kind: "drops", form: "leave-channel-send", check: ckHeld},
	{kind: "drops", form: "admitted-interface-holding-no-error", check: ckAdmitted},
	{kind: "drops", form: "ow07-channel-roundtrip", check: ckDrops},
	{kind: "drops", form: "nc21-tuple-result", check: ckDrops},
	{kind: "drops", form: "func-param-callback", check: ckDrops},
	{kind: "drops", form: "admitted-log-then-drop-beneath", check: ckAdmitted},
	{kind: "drops", form: "leave-panic", check: ckHeld},
	{kind: "drops", form: "leave-go-channel", check: ckHeld},
	{kind: "drops", form: "error-writer-from-struct", check: ckRule},
	{kind: "drops", form: "leave-writer-in-struct-4xx", check: ckHeld},
	// nostop: a rule with no stop, which its judge does not reach, and the decoder's route layers.
	{kind: "nostop", form: "nc3a-inline", check: ckRule},
	{kind: "nostop", form: "ow00-inline-errorf", check: ckRule},
	{kind: "nostop", form: "nc3b-named", check: ckRule},
	{kind: "nostop", form: "nc10-readv2body", check: ckRule},
	{kind: "nostop", form: "nc11-readv2query", check: ckRule},
	{kind: "nostop", form: "nc12-readv2upload", check: ckRule},
	{kind: "nostop", form: "admitted", check: ckAdmitted},
	{kind: "nostop", form: "errnorows-return", check: ckRule},
	{kind: "nostop", form: "errnorows-wrapped", check: ckRule},
	{kind: "nostop", form: "errnorows-alias", check: ckRule},
	{kind: "nostop", form: "errnorows-in-struct", check: ckRule},
}

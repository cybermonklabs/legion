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

type corpusRow struct {
	kind, form, check, tree, subject string
	naming                           []string
}

func (row corpusRow) treeName() string {
	if row.tree != "" {
		return row.tree
	}
	return row.kind
}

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

const corpusRequestKey = "store.beforeRequestWriteCommitKey"

type corpusPlace struct {
	subject string
	corpusSpan
	more []corpusSpan
}

type corpusSpan struct {
	file        string
	first, last int
}

func (place corpusPlace) holds(file string, line int) bool {
	for _, span := range append([]corpusSpan{place.corpusSpan}, place.more...) {
		if file == span.file && line >= span.first && line <= span.last {
			return true
		}
	}
	return false
}

type corpusDiagnostic struct {
	file    string
	line    int
	message string
}

var corpusMarker = regexp.MustCompile(`^corpus(\+?): (\S+)$`)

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

func (tree *corpusTree) in(place corpusPlace) []corpusDiagnostic {
	var found []corpusDiagnostic
	for _, diagnostic := range tree.diagnostics {
		if place.holds(diagnostic.file, diagnostic.line) {
			found = append(found, diagnostic)
		}
	}
	return found
}

func TestCorpus(t *testing.T) {
	trees := map[string]bool{}
	named := map[string]bool{}
	for _, row := range corpusRows {
		key := row.kind + "/" + row.form
		if named[key] {
			t.Errorf("corpusRows holds %s twice", key)
		}
		named[key] = true
		trees[row.treeName()] = true
	}
	dirs, err := os.ReadDir(filepath.Join(analysistest.TestData(), "corpus"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		if dir.IsDir() && !trees[dir.Name()] {
			t.Errorf("the corpus tree %s has no row in corpusRows, so nothing would read it", dir.Name())
		}
	}
	for name := range corpusTables {
		if !trees[name] {
			t.Errorf("corpusTables holds a table for %s, which no row names as its tree", name)
		}
	}
	runCorpus(t, func(kind string) bool { return kind != "writes" && kind != "sink" })
}

func TestCorpusWrites(t *testing.T) {
	runCorpus(t, func(kind string) bool { return kind == "writes" })
}

func TestCorpusSink(t *testing.T) {
	runCorpus(t, func(kind string) bool { return kind == "sink" })
}

func runCorpus(t *testing.T, ofKind func(string) bool) {
	trees := map[string]*corpusTree{}
	for _, row := range corpusRows {
		if ofKind(row.kind) && trees[row.treeName()] == nil {
			trees[row.treeName()] = &corpusTree{}
		}
	}
	for _, row := range corpusRows {
		if !ofKind(row.kind) {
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

func corpusOutcome(row corpusRow, place corpusPlace, found []corpusDiagnostic) (bool, string) {
	if row.check == ckAdmitted {
		return len(found) == 0, "no report"
	}
	subject := place.subject
	if row.subject != "" {
		subject = row.subject
	}
	prefix := "capabilitycensus: " + row.check + ": " + subject
	want := "a report starting " + strconv.Quote(prefix)
	if len(row.naming) > 0 {
		want += " that names " + strings.Join(row.naming, " and ")
	}
	return slices.ContainsFunc(found, func(diagnostic corpusDiagnostic) bool {
		rest, ok := strings.CutPrefix(diagnostic.message, prefix)
		return ok && (rest == "" || !corpusNameByte(rest[0])) && !slices.ContainsFunc(row.naming, func(name string) bool { return !strings.Contains(rest, name) })
	}), want
}

func corpusNameByte(b byte) bool {
	return b == '.' || b == '_' || 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}

var corpusRows = []corpusRow{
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
	{kind: "sink", form: "wrapper-status-from-row", check: ckRule, tree: "sinkwrap"},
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
	{kind: "sink", form: "writer-maps-by-message", check: ckRule, tree: "sinkmsg"},
	{kind: "sink", form: "writer-fallback-refuses", check: ckRule, tree: "sinkfall"},
	{kind: "sink", form: "ctx-err-with-module-context", check: ckRule, tree: "sinkctx"},
	{kind: "sink", form: "default-transport-assigned", check: ckRule, tree: "sinkglobal"},
	{kind: "sink", form: "admitted-default-client-nil", check: ckAdmitted, tree: "sinkglobal"},
	{kind: "sink", form: "sentinel-reassigned", check: ckRule, tree: "sinkreassign"},
	{kind: "sink", form: "ctx-err-served-module-context", check: ckRule, tree: "sinkserved"},
	{kind: "judgecarry", form: "judgestep-drops-judge", check: ckRule, tree: "judgestep"},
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
	{kind: "judgecarry", form: "admitted-later-call-handed", check: ckAdmitted},
	{kind: "judgecarry", form: "later-handed-builder-returns-an-input-pointer", check: ckCarry,
		naming: []string{"holds the call of api.handCheck by its hand-off", "made by api.handBasisOf, which returns labels"}},
	{kind: "judgecarry", form: "later-handed-the-later-operand", check: ckCarry,
		naming: []string{"holds the call of api.handMoveCheck by its hand-off", "hands it move, which is neither ctx"}},
	{kind: "judgecarry", form: "later-handed-a-receiver-the-later-call-holds", check: ckCarry,
		naming: []string{"holds the call of api.pinnedMove.handOwnCheck by its hand-off", "hands it the receiver move, which the later call is handed too"}},
	{kind: "judgecarry", form: "later-handed-a-written-builder-value", check: ckCarry,
		naming: []string{"holds the call of api.handCheck by its hand-off", "hands it basis, which it uses at", "between its build and the hand-off"}},
	{kind: "judgecarry", form: "later-handed-builder-takes-a-call-result", check: ckCarry,
		naming: []string{"made by api.pairedBasis, which assigns basis one of the results of pairBasis(labels)"}},
	{kind: "judgecarry", form: "later-handed-builder-ranges-over-its-input", check: ckCarry,
		naming: []string{"made by api.rangedBasis, which takes each from what it ranges over"}},
	{kind: "judgecarry", form: "later-handed-builder-hands-its-value-as-a-receiver", check: ckCarry,
		naming: []string{"made by api.keptBasis, which hands basis to a call as its receiver"}},
	{kind: "judgecarry", form: "admitted-later-handed-builder-takes-a-plain-call-result", check: ckAdmitted},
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
	{kind: "judgecarry", form: "imported-plain-translation", check: ckAdmitted},
	{kind: "judgecarry", form: "imported-plain-drop", check: ckAdmitted},
	{kind: "judgecarry", form: "imported-refusal-dropped", check: ckRule,
		naming: []string{"carrystore.DropClaim calls carryunits.DroppedClaim: it is bound to _"}},
	{kind: "judgecarry", form: "imported-refusal-turned", check: ckRule,
		naming: []string{`carrystore.TurnClaim calls carryunits.TurnedClaim: it needs Translations to name its site "err != nil" #1`}},
	{kind: "judgecarry", form: "context-cause-dropped", check: ckCarry},
	{kind: "judgecarry", form: "context-value-error", check: ckCarry},
	{kind: "judgecarry", form: "admitted-context-value", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-defer-cancel", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-shared-drop", check: ckAdmitted},
	{kind: "judgecarry", form: "admitted-shared-drop-logged-value-answering-zero", check: ckAdmitted},
	{kind: "judgecarry", form: "shared-drop-logged-value-answering-a-label", check: ckCarry, naming: []string{"the Drops stop of api.heldWatchersLabel"}},
	{kind: "judgecarry", form: "shared-drop-logged-through-a-string", check: ckCarry, naming: []string{"the Drops stop of api.describedWatchersLabel"}},
	{kind: "judgecarry", form: "shared-drop-logged-through-an-unnamed-value", check: ckCarry, naming: []string{"the Drops stop of api.valuedWatchersLabel"}},
	{kind: "judgecarry", form: "shared-drop-conditional", check: ckRule},
	{kind: "judgecarry", form: "shared-drop-write-applies-elsewhere", check: ckRule},
	{kind: "sink", form: "notice-field-answered", check: ckRule, tree: "judgecarry"},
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
	{kind: "writes", form: "nextval-after-line-comment-holding-a-built-mark", check: ckWrites},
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
	{kind: "writes", form: "built-read-texts-call-two-unlisted", check: ckWrites, naming: []string{"sha224", "sha512"}},
	{kind: "writes", form: "built-read-texts-lock-and-call-two-unlisted", check: ckWrites, naming: []string{"sha224", "sha512"}},
	{kind: "writes", form: "built-read-past-the-cap-calls-two-unlisted", check: ckWrites, naming: []string{"sha224", "sha512"}},
	{kind: "writes", form: "built-read-past-the-cap-call-split-across-literals", check: ckWrites, naming: []string{"call setseed"}},
	{kind: "writes", form: "built-read-past-the-cap-call-name-across-three-literals", check: ckWrites, naming: []string{"sha224"}},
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
	{kind: "writes", form: "pgx-scan-module-scanner", check: ckWrites},
	{kind: "writes", form: "pgx-argument-module-valuer", check: ckWrites},
	{kind: "writes", form: "pgx-json-destination-module-unmarshaler", check: ckWrites},
	{kind: "writes", form: "pgx-tracer-module-writer", check: ckWrites},
	{kind: "writes", form: "module-context-value-writes", check: ckWrites},
	{kind: "writes", form: "json-marshal-module-writer", check: ckWrites, tree: "writesformat"},
	{kind: "writes", form: "fmt-sprint-module-writer", check: ckWrites, tree: "writesformat"},
	{kind: "writes", form: "fprintf-module-writer", check: ckWrites, tree: "writesformat"},
	{kind: "writes", form: "tee-writer-under-readall", check: ckWrites, tree: "writestee"},
	{kind: "writes", form: "context-method-module-writes", check: ckWrites, tree: "writestee"},
	{kind: "writes", form: "base64-encoder-module-writer", check: ckWrites, tree: "writeshanded"},
	{kind: "writes", form: "context-afterfunc-module-parent", check: ckWrites, tree: "writeshanded"},
	{kind: "writes", form: "binary-read-module-byteorder", check: ckWrites, tree: "writeshanded"},
	{kind: "writes", form: "errors-is-module-writer", check: ckWrites, tree: "writeshanded"},
	{kind: "writes", form: "slog-handler-module-writer", check: ckWrites, tree: "writeslog"},
	{kind: "writes", form: "request-body-module-reader", check: ckWrites, tree: "writesrequest"},
	{kind: "writes", form: "slice-of-module-writers", check: ckWrites, tree: "writesslice"},
	{kind: "writes", form: "bufio-writer-made-earlier", check: ckWrites, tree: "writeskept"},
	{kind: "writes", form: "map-of-any-module-value", check: ckWrites, tree: "writesboxed"},
	{kind: "writes", form: "func-result-module-writer", check: ckWrites, tree: "writesfunc"},
	{kind: "writes", form: "func-result-module-value", check: ckWrites, tree: "writesfunc"},
	{kind: "writes", form: "func-parameter-module-value", check: ckWrites, tree: "writesfunc"},
	{kind: "writes", form: "admitted-func-of-no-module-value", check: ckAdmitted, tree: "writesfunc"},
	{kind: "writes", form: "pool-new-writes", check: ckWrites, tree: "writesfunc"},
	{kind: "writes", form: "admitted-pool-new-writes-nothing", check: ckAdmitted, tree: "writesfunc"},
	{kind: "writes", form: "admitted-later-call-hands-a-reached-literal-a-func-value", check: ckAdmitted, tree: "writesfunc"},
	{kind: "writes", form: "pool-new-unread", check: ckWrites, tree: "writespool"},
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
	{kind: "writes", form: "admitted-param-sent-pinned", check: ckAdmitted, tree: "writesparam"},
	{kind: "writes", form: "param-sent-planted-session-setting", check: ckWrites, tree: "writesparam", naming: []string{"and that code now hashes to"}},
	{kind: "writes", form: "param-sent-pin-changed", check: ckWrites, tree: "writesparam",
		naming: []string{"pins the code that builds and sends it as 0123456789abcdef"}},
	{kind: "writes", form: "param-sent-unpinned", check: ckWrites, tree: "writesparam",
		naming: []string{"which sends a statement whose SQL the program summary keeps no text of"}},
	{kind: "writes", form: "admitted-built-read-case-end-piece", check: ckAdmitted, tree: "writesparam"},
	{kind: "writes", form: "built-read-case-end-piece-beside-a-leaf", check: ckWrites, tree: "writesparam",
		naming: []string{"which reads as a write, a lock or a transaction's begin or end"}},
	{kind: "unread", form: "ow30-func-from-map", check: ckAdmitted},
	{kind: "unread", form: "ow31-interface-method", check: ckRule},
	{kind: "unread", form: "ow32-three-helpers", check: ckRule},
	{kind: "unread", form: "method-value", check: ckAdmitted},
	{kind: "unread", form: "generic-instantiation", check: ckAdmitted},
	{kind: "unread", form: "type-param-method", check: ckUnread},
	{kind: "unread", form: "admitted-outside-callback-parameter-the-table-names", check: ckAdmitted},
	{kind: "unread", form: "callback-literals-swapped", check: ckUnread},
	{kind: "unread", form: "wg-go", check: ckRule},
	{kind: "unread", form: "goroutine-channel", check: ckRule},
	{kind: "unread", form: "judge-walk-unfollowed", check: ckUnread},
	{kind: "unread", form: "write-walk-unfollowed", check: ckUnread},
	{kind: "unread", form: "admitted-param-callback", check: ckAdmitted},
	{kind: "unread", form: "param-callback-unnamed", check: ckAdmitted},
	{kind: "unread", form: "param-callback-variable", check: ckUnread},
	{kind: "unread", form: "admitted-param-callback-local-literal", check: ckAdmitted},
	{kind: "unread", form: "admitted-param-callback-local-returned-closure", check: ckAdmitted},
	{kind: "unread", form: "param-callback-local-returned-named", check: ckUnread, naming: []string{"passes the local variable check"}},
	{kind: "unread", form: "is-method", check: ckUnread},
	{kind: "unread", form: "stored-default-and-map", check: ckUnread},
	{kind: "unread", form: "admitted-test-seam", check: ckAdmitted},
	{kind: "unread", form: "deps-func-field-unnamed", check: ckUnread},
	{kind: "unread", form: "admitted-deps-func-field-named", check: ckAdmitted},
	{kind: "unread", form: "interface-unlisted", check: ckUnread},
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
	{kind: "mapping", form: "errnorows-querier-row", check: ckRule, naming: []string{"404 NOT_FOUND"}},
	{kind: "mapping", form: "admitted-errnorows-querier-judged-read", check: ckAdmitted},
	{kind: "mapping", form: "row-querier-row-unread", check: ckRule, naming: []string{"a code it cannot read"}},
	{kind: "mapping", form: "shaped-querier-row-unread", check: ckRule, naming: []string{"a code it cannot read"}},
	{kind: "mapping", form: "admitted-errnorows-tested-and-dropped", check: ckAdmitted},
	{kind: "mapping", form: "scan-into-module-scanner", check: ckRule},
	{kind: "mapping", form: "collect-rows-module-callback", check: ckRule},
	{kind: "mapping", form: "admitted-collect-rows-inert-callback", check: ckAdmitted},
	{kind: "mapping", form: "errnorows-batch-row", check: ckRule},
	{kind: "mapping", form: "admitted-errnorows-batch-judged-read", check: ckAdmitted},
	{kind: "mapping", form: "admitted-errnorows-batch-tested-and-dropped", check: ckAdmitted},
	{kind: "mapping", form: "row-parameter-module-row", check: ckRule, tree: "rowparam"},
	{kind: "mapping", form: "admitted-module-row-no-origin", check: ckAdmitted, tree: "rowdispatch"},
	{kind: "mapping", form: "admitted-row-parameter-database-row", check: ckAdmitted, tree: "rowdispatch"},
	{kind: "mapping", form: "admitted-collect-rows-pgx-rows", check: ckAdmitted, tree: "rowdispatch"},
	{kind: "mapping", form: "begin-tx-func-callback", check: ckRule},
	{kind: "mapping", form: "admitted-begin-tx-func-database-error", check: ckAdmitted},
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
	{kind: "mapping", form: "admitted-one-row-stop-pinned", check: ckAdmitted},
	{kind: "mapping", form: "one-row-stop-edited", check: ckStop},
	{kind: "mapping", form: "admitted-judge-reads-row-keyed-from-its-read", check: ckAdmitted},
	{kind: "mapping", form: "judge-skips-row-keyed-from-its-read", check: ckRule},
	{kind: "mapping", form: "admitted-one-row-row-handed-to-helper", check: ckAdmitted},
	{kind: "mapping", form: "one-row-row-handed-no-stop", check: ckRule},
	{kind: "builtsql", form: "admitted-built-stop-pinned", check: ckAdmitted},
	{kind: "builtsql", form: "built-stop-builder-edited", check: ckStop},
	{kind: "builtsql", form: "built-stop-const-edited", check: ckStop},
	{kind: "builtsql", form: "built-stop-filter-from-request", check: ckStop},
	{kind: "builtsql", form: "admitted-built-stop-filter-from-callers", check: ckAdmitted},
	{kind: "builtsql", form: "built-stop-limit-from-request", check: ckStop},
	{kind: "builtsql", form: "admitted-built-builder-stored-as-func-value", check: ckAdmitted},
	{kind: "builtsql", form: "built-stop-builder-argument-edited", check: ckStop},
	{kind: "builtsql", form: "admitted-built-builder-takes-stopped-parameter", check: ckAdmitted},
	{kind: "builtsql", form: "built-stop-builder-takes-request-parameter", check: ckStop},
	{kind: "mapping", form: "errnorows-tested-with-equality", check: ckRule},
	{kind: "mapping", form: "errnorows-tested-with-condition", check: ckRule},
	{kind: "layers", form: "admitted", check: ckAdmitted},
	{kind: "layers", form: "wrapper-refusal", check: ckRule},
	{kind: "layers", form: "judge-misses-wrap", check: ckRule},
	{kind: "layers", form: "judges-swapped", check: ckLayers},
	{kind: "layers", form: "judges-swapped-pair", check: ckLayers},
	{kind: "layers", form: "applies-literal", check: ckLayers},
	{kind: "layers", form: "next-reassigned", check: ckLayers},
	{kind: "unread", form: "next-other-param", check: ckUnread, tree: "layers"},
	{kind: "site", form: "admitted", check: ckAdmitted},
	{kind: "site", form: "nc8-third-refusal", check: ckStop},
	{kind: "literal", form: "admitted", check: ckAdmitted},
	{kind: "literal", form: "third-refusal", check: ckStop},
	{kind: "literal", form: "moved-out", check: ckStop},
	{kind: "literal", form: "swapped", check: ckStop},
	{kind: "literal", form: "unpinned", check: ckStop},
	{kind: "literal", form: "walk-stop", check: ckStop},
	{kind: "literal", form: "same-read-pinned", check: ckAdmitted},
	{kind: "literal", form: "same-read-unpinned", check: ckStop},
	{kind: "route", form: "admitted", check: ckAdmitted},
	{kind: "route", form: "admitted-atcall", check: ckAdmitted},
	{kind: "route", form: "atcall-unnamed", check: ckRule},
	{kind: "atcall", form: "admitted", check: ckAdmitted},
	{kind: "atcall", form: "new-refusal-beneath", check: ckHeld},
	{kind: "atcall", form: "result-dropped", check: ckRule},
	{kind: "atcall", form: "dropped-one-up", check: ckRule},
	{kind: "atcall", form: "same-code", check: ckRule},
	{kind: "atcall", form: "rule-with-no-reason", check: ckAtCall, naming: []string{"plantstore.Store.Note", "Census.AtCallReasons"}},
	{kind: "atcall", form: "second-judge-misses-a-rule", check: ckRule,
		naming: []string{"POST /api/v2/atcall/branched", "is not reached from its judge api.server.judgeBranchedPlain"}},
	{kind: "atcall", form: "admitted-each-judge-names-the-rule", check: ckAdmitted},
	{kind: "atcall", form: "unpaired-judge-held-to-every-rule", check: ckRule,
		naming: []string{"POST /api/v2/atcall/archived", "is not reached from its judge api.server.judgeArchivedPlain", "cannot pair"}},
	{kind: "atcall", form: "admitted-binding-stops-leave-out-the-other-transition", check: ckAdmitted},
	{kind: "atcall", form: "binding-stop-hands-the-wrong-transition", check: ckStop,
		naming: []string{"the transition the binding's branch hands its executor stores the function literal"}},
	{kind: "atcall", form: "binding-stop-left-out-by-every-binding", check: ckStop,
		naming: []string{"which no other binding of the route reaches"}},
	{kind: "atcall", form: "binding-stop-transition-read-from-a-field", check: ckStop,
		naming: []string{"api.server.savedTransitClose hands an executor held.t", "a savedTransit it does not build"}},
	{kind: "atcall", form: "binding-stop-callee-writes-a-func-field", check: ckStop,
		naming: []string{"api.retarget writes the func field Apply of t"}},
	{kind: "atcall", form: "binding-stop-executor-calls-another-value", check: ckStop,
		naming: []string{"api.server.runFallbackTransit reads the func field Apply of other"}},
	{kind: "atcall", form: "binding-stop-executor-reads-through-an-embedding", check: ckStop,
		naming: []string{"api.server.runEmbeddedTransit reads the func field Apply of held"}},
	{kind: "atcall", form: "admitted-a-nil-test-pairs-the-judges", check: ckAdmitted},
	{kind: "atcall", form: "a-declared-judge-calls-two-judges-unpaired", check: "route",
		naming: []string{"POST /api/v2/atcall/two-unpaired: the declared judge calls more than one judge",
			"api.server.judgeTwoUnpairedFirst, api.server.judgeTwoUnpairedSecond"}},
	{kind: "atcall", form: "a-write-tests-a-changed-body", check: "route",
		naming: []string{"POST /api/v2/atcall/changed-body: the declared judge calls more than one judge", "the census cannot pair its judges"}},
	{kind: "atcall", form: "a-judge-answer-bound-through-variables", check: "route",
		naming: []string{"POST /api/v2/atcall/bound-answer: the declared judge calls more than one judge",
			"api.server.judgeBoundAnswerClose, api.server.judgeBoundAnswerPlain"}},
	{kind: "atcall", form: "a-third-judge-outside-the-paired-branches", check: "route",
		naming: []string{"POST /api/v2/atcall/third-judge: the declared judge calls more than one judge",
			"it calls api.server.judgeThirdJudgeFirst outside the branches the census pairs with the write"}},
	{kind: "nostop", form: "rendering-method-makes-a-refusal", check: ckRule, naming: []string{"a method that renders or unwraps a value makes 404 NOT_FOUND"}},
	{kind: "holds", form: "admitted", check: ckAdmitted},
	{kind: "holds", form: "admitted-found", check: ckAdmitted},
	{kind: "holds", form: "nc13-new-refusal", check: ckHeld},
	{kind: "holds", form: "nc14-beneath", check: ckHeld},
	{kind: "holds", form: "refusal-moved", check: ckHeld},
	{kind: "holds", form: "unread-code", check: ckHeld},
	{kind: "holds", form: "route-new-refusal", check: ckHeld},
	{kind: "holds", form: "admitted-route-param-at-call", check: ckAdmitted},
	{kind: "holds", form: "status-written", check: ckHeld},
	{kind: "holds", form: "caller-filter-removed", check: ckHeld},
	{kind: "holds", form: "caller-filter-indirect", check: ckHeld},
	{kind: "holds", form: "caller-filter-equality", check: ckHeld},
	{kind: "holds", form: "beneath-unfollowed", check: ckUnread},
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
	{kind: "writerreads", form: "admitted-reader-beneath-a-writer", check: ckAdmitted, tree: "nostop"},
	{kind: "writerreads", form: "reader-beneath-a-writer-unnamed", check: ckStop, tree: "nostop", naming: []string{"calls api.server.unnamedParticipants, which reads rows"}},
	{kind: "writerreads", form: "reader-beneath-a-helper", check: ckStop, tree: "nostop", naming: []string{"calls api.server.helpedParticipants, which reads rows"}},
	{kind: "writerreads", form: "writer-reads-itself", check: ckStop, tree: "nostop", naming: []string{"reads rows itself"}},
	{kind: "writerreads", form: "writer-literal-reads", check: ckStop, tree: "nostop", naming: []string{"reads rows itself"}},
	{kind: "writerreads", form: "reader-pin-changed", check: ckStop, tree: "nostop", naming: []string{"Census.WriterReads", "now hashes to"}},
	{kind: "writerreads", form: "entry-unmet", check: ckStop, tree: "nostop", naming: []string{"no error writer runs it as a function that reads rows"}},
	{kind: "writerreads", form: "admitted-answer-layer-read-beneath-a-response-helper", check: ckAdmitted, tree: "nostop"},
	{kind: "writerreads", form: "writer-renders-a-reading-error", check: ckStop, tree: "nostop", naming: []string{"reads rows"}},
	{kind: "writerreads", form: "admitted-entry-reading-in-its-literal", check: ckAdmitted, tree: "nostop"},
	{kind: "writerreads", form: "entry-reading-only-beneath-an-entry", check: ckStop, tree: "nostop", naming: []string{"no error writer runs it as a function that reads rows"}},
	{kind: "writerreads", form: "admitted-entry-storing-a-reading-literal", check: ckAdmitted, tree: "nostop"},
	{kind: "writerreads", form: "admitted-reader-beneath-a-pinned-callee", check: ckAdmitted, tree: "nostop"},
	{kind: "writerreads", form: "reader-callee-changed", check: ckStop, tree: "nostop", naming: []string{"pins the code of api.server.changedNames in Beneath as b3ec487d4c0c8e5f", "now hashes to"}},
	{kind: "writerreads", form: "reader-callee-unpinned", check: ckStop, tree: "nostop", naming: []string{"pins no code of api.server.unpinnedNames in Beneath", "now hashes to"}},
	{kind: "writerreads", form: "callee-pin-not-beneath", check: ckStop, tree: "nostop", naming: []string{"pins the code of api.server.keptNames in Beneath", "take the pin out"}},
	{kind: "writerreads", form: "admitted-reader-through-the-module-pool", check: ckAdmitted, tree: "nostop"},
	{kind: "writerreads", form: "entry-beneath-an-error-a-writer-renders", check: ckRule, tree: "nostop", subject: "api.namingLost.Error",
		naming: []string{"a method that renders or unwraps a value reaches api.namedLostPeople, which reads rows"}},
	{kind: "writerreads", form: "writer-renders-a-reading-error-through-the-error-interface", check: ckStop, tree: "nostop"},
	{kind: "writerreads", form: "writer-renders-a-reading-error-through-its-type", check: ckStop, tree: "nostop", naming: []string{"calls api.textLost.Error, which reads rows"}},
	{kind: "writerreads", form: "writer-prints-a-reading-error", check: ckStop, tree: "nostop"},
	{kind: "writerreads", form: "writer-prints-the-text-of-a-reading-error", check: ckStop, tree: "nostop", naming: []string{"calls api.printedLost.Error, which reads rows"}},
	{kind: "writerreads", form: "writer-prints-a-reading-error-converted-to-any", check: ckRule, tree: "nostop", subject: "api.printedLost.Error",
		naming: []string{"a method that renders or unwraps a value reads rows through participantsPool.Query"}},
	{kind: "writerreads", form: "writer-prints-a-reading-error-unconverted", check: ckStop, tree: "nostop"},
	{kind: "writerreads", form: "writer-hands-a-helper-a-function-out-of-an-any", check: ckUnread, tree: "nostop", subject: "api.applyText",
		naming: []string{"which api.server.writeOpaqueTextEdit passes a value the census cannot follow"}},
	{kind: "writerreads", form: "writer-hands-a-helper-a-reading-function", check: ckStop, tree: "nostop", naming: []string{"calls api.lostPeopleText, which reads rows"}},
	{kind: "writerreads", form: "entry-hands-a-helper-a-function-out-of-an-any", check: ckUnread, tree: "nostop", naming: []string{"applyEntryText", "the census cannot follow"}},
	{kind: "writerreads", form: "entry-hands-a-helper-a-reading-function", check: ckStop, tree: "nostop",
		naming: []string{"pins no code of api.lostPeopleText in Beneath", "now hashes to"}},
	{kind: "shared", form: "go-hands-a-tuple", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement"}},
	{kind: "shared", form: "go-hands-a-context-and-its-cancel", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement", "receives derived"}},
	{kind: "shared", form: "runner-fed-a-tuple", check: ckStop, subject: corpusRequestKey, naming: []string{"handed to singleflight.Group.Do"}},
	{kind: "shared", form: "runner-fed-its-key-and-function", check: ckStop, subject: corpusRequestKey, naming: []string{"handed to singleflight.Group.Do", "is commit"}},
	{kind: "shared", form: "go-literal-calls-a-method-of-a-context-embedding-value", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by a go statement", "captures j"}},
	{kind: "shared", form: "go-starts-a-method-of-a-context-embedding-value", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by a go statement", "receives its receiver j"}},
	{kind: "shared", form: "go-starts-an-interface-method-value", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement"}},
	{kind: "shared", form: "go-starts-a-concrete-method-value", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by a go statement", "receives its receiver j"}},
	{kind: "shared", form: "once-method-expression", check: ckStop, subject: corpusRequestKey, naming: []string{"handed to sync.Once.Do"}},
	{kind: "shared", form: "once-method-call", check: ckStop, subject: corpusRequestKey, naming: []string{"handed to sync.Once.Do on shareOnce", "captures ctx"}},
	{kind: "shared", form: "go-starts-a-method-expression", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement"}},
	{kind: "shared", form: "go-starts-a-method-value-with-its-argument", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by a go statement", "receives its receiver j"}},
	{kind: "shared", form: "go-literal-calls-a-method-expression", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement"}},
	{kind: "shared", form: "go-literal-calls-a-method-of-a-context-holding-value", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by a go statement", "captures j"}},
	{kind: "shared", form: "go-inside-a-called-string-method", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement", "captures l"}},
	{kind: "shared", form: "go-inside-a-called-method", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement", "captures l"}},
	{kind: "shared", form: "installed-through-a-helper-that-calls-its-parameter", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by a go statement", "captures ctx"}},
	{kind: "shared", form: "installed-by-a-direct-call", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement", "captures ctx"}},
	{kind: "shared", form: "installed-and-started-by-wait-group-go", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by sync.WaitGroup.Go", "captures ctx"}},
	{kind: "shared", form: "go-captures-a-parameter-stripped-after-it", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by a go statement", "captures ctx"}},
	{kind: "shared", form: "go-captures-a-parameter-stripped-in-a-branch", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by a go statement", "captures ctx"}},
	{kind: "shared", form: "admitted-go-captures-a-context-defined-stripped", check: ckAdmitted},
	{kind: "shared", form: "installed-by-a-direct-setter-call", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement", "captures ctx"}},
	{kind: "shared", form: "go-in-a-module-package-outside-dispatch", check: ckStop, subject: corpusRequestKey,
		naming: []string{"started by a go statement", "captures ctx"}},
	{kind: "shared", form: "go-in-a-dispatch-package", check: ckStop, subject: corpusRequestKey, naming: []string{"started by a go statement", "captures ctx"}},
	{kind: "shared", form: "error-method-starts-a-goroutine", check: ckRule, naming: []string{"a method that renders or unwraps a value starts a goroutine"}},
	{kind: "shared", form: "error-method-calls-a-singleflight-group", check: ckRule,
		naming: []string{"a method that renders or unwraps a value calls a shared runner, shareFlights.Do"}},
	{kind: "shared", form: "error-method-calls-a-helper-that-starts-a-goroutine", check: ckRule,
		naming: []string{"a method that renders or unwraps a value reaches api.auditLater, which starts a goroutine (internal/dispatch/api/rows_rendering_work.go:"}},
	{kind: "shared", form: "error-method-calls-a-helper-that-starts-a-wait-group-goroutine", check: ckRule,
		naming: []string{"a method that renders or unwraps a value reaches api.waitLater, which starts a goroutine through waitAudits.Go"}},
	{kind: "shared", form: "error-method-calls-a-method-of-another-package-that-starts-a-goroutine", check: ckRule,
		naming: []string{"a method that renders or unwraps a value reaches store.Auditor.Later, which starts a goroutine (internal/dispatch/store/audit.go:"}},
	{kind: "shared", form: "error-method-runs-a-context-after-func", check: ckRule,
		naming: []string{"a method that renders or unwraps a value starts a goroutine through context.AfterFunc"}},
	{kind: "shared", form: "error-method-reads-a-row", check: ckRule, naming: []string{"a method that renders or unwraps a value reads rows through sharedPool.QueryRow"}},
	{kind: "shared", form: "error-method-calls-a-helper-that-reads-a-row", check: ckRule,
		naming: []string{"a method that renders or unwraps a value reaches api.issueTitle, which reads rows"}},
	{kind: "readfirst", form: "literal-called-in-the-check-arguments", check: ckRule, naming: []string{"comes before its read check"}},
	{kind: "readfirst", form: "literal-called-before-the-check", check: ckRule, naming: []string{"a call through a value", "comes before its read check"}},
	{kind: "readfirst", form: "rendering-through-fmt-before-the-check", check: ckRule, naming: []string{"comes before its read check"}},
	{kind: "readfirst", form: "rendering-method-called-before-the-check", check: ckRule, naming: []string{"a call of api.noteLabel.String", "comes before its read check"}},
	{kind: "nostop", form: "not-found-after-a-read-through-a-rendering-method", check: ckRule, naming: []string{"404 NOT_FOUND", "is not reached from its judge"}},
	{kind: "nostop", form: "not-found-after-a-read-through-a-named-method", check: ckRule, naming: []string{"404 NOT_FOUND", "is not reached from its judge"}},
}

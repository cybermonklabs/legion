package pmdoc

// The pmdoc differential's judgment, run in the head's binary alone (gen/differential.sh, which
// copies differential_test.go into the base revision and this file nowhere): it may name what this
// revision holds, where the reading beside it may not.
//
// Among what TestDifferentialCompare counts: a document the head reads as the engine but its
// writer refuses, because of the rendering it would store, is reported ("refused by the writer")
// and gates where the base stores it ("newly refused by the writer"); any other document the base
// stores and the head does not is reported ("newly refused"). A document the engine itself threw
// on is reported ("engine cannot read"), the throw being the engine's own; one whose reading Go's
// schema refuses gates ("engine reading Go's schema refuses"), since no other gate can judge a
// document Go cannot hold.
//
// With no base (PMDOC_DIFF_NO_BASE=1, which gen/differential.sh sets under the no-base fact
// CI_COMPARISON_KIND=none) there is no base revision: the comparison reads the head's
// dump alone, runs the gates that read the head alone (the head's panics, the engine readings Go's
// schema refuses and the two cross-reader gates) and the head's own report, and prints each gate
// that compares the head with the base as a NO-BASE line that judges nothing.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testcheckout"
)

// diffSide is what one revision does with one document.
type diffSide struct {
	dump diffDump
	// stores: the write is taken and the tree renders, with nothing panicking.
	stores bool
	// correct: it stores the document as the engine reads it, in markdown both readers read back
	// as that tree.
	correct bool
	// renders: the engine's tree renders into markdown both readers read back as that tree.
	renders bool
	// engineOnly: it stores a tree Go reads back as written and the engine reads otherwise.
	engineOnly bool
	// Why correct fails: the tree differs from the engine's reading, or the engine reads the
	// rendering back otherwise (Go's read-back is in dump).
	ReadsAsEngine, EngineReadsBack bool
}

// diffRenderings is the engine's reading of one revision's two renderings of a document.
type diffRenderings struct {
	ID           string       `json:"id"`
	Render       *diffReading `json:"render"`
	EngineRender *diffReading `json:"engine_render"`
}

func judge(dump diffDump, source *Node, reading diffRenderings) diffSide {
	side := diffSide{dump: dump}
	var tree *Node
	if dump.Tree != nil {
		tree, _ = FromJSON(dump.Tree)
	}
	side.stores = dump.Write == "" && tree != nil && dump.Render != nil && len(dump.Panics) == 0
	engineBack := diffTree(reading.Render)
	side.EngineReadsBack = tree != nil && engineBack != nil && StripAnchorMarks(tree).Equal(engineBack)
	side.ReadsAsEngine = tree != nil && source != nil && tree.Equal(source)
	side.correct = side.stores && side.ReadsAsEngine && dump.ReadsBack && side.EngineReadsBack
	side.engineOnly = side.stores && dump.ReadsBack && !side.EngineReadsBack
	engineRenderBack := diffTree(reading.EngineRender)
	side.renders = source != nil && dump.EngineRender != nil && dump.EngineReadsBack && engineRenderBack != nil && source.Equal(engineRenderBack) && len(dump.Panics) == 0
	return side
}

// differs reports whether two renderings differ, one missing counting as a difference.
func differs(base, head *string) bool {
	return base == nil || head == nil || *base != *head
}

// refusesItsRendering reports whether this revision refuses the write of markdown for the
// rendering it would store: one that reads back as another document (ErrMisreadRendering) or that
// no reader of this package reads at all (ErrRenderingRefused). The comparison runs in the head's
// binary, so it asks the error rather than reading the dump's sentence, which each revision
// writes in its own words. Parts of a write run outside recoverPanic, and the dump step ran this
// same call under diffStep, which records a panic rather than dying of it; so this one recovers
// too and answers the panic, which the comparison counts as a gate of its own instead of losing
// the whole summary to it.
func refusesItsRendering(markdown string) (refuses bool, panicked string) {
	defer func() {
		if value := recover(); value != nil {
			refuses, panicked = false, fmt.Sprint(value)
		}
	}()
	SetBlockIDGenerator(counterBlockIDs())
	// The generator is the whole process's: put the default back, or every later parse in this
	// binary mints counter ids (a heavy-bodies row read its encoded size off them).
	defer SetBlockIDGenerator(nil)
	_, err := gateWrite(markdown)
	return errors.Is(err, ErrMisreadRendering) || errors.Is(err, ErrRenderingRefused), ""
}

// gateWrite is the write refusesItsRendering asks about, a variable so that a test can plant a
// panic in it; nothing but a test replaces it.
var gateWrite = func(markdown string) (*Node, error) { return ParseForWrite(markdown, nil) }

func TestTheGateAnswersAPanicInItsReParse(t *testing.T) {
	previous := gateWrite
	gateWrite = func(string) (*Node, error) { panic("planted: a write that panics outside recoverPanic") }
	defer func() { gateWrite = previous }()
	refuses, panicked := refusesItsRendering("- a\n")
	if refuses {
		t.Error("a write that panicked was taken for a refusal of its rendering")
	}
	if !strings.Contains(panicked, "planted") {
		t.Errorf("the panic is answered as %q, which does not name it", panicked)
	}
}

func TestDifferentialCompare(t *testing.T) {
	noBaseValue, noBaseSet := os.LookupEnv("PMDOC_DIFF_NO_BASE")
	noBase := noBaseValue == "1"
	switch {
	case noBaseSet && !noBase:
		t.Fatalf("PMDOC_DIFF_NO_BASE is %q: a comparison with no base sets it to 1", noBaseValue)
	case noBase && (os.Getenv("PMDOC_DIFF_BASE") != "" || os.Getenv("PMDOC_DIFF_BASE_ENGINE") != ""):
		t.Fatal("PMDOC_DIFF_NO_BASE=1 beside PMDOC_DIFF_BASE or PMDOC_DIFF_BASE_ENGINE: a comparison has its base or none")
	case !noBase && os.Getenv("PMDOC_DIFF_BASE") == "":
		t.Skip("PMDOC_DIFF_BASE and PMDOC_DIFF_NO_BASE unset; gen/differential.sh runs this")
	}
	engine := openDiffLines(t, "PMDOC_DIFF_ENGINE")
	readOnly := openDiffLines(t, "PMDOC_DIFF_ENGINE_READONLY")
	corpus := openDiffLines(t, "PMDOC_DIFF_CORPUS")
	// The base's dumps and readings at index 0, the head's at 1; with no base, index 0 is nil.
	var dumps, readings [2]*diffLines
	if !noBase {
		dumps[0], readings[0] = openDiffLines(t, "PMDOC_DIFF_BASE"), openDiffLines(t, "PMDOC_DIFF_BASE_ENGINE")
	}
	dumps[1], readings[1] = openDiffLines(t, "PMDOC_DIFF_HEAD"), openDiffLines(t, "PMDOC_DIFF_HEAD_ENGINE")
	report, err := os.Create(os.Getenv("PMDOC_DIFF_REPORT"))
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	writer := bufio.NewWriter(report)
	defer writer.Flush()

	counts := map[string]int{}
	flaggedIDs := map[string][]string{}
	flag := func(class string, sides [2]diffSide) {
		id := sides[1].dump.ID
		counts[class]++
		flaggedIDs[class] = append(flaggedIDs[class], id)
		record := map[string]any{
			"class": class, "id": id, "head": sides[1].dump,
			"head_reads_as_engine": sides[1].ReadsAsEngine, "head_engine_reads_back": sides[1].EngineReadsBack,
		}
		if !noBase {
			record["base"] = sides[0].dump
			record["base_reads_as_engine"], record["base_engine_reads_back"] = sides[0].ReadsAsEngine, sides[0].EngineReadsBack
		}
		line, _ := json.Marshal(record)
		writer.Write(append(line, '\n'))
	}
	documents := 0
	for {
		var read struct {
			ID string       `json:"id"`
			MD *diffReading `json:"md"`
		}
		if !engine.next(t, &read) {
			break
		}
		documents++
		var written struct {
			ID string `json:"id"`
			MD string `json:"md"`
		}
		if !corpus.next(t, &written) || written.ID != read.ID {
			t.Fatalf("the corpus does not follow the engine's readings at %q", read.ID)
		}
		source, refused := diffRead(read.MD)
		// A reading the engine threw on is the engine's own refusal, and only reported.
		if source == nil && !refused {
			counts["engine cannot read"]++
		}
		var shownRead struct {
			ID string       `json:"id"`
			MD *diffReading `json:"md_readonly"`
		}
		if !readOnly.next(t, &shownRead) || shownRead.ID != read.ID {
			t.Fatalf("the read-only engine's readings do not follow the corpus at %q", read.ID)
		}
		shown := diffTree(shownRead.MD)
		var sides [2]diffSide
		for index := range sides {
			if dumps[index] == nil {
				continue
			}
			var dump diffDump
			var reading diffRenderings
			if !dumps[index].next(t, &dump) || !readings[index].next(t, &reading) || dump.ID != read.ID || reading.ID != read.ID {
				t.Fatalf("the runs do not follow the corpus at %q", read.ID)
			}
			sides[index] = judge(dump, source, reading)
		}
		// A reading Go's schema refuses cannot be judged by the gates that need the engine's
		// tree, so the refusal gates on its own.
		if refused {
			flag("engine reading Go's schema refuses", sides)
		}
		head := sides[1]
		// The cross-reader gates, on the head alone (gen/differential.sh's usage says why): the
		// display read must read a document as the browser's read-only engine reads it, and its
		// version mode as the editing engine does, block ids ignored. A document an engine
		// cannot read is left to that engine's own count, and a revision with no display read
		// dumps neither tree and answers neither gate.
		if head.dump.Display != nil && shown != nil {
			if tree, err := FromJSON(head.dump.Display); err != nil || !tree.Equal(shown) {
				flag("display differs from the read-only engine", sides)
			}
		}
		if head.dump.DisplayVersion != nil && source != nil {
			if tree, err := FromJSON(head.dump.DisplayVersion); err != nil || !tree.Equal(source) {
				flag("version differs from the editing engine", sides)
			}
		}
		for index, name := range []string{"base", "head"} {
			if dumps[index] == nil {
				continue
			}
			side := sides[index]
			if side.correct {
				counts[name+" stores correctly"]++
			}
			if side.renders {
				counts[name+" renders the engine's tree correctly"]++
			}
			if side.engineOnly {
				counts[name+" engine-only read-back"]++
			}
			if len(side.dump.Panics) > 0 {
				counts[name+" panics"]++
			}
		}
		if len(head.dump.Panics) > 0 {
			flag("head panic", sides)
		}
		// The writer refuses a document the head reads as the engine for the rendering it would
		// store - one that reads back as another document, or that no reader reads at all - which
		// is read from the error this binary raises for it (refusesItsRendering) rather than from
		// the sentence the dump recorded; one the base stores is newly refused by the writer, and
		// gates. A write that panics in that re-read answers no refusal and gates on its own, as
		// the dump's own panic does.
		writerRefuses := false
		if head.dump.Parse == "" && head.dump.Write != "" && head.ReadsAsEngine {
			refuses, panicked := refusesItsRendering(written.MD)
			writerRefuses = refuses
			if panicked != "" {
				flag("head panic in the gate's re-read", sides)
			}
		}
		if writerRefuses {
			flag("refused by the writer", sides)
		}
		// Everything below compares the head with the base, which a run with no base has not.
		if noBase {
			continue
		}
		base := sides[0]
		switch {
		case base.correct && !head.correct:
			flag("regression", sides)
		case !base.stores && head.stores && !head.correct:
			flag("misread", sides)
		case !base.correct && head.correct:
			flag("fixed", sides)
		}
		// A fixed point base kept of a document it read otherwise than the editor is a misread kept
		// stable; it is counted apart, and only one of a document base read as the editor gates.
		switch lost := base.dump.FixedPoint && !head.dump.FixedPoint; {
		case lost && base.ReadsAsEngine:
			flag("lost fixed point", sides)
		case lost:
			flag("lost fixed point of a misread", sides)
		}
		if base.correct && differs(base.dump.Render, head.dump.Render) {
			flag("churn", sides)
		}
		if base.renders && !head.renders {
			flag("engine-tree regression", sides)
		}
		if base.renders && differs(base.dump.EngineRender, head.dump.EngineRender) {
			flag("engine-tree churn", sides)
		}
		if !base.renders && head.renders {
			flag("engine-tree fixed", sides)
		}
		if !base.engineOnly && head.engineOnly {
			flag("new engine-only read-back", sides)
		}
		switch {
		case writerRefuses && base.stores:
			flag("newly refused by the writer", sides)
		case base.stores && !head.stores:
			flag("newly refused", sides)
		}
	}

	var summary strings.Builder
	fmt.Fprintf(&summary, "documents: %d (the engine cannot read %d)\n", documents, counts["engine cannot read"])
	if noBase {
		summary.WriteString("no base (PMDOC_DIFF_NO_BASE=1, the run's CI_COMPARISON_KIND=none): the head alone is judged, and each NO-BASE line compares nothing\n")
	}
	renderingReported := os.Getenv("PMDOC_DIFF_RENDERING_REPORTED") == "1"
	reportCount := func(label, key string) {
		fmt.Fprintf(&summary, "REPORTED %-82s %d\n", label, counts[key])
	}
	noBaseLine := func(label string) {
		fmt.Fprintf(&summary, "NO-BASE %s\n", label)
	}
	// base marks a gate that compares the head with the base.
	gates := []struct {
		label, key      string
		rendering, base bool
	}{
		{"regressions (base stores correctly, head does not)", "regression", false, true},
		{"misreads (base refuses, head stores what reads back otherwise)", "misread", false, true},
		{"churn (base stores correctly, head's bytes differ)", "churn", true, true},
		{"engine-tree regressions (base renders the engine's tree correctly, head does not)", "engine-tree regression", false, true},
		{"engine-tree churn (base renders the engine's tree correctly, head's bytes differ)", "engine-tree churn", true, true},
		{"head panics (recovered or not)", "head panic", false, false},
		{"head panics in the gate's re-read of a refused write", "head panic in the gate's re-read", false, false},
		{"lost fixed points (base reads the markdown as the engine and writes it back as read, head does not)", "lost fixed point", true, true},
		{"newly refused by the writer (base stores, head refuses the rendering it would store)", "newly refused by the writer", false, true},
		{"engine readings Go's schema refuses (FromJSON cannot hold what the engine read)", "engine reading Go's schema refuses", false, false},
		{"display readings unlike the read-only engine's (the head alone, block ids ignored)", "display differs from the read-only engine", false, false},
		{"version readings unlike the editing engine's (the head alone, block ids ignored)", "version differs from the editing engine", false, false},
	}
	for _, line := range gates {
		if noBase && line.base {
			noBaseLine(line.label)
			continue
		}
		if renderingReported && line.rendering {
			reportCount(line.label, line.key)
			continue
		}
		count := counts[line.key]
		fmt.Fprintf(&summary, "GATE %-86s %d\n", line.label, count)
		if count > 0 {
			t.Errorf("%d %s: document IDs %q; each document's readings are in %s", count, line.key, flaggedIDs[line.key], os.Getenv("PMDOC_DIFF_REPORT"))
		}
	}
	// base marks a report line that compares the head with the base.
	for _, line := range []struct {
		label, key string
		base       bool
	}{
		{"refused by the writer (head reads it as the engine, and refuses the rendering it would store)", "refused by the writer", false},
		{"newly refused (base stores, head does not, other than newly refused by the writer)", "newly refused", true},
	} {
		if noBase && line.base {
			noBaseLine(line.label)
			continue
		}
		reportCount(line.label, line.key)
	}
	keys := make([]string, 0, len(counts))
	for key := range counts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		fmt.Fprintf(&summary, "  %s: %d\n", key, counts[key])
	}
	fmt.Print(summary.String())
}

// TestDifferentialCompareWithNoBase runs the comparison in a child of this binary as
// gen/differential.sh runs it under the no-base fact, over a head dump alone of documents the
// engine could not read. With one clean document it passes, saying it has no base, with a GATE
// line for each gate that reads the head alone and a NO-BASE line for each that compares the head
// with a base. A second document whose dump records a panic fails the head-panic gate with no
// base, and its report record holds the head and no base. The no-base fact beside a base, or of
// another value, fails the comparison.
func TestDifferentialCompareWithNoBase(t *testing.T) {
	for _, name := range []string{"PMDOC_DIFF_NO_BASE", "PMDOC_DIFF_BASE", "PMDOC_DIFF_BASE_ENGINE"} {
		if _, set := os.LookupEnv(name); set {
			t.Skipf("%s is set, and would reach every child this test starts: testwait.RunChild adds a child's variables to this process's environment", name)
		}
	}
	dir := t.TempDir()
	write := func(name string, lines ...string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	documents := []string{"clean", "panics"}
	files := func(n int) []string {
		var corpus, engine, readOnly, dumps, readings []string
		for _, id := range documents[:n] {
			corpus = append(corpus, fmt.Sprintf(`{"id":%q,"md":"text\n"}`, id))
			engine = append(engine, fmt.Sprintf(`{"id":%q,"md":{"err":"the engine cannot read it"}}`, id))
			readOnly = append(readOnly, fmt.Sprintf(`{"id":%q,"md_readonly":null}`, id))
			panics := ""
			if id == "panics" {
				panics = `,"panics":["parse"]`
			}
			dumps = append(dumps, fmt.Sprintf(`{"id":%q,"render":null,"reads_back":false,"fixed_point":false,"engine_render":null,"engine_reads_back":false%s}`, id, panics))
			readings = append(readings, fmt.Sprintf(`{"id":%q,"render":null,"engine_render":null}`, id))
		}
		prefix := fmt.Sprintf("%d-", n)
		return []string{
			"PMDOC_DIFF_CORPUS=" + write(prefix+"corpus.jsonl", corpus...),
			"PMDOC_DIFF_ENGINE=" + write(prefix+"engine.jsonl", engine...),
			"PMDOC_DIFF_ENGINE_READONLY=" + write(prefix+"engine-readonly.jsonl", readOnly...),
			"PMDOC_DIFF_HEAD=" + write(prefix+"head.jsonl", dumps...),
			"PMDOC_DIFF_HEAD_ENGINE=" + write(prefix+"head-engine.jsonl", readings...),
			"PMDOC_DIFF_REPORT=" + filepath.Join(dir, prefix+"report.jsonl"),
			"PMDOC_DIFF_RENDERING_REPORTED=1",
		}
	}
	lines := func(out, prefix string) int {
		count := 0
		for _, line := range strings.Split(out, "\n") {
			if strings.HasPrefix(line, prefix) {
				count++
			}
		}
		return count
	}

	clean := files(1)
	out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestDifferentialCompare$", append(clean, "PMDOC_DIFF_NO_BASE=1")...)
	if err != nil {
		t.Fatalf("the comparison with no base of a clean head failed: %v\n%s%s", err, out, stderr)
	}
	// Five gates read the head alone; of the base-against-head ones, three are reported under
	// PMDOC_DIFF_RENDERING_REPORTED=1 with a base and none without one.
	if gates, noBase := lines(out, "GATE "), lines(out, "NO-BASE "); gates != 5 || noBase != 8 {
		t.Errorf("the comparison with no base printed %d GATE and %d NO-BASE lines, want 5 and 8:\n%s", gates, noBase, out)
	}
	if want := "\nno base (PMDOC_DIFF_NO_BASE=1, the run's CI_COMPARISON_KIND=none): the head alone is judged, and each NO-BASE line compares nothing\n"; !strings.Contains(out, want) {
		t.Errorf("the comparison with no base printed no line saying so (%q):\n%s", want, out)
	}

	out, stderr, err = testwait.RunChild(t, os.Args[0], 0, "^TestDifferentialCompare$", append(files(2), "PMDOC_DIFF_NO_BASE=1")...)
	if err == nil {
		t.Fatalf("the comparison with no base passed a head that panics:\n%s%s", out, stderr)
	}
	raw, readErr := os.ReadFile(filepath.Join(dir, "2-report.jsonl"))
	if readErr != nil {
		t.Fatal(readErr)
	}
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("report line %q: %v", line, err)
		}
		records = append(records, record)
	}
	if len(records) != 1 || records[0]["class"] != "head panic" || records[0]["id"] != "panics" {
		t.Fatalf("the report with no base holds %v, want the one head panic", records)
	}
	if _, ok := records[0]["base"]; ok {
		t.Errorf("the report with no base records a base: %v", records[0])
	}

	for _, extra := range [][]string{
		{"PMDOC_DIFF_NO_BASE=1", "PMDOC_DIFF_BASE=" + filepath.Join(dir, "1-head.jsonl")},
		{"PMDOC_DIFF_NO_BASE=yes", "PMDOC_DIFF_BASE=" + filepath.Join(dir, "1-head.jsonl"), "PMDOC_DIFF_BASE_ENGINE=" + filepath.Join(dir, "1-head-engine.jsonl")},
	} {
		if out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestDifferentialCompare$", append(clean, extra...)...); err == nil || lines(out, "GATE ") != 0 {
			t.Errorf("with %q the comparison exited %v and printed:\n%s%s", extra, err, out, stderr)
		}
	}
}

// TestDifferentialScriptTakesTheNoBaseFactAlone runs gen/differential.sh, from the checkout, as a
// run outside CI would: before it reads the corpus or builds a revision it refuses
// CI_COMPARISON_KIND of another value and the no-base fact beside --base, given even empty, each
// by name and with exit 2, and a run with neither still needs --base. A --base the checkout does
// not hold and an --out of the test's own keep a script that read past its arguments from
// building or writing anything else.
func TestDifferentialScriptTakesTheNoBaseFactAlone(t *testing.T) {
	script := testcheckout.In(t, filepath.Join("gen", "differential.sh"))
	const base = "no-such-revision-of-this-test"
	for _, tc := range []struct {
		fact    []string
		args    []string
		refusal string
	}{
		{args: nil, refusal: "differential.sh: --base <rev> is required\n"},
		{fact: []string{"CI_COMPARISON_KIND=none"}, args: []string{"--base", base}, refusal: "differential.sh: --base '" + base + "' names a base, and CI_COMPARISON_KIND=none says this run has none\n"},
		{fact: []string{"CI_COMPARISON_KIND=none"}, args: []string{"--base", ""}, refusal: "differential.sh: --base '' names a base, and CI_COMPARISON_KIND=none says this run has none\n"},
		{fact: []string{"CI_COMPARISON_KIND=commit"}, args: []string{"--base", base}, refusal: "differential.sh: CI_COMPARISON_KIND is 'commit': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND\n"},
		{fact: []string{"CI_COMPARISON_KIND="}, args: nil, refusal: "differential.sh: CI_COMPARISON_KIND is '': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND\n"},
		{fact: []string{"CI_COMPARISON_KIND=NONE"}, args: nil, refusal: "differential.sh: CI_COMPARISON_KIND is 'NONE': a run with no base passes none, and a run with a base passes no CI_COMPARISON_KIND\n"},
	} {
		cmd := exec.CommandContext(t.Context(), "bash", append([]string{script, "--out", t.TempDir()}, tc.args...)...)
		cmd.Env = append(slices.DeleteFunc(os.Environ(), func(variable string) bool {
			return strings.HasPrefix(variable, "CI_COMPARISON_KIND=")
		}), tc.fact...)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || stdout.Len() != 0 || stderr.String() != tc.refusal {
			t.Errorf("%q differential.sh %q: %v, stdout %q, stderr %q; want exit 2 and %q", tc.fact, tc.args, err, &stdout, &stderr, tc.refusal)
		}
	}
}

package pmdoc

// The pmdoc differential's judgment, run in the head's binary alone (gen/differential.sh, which
// copies differential_test.go into the base revision and this file nowhere): it may name what this
// revision holds, where the reading beside it may not.
//
// Among what TestDifferentialCompare counts: a document the head reads as the engine but its
// writer refuses, because of the rendering it would store, is reported ("refused by the writer")
// and gates where the base stores it ("newly refused by the writer"); any other document the base
// stores and the head does not gates too ("newly refused"), since no write the base takes may be
// refused. A document the engine itself threw on is reported ("engine cannot read"), the throw
// being the engine's own; one whose reading Go's schema refuses gates ("engine reading Go's schema
// refuses"), since no other gate can judge a document Go cannot hold. A document Parse refuses
// and the write takes is judged by the write's tree (diffDump.TreeFrom), and the head's count of
// them is reported ("judged by the write's tree"). A link around one whole image gates unless the
// head stores its document correctly ("head loses a whole-image link"), and the images, not the
// documents, are counted: each the engine reads with a link of its own ("engine links a whole
// image") and each of those the head keeps ("linked image kept"). A document goldmark opens a
// block of HTML in gates unless the head stores it correctly ("head loses a block of HTML"), and
// such documents are counted ("block of HTML read", "block of HTML stored").
//
// With no base (PMDOC_DIFF_NO_BASE=1, which gen/differential.sh sets under the no-base fact
// CI_COMPARISON_KIND=none) there is no base revision: the comparison reads the head's dump alone
// and judges each document by every gate and report but those of flagAgainstBase, which compare
// the head with the base and which it prints as NO-BASE lines that judge nothing.

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/yuin/goldmark/ast"
)

// diffSide is what one revision does with one document.
type diffSide struct {
	dump diffDump
	// tree: dump's tree, the one judged; nil where the revision reads none.
	tree *Node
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
	var tree *Node
	if dump.Tree != nil {
		tree, _ = FromJSON(dump.Tree)
	}
	side := diffSide{dump: dump, tree: tree}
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

// linkedImages is each image under doc that holds a link of its own (imageLink), a link around
// one whole image, in document order.
func linkedImages(doc *Node) []*Node {
	var images []*Node
	if doc == nil {
		return nil
	}
	Walk(doc, func(node *Node) bool {
		if _, _, linked := imageLink(node); linked {
			images = append(images, node)
		}
		return true
	})
	return images
}

// keepsLink reports whether kept holds image's `link` and `linkTitle`, each as image holds it.
func keepsLink(image, kept *Node) bool {
	want, got := attrsOf[ImageAttrs](image.Attrs.Core), attrsOf[ImageAttrs](kept.Attrs.Core)
	return equalAttr(want.Link, got.Link) && equalAttr(want.LinkTitle, got.LinkTitle)
}

// opensBlockOfHTML reports whether goldmark opens a block of HTML in markdown past its front
// matter, read with Parse's reader, which refuses such a block (ErrBlockHTML).
func opensBlockOfHTML(markdown string) bool {
	source := []byte(LineFeeds(markdown))
	_, rest, unclosed := parseFrontmatterBlock(source)
	root, err := blockReader.parse(source[rest:], unclosed, NewWriteBudget(), fromStart)
	if err != nil {
		return false
	}
	opens := false
	_ = ast.Walk(root, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if _, opens = node.(*ast.HTMLBlock); opens {
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return opens
}

// flagAgainstBase flags each gate and report that compares what the head does with one document
// with what the base does, which a run with no base (PMDOC_DIFF_NO_BASE=1) has nothing to compare
// with, so TestDifferentialCompare calls it only with a base. writerRefuses is whether the head's
// writer refuses the rendering it would store (refusesItsRendering).
func flagAgainstBase(sides [2]diffSide, writerRefuses bool, flag func(class string, sides [2]diffSide)) {
	base, head := sides[0], sides[1]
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
			// A run with no base has no base side, index 0, to read.
			if noBase && index == 0 {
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
			if noBase && index == 0 {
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
			if side.dump.TreeFrom == "write" {
				counts[name+" judged by the write's tree"]++
			}
		}
		// The base reads a link around one whole image as the image alone, so it stores none of
		// these documents correctly, and no gate that holds the head to the base sees a head that
		// loses the link as the base does: such a document gates unless the head stores it
		// correctly. Each image the engine reads with a link of its own is counted, and counted kept
		// where the head stores its document correctly with that image's link and link title.
		engineLinks := linkedImages(source)
		counts["engine links a whole image"] += len(engineLinks)
		if len(engineLinks) > 0 && !head.correct {
			flag("head loses a whole-image link", sides)
		}
		if head.correct {
			kept := linkedImages(head.tree)
			for index, image := range engineLinks {
				if index < len(kept) && keepsLink(image, kept[index]) {
					counts["linked image kept"]++
				}
			}
		}
		// Parse refuses a block of HTML goldmark opens, and the base's write does too, where a
		// document's read takes it as the engine reads it, a paragraph holding one html node
		// (blocksOfHTMLRead): no gate that holds the head to the base sees a head that refuses or
		// misreads such a document as the base does, so it gates unless the head stores it
		// correctly.
		if source != nil && opensBlockOfHTML(written.MD) {
			counts["block of HTML read"]++
			if head.correct {
				counts["block of HTML stored"]++
			} else {
				flag("head loses a block of HTML", sides)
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
		// The gates that compare the head with the base, which a run with no base has none to
		// compare with; a gate added after this call judges a document in both.
		if !noBase {
			flagAgainstBase(sides, writerRefuses, flag)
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
		{label: "regressions (base stores correctly, head does not)", key: "regression", base: true},
		{label: "misreads (base refuses, head stores what reads back otherwise)", key: "misread", base: true},
		{label: "churn (base stores correctly, head's bytes differ)", key: "churn", rendering: true, base: true},
		{label: "engine-tree regressions (base renders the engine's tree correctly, head does not)", key: "engine-tree regression", base: true},
		{label: "engine-tree churn (base renders the engine's tree correctly, head's bytes differ)", key: "engine-tree churn", rendering: true, base: true},
		{label: "head panics (recovered or not)", key: "head panic"},
		{label: "head panics in the gate's re-read of a refused write", key: "head panic in the gate's re-read"},
		{label: "lost fixed points (base reads the markdown as the engine and writes it back as read, head does not)", key: "lost fixed point", rendering: true, base: true},
		{label: "newly refused by the writer (base stores, head refuses the rendering it would store)", key: "newly refused by the writer", base: true},
		{label: "newly refused (base stores, head does not, other than newly refused by the writer)", key: "newly refused", base: true},
		{label: "engine readings Go's schema refuses (FromJSON cannot hold what the engine read)", key: "engine reading Go's schema refuses"},
		{label: "display readings unlike the read-only engine's (the head alone, block ids ignored)", key: "display differs from the read-only engine"},
		{label: "version readings unlike the editing engine's (the head alone, block ids ignored)", key: "version differs from the editing engine"},
		{label: "head loses a whole-image link (the engine reads an image with a link of its own, the head does not store the document correctly)", key: "head loses a whole-image link"},
		{label: "head loses a block of HTML (goldmark opens one, the engine reads the document, the head does not store it correctly)", key: "head loses a block of HTML"},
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
		{label: "refused by the writer (head reads it as the engine, and refuses the rendering it would store)", key: "refused by the writer"},
		{label: "judged by the write's tree (documents Parse refuses and the head's ParseForWrite takes, judged by what it reads)", key: "head judged by the write's tree"},
		{label: "engine links a whole image (images, not documents: each the engine reads with a link of its own)", key: "engine links a whole image"},
		{label: "linked image kept (images: each of those in a document the head stores correctly, with its link and link title)", key: "linked image kept"},
		{label: "block of HTML read (documents goldmark opens a block of HTML in and the engine reads)", key: "block of HTML read"},
		{label: "block of HTML stored (of those, each the head stores correctly)", key: "block of HTML stored"},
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
// gen/differential.sh runs it under the no-base fact, over a head dump alone. With one clean
// document, which the engine could not read, it passes, saying it has no base, with a GATE line
// for each gate that reads the head alone and a NO-BASE line for each that compares the head with
// a base. Beside it, each of five documents fails a gate with no base, and the report holds it
// alone, under that gate's class, with the head and no base: one whose dump records a panic (the
// head-panic gate), one whose engine reading Go's schema refuses (the schema-refuses gate), one
// whose display read differs from the read-only engine's (a cross-reader gate), one the engine
// reads with a link around a whole image that the head does not store (the whole-image-link
// gate) and one holding a block of HTML that the head does not store (the block-of-HTML gate).
// The no-base fact beside a base, or of another value, fails the comparison.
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
	paragraph := func(text string) string {
		return fmt.Sprintf(`{"type":"doc","content":[{"type":"paragraph","content":[{"type":"text","text":%q}]}]}`, text)
	}
	// files writes the comparison's inputs for the documents ids under names starting prefix.
	// The engine reads none of them but schema-refused, whose reading Go's schema refuses,
	// loses-image-link, a link around a whole image, and loses-html-block, a block of HTML, of
	// which the head's dump holds no tree.
	files := func(prefix string, ids ...string) []string {
		var corpus, engine, readOnly, dumps, readings []string
		for _, id := range ids {
			markdown, read, shown, dumped := "text\n", `{"err":"the engine cannot read it"}`, "null", ""
			switch id {
			case "panics":
				dumped = `,"panics":["parse"]`
			case "schema-refused":
				read = `{"pm":{"type":"no_such_node"}}`
			case "display-differs":
				shown, dumped = `{"pm":`+paragraph("shown")+`}`, `,"display":`+paragraph("displayed")
			case "loses-image-link":
				read = `{"pm":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"image","attrs":{"src":"i.png","alt":"x","link":"https://u.test"}}]}]}}`
			case "loses-html-block":
				markdown, read = "<div>\n", `{"pm":{"type":"doc","content":[{"type":"paragraph","content":[{"type":"html","attrs":{"value":"<div>"}}]}]}}`
			}
			corpus = append(corpus, fmt.Sprintf(`{"id":%q,"md":%q}`, id, markdown))
			engine = append(engine, fmt.Sprintf(`{"id":%q,"md":%s}`, id, read))
			readOnly = append(readOnly, fmt.Sprintf(`{"id":%q,"md_readonly":%s}`, id, shown))
			dumps = append(dumps, fmt.Sprintf(`{"id":%q,"render":null,"reads_back":false,"fixed_point":false,"engine_render":null,"engine_reads_back":false%s}`, id, dumped))
			readings = append(readings, fmt.Sprintf(`{"id":%q,"render":null,"engine_render":null}`, id))
		}
		prefix += "-"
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

	clean := files("clean", "clean")
	out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestDifferentialCompare$", append(clean, "PMDOC_DIFF_NO_BASE=1")...)
	if err != nil {
		t.Fatalf("the comparison with no base of a clean head failed: %v\n%s%s", err, out, stderr)
	}
	// Seven gates read the head alone; of the base-against-head ones, three are reported under
	// PMDOC_DIFF_RENDERING_REPORTED=1 with a base and none without one.
	if gates, noBase := lines(out, "GATE "), lines(out, "NO-BASE "); gates != 7 || noBase != 8 {
		t.Errorf("the comparison with no base printed %d GATE and %d NO-BASE lines, want 7 and 8:\n%s", gates, noBase, out)
	}
	if want := "\nno base (PMDOC_DIFF_NO_BASE=1, the run's CI_COMPARISON_KIND=none): the head alone is judged, and each NO-BASE line compares nothing\n"; !strings.Contains(out, want) {
		t.Errorf("the comparison with no base printed no line saying so (%q):\n%s", want, out)
	}

	for _, failing := range []struct{ id, class string }{
		{id: "panics", class: "head panic"},
		{id: "schema-refused", class: "engine reading Go's schema refuses"},
		{id: "display-differs", class: "display differs from the read-only engine"},
		{id: "loses-image-link", class: "head loses a whole-image link"},
		{id: "loses-html-block", class: "head loses a block of HTML"},
	} {
		out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestDifferentialCompare$", append(files(failing.id, "clean", failing.id), "PMDOC_DIFF_NO_BASE=1")...)
		if err == nil {
			t.Errorf("the comparison with no base passed %s, which fails %q:\n%s%s", failing.id, failing.class, out, stderr)
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, failing.id+"-report.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		var records []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
			var record map[string]any
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("%s: report line %q: %v", failing.id, line, err)
			}
			records = append(records, record)
		}
		if len(records) != 1 || records[0]["class"] != failing.class || records[0]["id"] != failing.id {
			t.Errorf("the report with no base of %s holds %v, want its one %q", failing.id, records, failing.class)
			continue
		}
		if _, ok := records[0]["base"]; ok {
			t.Errorf("the report with no base records a base: %v", records[0])
		}
	}

	for _, extra := range [][]string{
		{"PMDOC_DIFF_NO_BASE=1", "PMDOC_DIFF_BASE=" + filepath.Join(dir, "clean-head.jsonl")},
		{"PMDOC_DIFF_NO_BASE=yes", "PMDOC_DIFF_BASE=" + filepath.Join(dir, "clean-head.jsonl"), "PMDOC_DIFF_BASE_ENGINE=" + filepath.Join(dir, "clean-head-engine.jsonl")},
	} {
		if out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestDifferentialCompare$", append(clean, extra...)...); err == nil || lines(out, "GATE ") != 0 {
			t.Errorf("with %q the comparison exited %v and printed:\n%s%s", extra, err, out, stderr)
		}
	}
}

// TestDifferentialDumpReadsAWriteTreeBackAsTheWrite runs the dump in a child of this binary over
// one document Parse refuses and the write takes, a code block whose language holds a space: the
// document is judged by the write's tree, whose rendering spells that space as a reference, and
// that rendering reads back through the write's parse, which decodes a language as Parse does not.
//
//nolint:paralleltest // it changes no process-wide state: its PMDOC_DIFF_ variables reach only the child of the test binary its dump runs in (testwait.RunChild), and it stays serial as this file's other tests are.
func TestDifferentialDumpReadsAWriteTreeBackAsTheWrite(t *testing.T) {
	for _, name := range []string{"PMDOC_DIFF_OUT", "PMDOC_DIFF_CORPUS", "PMDOC_DIFF_ENGINE"} {
		if _, set := os.LookupEnv(name); set {
			t.Skipf("%s is set, and would reach every child this test starts: testwait.RunChild adds a child's variables to this process's environment", name)
		}
	}
	dir := t.TempDir()
	write := func(name, line string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(line+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	dump := filepath.Join(dir, "head.jsonl")
	out, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestDifferentialDump$",
		"PMDOC_DIFF_CORPUS="+write("corpus.jsonl", `{"id":"language","md":"`+"```a&#32;b\\nx\\n```\\n"+`"}`),
		"PMDOC_DIFF_ENGINE="+write("engine.jsonl", `{"id":"language","md":{"err":"not read"}}`),
		"PMDOC_DIFF_OUT="+dump)
	if err != nil {
		t.Fatalf("the dump failed: %v\n%s%s", err, out, stderr)
	}
	raw, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	var record diffDump
	if err := json.Unmarshal(raw, &record); err != nil {
		t.Fatalf("dump %q: %v", raw, err)
	}
	if record.TreeFrom != "write" || record.Render == nil || !record.ReadsBack {
		t.Fatalf("the dump judged the document by %q, rendered %v and read it back %v (%s), want the write's tree read back", record.TreeFrom, record.Render, record.ReadsBack, raw)
	}
}

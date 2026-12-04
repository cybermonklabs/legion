package pmdoc

// The pmdoc differential's judgment, run in the head's binary alone (gen/differential.sh, which
// copies differential_test.go into the base revision and this file nowhere): it may name what this
// revision holds, where the reading beside it may not.
//
// TestDifferentialCompare judges every document the run read. The corpus (PMDOC_DIFF_CORPUS)
// leads, and every other file - each engine's readings of the inputs, each revision's dump, and
// the editing engine's readings of each revision's renderings - must hold the corpus's document
// at each line and no line after its last, or the test fails naming that file. The documents
// judged are counted by id prefix (`JUDGED <prefix> <n>`) and held to the counts differential.sh
// wrote while it built the corpus (PMDOC_DIFF_SOURCES, sources.tsv).
//
// Every reading the run asks of an engine is in exactly one class: the editing engine's of each
// input (md) and of each revision's two renderings (render, engine_render), and the read-only
// engine's of each input (md_readonly). A tree Go reads, which the gates compare; a refusal, or a
// read-back of gate (a) or (b) below, that testdata/engine-exceptions.json lists with that text
// (REPORTED); one it does not list, under its engine's refusal gate or its read-back gate; a tree
// Go's schema refuses, under its engine's schema gate; or no reading at all ("engine readings
// missing"). An input reading, the head's renderings and the read-backs are judged against the
// head's file (PMDOC_DIFF_ENGINE_EXCEPTIONS), and the base's renderings against the base's
// (PMDOC_DIFF_BASE_ENGINE_EXCEPTIONS), so a head that fixes a rendering the base refuses passes,
// the base's refusal REPORTED. A listed entry its reading no longer matches: one of the head's
// file that the run reads as neither a refusal nor a read-back, or does not read, gates; one of
// the base's file for a rendering of the base's that no longer refuses, or refuses with another
// text, is stale and gates nothing, since a pull request cannot change its base's file, and is
// counted on its REPORTED line, named by id, reading and what the run read. A refusal of the
// base's that its file does not list gates.
//
// Both revisions' renderings are read with the head's engine, so a wrong but valid reading of a
// rendering costs both the same and no base-against-head row sees it; two gates hold the head
// alone. Gate (a): where the head stores the tree the editing engine read, the editing engine's
// reading of the head's render must be that tree. Gate (b): where Go reads the head's
// engine_render back, the editing engine's reading of it must be its reading of the input. The
// cross-reader gates put every document in one class (`JUDGED <gate>: <class> <n>`) and fail
// naming a document no class holds.
//
// `bash gen/differential.sh --base <rev> --write-refusals` is engine-exceptions.json's one
// writer: it runs this test with PMDOC_DIFF_WRITE_EXCEPTIONS, which writes every refusal of every
// reading and every read-back of gate (b) of the head's side, sorted by engine, reading and id,
// and judges nothing; the run's comparison then judges against what it wrote.
//
// Among the rest: a document the head reads as the engine but its writer refuses, because of the
// rendering it would store, is reported ("refused by the writer") and gates where the base stores
// it ("newly refused by the writer"); any other document the base stores and the head does not is
// reported ("newly refused").

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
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

// engineReading is one reading of an engine, read through diffRead: a tree Go reads, the engine's
// refusal (its text as differential.ts writes it), a tree Go's schema refuses, or, with none of
// the three, no reading at all (a null reading, or one with neither pm nor err).
type engineReading struct {
	tree          *Node
	refusal       string
	schemaRefused bool
}

func readingOf(reading *diffReading) engineReading {
	tree, schemaRefused := diffRead(reading)
	read := engineReading{tree: tree, schemaRefused: schemaRefused}
	if tree == nil && !schemaRefused && reading != nil {
		read.refusal = reading.Err
	}
	return read
}

// missing reports whether there is no reading at all.
func (read engineReading) missing() bool {
	return read.tree == nil && read.refusal == "" && !read.schemaRefused
}

// judge is what one revision does with one document: source is the editing engine's reading of
// it, render and engineRender that engine's readings of the revision's two renderings, each nil
// where it is no tree Go reads.
func judge(dump diffDump, source, render, engineRender *Node) diffSide {
	side := diffSide{dump: dump}
	var tree *Node
	if dump.Tree != nil {
		tree, _ = FromJSON(dump.Tree)
	}
	side.stores = dump.Write == "" && tree != nil && dump.Render != nil && len(dump.Panics) == 0
	side.EngineReadsBack = tree != nil && render != nil && StripAnchorMarks(tree).Equal(render)
	side.ReadsAsEngine = tree != nil && source != nil && tree.Equal(source)
	side.correct = side.stores && side.ReadsAsEngine && dump.ReadsBack && side.EngineReadsBack
	side.engineOnly = side.stores && dump.ReadsBack && !side.EngineReadsBack
	side.renders = source != nil && dump.EngineRender != nil && dump.EngineReadsBack && engineRender != nil && source.Equal(engineRender) && len(dump.Panics) == 0
	return side
}

// readsBackOtherwise is the error engine-exceptions.json gives a read-back of gate (a) or (b): a
// rendering the editing engine reads as a tree Go reads, and as another tree than it is held to.
const readsBackOtherwise = "reads back otherwise"

// engineException is one entry of testdata/engine-exceptions.json: an engine reading that is on
// purpose no tree the gates compare. Engine is "editing" or "read-only"; Reading is "md" (the
// input) or, the editing engine's alone, "render" or "engine_render" (a revision's renderings);
// Error is the engine's refusal as differential.ts writes it, or readsBackOtherwise.
type engineException struct {
	Engine  string `json:"engine"`
	Reading string `json:"reading"`
	ID      string `json:"id"`
	Error   string `json:"error"`
}

// exceptionSlot is the one reading an entry lists.
type exceptionSlot struct{ engine, reading, id string }

// listedException is an entry and what the run read for it: judged once the run reads its
// reading, now that reading's refusal, readsBackOtherwise, or "" for neither.
type listedException struct {
	engineException
	judged bool
	now    string
}

// engineExceptions is one revision's engine-exceptions.json, its entries in the file's order, and
// how many readings matched one (REPORTED).
type engineExceptions struct {
	path     string
	list     []*listedException
	slots    map[exceptionSlot]*listedException
	reported int
}

// readEngineExceptions reads the file variable names, failing where it is unset, does not read, or
// holds an entry that names no reading the run makes, or one reading twice.
func readEngineExceptions(t *testing.T, variable string) *engineExceptions {
	t.Helper()
	path := os.Getenv(variable)
	if path == "" {
		t.Fatalf("%s unset; gen/differential.sh sets it", variable)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%s: %v", variable, err)
	}
	var entries []engineException
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("%s: %s: %v", variable, path, err)
	}
	file := &engineExceptions{path: path, slots: make(map[exceptionSlot]*listedException, len(entries))}
	for _, entry := range entries {
		slot := exceptionSlot{entry.Engine, entry.Reading, entry.ID}
		// The read-only engine reads the input alone, and a read-back is of a rendering.
		made := entry.Reading == "md" || entry.Engine == "editing" && (entry.Reading == "render" || entry.Reading == "engine_render")
		ofARendering := entry.Error != readsBackOtherwise || entry.Reading != "md"
		if entry.Engine != "editing" && entry.Engine != "read-only" || !made || !ofARendering || entry.ID == "" || entry.Error == "" {
			t.Fatalf("%s: %s: %+v names no reading the differential makes", variable, path, entry)
		}
		if file.slots[slot] != nil {
			t.Fatalf("%s: %s: %+v lists a reading listed before", variable, path, entry)
		}
		listed := &listedException{engineException: entry}
		file.list = append(file.list, listed)
		file.slots[slot] = listed
	}
	return file
}

// judge records now, what the run read for slot, and reports whether the file lists exactly that.
func (file *engineExceptions) judge(slot exceptionSlot, now string) bool {
	entry := file.slots[slot]
	if entry == nil {
		return false
	}
	entry.judged, entry.now = true, now
	listed := now != "" && now == entry.Error
	if listed {
		file.reported++
	}
	return listed
}

// writeEngineExceptions writes entries to path as engine-exceptions.json holds them: one JSON
// array sorted by engine, reading and id.
func writeEngineExceptions(path string, entries []engineException) error {
	slices.SortFunc(entries, func(a, b engineException) int {
		return cmp.Or(strings.Compare(a.Engine, b.Engine), strings.Compare(a.Reading, b.Reading), strings.Compare(a.ID, b.ID))
	})
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(entries); err != nil {
		return err
	}
	return os.WriteFile(path, out.Bytes(), 0o644)
}

// readDiffSources reads sources.tsv (PMDOC_DIFF_SOURCES): one `<prefix>\t<count>` line for each
// file differential.sh put in the corpus, the count of documents it put there. It answers the
// prefixes in the file's order and each one's count, a prefix named twice summed.
func readDiffSources(t *testing.T) ([]string, map[string]int) {
	t.Helper()
	path := os.Getenv("PMDOC_DIFF_SOURCES")
	if path == "" {
		t.Fatal("PMDOC_DIFF_SOURCES unset; gen/differential.sh sets it")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("PMDOC_DIFF_SOURCES: %v", err)
	}
	var order []string
	counts := map[string]int{}
	for line := range strings.Lines(string(data)) {
		line = strings.TrimSuffix(line, "\n")
		prefix, count, cut := strings.Cut(line, "\t")
		n, err := strconv.Atoi(count)
		if !cut || prefix == "" || err != nil || n < 0 {
			t.Fatalf("PMDOC_DIFF_SOURCES: %s: %q is no <prefix>\\t<count> line", path, line)
		}
		if _, named := counts[prefix]; !named {
			order = append(order, prefix)
		}
		counts[prefix] += n
	}
	return order, counts
}

// follow reads the next object of lines into into, whose id is *got, failing, naming the file,
// where the file ends before the corpus does or holds another document than the corpus's id.
func follow(t *testing.T, lines *diffLines, id string, into any, got *string) {
	t.Helper()
	if !lines.next(t, into) {
		t.Fatalf("%s ends before the corpus does, at %q", lines.name, id)
	}
	if *got != id {
		t.Fatalf("%s does not follow the corpus at %q: it holds %q there", lines.name, id, *got)
	}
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
	if os.Getenv("PMDOC_DIFF_BASE") == "" {
		t.Skip("PMDOC_DIFF_BASE unset; gen/differential.sh runs this")
	}
	engine := openDiffLines(t, "PMDOC_DIFF_ENGINE")
	readOnly := openDiffLines(t, "PMDOC_DIFF_ENGINE_READONLY")
	corpus := openDiffLines(t, "PMDOC_DIFF_CORPUS")
	dumps := [2]*diffLines{openDiffLines(t, "PMDOC_DIFF_BASE"), openDiffLines(t, "PMDOC_DIFF_HEAD")}
	readings := [2]*diffLines{openDiffLines(t, "PMDOC_DIFF_BASE_ENGINE"), openDiffLines(t, "PMDOC_DIFF_HEAD_ENGINE")}
	sourceOrder, sourceCounts := readDiffSources(t)
	// Each revision's engine-exceptions.json, the base's first. The file's writer
	// (PMDOC_DIFF_WRITE_EXCEPTIONS) reads neither: it keeps what the head's side reads.
	writeTo := os.Getenv("PMDOC_DIFF_WRITE_EXCEPTIONS")
	exceptions := [2]*engineExceptions{{}, {}}
	if writeTo == "" {
		exceptions = [2]*engineExceptions{readEngineExceptions(t, "PMDOC_DIFF_BASE_ENGINE_EXCEPTIONS"), readEngineExceptions(t, "PMDOC_DIFF_ENGINE_EXCEPTIONS")}
	}
	kept := []engineException{}
	report, err := os.Create(os.Getenv("PMDOC_DIFF_REPORT"))
	if err != nil {
		t.Fatal(err)
	}
	defer report.Close()
	writer := bufio.NewWriter(report)
	defer writer.Flush()

	// The keys of the gates an engine reading's exception is judged under, a listed entry its
	// reading no longer matches among them.
	const (
		editingRefusal       = "editing engine refusal not listed"
		readOnlyRefusal      = "read-only engine refusal not listed"
		renderReadBack       = "editing engine reads the head's render back otherwise"
		engineRenderReadBack = "editing engine reads the head's engine_render back otherwise"
	)
	counts := map[string]int{}
	flaggedIDs := map[string][]string{}
	// note counts one flagged document or reading under class, by name, and writes line, its
	// record, to the report.
	note := func(class, name string, line map[string]any) {
		counts[class]++
		flaggedIDs[class] = append(flaggedIDs[class], name)
		line["class"] = class
		encoded, _ := json.Marshal(line)
		writer.Write(append(encoded, '\n'))
	}
	sidesLine := func(sides [2]diffSide) map[string]any {
		return map[string]any{
			"id":   sides[1].dump.ID,
			"base": sides[0].dump, "head": sides[1].dump,
			"base_reads_as_engine": sides[0].ReadsAsEngine, "base_engine_reads_back": sides[0].EngineReadsBack,
			"head_reads_as_engine": sides[1].ReadsAsEngine, "head_engine_reads_back": sides[1].EngineReadsBack,
		}
	}
	flag := func(class string, sides [2]diffSide) {
		note(class, sides[1].dump.ID, sidesLine(sides))
	}
	// flagReading flags one engine reading of the document, named by its revision (input, base or
	// head) and its field (md, md_readonly, render or engine_render).
	flagReading := func(class string, sides [2]diffSide, revision, field string) {
		line := sidesLine(sides)
		line["reading"] = revision + " " + field
		note(class, fmt.Sprintf("%s %s (%s)", sides[1].dump.ID, field, revision), line)
	}
	// except judges one engine reading against a revision's file (0 the base's, 1 the head's,
	// which judges the inputs too): now is the reading's refusal, readsBackOtherwise for a
	// read-back of gate (a) or (b), or "" for neither, and one the file does not list counts under
	// gate. A base rendering's refusal that the base's file lists with another text is a stale
	// entry of that file, reported below, and gates nothing. It reports whether the file lists it.
	// The writer keeps each of the head's side but a read-back of gate (a).
	except := func(index int, slot exceptionSlot, now, gate string, sides [2]diffSide, revision, field string) bool {
		listed := exceptions[index].judge(slot, now)
		entry := exceptions[index].slots[slot]
		staleBase := index == 0 && entry != nil && entry.Error != readsBackOtherwise
		if now != "" && !listed && !staleBase {
			flagReading(gate, sides, revision, field)
		}
		if writeTo != "" && index == 1 && now != "" && (slot.reading != "render" || now != readsBackOtherwise) {
			kept = append(kept, engineException{Engine: slot.engine, Reading: slot.reading, ID: slot.id, Error: now})
		}
		return listed
	}
	// The cross-reader gates, and the classes each puts every document in.
	const (
		displayGate   = "display differs from the read-only engine"
		versionGate   = "version differs from the editing engine"
		compared      = "compared"
		listedRefusal = "refusal engine-exceptions.json lists (REPORTED)"
		refusal       = "refusal it does not list"
		schemaRefused = "reading Go's schema refuses"
		missing       = "reading missing"
		displayPanic  = "head display read panicked"
	)
	judgedClasses := map[[2]string]int{}
	unclassed := map[string][]string{}
	// crossRead puts the document in one class of a cross-reader gate, on the head alone
	// (gen/differential.sh's usage says why): the display read must read a document as the
	// browser's read-only engine reads it, and its version mode as the editing engine does, block
	// ids ignored. reading is the gate's engine's reading of the input, listed whether
	// engine-exceptions.json lists its refusal, and display the head's display read in the gate's
	// mode, which is compared with the reading's tree.
	crossRead := func(gate string, reading engineReading, listed bool, display json.RawMessage, sides [2]diffSide) {
		head := sides[1].dump
		var class string
		switch {
		case reading.refusal != "" && listed:
			class = listedRefusal
		case reading.refusal != "":
			class = refusal
		case reading.schemaRefused:
			class = schemaRefused
		case reading.tree == nil:
			class = missing
		case slices.Contains(head.Panics, "display"):
			class = displayPanic
		case display == nil:
			unclassed[gate] = append(unclassed[gate], head.ID)
			return
		default:
			class = compared
			if tree, err := FromJSON(display); err != nil || !tree.Equal(reading.tree) {
				flag(gate, sides)
			}
		}
		judgedClasses[[2]string{gate, class}]++
	}
	documents := 0
	judged := map[string]int{}
	for {
		var written struct {
			ID string `json:"id"`
			MD string `json:"md"`
		}
		if !corpus.next(t, &written) {
			break
		}
		id := written.ID
		documents++
		prefix, _, _ := strings.Cut(id, ":")
		judged[prefix]++
		var read struct {
			ID string       `json:"id"`
			MD *diffReading `json:"md"`
		}
		follow(t, engine, id, &read, &read.ID)
		var shownRead struct {
			ID string       `json:"id"`
			MD *diffReading `json:"md_readonly"`
		}
		follow(t, readOnly, id, &shownRead, &shownRead.ID)
		input, shown := readingOf(read.MD), readingOf(shownRead.MD)
		// Each revision's render and engine_render, as the editing engine reads them.
		var rendered [2][2]engineReading
		var sides [2]diffSide
		for index := range sides {
			var dump diffDump
			var reading diffRenderings
			follow(t, dumps[index], id, &dump, &dump.ID)
			follow(t, readings[index], id, &reading, &reading.ID)
			rendered[index] = [2]engineReading{readingOf(reading.Render), readingOf(reading.EngineRender)}
			sides[index] = judge(dump, input.tree, rendered[index][0].tree, rendered[index][1].tree)
		}
		base, head := sides[0], sides[1]
		// Every engine reading's verdict. One missing, or a tree Go's schema refuses, which no
		// other gate can judge, gates on its own; a refusal is judged against
		// engine-exceptions.json.
		switch {
		case input.missing():
			flagReading("engine reading missing", sides, "input", "md")
		case input.schemaRefused:
			flagReading("engine reading Go's schema refuses", sides, "input", "md")
		}
		inputListed := except(1, exceptionSlot{"editing", "md", id}, input.refusal, editingRefusal, sides, "input", "md")
		switch {
		case shown.missing():
			flagReading("engine reading missing", sides, "input", "md_readonly")
		case shown.schemaRefused:
			flagReading("read-only engine reading Go's schema refuses", sides, "input", "md_readonly")
		}
		shownListed := except(1, exceptionSlot{"read-only", "md", id}, shown.refusal, readOnlyRefusal, sides, "input", "md_readonly")
		// Each revision's two renderings, where its dump holds one, the base's judged against the
		// base's file and the head's against the head's. The head's alone are held to the
		// read-back gates: (a), its render read back as the tree it stores, where that tree is
		// the editing engine's reading of the input; (b), its engine_render read back as that
		// reading, where Go reads the engine_render back.
		for index, revision := range []string{"base", "head"} {
			side := sides[index]
			for which, field := range []string{"render", "engine_render"} {
				rendering := side.dump.Render
				if which == 1 {
					rendering = side.dump.EngineRender
				}
				if rendering == nil {
					continue
				}
				reading := rendered[index][which]
				switch {
				case reading.missing():
					flagReading("engine reading missing", sides, revision, field)
				case reading.schemaRefused:
					flagReading("engine reading Go's schema refuses", sides, revision, field)
				}
				now, gate := reading.refusal, editingRefusal
				switch {
				case index == 0 || reading.tree == nil:
				case which == 0 && side.stores && side.ReadsAsEngine && !side.EngineReadsBack:
					now, gate = readsBackOtherwise, renderReadBack
				case which == 1 && input.tree != nil && side.dump.EngineReadsBack && !input.tree.Equal(reading.tree):
					now, gate = readsBackOtherwise, engineRenderReadBack
				}
				except(index, exceptionSlot{"editing", field, id}, now, gate, sides, revision, field)
			}
		}
		crossRead(displayGate, shown, shownListed, head.dump.Display, sides)
		crossRead(versionGate, input, inputListed, head.dump.DisplayVersion, sides)
		for index, name := range []string{"base", "head"} {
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
		if len(head.dump.Panics) > 0 {
			flag("head panic", sides)
		}
		if !base.engineOnly && head.engineOnly {
			flag("new engine-only read-back", sides)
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
		switch {
		case writerRefuses && base.stores:
			flag("newly refused by the writer", sides)
		case base.stores && !head.stores:
			flag("newly refused", sides)
		}
	}
	// Every file ends where the corpus does.
	for _, lines := range []*diffLines{engine, readOnly, dumps[0], dumps[1], readings[0], readings[1]} {
		var rest json.RawMessage
		if lines.next(t, &rest) {
			t.Errorf("%s holds a line after the corpus's last document, which the comparison did not judge", lines.name)
		}
	}
	if writeTo != "" {
		if err := writeEngineExceptions(writeTo, kept); err != nil {
			t.Fatal(err)
		}
		fmt.Printf("engine exceptions: wrote %d to %s\n", len(kept), writeTo)
		return
	}
	// A listed entry its reading no longer matches. Of the head's file, one whose reading the run
	// read as neither a refusal nor a read-back, or did not read, gates (one the run read refused
	// with another text is counted already). Of the base's, which judges the refusals of the base's
	// renderings alone, one whose rendering the run read and that no longer refuses, or refuses
	// with another text, is stale: a pull request cannot change its base's file, so it gates
	// nothing and is counted on its REPORTED line, named by what the run read.
	const staleBaseEntry = "stale in the base's engine-exceptions.json"
	for _, entry := range exceptions[0].list {
		if !entry.judged || entry.Reading == "md" || entry.Error == readsBackOtherwise || entry.now == entry.Error {
			continue
		}
		stale := "no longer refuses"
		if entry.now != "" {
			stale = fmt.Sprintf("refuses with %q", entry.now)
		}
		note(staleBaseEntry, fmt.Sprintf("%s %s (base, listed %q, %s)", entry.ID, entry.Reading, entry.Error, stale), map[string]any{
			"id": entry.ID, "reading": "base " + entry.Reading, "listed": entry.engineException, "now": entry.now, "file": exceptions[0].path,
		})
	}
	for _, entry := range exceptions[1].list {
		if entry.now != "" {
			continue
		}
		at, field, gate := "head", entry.Reading, editingRefusal
		if entry.Reading == "md" {
			at = "input"
		}
		switch {
		case entry.Error == readsBackOtherwise && entry.Reading == "render":
			gate = renderReadBack
		case entry.Error == readsBackOtherwise:
			gate = engineRenderReadBack
		case entry.Engine == "read-only":
			field, gate = "md_readonly", readOnlyRefusal
		}
		note(gate, fmt.Sprintf("%s %s (%s, listed %q)", entry.ID, field, at, entry.Error), map[string]any{
			"id": entry.ID, "reading": at + " " + field, "listed": entry.engineException, "file": exceptions[1].path,
		})
	}

	var summary strings.Builder
	fmt.Fprintf(&summary, "documents: %d\n", documents)
	// Each file of the corpus judged whole: as many documents of its prefix as sources.tsv says
	// differential.sh put in the corpus, and at least one.
	for _, prefix := range sourceOrder {
		fmt.Fprintf(&summary, "JUDGED %s %d\n", prefix, judged[prefix])
		if judged[prefix] == 0 || judged[prefix] != sourceCounts[prefix] {
			t.Errorf("JUDGED %s: %d documents judged, where sources.tsv (%s) holds %d", prefix, judged[prefix], os.Getenv("PMDOC_DIFF_SOURCES"), sourceCounts[prefix])
		}
	}
	for _, prefix := range slices.Sorted(maps.Keys(judged)) {
		if _, named := sourceCounts[prefix]; !named {
			fmt.Fprintf(&summary, "JUDGED %s %d\n", prefix, judged[prefix])
			t.Errorf("JUDGED %s: %d documents judged, a prefix sources.tsv (%s) does not name", prefix, judged[prefix], os.Getenv("PMDOC_DIFF_SOURCES"))
		}
	}
	for _, gate := range []string{displayGate, versionGate} {
		for _, class := range []string{compared, listedRefusal, refusal, schemaRefused, missing, displayPanic} {
			fmt.Fprintf(&summary, "JUDGED %s: %s %d\n", gate, class, judgedClasses[[2]string{gate, class}])
		}
		if ids := unclassed[gate]; len(ids) > 0 {
			t.Errorf("%d documents no class of %s holds (the head's dump holds no display read of them, and it did not panic): document IDs %q", len(ids), gate, ids)
		}
	}
	renderingReported := os.Getenv("PMDOC_DIFF_RENDERING_REPORTED") == "1"
	reportCount := func(label, key string) {
		fmt.Fprintf(&summary, "REPORTED %-82s %d\n", label, counts[key])
	}
	gates := []struct {
		label, key string
		rendering  bool
	}{
		{"regressions (base stores correctly, head does not)", "regression", false},
		{"misreads (base refuses, head stores what reads back otherwise)", "misread", false},
		{"churn (base stores correctly, head's bytes differ)", "churn", true},
		{"engine-tree regressions (base renders the engine's tree correctly, head does not)", "engine-tree regression", false},
		{"engine-tree churn (base renders the engine's tree correctly, head's bytes differ)", "engine-tree churn", true},
		{"head panics (recovered or not)", "head panic", false},
		{"head panics in the gate's re-read of a refused write", "head panic in the gate's re-read", false},
		{"lost fixed points (base reads the markdown as the engine and writes it back as read, head does not)", "lost fixed point", true},
		{"newly refused by the writer (base stores, head refuses the rendering it would store)", "newly refused by the writer", false},
		{"engine readings Go's schema refuses (FromJSON cannot hold what the engine read)", "engine reading Go's schema refuses", false},
		{"read-only engine readings Go's schema refuses", "read-only engine reading Go's schema refuses", false},
		{"editing engine refusals not listed in engine-exceptions.json", editingRefusal, false},
		{"read-only engine refusals not listed in engine-exceptions.json", readOnlyRefusal, false},
		{"engine readings missing", "engine reading missing", false},
		{"head stores as the editing engine reads, and the editing engine reads its render back otherwise", renderReadBack, false},
		{"Go reads engine_render back, and the editing engine reads it otherwise", engineRenderReadBack, false},
		{"display readings unlike the read-only engine's (the head alone, block ids ignored)", displayGate, false},
		{"version readings unlike the editing engine's (the head alone, block ids ignored)", versionGate, false},
	}
	for _, line := range gates {
		if renderingReported && line.rendering {
			reportCount(line.label, line.key)
			continue
		}
		count := counts[line.key]
		fmt.Fprintf(&summary, "GATE %-86s %d\n", line.label, count)
		if count > 0 {
			t.Errorf("%d %s: %q; each one's readings are in %s", count, line.key, flaggedIDs[line.key], os.Getenv("PMDOC_DIFF_REPORT"))
		}
	}
	counts["listed in the head's engine-exceptions.json"] = exceptions[1].reported
	counts["listed in the base's engine-exceptions.json"] = exceptions[0].reported
	for _, line := range []struct{ label, key string }{
		{"refused by the writer (head reads it as the engine, and refuses the rendering it would store)", "refused by the writer"},
		{"newly refused (base stores, head does not, other than newly refused by the writer)", "newly refused"},
		{"engine exceptions the head's engine-exceptions.json lists (inputs, head renderings, read-backs)", "listed in the head's engine-exceptions.json"},
		{"engine exceptions the base's engine-exceptions.json lists (base renderings)", "listed in the base's engine-exceptions.json"},
	} {
		reportCount(line.label, line.key)
	}
	// Each stale entry of the base's file, named on its line.
	fmt.Fprintf(&summary, "REPORTED %-82s %d", "stale entries of the base's engine-exceptions.json (base renderings it lists that no longer refuse, or refuse with another text)", counts[staleBaseEntry])
	if names := flaggedIDs[staleBaseEntry]; len(names) > 0 {
		fmt.Fprintf(&summary, " %q", names)
	}
	summary.WriteString("\n")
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

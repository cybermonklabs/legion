package pmdoc

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
)

// TestLoneCRCompatibility reads every text of this package's fixtures and corpora, the CR LF rows,
// the fallback rows and each text of loneCRCases with its lone CRs and with them taken out, with
// each reader of loneCRReaders, and holds a revision's readings to another's through a baseline
// file. It uses only what the package held before lone CRs ended lines, so the same file runs at
// both revisions:
//
//	PMDOC_LONE_CR_BASELINE_OUT=<file> writes one JSON line per text: its id, the SHA-256 of its
//	bytes, whether it holds a lone CR, and each reader's reading (tree with its block ids, offsets,
//	refusal by the errors it is and its text), as String writes it out.
//	PMDOC_LONE_CR_BASELINE=<file> compares this revision's readings with that file's: a text with
//	no lone CR reads the same, reading for reading; a text holding a lone CR that a reader takes
//	there is taken here; and where this revision refuses such a text's line-feed reading, it reads
//	the text as the file's revision did.
//
// Either, both or neither may be set. With neither, it holds what one revision can show: each text
// reads alike in the readers that share a parse - Parse and ParseWithSourceStarts, but for the
// U+FEFF a text may start with (loneCRReadersDisagree), ParseRendering and
// ParseRenderingWithBlockIDs, and RenderingOutline's refusal and ParseRendering's - and each CR LF
// row's blocks start where its stored bytes place them.
func TestLoneCRCompatibility(t *testing.T) {
	t.Cleanup(func() { SetBlockIDGenerator(nil) })
	inputs := loneCRCompatibilityInputs(t)
	readers := loneCRReaders()
	var baseline map[string]loneCRObservation
	if path := os.Getenv(loneCRBaselineVariable); path != "" {
		baseline = readLoneCRBaseline(t, path)
	}
	var out *bufio.Writer
	if path := os.Getenv(loneCRBaselineOutVariable); path != "" {
		file, err := os.Create(path)
		if err != nil {
			t.Fatalf("%s: %v", loneCRBaselineOutVariable, err)
		}
		out = bufio.NewWriterSize(file, 1<<20)
		defer func() {
			if err := out.Flush(); err != nil {
				t.Errorf("%s: %v", path, err)
			}
			if err := file.Close(); err != nil {
				t.Errorf("%s: %v", path, err)
			}
			t.Logf("wrote the readings of %d texts to %s", len(inputs), path)
		}()
	}
	record := out != nil || baseline != nil
	var failures loneCRFailures
	seen := make(map[string]bool, len(inputs))
	withLoneCR, withCRLF := 0, 0
	compared, withoutLoneCRCompared, takenThere, fallbacks := 0, 0, 0, 0
	for _, input := range inputs {
		seen[input.id] = true
		observation := loneCRObservation{ID: input.id, SHA256: loneCRDigest(input.markdown), LoneCR: holdsLoneCR(input.markdown)}
		readings := make(map[string]loneCRReading, len(readers))
		for _, reader := range readers {
			reading := reader.of(input.markdown)
			readings[reader.name] = reading
			if record {
				observation.Readings = append(observation.Readings, loneCRObserved{Reader: reader.name, Refused: reading.refused(), Reading: reading.String()})
			}
		}
		switch {
		case observation.LoneCR:
			withLoneCR++
		case strings.Contains(input.markdown, "\r\n"):
			withCRLF++
		}
		if why := loneCRReadersDisagree(input.markdown, readings); why != "" {
			failures.add("readers that share a parse read a text otherwise", input.id+": "+why)
		}
		if out != nil {
			line, err := json.Marshal(observation)
			if err != nil {
				t.Fatalf("%s: %v", input.id, err)
			}
			out.Write(append(line, '\n'))
		}
		base, ok := baseline[input.id]
		if !ok {
			continue
		}
		compared++
		if base.SHA256 != observation.SHA256 {
			failures.add("a text differs from the baseline's text of its id", input.id)
			continue
		}
		if len(base.Readings) != len(observation.Readings) {
			t.Fatalf("the baseline reads %s with %d readers, this revision with %d", input.id, len(base.Readings), len(observation.Readings))
		}
		if !observation.LoneCR {
			withoutLoneCRCompared++
		}
		for index, here := range observation.Readings {
			there := base.Readings[index]
			if there.Reader != here.Reader {
				t.Fatalf("the baseline's reader %d is %s, this revision's %s", index, there.Reader, here.Reader)
			}
			if !observation.LoneCR {
				if here.Reading != there.Reading {
					failures.add(here.Reader+": a text holding no lone CR reads otherwise than in the baseline", loneCRChange(input.id, there, here))
				}
				continue
			}
			if there.Refused {
				continue
			}
			takenThere++
			if here.Refused {
				failures.add(here.Reader+": a text holding a lone CR the baseline's revision takes is refused", loneCRChange(input.id, there, here))
				continue
			}
			if readers[index].of(loneCRAsLineFeed(input.markdown)).refused() {
				fallbacks++
				if here.Reading != there.Reading {
					failures.add(here.Reader+": a text holding a lone CR whose line-feed reading it refuses reads otherwise than in the baseline", loneCRChange(input.id, there, here))
				}
			}
		}
	}

	starts := loneCRReaderNamed(t, "ParseWithSourceStarts")
	for _, row := range crlfRows {
		if reading := starts.of(row.markdown); reading.refused() || !slices.Equal(reading.starts, row.starts) {
			failures.add("a CR LF row's blocks start elsewhere than its stored bytes place them",
				fmt.Sprintf("%q: %s, want starts %v", row.markdown, loneCRClip(reading.String()), row.starts))
		}
	}

	t.Logf("%d texts read: %d hold a lone CR, %d of the others a CR LF", len(inputs), withLoneCR, withCRLF)
	if baseline != nil {
		onlyThere := 0
		for id := range baseline {
			if !seen[id] {
				onlyThere++
			}
		}
		t.Logf("against %s: %d texts compared, %d of them holding no lone CR; %d readings of a text holding a lone CR the baseline's revision takes, %d of them whose line-feed reading this revision refuses; %d texts only here, %d only in the baseline",
			os.Getenv(loneCRBaselineVariable), compared, withoutLoneCRCompared, takenThere, fallbacks, len(inputs)-compared, onlyThere)
		if compared != len(inputs) || onlyThere != 0 {
			t.Fatalf("the input sets differ: %d texts only here, %d only in the baseline", len(inputs)-compared, onlyThere)
		}
	}
	failures.report(t)
}

const (
	loneCRBaselineOutVariable = "PMDOC_LONE_CR_BASELINE_OUT"
	loneCRBaselineVariable    = "PMDOC_LONE_CR_BASELINE"
)

// loneCRObservation is one line of a baseline file: one text and what each reader read it as.
type loneCRObservation struct {
	ID       string           `json:"id"`
	SHA256   string           `json:"sha256"`
	LoneCR   bool             `json:"lone_cr"`
	Readings []loneCRObserved `json:"readings"`
}

// loneCRObserved is one reader's reading of a text, written out (loneCRReading.String).
type loneCRObserved struct {
	Reader  string `json:"reader"`
	Refused bool   `json:"refused"`
	Reading string `json:"reading"`
}

type loneCRInput struct{ id, markdown string }

// loneCRCompatibilityInputs is every text TestLoneCRCompatibility reads, each under an id of its
// own: the fixtures, the documents of testdata/corpus, corpus-errors and corpus-display, the CR LF
// rows, the fallback rows that spend little, and each text of loneCRCases with its lone CRs and
// with them taken out.
func loneCRCompatibilityInputs(t *testing.T) []loneCRInput {
	t.Helper()
	var inputs []loneCRInput
	counts := map[string]int{}
	add := func(id, markdown string) {
		counts[id]++
		if counts[id] > 1 {
			id = fmt.Sprintf("%s #%d", id, counts[id])
		}
		inputs = append(inputs, loneCRInput{id: id, markdown: markdown})
	}
	for _, fx := range loadFixtures(t) {
		add("fixture:"+fx.Name, fx.Markdown)
	}
	for _, corpus := range []string{"corpus", "corpus-errors", "corpus-display"} {
		paths, err := filepath.Glob(filepath.Join("testdata", corpus, "*.md"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("testdata/%s: %d documents, %v", corpus, len(paths), err)
		}
		for _, path := range paths {
			markdown, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			add(corpus+":"+filepath.Base(path), string(markdown))
		}
	}
	for _, row := range crlfRows {
		add("crlf:"+row.name, row.markdown)
	}
	for _, row := range loneCRFallbackRows() {
		if row.spends == "" {
			add("fallback:"+row.name, row.markdown)
		}
	}
	for _, c := range loneCRCases() {
		add("lone-cr:"+c.name, c.markdown)
		add("without-lone-cr:"+c.name, withoutLoneCRs(c.markdown))
	}
	return inputs
}

func loneCRDigest(markdown string) string {
	sum := sha256.Sum256([]byte(markdown))
	return hex.EncodeToString(sum[:])
}

// loneCRReadersDisagree is how readings of markdown, by reader name, part where two readers share
// one parse: Parse and ParseWithSourceStarts read one tree, ParseRendering and
// ParseRenderingWithBlockIDs read one tree, and RenderingOutline refuses what ParseRendering
// refuses, as it refuses it. ParseWithSourceStarts reads a U+FEFF markdown starts with as text,
// where Parse drops it as a byte order mark, so the tree of such a text is held to Parse's own
// parse of it with the mark kept (keepLeadingMark). It is "" where they agree.
func loneCRReadersDisagree(markdown string, readings map[string]loneCRReading) string {
	parse := readings["Parse"]
	if strings.HasPrefix(markdown, plain.ByteOrderMark) {
		parse = loneCRReader{name: "Parse, the mark kept", read: func(markdown string) loneCRReading {
			SetBlockIDGenerator(counterBlockIDs())
			tree, err := parseStamped(markdown, keepLeadingMark, NewWriteBudget())
			return loneCRReading{tree: tree, err: err}
		}}.of(markdown)
	}
	switch {
	case !loneCRSameTree(parse, readings["ParseWithSourceStarts"]):
		return "Parse and ParseWithSourceStarts read it otherwise"
	case !loneCRSameTree(readings["ParseRendering"], readings["ParseRenderingWithBlockIDs"]):
		return "ParseRendering and ParseRenderingWithBlockIDs read it otherwise"
	case loneCRRefusal(readings["ParseRendering"]) != loneCRRefusal(readings["RenderingOutline"]):
		return fmt.Sprintf("ParseRendering answers %q and RenderingOutline %q",
			loneCRRefusal(readings["ParseRendering"]), loneCRRefusal(readings["RenderingOutline"]))
	}
	return ""
}

// loneCRSameTree reports whether two readings refuse alike or read one tree with the same block ids.
func loneCRSameTree(a, b loneCRReading) bool {
	if loneCRRefusal(a) != loneCRRefusal(b) || (a.tree == nil) != (b.tree == nil) {
		return false
	}
	return a.tree == nil || a.tree.EqualWithBlockIDs(b.tree)
}

func loneCRRefusal(reading loneCRReading) string {
	if reading.err == nil {
		return ""
	}
	return reading.err.Error()
}

func loneCRChange(id string, there, here loneCRObserved) string {
	what := ""
	if there.Refused && here.Refused {
		what = " (both refuse it)"
	}
	return fmt.Sprintf("%s%s\n    baseline:      %s\n    this revision: %s", id, what, loneCRClip(there.Reading), loneCRClip(here.Reading))
}

func readLoneCRBaseline(t *testing.T, path string) map[string]loneCRObservation {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("%s: %v", loneCRBaselineVariable, err)
	}
	defer file.Close()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<20), 1<<30)
	observations := map[string]loneCRObservation{}
	for scanner.Scan() {
		var observation loneCRObservation
		if err := json.Unmarshal(scanner.Bytes(), &observation); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		observations[observation.ID] = observation
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if len(observations) == 0 {
		t.Fatalf("%s holds no reading", path)
	}
	return observations
}

// loneCRFailures counts each kind of failure and keeps the first few of each, so a run that fails
// on thousands of texts says how many and shows a handful.
type loneCRFailures struct {
	kinds    []string
	counts   map[string]int
	examples map[string][]string
}

func (f *loneCRFailures) add(kind, example string) {
	if f.counts == nil {
		f.counts, f.examples = map[string]int{}, map[string][]string{}
	}
	if f.counts[kind] == 0 {
		f.kinds = append(f.kinds, kind)
	}
	f.counts[kind]++
	if len(f.examples[kind]) < loneCRExamples {
		f.examples[kind] = append(f.examples[kind], example)
	}
}

func (f *loneCRFailures) report(t *testing.T) {
	t.Helper()
	for _, kind := range f.kinds {
		t.Errorf("%s: %d; the first %d:\n%s", kind, f.counts[kind], len(f.examples[kind]), strings.Join(f.examples[kind], "\n"))
	}
}

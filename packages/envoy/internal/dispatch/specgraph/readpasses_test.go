package specgraph

// Each pass that INFRA-9347 cut out of the reader gives what the pass gave before: these tests
// compare the reader with the copies of oldread_test.go, at the edges of each rule and over every
// spec file of the repository.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"gopkg.in/yaml.v3"
)

// edgeTexts are texts at the edges of the rules of the reader: each line break of YAML 1.1 and the
// parts of its bytes, NUL, tab, empty lines and texts, bytes that are not UTF-8, byte order marks,
// spaces at the ends, ": ", " #", quotes and text out of ASCII.
var edgeTexts = []string{
	"", "a", "\n", "\r", "\r\n", "\n\r", "\r\r\n", "\n\n", "\u0085", "\u2028", "\u2029",
	"\u2027", "\u202a", "\u0084", "\u0086", "\u00a0", "\u2026", "\u201c",
	"\xc2", "\xe2", "\xe2\x80", "\xc2\xc2\x85", "\xe2\xe2\x80\xa8", "\xe2\x80\xe2\x80\xa9", "\xe2\x80\xa8\xa8", "\x85", "\xa8", "\x80\xa8",
	"\x00", "a\x00b", "\t", "a\tb", "\ufeff", "\ufeffa\n", "\xff", "\xfe\xff", "\xff\xfe",
	" lead", "trail ", " ", "a: b", "a:", "a #b", "a#b", "'q'", `"q"`, `a "q" b`, "café", "emoji \U0001F600", "\xe9",
	"line\n\nline\n", "a\u2028b\u2029c\u0085d\r\ne\rf\ng", "\r\n\r\n",
}

// edgePieces are the parts that the tests build texts of.
var edgePieces = []string{
	"\r", "\n", "\r\n", "\xc2", "\x85", "\xe2", "\x80", "\xa8", "\xa9", "\u0085", "\u2028", "\u2029",
	"a", "Z", " ", "\x00", "\t", "\xff", "\xfe", "é", ":", "#", "'", `"`, "\ufeff", "\U0001F600",
}

func randomText(rng *rand.Rand, pieces []string, n int) string {
	var b strings.Builder
	for range n {
		b.WriteString(pieces[rng.IntN(len(pieces))])
	}
	return b.String()
}

func edgeAndRandomTexts(seed uint64, pieces []string, count, longest int) []string {
	rng := rand.New(rand.NewPCG(9347, seed))
	texts := slices.Clone(edgeTexts)
	for range count {
		texts = append(texts, randomText(rng, pieces, rng.IntN(longest+1)))
	}
	return texts
}

func TestLineStartsGivesWhatTheTestOfEachByteGave(t *testing.T) {
	t.Parallel()
	texts := edgeAndRandomTexts(1, edgePieces, 20000, 40)
	texts = append(texts, strings.Repeat("a", 1<<16)+"\r\n"+strings.Repeat("\xe2\x80", 100)+"\u2029\xc2"+strings.Repeat("\xc2", 50)+"\x85")
	breaks := map[string]int{}
	for _, text := range texts {
		data := []byte(text)
		if got, want := lineStarts(data), oldLineStarts(data); !slices.Equal(got, want) {
			t.Fatalf("lineStarts(%q) = %v, want %v", text, got, want)
		}
		if got, want := textLines(text), oldTextLines(text); !slices.Equal(got, want) {
			t.Fatalf("textLines(%q) = %q, want %q", text, got, want)
		}
		if got, want := refusedLine(data), oldRefusedLine(data); got != want {
			t.Fatalf("refusedLine(%q) = %d, want %d", text, got, want)
		}
		for _, lineBreak := range []string{"\r\n", "\r", "\n", "\u0085", "\u2028", "\u2029"} {
			if strings.Contains(text, lineBreak) {
				breaks[lineBreak]++
			}
		}
	}
	for _, lineBreak := range []string{"\r\n", "\r", "\n", "\u0085", "\u2028", "\u2029"} {
		if breaks[lineBreak] < 1000 {
			t.Errorf("%d texts hold %q, want 1,000 or more", breaks[lineBreak], lineBreak)
		}
	}
}

func TestQuotedScalarGivesWhatContainsAnyGave(t *testing.T) {
	t.Parallel()
	pieces := append(slices.Clone(edgePieces), "yes", "null", "1", ".5", "2026-11-16", "-", "x", "\xe2\x80")
	texts := append(edgeAndRandomTexts(2, pieces, 20000, 6), "yes", "2026-11-16", "1.5", "a\u2028", "\u2029b")
	var quoted int
	for _, text := range texts {
		got, want := quotedScalar(text), oldQuotedScalar(text)
		if got != want {
			t.Fatalf("quotedScalar(%q) = %t, want %t", text, got, want)
		}
		if got {
			quoted++
		}
	}
	if quoted < 1000 || len(texts)-quoted < 1000 {
		t.Errorf("%d texts quoted and %d plain, want 1,000 or more of each", quoted, len(texts)-quoted)
	}
}

func TestTheLinePatternMatchesWhereGoRegexpMatches(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(linePattern)
	line, err := schemaRegexp(linePattern)
	if err != nil {
		t.Fatal(err)
	}
	if _, own := line.(lineRegexp); !own {
		t.Fatalf("schemaRegexp(%q) is a %T, want lineRegexp", linePattern, line)
	}
	if line.String() != re.String() {
		t.Fatalf("lineRegexp.String() = %q, want %q", line.String(), re.String())
	}
	var matched int
	for _, text := range edgeAndRandomTexts(3, edgePieces, 20000, 12) {
		got, want := line.MatchString(text), re.MatchString(text)
		if got != want {
			t.Fatalf("lineRegexp.MatchString(%q) = %t, want %t", text, got, want)
		}
		if got {
			matched++
		}
	}
	if matched < 1000 || 20000-matched < 1000 {
		t.Errorf("%d texts match, want 1,000 or more that match and that do not", matched)
	}
}

func TestEachPatternOfTheSchemaCompilesAsBefore(t *testing.T) {
	t.Parallel()
	var doc any
	if err := json.Unmarshal(schemaJSON, &doc); err != nil {
		t.Fatal(err)
	}
	var patterns []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for key, item := range v {
				if text, ok := item.(string); ok && key == "pattern" {
					patterns = append(patterns, text)
				}
				if key == "patternProperties" {
					if object, ok := item.(map[string]any); ok {
						patterns = append(patterns, slices.Collect(maps.Keys(object))...)
					}
				}
				walk(item)
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(doc)
	if !slices.Contains(patterns, linePattern) {
		t.Fatalf("the schema's patterns are %q, and linePattern %q is none of them", patterns, linePattern)
	}
	for _, pattern := range patterns {
		got, err := schemaRegexp(pattern)
		want, wantErr := regexp.Compile(pattern)
		if err != nil || wantErr != nil || got.String() != want.String() {
			t.Errorf("the pattern %q: schemaRegexp gives %v, %v; regexp.Compile %v, %v", pattern, got, err, want, wantErr)
		}
	}
	var patternRefusals int
	for _, text := range edgeTexts {
		inst := map[string]any{"type": "term", "id": "a-term", "name": text, "definition": []any{text, "A word."}}
		got, want := schemaRefusals(inst), oldSchemaRefusals(inst)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("the schema refuses the name and definition %q with %+v, and before with %+v", text, got, want)
		}
		// The schema lists the refusals of the members of an object in the order of a map.
		err, oldErr := fmt.Sprint(nodeSchema().Validate(inst)), fmt.Sprint(oldNodeSchema().Validate(inst))
		if lines, oldLines := strings.Split(err, "\n"), strings.Split(oldErr, "\n"); !slices.Equal(slices.Sorted(slices.Values(lines)), slices.Sorted(slices.Values(oldLines))) {
			t.Errorf("the name and definition %q: the schema gives %s, and before %s", text, err, oldErr)
		}
		for _, r := range got {
			if strings.Contains(r.detail, "does not match pattern") {
				patternRefusals++
			}
		}
	}
	if patternRefusals == 0 {
		t.Error("the schema refuses no line of edgeTexts by its pattern")
	}
}

// yamlValueTexts are documents whose values yaml.v3 decodes to each type that it gives.
var yamlValueTexts = []string{
	"a: 1", "a: -1", "a: 0x10", "a: 0o17", "a: 1_000", "a: 18446744073709551615", "a: -9223372036854775808", "a: 9223372036854775808",
	"a: 1.5", "a: -0.0", "a: 1e21", "a: 1e400", "a: .inf", "a: .nan", "a: 5e-324",
	"a: true", "a: False", "a: yes", "a: ~", "a: null", "a:", "a: []", "a: {}", "[]", "{}", "~", "plain text", "12",
	"a: 2026-11-16", "a: 2026-1-2", "a: 2026-11-16T10:00:00.123456789+05:30", "a: 2026-11-16 10:00:00", "a: 10000-01-01",
	"a: !!binary /w==", "a: !!binary aGk=", "!!binary /w==: x", "a: !!str 12", "a: !!float 1",
	`a: "\u2028\u2029\x85\t\x01"`, `a: "<&>"`, `a: "\\\""`, "a: café", "a: \"\\U0001F600\"", `a: "\0"`, "a: ' lead'",
	"id: x\ntype: term", "ID: x\nTYPE: term", "Id: x\nType: term", "iD: x\nid: y", "id: 12\ntype: term", "id: [x]\ntype: [term]",
	"id: {a: b}\ntype: 5", "id: true\ntype: null", "id: !!binary /w==\ntype: term", "id: 2026-11-16\ntype: term", "id: ''\ntype: ''",
	"1: x", "[a]: b", "a: {b: {c: [d, [e, {f: g}]]}}", "a: [1, two, 3.0, true, ~]", "<<: {a: b}\nc: d", "a: &x [1]\nb: *x",
	strings.Repeat("[", 150) + strings.Repeat("]", 150), "a: " + strings.Repeat("[", 99) + "x" + strings.Repeat("]", 99),
}

func randomYAMLValue(rng *rand.Rand, depth int) any {
	keys := []string{"id", "type", "ID", "Id", "TYPE", "Type", "a", "a\u2028", "é", "<&>", "", " ", "\"\\", "x\x00y"}
	texts := slices.Concat(edgeTexts, []string{"term", "check", "work-unit", strings.Repeat("ab ", 30)})
	switch k := rng.IntN(13); {
	case depth < 4 && k < 3:
		m := map[string]any{}
		for range rng.IntN(5) {
			m[keys[rng.IntN(len(keys))]] = randomYAMLValue(rng, depth+1)
		}
		return m
	case depth < 4 && k < 5:
		s := make([]any, rng.IntN(5))
		for i := range s {
			s[i] = randomYAMLValue(rng, depth+1)
		}
		return s
	case k == 5:
		return rng.IntN(2) == 0
	case k == 6:
		return int(rng.Int64()) >> rng.IntN(64)
	case k == 7:
		return []float64{0, math.Copysign(0, -1), 1.5, 1e21, 1e-7, 123456789, math.MaxFloat64, 5e-324, -2.5e-300}[rng.IntN(9)]
	case k == 8:
		return []any{uint64(math.MaxUint64 - rng.Uint64N(10)), int64(math.MinInt64), int64(rng.Int64())}[rng.IntN(3)]
	case k == 9:
		zone := time.FixedZone("", (rng.IntN(48)-24)*1800)
		return time.Date(1+rng.IntN(9998), time.Month(1+rng.IntN(12)), 1+rng.IntN(28), rng.IntN(24), rng.IntN(60), rng.IntN(60), rng.IntN(1e9), zone)
	case k >= 10 && k <= 11:
		return nil
	}
	return texts[rng.IntN(len(texts))]
}

func TestTheInstanceOfADocumentIsTheReadOfItsJSONForm(t *testing.T) {
	t.Parallel()
	var values []any
	for _, text := range yamlValueTexts {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte(text), &node); err != nil {
			continue
		}
		var value any
		if err := node.Decode(&value); err != nil {
			continue
		}
		values = append(values, value)
	}
	rng := rand.New(rand.NewPCG(9347, 4))
	for range 5000 {
		values = append(values, randomYAMLValue(rng, 0))
	}
	var direct, other int
	for _, value := range values {
		js, err := json.Marshal(value)
		if err != nil || !stringKeys(value) {
			continue
		}
		if !directValue(value, 0) {
			other++
			continue
		}
		direct++
		want, err := jsonschema.UnmarshalJSON(strings.NewReader(string(js)))
		if err != nil {
			t.Fatalf("%s: jsonschema.UnmarshalJSON: %v", js, err)
		}
		got, ok := instanceOf(value)
		if !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("instanceOf(%#v) = %#v, %t; want %#v, the read of %s", value, got, ok, want, js)
		}
		if place, null, err := nullPlace(js); place != "" || null || err != nil {
			t.Fatalf("directValue(%#v) holds, and nullPlace(%s) = %q, %t, %v", value, js, place, null, err)
		}
		var head struct {
			ID   string `json:"id,case:strict"`
			Type string `json:"type,case:strict"`
		}
		_ = json.Unmarshal(js, &head)
		if id, typ := memberText(got, "id"), memberText(got, "type"); id != head.ID || typ != head.Type {
			t.Fatalf("%s: the instance gives the id %q and the type %q, and json.Unmarshal %q and %q", js, id, typ, head.ID, head.Type)
		}
	}
	if direct < 1000 || other < 1000 {
		t.Errorf("%d values that directValue takes and %d that it does not, want 1,000 or more of each", direct, other)
	}
}

func TestPrintsAsIsHoldsOnlyWhereThePrintIsTheFile(t *testing.T) {
	t.Parallel()
	if padding := paddingFile(t, 0, notes.MaxFileSize); !plainVerbatim(strings.TrimSuffix(padding[strings.LastIndex(padding, "  - ")+4:], "\n")) {
		t.Fatal("control: plainVerbatim refuses the line of a padding file")
	}
	const firsts = "yntfoNYTFOabqzAQZ"
	const rest = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789      ::##--,,??[]{}''\"\"!&*|>%@`\\.~"
	risky := []string{"\t", "\x7f", "é", "\u2028"}
	var plain, other, asIs, printed atomic.Int64
	t.Run("texts", func(t *testing.T) {
		for part := range 6 {
			t.Run(fmt.Sprintf("part %d", part), func(t *testing.T) {
				t.Parallel()
				rng := rand.New(rand.NewPCG(9347, 5+uint64(part)))
				for range 500 {
					b := []byte{firsts[rng.IntN(len(firsts))]}
					for n := 64 + rng.IntN(33); len(b) < n; {
						if rng.IntN(150) == 0 {
							b = append(b, risky[rng.IntN(len(risky))]...)
							continue
						}
						b = append(b, rest[rng.IntN(len(rest))])
					}
					v := string(b)
					if !plainVerbatim(v) {
						other.Add(1)
						continue
					}
					plain.Add(1)
					check := Check{ID: "a-check", Serves: "a-statement", Subject: SubjectCode, Procedure: ProcedureAgent, Claim: v,
						ProcedureText: "An agent reads it.", FailingExample: "A file."}
					quotedCheck := check
					quotedCheck.ProcedureText = "null"
					program := check
					program.Claim, program.Procedure, program.Test = "It runs.", ProcedureProgram, &Test{Runner: "go", Selector: v, Job: "go-checks"}
					for _, row := range []struct {
						node Node
						line string
					}{
						{Term{ID: "a-term", Name: "a term", Definition: v}, "\n  - " + v + "\n"},
						{Term{ID: "a-term", Name: "yes", Definition: v + "\n" + v}, "\n  - " + v + "\n  - " + v + "\n"},
						{check, "\nclaim: " + v + "\n"},
						{quotedCheck, "\nclaim: " + v + "\n"},
						{program, "\n  selector: " + v + "\n"},
					} {
						document, err := printNode(row.node)
						if err != nil {
							t.Fatalf("printNode(%+v): %v", row.node, err)
						}
						if !strings.Contains(document, row.line) {
							t.Fatalf("printNode(%+v) = %q, which does not hold %q plain as it is", row.node, document, v)
						}
						for _, data := range []string{
							document,
							strings.Replace(document, v, "'"+v+"'", 1),
							strings.Replace(document, v, `"`+v+`"`, 1),
							strings.Replace(document, v, v+" ", 1),
							strings.Replace(document, v, v[:len(v)-1], 1),
							strings.Replace(document, v, v+"x", 1),
							strings.Replace(document, v, v+" # x", 1),
							document + document,
							strings.TrimSuffix(document, "\n"),
						} {
							got := printsAsIs([]byte(data), []Node{row.node})
							want := oldFirstUnprinted([]byte(data), []Node{row.node}, []int{1})
							if got != reflect.DeepEqual(want, unprinted{}) {
								t.Fatalf("printsAsIs(%q, %+v) = %t, and the print gives %+v", data, row.node, got, want)
							}
							if data == document && !got {
								t.Fatalf("printsAsIs gives false for the print %q of %+v", data, row.node)
							}
							if got {
								asIs.Add(1)
							}
							printed.Add(1)
						}
					}
				}
			})
		}
	})
	t.Logf("%d texts that plainVerbatim takes, %d that it refuses; printsAsIs holds for %d of %d files", plain.Load(), other.Load(), asIs.Load(), printed.Load())
	if plain.Load() < 1000 || other.Load() < 100 {
		t.Errorf("%d texts that plainVerbatim takes and %d that it refuses, want 1,000 and 100 or more", plain.Load(), other.Load())
	}
}

// paddingFile is the file of specPaddingFile in api/tests/checks/spec_results_test.go: a term of
// size bytes whose definition is one line of the letter a.
func paddingFile(t *testing.T, n, size int) string {
	t.Helper()
	term := Term{ID: fmt.Sprintf("padding-term%04d", n), Name: "padding", Definition: "a"}
	shortest, err := term.Print()
	if err != nil || size < len(shortest) {
		t.Fatalf("a padding file of %d bytes: the shortest is %d bytes (%v)", size, len(shortest), err)
	}
	prefix, ok := strings.CutSuffix(shortest, "definition:\n  - a\n")
	if !ok {
		t.Fatalf("the padding term's print %q does not end in its definition", shortest)
	}
	return prefix + "definition:\n  - " + strings.Repeat("a", size-len(shortest)+1) + "\n"
}

// canonicalFiles are files that the printer writes: each node of each kind, texts long enough for
// printsAsIs to stand in for, and the quoted form of the printer.
func canonicalFiles(t *testing.T) map[string][]byte {
	t.Helper()
	long := "A message that the listener stores before a restart reaches its session after the restart, once."
	return map[string][]byte{
		"all-kinds.yaml":  specFile(t, allKinds()...),
		"hard-texts.yaml": specFile(t, hardTextsTerm),
		"term.yaml":       []byte("---\ntype: term\nid: work-unit\nname: work unit\ndefinition:\n  - A work unit is work.\n"),
		"long-term.yaml":  specFile(t, Term{ID: "long-term", Name: "yes", Definition: long + "\n" + long}),
		"long.yaml": specFile(t,
			Check{ID: "a-long-check", Serves: "a-statement", Subject: SubjectCode, Procedure: ProcedureProgram, Claim: long,
				ProcedureText: long, FailingExample: "No.", Test: &Test{Runner: "go", Selector: long, Job: "go-checks"}, TimeLimit: time.Hour},
			Statement{ID: "a-statement", Kind: KindBehavior, Text: long, Serves: []string{long, "b"}, About: []string{"a"}},
			Component{ID: "a-component", Name: long, Purpose: long, Interface: true, Joins: []string{long, "x"}},
		),
		"padding-4k.yaml": []byte(paddingFile(t, 7, 4096)),
	}
}

// mutatedFiles gives files near the canonical files: for term.yaml and long-term.yaml each edge
// text at the start and the end of each line and after each ": " and "- "; for each file random
// changes of one byte, and changes of quotes, order, spaces, comments, documents and line ends.
func mutatedFiles(t *testing.T, canonical map[string][]byte) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	add := func(name string, text string) { files[fmt.Sprintf("%s-%d.yaml", name, len(files))] = []byte(text) }
	rng := rand.New(rand.NewPCG(9347, 7))
	bytePieces := []byte{' ', 'x', '\'', '"', ':', '#', '-', '\t', '\n', '\r', 0x00, 0xc2, 0x85, 0xe2, 0xff, '{', '[', '&', '*', '!', '|', '>'}
	for _, name := range slices.Sorted(maps.Keys(canonical)) {
		text := string(canonical[name])
		if name == "term.yaml" || name == "long-term.yaml" {
			for at := range len(text) + 1 {
				if at > 0 && text[at-1] != '\n' && (at == len(text) || text[at] != '\n') &&
					!strings.HasSuffix(text[:at], ": ") && !strings.HasSuffix(text[:at], "- ") {
					continue
				}
				for _, piece := range append(slices.Clone(edgeTexts), "---\n", "...\n", "~", "null", "yes", "  ", " # x", "# x\n") {
					add(name, text[:at]+piece+text[at:])
				}
			}
		}
		for range min(400, 2*len(text)) {
			at := rng.IntN(len(text))
			c := string(bytePieces[rng.IntN(len(bytePieces))])
			switch rng.IntN(3) {
			case 0:
				add(name, text[:at]+c+text[at:])
			case 1:
				add(name, text[:at]+text[at+1:])
			default:
				add(name, text[:at]+c+text[at+1:])
			}
		}
		lines := strings.SplitAfter(text, "\n")
		for i, line := range lines {
			if i+1 < len(lines) {
				swapped := slices.Clone(lines)
				swapped[i], swapped[i+1] = swapped[i+1], swapped[i]
				add(name, strings.Join(swapped, ""))
			}
			line = strings.TrimSuffix(line, "\n")
			key, value, found := strings.Cut(line, ": ")
			prefix := key + ": "
			if item := strings.Index(line, "- "); item >= 0 && strings.TrimSpace(line[:item]) == "" {
				prefix, value, found = line[:item+2], line[item+2:], true
			}
			if !found {
				continue
			}
			for _, changed := range []string{
				prefix + "'" + value + "'", prefix + `"` + value + `"`, prefix + " " + value, prefix + value + " ",
				prefix + value + " # x", " " + line, prefix + "|-\n    " + value, prefix + ">-\n    " + value, prefix + "&a " + value,
			} {
				add(name, strings.Join(lines[:i], "")+changed+"\n"+strings.Join(lines[i+1:], ""))
			}
		}
		add(name, "\ufeff"+text)
		add(name, strings.ReplaceAll(text, "\n", "\r\n"))
		add(name, strings.TrimPrefix(text, "---\n"))
		add(name, text+text)
		add(name, "# a comment\n"+text)
		add(name, text+"...\n")
	}
	return files
}

// specCorpus is each spec file of the spec testdata: that of specgraph and that of spec-check.
// testdata/nodes/models-check.yaml holds the shapes of .dispatch/spec, the directory that
// specresults.Dir names, that no other file of testdata holds, so that an edit of the
// repository's spec runs no test of this package.
func specCorpus(t *testing.T) map[string][]byte {
	t.Helper()
	files := map[string][]byte{}
	for _, dir := range []string{"testdata", "../../../cmd/spec-check/testdata"} {
		err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, FileSuffix) {
				return err
			}
			data, err := os.ReadFile(path)
			files[path] = data
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(files) < 50 {
		t.Fatalf("the corpus holds %d files, want 50 or more: %q", len(files), slices.Sorted(maps.Keys(files)))
	}
	return files
}

// brief cuts the print of a value of a test's error to a few kilobytes: a document of a padding
// file is a mebibyte.
func brief(v any) string {
	s := fmt.Sprintf("%+v", v)
	if len(s) > 4000 {
		s = s[:2000] + "…" + s[len(s)-2000:]
	}
	return s
}

// readAsBefore fails t unless readFile and firstUnprinted give for data what they gave before, and
// gives whether printsAsIs holds for data.
func readAsBefore(t *testing.T, name string, data []byte) (asIs bool) {
	t.Helper()
	documents, problems, uncounted := readFile(name, data)
	oldDocuments, oldProblems, oldUncounted := oldReadFile(name, data)
	if !reflect.DeepEqual(documents, oldDocuments) || !reflect.DeepEqual(problems, oldProblems) || uncounted != oldUncounted {
		t.Errorf("%s (%q): readFile gives\n%s\n%s\n%q\nand before\n%s\n%s\n%q", name, Cut(string(data)),
			brief(documents), brief(problems), uncounted, brief(oldDocuments), brief(oldProblems), oldUncounted)
	}
	read, _, _ := readDocuments(name, data)
	var nodes []Node
	var lines []int
	for _, d := range read {
		if d.data == nil {
			continue
		}
		if node, _ := readNode(name, d); node != nil {
			nodes, lines = append(nodes, node), append(lines, d.line)
		}
	}
	got, want := firstUnprinted(data, nodes, lines), oldFirstUnprinted(data, nodes, lines)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s (%q): firstUnprinted gives %s, and before %s", name, Cut(string(data)), brief(got), brief(want))
	}
	asIs = printsAsIs(data, nodes)
	if asIs && !reflect.DeepEqual(want, unprinted{}) {
		t.Errorf("%s (%q): printsAsIs holds, and the print gives %s", name, Cut(string(data)), brief(want))
	}
	return asIs
}

func TestFirstUnprintedGivesWhatThePrintGave(t *testing.T) {
	t.Parallel()
	files := mutatedFiles(t, canonicalFiles(t))
	maps.Copy(files, canonicalFiles(t))
	maps.Copy(files, specCorpus(t))
	names := slices.Sorted(maps.Keys(files))
	var asIs atomic.Int64
	t.Run("files", func(t *testing.T) {
		for start := 0; start < len(names); start += 500 {
			chunk := names[start:min(start+500, len(names))]
			t.Run(fmt.Sprintf("files %d to %d", start, start+len(chunk)-1), func(t *testing.T) {
				t.Parallel()
				for _, name := range chunk {
					if readAsBefore(t, name, files[name]) {
						asIs.Add(1)
					}
				}
			})
		}
	})
	t.Logf("%d files, %d that printsAsIs reads as the print", len(files), asIs.Load())
	if asIs.Load() < 100 || int64(len(files))-asIs.Load() < 1000 {
		t.Errorf("printsAsIs holds for %d of %d files, want 100 or more where it holds and 1,000 or more where it does not", asIs.Load(), len(files))
	}
}

func TestTheReaderReadsEachSpecFileAsBefore(t *testing.T) {
	t.Parallel()
	corpus := specCorpus(t)
	for _, name := range slices.Sorted(maps.Keys(corpus)) {
		readAsBefore(t, name, corpus[name])
	}
	sets := map[string]map[string][]byte{}
	for path, data := range corpus {
		dir, name := filepath.Split(path)
		if sets[dir] == nil {
			sets[dir] = map[string][]byte{}
		}
		sets[dir][name] = data
	}
	// The files that the printer writes, with texts long enough for printsAsIs to stand in for.
	sets["canonical"] = canonicalFiles(t)
	// Two of the 16 files of notes.MaxFileSize bytes of the check of a spec directory at
	// notes.MaxSetSize; the probe of INFRA-9347 timed all 16.
	sets["padding"] = map[string][]byte{}
	for n := range 2 {
		data := []byte(paddingFile(t, n, notes.MaxFileSize))
		sets["padding"][fmt.Sprintf("padding-%02d.yaml", n)] = data
		read, problems, _ := readDocuments("padding.yaml", data)
		if len(read) != 1 || read[0].value == nil || len(problems) != 0 {
			t.Fatalf("a padding file reads as %d documents, problems %+v, and its value is kept: %t; want one document read with no other pass", len(read), problems, len(read) == 1 && read[0].value != nil)
		}
		node, found := readNode("padding.yaml", read[0])
		if node == nil || len(found) != 0 {
			t.Fatalf("a padding file reads as the node %v with the problems %+v, want a term and none", node, found)
		}
		if !printsAsIs(data, []Node{node}) {
			t.Fatal("printsAsIs does not hold for a padding file, which the printer writes")
		}
	}
	var problems int
	for _, dir := range slices.Sorted(maps.Keys(sets)) {
		files := sets[dir]
		layout, found := readLayout(&fileReadCache{bound: fileReadsBound}, files)
		oldLayout, oldFound := oldLayout(files)
		if !reflect.DeepEqual(layout, oldLayout) || !reflect.DeepEqual(found, oldFound) {
			t.Errorf("%s: ReadLayout gives %s, %s; before %s, %s", dir, brief(layout), brief(found), brief(oldLayout), brief(oldFound))
		}
		if dir == "padding" && len(found) != 0 {
			t.Errorf("the padding files read with the problems %+v, want none", found)
		}
		tree, judged := Judge(files, Options{})
		oldTree, oldJudged := oldJudge(files, Options{})
		if !reflect.DeepEqual(tree, oldTree) || !reflect.DeepEqual(judged, oldJudged) {
			t.Errorf("%s: Judge gives %s, %s; before %s, %s", dir, brief(tree), brief(judged), brief(oldTree), brief(oldJudged))
		}
		problems += len(judged)
	}
	if sets["testdata/nodes/"]["models-check.yaml"] == nil || problems == 0 {
		t.Errorf("the sets are %q with %d problems: want testdata/nodes/models-check.yaml among them and a problem of a set of testdata", slices.Sorted(maps.Keys(sets)), problems)
	}
}

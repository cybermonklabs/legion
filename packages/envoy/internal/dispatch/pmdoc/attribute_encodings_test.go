package pmdoc

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/reearth/ygo/crdt"
)

const attributeCapturePath = "testdata/attribute-encodings.json"

// Run this command in a git-archive copy of the base commit.
const attributeCaptureCommand = `cd packages/envoy && PMDOC_CAPTURE_BASE=%s PMDOC_CAPTURE_ENCODINGS="$PWD/internal/dispatch/pmdoc/testdata/attribute-encodings.json" go test -count=1 -run '^TestEveryAttributeEncodingIsTheBases$' ./internal/dispatch/pmdoc/`

// Run this command in a copy of the revision to capture, with the existing fixture. It captures
// again each row PMDOC_CAPTURE_ROWS names, by its name, of any source, as that revision encodes it.
const attributeRecaptureCommand = `cd packages/envoy && GOWORK=off PMDOC_CAPTURE_BASE=%s PMDOC_CAPTURE_ROWS=%s PMDOC_CAPTURE_REASON=%s PMDOC_CAPTURE_ENCODINGS="$PWD/internal/dispatch/pmdoc/testdata/attribute-encodings.json" go test -count=1 -run '^TestEveryAttributeEncodingIsTheBases$' ./internal/dispatch/pmdoc/`

// correctedReference is the class of a row recaptured at a corrected reference: the base and a
// correctness change alone, whose reading of the row no build before the change gives. The class
// keeps such a row apart from the base's rows and ties it to the commit that recorded it.
const correctedReference = "corrected-reference"

// Run this command in a copy of the corrected reference, with this harness and the existing
// fixture. It recaptures the rows PMDOC_CAPTURE_ROWS names as that reference encodes them, and
// marks each with the class.
const attributeCorrectedRecaptureCommand = `cd packages/envoy && GOWORK=off PMDOC_CAPTURE_BASE=%s PMDOC_CAPTURE_CLASS=corrected-reference PMDOC_CAPTURE_ROWS=%s PMDOC_CAPTURE_REASON=%s PMDOC_CAPTURE_ENCODINGS="$PWD/internal/dispatch/pmdoc/testdata/attribute-encodings.json" go test -count=1 -run '^TestEveryAttributeEncodingIsTheBases$' ./internal/dispatch/pmdoc/`

// recaptureCommand is the command a recapture of class records.
func recaptureCommand(class string) string {
	if class == correctedReference {
		return attributeCorrectedRecaptureCommand
	}
	return attributeRecaptureCommand
}

type attributeEncodingCapture struct {
	Command           string                   `json:"command"`
	Base              *string                  `json:"base"`
	RecaptureCommands []string                 `json:"recapture_commands,omitempty"`
	Inputs            []attributeEncodingInput `json:"inputs"`
}

type attributeEncodingRef struct {
	Source string `json:"source"`
	Name   string `json:"name"`
}

type attributeEncodingInput struct {
	attributeEncodingRef
	InputSHA256 string            `json:"input_sha256,omitempty"`
	Fields      map[string]string `json:"fields"`
	CapturedAt  string            `json:"captured_at,omitempty"`
	Reason      string            `json:"reason,omitempty"`
	Class       string            `json:"class,omitempty"`
}

func quoteAttributeCaptureArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func attributeRecaptureRows(class, command, base, reason string) []string {
	// Match the entire command except the quoted row list, including the base and reason.
	prefix, suffix, _ := strings.Cut(fmt.Sprintf(recaptureCommand(class),
		quoteAttributeCaptureArg(base), "\x00", quoteAttributeCaptureArg(reason)), "\x00")
	rows, ok := strings.CutPrefix(command, prefix+"'")
	if !ok {
		return nil
	}
	rows, ok = strings.CutSuffix(rows, "'"+suffix)
	if !ok {
		return nil
	}
	names := strings.ReplaceAll(rows, `'\''`, "'")
	if quoteAttributeCaptureArg(names) != "'"+rows+"'" {
		return nil
	}
	return strings.Split(names, ",")
}

func (capture *attributeEncodingCapture) recordRecapture(class, base, names, reason string) {
	command := fmt.Sprintf(recaptureCommand(class), quoteAttributeCaptureArg(base),
		quoteAttributeCaptureArg(names), quoteAttributeCaptureArg(reason))
	rows := strings.Split(names, ",")
	slices.Sort(rows)
	for i, previous := range capture.RecaptureCommands {
		previousRows := attributeRecaptureRows(class, previous, base, reason)
		slices.Sort(previousRows)
		if slices.Equal(previousRows, rows) {
			capture.RecaptureCommands[i] = command
			return
		}
	}
	capture.RecaptureCommands = append(capture.RecaptureCommands, command)
}

func TestEveryAttributeEncodingIsTheBases(t *testing.T) {
	path := os.Getenv("PMDOC_CAPTURE_ENCODINGS")
	base := os.Getenv("PMDOC_CAPTURE_BASE")
	if path != "" && base == "" {
		t.Fatal("PMDOC_CAPTURE_BASE is required when PMDOC_CAPTURE_ENCODINGS is set")
	}
	names := os.Getenv("PMDOC_CAPTURE_ROWS")
	reason := os.Getenv("PMDOC_CAPTURE_REASON")
	ledgerPath := os.Getenv("PMDOC_CAPTURE_LEDGER")
	class := os.Getenv("PMDOC_CAPTURE_CLASS")
	partial := names != ""
	selected := make(map[string]bool)
	if partial {
		if path == "" || reason == "" {
			t.Fatal("PMDOC_CAPTURE_ROWS requires PMDOC_CAPTURE_ENCODINGS and PMDOC_CAPTURE_REASON")
		}
		for name := range strings.SplitSeq(names, ",") {
			if name == "" || selected[name] {
				t.Fatalf("empty or repeated recapture row %q", name)
			}
			selected[name] = true
		}
	}
	if class != "" && (class != correctedReference || !partial) {
		t.Fatalf("PMDOC_CAPTURE_CLASS %q: the one class is %q, which a recapture of named rows records", class, correctedReference)
	}
	var ledgerGate map[spellingGateKey]spellingGateRow
	if ledgerPath != "" {
		ledgerGate = readSpellingLedgerGate(t, ledgerPath)
	}
	// Full captures are for comparing revisions by hand, not for committing.
	full := path != "" && !partial && os.Getenv("PMDOC_CAPTURE_ENCODINGS_FULL") == "1"
	refs, inputs := attributeWireInputs(t)
	var capture attributeEncodingCapture
	if path != "" && !partial {
		capture.Command = fmt.Sprintf(attributeCaptureCommand, base)
		capture.Base = &base
		for _, ref := range refs {
			capture.Inputs = append(capture.Inputs, attributeEncodingInput{attributeEncodingRef: ref})
		}
	} else {
		if partial {
			readAttributeCaptureJSON(t, path, &capture)
			_, inputs = attributeWireInputs(t)
			capture.recordRecapture(class, base, names, reason)
		} else {
			readAttributeCaptureJSON(t, attributeCapturePath, &capture)
		}
		if capture.Base == nil {
			t.Fatalf("%s is missing its base field", attributeCapturePath)
		}
	}

	var capturedBuilt map[string]bool
	if partial {
		capturedBuilt = make(map[string]bool)
		for _, row := range capture.Inputs {
			if row.Source == "in-memory-ygo" {
				capturedBuilt[row.Name] = true
			}
		}
	}
	built := builtAttributeInputs()
	trees := make(map[string]*Node, len(built))
	for _, input := range built {
		trees[input.name] = readAttributeTree(t, input.doc)
		if path != "" && (!partial || selected[input.name] && !capturedBuilt[input.name]) {
			ref := attributeEncodingRef{Source: "in-memory-ygo", Name: input.name}
			capture.Inputs = append(capture.Inputs, attributeEncodingInput{attributeEncodingRef: ref})
		}
	}
	seenBuilt := make(map[string]bool, len(built))
	seenSelected := make(map[string]bool, len(selected))
	for i := range capture.Inputs {
		input := &capture.Inputs[i]
		if partial && !selected[input.Name] {
			continue
		}
		if partial {
			seenSelected[input.Name] = true
		}
		if path == "" && input.Class != "" && input.Class != correctedReference {
			t.Errorf("%s: class %q is not %q, the one class a recapture records", input.Name, input.Class, correctedReference)
		}
		if path == "" && input.Class != "" && input.CapturedAt == "" {
			t.Errorf("%s: a row of class %q names no commit that recorded it (captured_at)", input.Name, input.Class)
		}
		if path == "" && input.CapturedAt != "" {
			named := slices.ContainsFunc(capture.RecaptureCommands, func(command string) bool {
				return slices.Contains(attributeRecaptureRows(input.Class, command, input.CapturedAt, input.Reason), input.Name)
			})
			if !named {
				t.Errorf("%s: no recapture command of class %q names this row with its captured_at %q and reason %q", input.Name, input.Class, input.CapturedAt, input.Reason)
			}
		}
		t.Run(input.Source+"/"+filepath.Base(input.Name), func(t *testing.T) {
			var data []byte
			if input.Source != "in-memory-ygo" {
				var found bool
				data, found = inputs[input.attributeEncodingRef]
				digest := attributeEncodingSHA256(data)
				if !found || (path == "" && input.InputSHA256 != digest) {
					t.Fatalf("input %s changed since the capture: run the capture command again at the base", input.Name)
				}
				if path != "" {
					input.InputSHA256 = digest
				}
			}
			got := make(map[string]string)
			writtenTrees := make(map[string]*Node)
			record := func(prefix string, tree *Node) {
				recordAttributeTree(t, got, prefix, tree)
				writtenTrees[prefix] = tree
			}
			switch input.Source {
			case "corpus":
				tree, err := parseAttributeMarkdown(string(data), "b")
				if err != nil {
					got["refusal"] = err.Error()
				} else {
					record("", tree)
				}
			case "corpus-display":
				for _, mode := range []struct {
					name string
					mode DisplayMode
				}{{"latest", DisplayLatest}, {"version", DisplayVersion}, {"body", DisplayBody}} {
					tree := ReadForDisplay(string(data), mode.mode)
					got[mode.name+".display_json"] = attributeJSON(t, tree.toDisplayJSON())
					record(mode.name+".", tree)
				}
			case "fixtures.json", "browser-attributes.json":
				doc := crdt.New(crdt.WithClientID(2)) // Browser updates are written by client 1.
				if err := crdt.ApplyUpdateV1(doc, data, nil); err != nil {
					t.Fatal(err)
				}
				tree := readAttributeTree(t, doc)
				record("", tree)
				recordAttributeEdits(t, got, doc, tree)
			case "in-memory-ygo":
				idx := slices.IndexFunc(built, func(row builtAttributeInput) bool { return row.name == input.Name })
				if idx < 0 || seenBuilt[input.Name] {
					t.Fatalf("unknown or repeated in-memory input %q", input.Name)
				}
				seenBuilt[input.Name] = true
				row, tree := built[idx], trees[input.Name]
				record("", tree)
				if row.compareTo != "" {
					other := trees[row.compareTo]
					got["equal_to:"+row.compareTo] = fmt.Sprint(tree.Equal(other))
					got["equal_with_block_ids_to:"+row.compareTo] = fmt.Sprint(tree.EqualWithBlockIDs(other))
				}
				if row.span {
					got["colspan_read_as_number"] = readCapturedColspan(t, got["full_json"])
				}
				got["no_write"] = fmt.Sprint(attributeUpdateWritesNothing(t, row.doc, tree))
			default:
				t.Fatalf("unknown input source %q", input.Source)
			}
			if path != "" {
				// A corrected-reference row records a reading that differs from the base by design;
				// its class, recorded commit and command keep it apart, where the spelling gate
				// admits markdown spellings alone.
				if partial && class == "" && (ledgerPath != "" || input.Source != "in-memory-ygo" || strings.HasPrefix(reason, "spelling ledger:")) {
					if ledgerGate == nil {
						t.Fatalf("%s: wire or spelling recapture requires PMDOC_CAPTURE_LEDGER", input.Name)
					}
					verifySpellingRecapture(t, input, got, ledgerGate, reason)
				}
				if !full {
					for field, value := range got {
						if len(value) > 64 {
							got[field] = "sha256:" + attributeEncodingSHA256([]byte(value))
						}
					}
				}
				if partial {
					// Nothing compares a field D4 leaves unpinned, so a recapture keeps it as recorded.
					for field, recorded := range input.Fields {
						if attributeFieldUnpinned(input.attributeEncodingRef, field) {
							got[field] = recorded
						}
					}
					input.CapturedAt = base
					input.Reason = reason
					input.Class = class
				}
				input.Fields = got
				return
			}
			for _, field := range slices.Sorted(maps.Keys(input.Fields)) {
				if attributeFieldUnpinned(input.attributeEncodingRef, field) {
					continue
				}
				actual, ok := got[field]
				if !ok {
					t.Errorf("%s: missing field %s", input.Name, field)
					continue
				}
				// The retired writer's bytes stay as evidence: they are main's own writing, which some
				// rows' trees only hold in part (an absent level or rowspan the reader defaults, a column
				// width Markdown has no syntax for). Any other writing must read back as the tree.
				if prefix, markdown := strings.CutSuffix(field, "markdown"); markdown {
					if err := attributeMarkdownVerdict(input.attributeEncodingRef, prefix, input.Fields[field], actual, writtenTrees[prefix]); err != nil {
						t.Errorf("%s: field %s: %v", input.Name, field, err)
					}
					continue
				}
				want := input.Fields[field]
				if digest, hashed := strings.CutPrefix(want, "sha256:"); hashed {
					if head := attributeEncodingSHA256([]byte(actual)); head != digest {
						t.Errorf("%s: field %s differs: head starts %q (SHA-256 %s, base %s)",
							input.Name, field, actual[:min(200, len(actual))], head, digest)
					}
				} else if actual != want {
					t.Errorf("%s: field %s differs: got %q, base %q",
						input.Name, field, actual[:min(200, len(actual))], want[:min(200, len(want))])
				}
			}
			for _, field := range slices.Sorted(maps.Keys(got)) {
				if _, ok := input.Fields[field]; !ok {
					t.Errorf("%s: unexpected field %s", input.Name, field)
				}
			}
		})
	}
	if partial {
		for _, name := range slices.Sorted(maps.Keys(selected)) {
			if !seenSelected[name] {
				t.Fatalf("no capture row %q", name)
			}
		}
	} else if len(seenBuilt) != len(built) {
		t.Fatalf("capture has %d of %d in-memory inputs", len(seenBuilt), len(built))
	}
	if path != "" && !t.Failed() {
		var output bytes.Buffer
		enc := json.NewEncoder(&output)
		enc.SetIndent("", "  ")
		enc.SetEscapeHTML(false)
		if err := enc.Encode(capture); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, output.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func attributeRecordedBytes(want, actual string) bool {
	if digest, hashed := strings.CutPrefix(want, "sha256:"); hashed {
		return attributeEncodingSHA256([]byte(actual)) == digest
	}
	return actual == want
}

func attributeMarkdownVerdict(row attributeEncodingRef, prefix, recorded, markdown string, tree *Node) error {
	if (row.Source == "corpus" && row.Name == "testdata/corpus/marks-on-images.md") ||
		(row.Source == "fixtures.json" && row.Name == "marks-on-images") {
		original, err := os.ReadFile(attributeImageBaseline)
		if err != nil {
			return err
		}
		if attributeEncodingSHA256(original) != attributeImageBaselineSHA {
			return fmt.Errorf("the original image byte capture changed")
		}
		want, err := attributeImageBytes(string(original))
		if err != nil {
			return err
		}
		got, err := attributeImageBytes(markdown)
		if err != nil {
			return err
		}
		if len(got) != len(want) {
			return fmt.Errorf("written markdown holds %d images, the original capture %d", len(got), len(want))
		}
		var differs []string
		for index := range want {
			if got[index] != want[index] {
				differs = append(differs, fmt.Sprintf("image %d written %q, original %q", index+1, got[index], want[index]))
			}
		}
		if len(differs) > 0 {
			return fmt.Errorf("written image bytes differ from the original capture: %s", strings.Join(differs, "; "))
		}
	}
	if attributeRecordedBytes(recorded, markdown) {
		return nil
	}
	return attributeMarkdownReadback(markdown, tree, row.Source, prefix)
}

func attributeImageBytes(markdown string) ([]string, error) {
	tree, err := ReadSyntax(markdown)
	if err != nil {
		return nil, err
	}
	var images []string
	WalkSyntax(tree, func(node *SyntaxNode) bool {
		if node.Type == "image" {
			if node.From < 0 || node.To < node.From || node.To > len(markdown) {
				err = fmt.Errorf("image has no source span: %d:%d", node.From, node.To)
				return false
			}
			images = append(images, markdown[node.From:node.To])
		}
		return true
	})
	return images, err
}

// attributeFieldUnpinned reports whether D4 leaves field of row unpinned: the full JSON of the int64
// spans at 2^53 and 2^53+1 and of the 1.5 colspan. Their number, token and equality are still
// compared, without pinning the source form.
func attributeFieldUnpinned(row attributeEncodingRef, field string) bool {
	return row.Source == "in-memory-ygo" && field == "full_json" &&
		slices.Contains([]string{"colspan-2^53", "colspan-2^53+1", "colspan-fraction"}, row.Name)
}

func attributeMarkdownReadback(markdown string, tree *Node, source, prefix string) error {
	var back *Node
	var err error
	if source == "corpus-display" {
		var mode DisplayMode
		switch prefix {
		case "latest.":
			mode = DisplayLatest
		case "version.":
			mode = DisplayVersion
		case "body.":
			mode = DisplayBody
		default:
			return fmt.Errorf("unknown display mode %q", prefix)
		}
		back = ReadForDisplay(markdown, mode)
	} else {
		back, err = parseAttributeMarkdown(markdown, "b")
		if err != nil {
			return fmt.Errorf("read written markdown: %w", err)
		}
	}
	written := cloneNode(tree)
	Walk(written, func(node *Node) bool {
		if listSpread(node).state != attrAbsent {
			return true
		}
		switch node.Type {
		case "bullet_list", "ordered_list", "list_item":
			for _, field := range nodeAttrCodecs[node.Type].decls {
				if field.name == "spread" && field.hasDefault {
					if value, ok := field.editorDefault.(bool); ok {
						setListSpread(node, Some(value))
					}
				}
			}
		}
		return true
	})
	if difference := readDifference(asWritten(written), back, skip{}); difference != "" {
		return fmt.Errorf("written markdown changes the recorded tree: %s", difference)
	}
	return nil
}

func TestAttributeMarkdownReadbackKeepsWrittenAttributes(t *testing.T) {
	t.Parallel()
	tree, err := parseAttributeMarkdown(":::callout{#note kind=\"note\" title=\"kept\"}\nText.\n:::\n", "b")
	if err != nil {
		t.Fatal(err)
	}
	markdown, _, _, err := RenderWithLayout(tree)
	if err != nil {
		t.Fatal(err)
	}
	dropped := strings.Replace(markdown, ` title="kept"`, "", 1)
	if dropped == markdown {
		t.Fatal("the writer did not write the title used by the control")
	}
	for _, policy := range []struct{ source, prefix string }{
		{"corpus", ""},
		{"fixtures.json", ""},
		{"browser-attributes.json", ""},
		{"in-memory-ygo", ""},
		{"corpus-display", "latest."},
		{"corpus-display", "version."},
		{"corpus-display", "body."},
	} {
		t.Run(policy.source+"/"+policy.prefix, func(t *testing.T) {
			if err := attributeMarkdownReadback(markdown, tree, policy.source, policy.prefix); err != nil {
				t.Fatalf("the written title did not read back: %v", err)
			}
			if err := attributeMarkdownReadback(dropped, tree, policy.source, policy.prefix); err == nil || !strings.Contains(err.Error(), "title") {
				t.Fatalf("a writer dropping the title = %v, want a title difference", err)
			}
		})
	}
}

func TestAttributeMarkdownReadbackUsesTheListsDeclaredSpreadDefault(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, tight, spread string }{
		{"bullet", "- one\n- two\n", "- one\n\n- two\n"},
		{"ordered", "1. one\n2. two\n", "1. one\n\n2. two\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tight, err := parseAttributeMarkdown(test.tight, "b")
			if err != nil {
				t.Fatal(err)
			}
			absent := cloneNode(tight)
			absent.Children[0].ClearListSpread()
			before, err := absent.JSON()
			if err != nil {
				t.Fatal(err)
			}
			if err := attributeMarkdownReadback(test.tight, absent, "in-memory-ygo", ""); err != nil {
				t.Errorf("an absent list spread does not read as its declared default: %v", err)
			}
			after, err := absent.JSON()
			if err != nil || !bytes.Equal(before, after) {
				t.Errorf("the Markdown comparison changed the captured absent attribute: %s (%v), want %s", after, err, before)
			}
			spread, err := parseAttributeMarkdown(test.spread, "b")
			if err != nil {
				t.Fatal(err)
			}
			for _, changed := range []struct {
				markdown string
				tree     *Node
			}{{test.tight, spread}, {test.spread, tight}} {
				if err := attributeMarkdownReadback(changed.markdown, changed.tree, "in-memory-ygo", ""); err == nil || !strings.Contains(err.Error(), "spread") {
					t.Errorf("a real true/false spread change returned %v, want a spread mismatch", err)
				}
			}
		})
	}
}

const attributeImageBaseline = "testdata/marks-on-images-original.md"
const attributeImageBaselineSHA = "6cfcd2d6a8dbf4bca79187919ac5ef8d1b35337b7e7357e3371c4d70a73c1cd6"

func TestAttributeMarkdownVerdictPinsImageBytes(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(attributeImageBaseline)
	if err != nil {
		t.Fatal(err)
	}
	if got := attributeEncodingSHA256(raw); got != attributeImageBaselineSHA {
		t.Fatalf("the original image byte capture has SHA-256 %s, want %s", got, attributeImageBaselineSHA)
	}
	original := string(raw)
	tree, err := parseAttributeMarkdown(original, "b")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []attributeEncodingRef{
		{Source: "corpus", Name: "testdata/corpus/marks-on-images.md"},
		{Source: "fixtures.json", Name: "marks-on-images"},
	} {
		t.Run(row.Source, func(t *testing.T) {
			recorded := "sha256:" + attributeImageBaselineSHA
			if err := attributeMarkdownVerdict(row, "", recorded, original, tree); err != nil {
				t.Fatalf("the original image bytes are refused: %v", err)
			}
			for _, outside := range []struct{ name, old, new string }{
				{"space entity", "&#32;", "&#x20;"},
				{"bullets", "- ![x](i.png)", "* ![x](i.png)"},
				{"table padding", "| a |\n| --- |\n| ![x](i.png) |", "| a           |\n| ----------- |\n| ![x](i.png) |"},
			} {
				t.Run(outside.name, func(t *testing.T) {
					respelled := strings.ReplaceAll(original, outside.old, outside.new)
					if respelled == original {
						t.Fatal("the non-image control changed no bytes")
					}
					if err := attributeMarkdownVerdict(row, "", recorded, respelled, tree); err != nil {
						t.Errorf("a non-image spelling with the same reading is refused: %v", err)
					}
				})
			}
			for _, image := range []struct{ name, old, new string }{
				{"HTML", "![r <b> s]", `![r \<b> s]`},
				{"CDATA", `![r \<\!\[CDATA\[x\]\]\> s]`, `![r \<!\[CDATA\[x\]\]> s]`},
			} {
				t.Run(image.name, func(t *testing.T) {
					changed := strings.Replace(original, image.old, image.new, 1)
					if changed == original {
						t.Fatal("the image control changed no bytes")
					}
					if err := attributeMarkdownReadback(changed, tree, row.Source, ""); err != nil {
						t.Fatalf("the image spelling control must keep the parsed tree: %v", err)
					}
					for _, captured := range []string{recorded, "sha256:" + attributeEncodingSHA256([]byte(changed))} {
						if err := attributeMarkdownVerdict(row, "", captured, changed, tree); err == nil {
							t.Errorf("changed image bytes passed with capture %s; neither read-back nor a recaptured hash may excuse them", captured)
						}
					}
				})
			}
		})
	}
}

// spellingGateKey is one field of one capture row, as the spelling ledger names it in its test
// column: TestEveryAttributeEncodingIsTheBases/<source>/<name>/<field>.
type spellingGateKey struct{ source, name, field string }

// spellingGateRow is a spelling ledger row: the base's bytes, this build's, the ledger class of
// their difference, and whether main's reading of the base's equals the engine's of this build's.
type spellingGateRow struct{ old, new, class, mainEquality string }

// approvedSpellingClasses are the spelling-only classes the spelling ledger approves.
var approvedSpellingClasses = map[string]bool{
	"URL autolink":                            true,
	"backslash escape":                        true,
	"blank line before sublist":               true,
	"blank quote line without trailing space": true,
	"bullet marker *":                         true,
	"destination < escape":                    true,
	"email autolink":                          true,
	"empty attribute bare":                    true,
	"reference to escape":                     true,
	"rule ***":                                true,
	"table cell padding":                      true,
	"typed block fence length":                true,
	"whitespace-only code line":               true,
	"www explicit link":                       true,
}

// spellingClassApproved reports whether class is a non-empty comma-separated list of approved
// spelling ledger classes.
func spellingClassApproved(class string) bool {
	if strings.TrimSpace(class) == "" {
		return false
	}
	for part := range strings.SplitSeq(class, ",") {
		if !approvedSpellingClasses[strings.TrimSpace(part)] {
			return false
		}
	}
	return true
}

// readSpellingLedgerGate reads the spelling ledger at path (a TSV of test, input, old bytes, new
// bytes, class, main equality, the bytes as JSON strings) for its rows of this test.
func readSpellingLedgerGate(t *testing.T, path string) map[spellingGateKey]spellingGateRow {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rows := make(map[spellingGateKey]spellingGateRow)
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")[1:] {
		fields := strings.Split(line, "\t")
		if len(fields) != 6 {
			t.Fatalf("spelling ledger row of %d fields: %.80q", len(fields), line)
		}
		test, ours := strings.CutPrefix(fields[0], "TestEveryAttributeEncodingIsTheBases/")
		if !ours {
			continue
		}
		source, rest, _ := strings.Cut(test, "/")
		cut := strings.LastIndex(rest, "/")
		var old, next string
		if cut < 0 || json.Unmarshal([]byte(fields[2]), &old) != nil || json.Unmarshal([]byte(fields[3]), &next) != nil {
			t.Fatalf("spelling ledger row %q names no field or holds bytes that are not JSON strings", fields[0])
		}
		rows[spellingGateKey{source, rest[:cut], rest[cut+1:]}] = spellingGateRow{old: old, new: next, class: fields[4], mainEquality: fields[5]}
	}
	return rows
}

// verifySpellingRecapture refuses to recapture a row that differs from the base other than by a
// markdown spelling the spelling ledger approves: each differing field must be a markdown field
// with a ledger row whose old bytes are the base's, whose new bytes are this build's, whose class
// the recapture's reason names, and whose main reading of the base's bytes equals the engine's of
// this build's; every other field must be the base's, apart from one D4 leaves unpinned
// (attributeFieldUnpinned), which the recapture keeps as recorded.
func verifySpellingRecapture(t *testing.T, input *attributeEncodingInput, got map[string]string, gate map[spellingGateKey]spellingGateRow, reason string) {
	t.Helper()
	same := func(want, actual string) bool {
		if digest, hashed := strings.CutPrefix(want, "sha256:"); hashed {
			return attributeEncodingSHA256([]byte(actual)) == digest
		}
		return want == actual
	}
	for field := range input.Fields {
		if _, ok := got[field]; !ok {
			t.Fatalf("%s: this build records no field %s", input.Name, field)
		}
	}
	for _, field := range slices.Sorted(maps.Keys(got)) {
		want, ok := input.Fields[field]
		if ok && same(want, got[field]) || attributeFieldUnpinned(input.attributeEncodingRef, field) {
			continue
		}
		if field != "markdown" && !strings.HasSuffix(field, ".markdown") {
			t.Fatalf("%s: field %s differs from the base, and only a markdown spelling is recaptured", input.Name, field)
		}
		row, ledgered := gate[spellingGateKey{input.Source, input.Name, field}]
		switch {
		case !ledgered:
			t.Fatalf("%s: field %s differs from the base, and the spelling ledger holds no row for it", input.Name, field)
		case !ok || !same(want, row.old) || row.new != got[field]:
			t.Fatalf("%s: field %s: the spelling ledger's bytes are not the base's and this build's", input.Name, field)
		case !spellingClassApproved(row.class) || reason != "spelling ledger: "+row.class:
			t.Fatalf("%s: field %s: reason %q / class %q is not an approved spelling ledger class", input.Name, field, reason, row.class)
		case !strings.HasPrefix(row.mainEquality, "true"):
			t.Fatalf("%s: field %s: main's reading of the base's bytes is not the engine's of this build's", input.Name, field)
		}
	}
}

func attributeWireInputs(t *testing.T) ([]attributeEncodingRef, map[attributeEncodingRef][]byte) {
	t.Helper()
	var refs []attributeEncodingRef
	inputs := make(map[attributeEncodingRef][]byte)
	add := func(ref attributeEncodingRef, data []byte) {
		if _, duplicate := inputs[ref]; duplicate {
			t.Fatalf("duplicate input %s/%s", ref.Source, ref.Name)
		}
		refs = append(refs, ref)
		inputs[ref] = data
	}
	for _, source := range []string{"corpus", "corpus-display"} {
		paths, err := filepath.Glob(filepath.Join("testdata", source, "*.md"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("find %s inputs: %v (%d files)", source, err, len(paths))
		}
		for _, path := range paths {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			add(attributeEncodingRef{Source: source, Name: filepath.ToSlash(path)}, data)
		}
	}
	type wireFixture struct {
		Name   string `json:"name"`
		Update []byte `json:"yjs_update_v1_b64"`
	}
	var fixtures []wireFixture
	readAttributeCaptureJSON(t, "testdata/fixtures.json", &fixtures)
	var browser struct {
		Fixtures []wireFixture `json:"fixtures"`
	}
	readAttributeCaptureJSON(t, "testdata/browser-attributes.json", &browser)
	for _, source := range []struct {
		name string
		rows []wireFixture
	}{{"fixtures.json", fixtures}, {"browser-attributes.json", browser.Fixtures}} {
		for _, row := range source.rows {
			add(attributeEncodingRef{Source: source.name, Name: row.Name}, row.Update)
		}
	}
	return refs, inputs
}

func attributeEncodingSHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readAttributeCaptureJSON(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func parseAttributeMarkdown(markdown, prefix string) (*Node, error) {
	n := 0
	return ParseWithBlockIDs(markdown, func() string {
		n++
		return fmt.Sprintf("%s-%06d", prefix, n)
	})
}

func attributeJSON(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func recordAttributeTree(t *testing.T, fields map[string]string, prefix string, tree *Node) {
	t.Helper()
	var spans []TokenSpan
	token, err := EncodeTokenJSON(tree, &spans)
	if err != nil {
		if prefix == "" {
			t.Fatalf("encode token: %v", err)
		}
		fields[prefix+"token_error"] = err.Error()
	} else {
		fields[prefix+"token"] = string(token)
		fields[prefix+"token_block_spans"] = attributeJSON(t, spans)
	}
	full, err := tree.JSON()
	if err != nil {
		if prefix == "" {
			t.Fatalf("encode full JSON: %v", err)
		}
		fields[prefix+"full_json_error"] = err.Error()
	} else {
		fields[prefix+"full_json"] = string(full)
	}
	markdown, _, _, err := RenderWithLayout(tree)
	if err != nil {
		if prefix == "" {
			t.Fatalf("render markdown: %v", err)
		}
		fields[prefix+"markdown_error"] = err.Error()
	} else {
		fields[prefix+"markdown"] = markdown
	}
}

func readAttributeTree(t *testing.T, doc *crdt.Doc) *Node {
	t.Helper()
	tree, err := Read(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read Yjs tree: %v", err)
	}
	return tree
}

func writeAttributeTree(t *testing.T, doc *crdt.Doc, tree *Node) {
	t.Helper()
	frag := doc.GetXmlFragment("prosemirror")
	var err error
	doc.Transact(func(txn *crdt.Transaction) { err = Update(txn, frag, tree) })
	if err != nil {
		t.Fatal(err)
	}
}

func attributeUpdateWritesNothing(t *testing.T, doc *crdt.Doc, tree *Node) bool {
	t.Helper()
	before := crdt.EncodeStateAsUpdateV1(doc, nil)
	writeAttributeTree(t, doc, tree)
	return bytes.Equal(before, crdt.EncodeStateAsUpdateV1(doc, nil))
}

func recordAttributeEdits(t *testing.T, fields map[string]string, doc *crdt.Doc, tree *Node) {
	t.Helper()
	frag := doc.GetXmlFragment("prosemirror")
	// Check an unchanged browser document, before any new elements have been written.
	before := crdt.EncodeStateAsUpdateV1(doc, nil)
	fields["no_write"] = fmt.Sprint(attributeUpdateWritesNothing(t, doc, tree))
	if fields["no_write"] == "false" {
		// Start the edits from the original browser state even if an equal-tree update wrote.
		doc = crdt.New(crdt.WithClientID(2))
		if err := crdt.ApplyUpdateV1(doc, before, nil); err != nil {
			t.Fatal(err)
		}
		frag = doc.GetXmlFragment("prosemirror")
	}
	want := *tree
	want.Children = append(slices.Clone(tree.Children), &Node{Type: "paragraph", Children: []*Node{{Type: "text", Text: "Appended paragraph."}}})
	writeAttributeTree(t, doc, &want)
	fields["after_append_paragraph"] = attributeJSON(t, rawAttributeXML(t, frag))

	// Paragraphs cannot be inserted alongside inline text. Insert before the root block
	// containing the first marked run, leaving the original run and its block in place.
	for i, block := range tree.Children {
		if run := firstAttributeMarkedRun(block); run != nil {
			copy := *run
			copy.Marks = slices.Clone(run.Marks)
			paragraph := &Node{Type: "paragraph", Children: []*Node{&copy}}
			want.Children = slices.Insert(want.Children, i, paragraph)
			break
		}
	}
	writeAttributeTree(t, doc, &want)
	fields["after_copy_marked_run"] = attributeJSON(t, rawAttributeXML(t, frag))

	table, err := parseAttributeMarkdown("| a |\n| - |\n| 1 |\n", "attribute-capture-table")
	if err != nil {
		t.Fatal(err)
	}
	state := doc.StateVector()
	want.Children = append(want.Children, table.Children...)
	writeAttributeTree(t, doc, &want)
	fields["after_append_table"] = attributeJSON(t, rawAttributeXML(t, frag))
	fields["appended_table_colspans"] = attributeJSON(t, appendedTableColspans(t, doc, state))
}

func firstAttributeMarkedRun(node *Node) *Node {
	if node.Type == "text" && len(node.Marks) != 0 {
		return node
	}
	for _, child := range node.Children {
		if run := firstAttributeMarkedRun(child); run != nil {
			return run
		}
	}
	return nil
}

type capturedAttributeXML struct {
	Type       string                 `json:"type"`
	Text       string                 `json:"text,omitempty"`
	Attributes map[string]any         `json:"attributes,omitempty"`
	Children   []capturedAttributeXML `json:"children,omitempty"`
}

func rawAttributeXML(t *testing.T, frag *crdt.YXmlFragment) []capturedAttributeXML {
	t.Helper()
	var out []capturedAttributeXML
	for _, child := range frag.Children() {
		switch child := child.(type) {
		case *crdt.YXmlElement:
			out = append(out, capturedAttributeXML{Type: child.NodeName, Attributes: child.GetAttributeValues(), Children: rawAttributeXML(t, &child.YXmlFragment)})
		case *crdt.YXmlText:
			for _, run := range child.ToDelta() {
				text, ok := run.Insert.(string)
				if !ok || run.Op != crdt.DeltaOpInsert {
					t.Fatalf("unexpected Yjs text run: %#v", run)
				}
				out = append(out, capturedAttributeXML{Type: "text", Text: text, Attributes: run.Attributes})
			}
		default:
			t.Fatalf("unexpected Yjs child %T", child)
		}
	}
	return out
}

type builtAttributeInput struct {
	name, compareTo string
	span            bool
	doc             *crdt.Doc
}

func builtAttributeInputs() []builtAttributeInput {
	element := func(name string, attributes map[string]any) *crdt.YXmlElement {
		e := crdt.NewYXmlElement(name)
		for _, key := range slices.Sorted(maps.Keys(attributes)) {
			e.SetAttributeValue(nil, key, attributes[key])
		}
		return e
	}
	text := func(attributes crdt.Attributes) *crdt.YXmlText {
		t := crdt.NewYXmlText()
		t.Insert(nil, 0, "text", attributes)
		return t
	}
	paragraph := func(attributes map[string]any, marks crdt.Attributes) *crdt.YXmlElement {
		p := element("paragraph", attributes)
		p.InsertText(nil, 0, text(marks))
		return p
	}
	heading := func(attributes map[string]any) *crdt.YXmlElement {
		h := element("heading", attributes)
		h.InsertText(nil, 0, text(nil))
		return h
	}
	table := func(cellAttributes map[string]any) *crdt.YXmlElement {
		t := element("table", nil)
		header := element("table_header_row", nil)
		h := element("table_header", map[string]any{"colspan": 1})
		h.InsertElement(nil, 0, paragraph(nil, nil))
		header.InsertElement(nil, 0, h)
		row := element("table_row", nil)
		cell := element("table_cell", cellAttributes)
		cell.InsertElement(nil, 0, paragraph(nil, nil))
		row.InsertElement(nil, 0, cell)
		t.InsertElement(nil, 0, header)
		t.InsertElement(nil, 1, row)
		return t
	}
	list := element("bullet_list", nil)
	item := element("list_item", map[string]any{"label": "•", "listType": "bullet", "spread": false})
	item.InsertElement(nil, 0, paragraph(nil, nil))
	list.InsertElement(nil, 0, item)
	ordered := element("ordered_list", map[string]any{"order": math.Copysign(0, -1)})
	orderedItem := element("list_item", map[string]any{"label": "0.", "listType": "ordered", "spread": false})
	orderedParagraph := element("paragraph", nil)
	orderedText := crdt.NewYXmlText()
	orderedText.Insert(nil, 0, "a", nil)
	orderedParagraph.InsertText(nil, 0, orderedText)
	orderedItem.InsertElement(nil, 0, orderedParagraph)
	ordered.InsertElement(nil, 0, orderedItem)
	inline := element("paragraph", nil)
	inline.InsertElement(nil, 0, element("image", map[string]any{"blockId": "inline-id", "src": "image.png", "alt": "image"}))
	carried := map[string]any{"futureNumber": int64(5), "futureList": []any{"a", int64(1)}, "futureObject": map[string]any{"nested": true}}
	mark := maps.Clone(carried)
	mark["id"], mark["by"] = "comment-1", "editor"

	var inputs []builtAttributeInput
	add := func(name, compareTo string, span bool, node *crdt.YXmlElement) {
		doc := crdt.New(crdt.WithClientID(1))
		frag := doc.GetXmlFragment("prosemirror")
		doc.Transact(func(txn *crdt.Transaction) { frag.InsertElement(txn, 0, node) })
		inputs = append(inputs, builtAttributeInput{name: name, compareTo: compareTo, span: span, doc: doc})
	}
	add("level-absent", "", false, heading(nil))
	add("spread-absent", "", false, list)
	add("colspan-absent", "", false, table(nil))
	add("level-int64", "", false, heading(map[string]any{"level": int64(2)}))
	add("level-float64", "level-int64", false, heading(map[string]any{"level": float64(2)}))
	add("level-zero", "", false, heading(map[string]any{"level": float64(0)}))
	add("level-negative-zero", "level-zero", false, heading(map[string]any{"level": math.Copysign(0, -1)}))
	add("colspan-2^53", "", true, table(map[string]any{"colspan": int64(1 << 53)}))
	add("colspan-2^53+1", "colspan-2^53", true, table(map[string]any{"colspan": int64(1<<53 + 1)}))
	add("colspan-fraction", "", true, table(map[string]any{"colspan": 1.5}))
	add("level-string", "", false, heading(map[string]any{"level": "2"}))
	add("level-fraction", "", false, heading(map[string]any{"level": 1.5}))
	add("block-id-absent", "", false, paragraph(nil, nil))
	add("block-id-null", "block-id-absent", false, paragraph(map[string]any{"blockId": nil}, nil))
	add("block-id-empty", "block-id-absent", false, paragraph(map[string]any{"blockId": ""}, nil))
	add("carried-paragraph", "", false, paragraph(carried, nil))
	add("carried-record-mark", "", false, paragraph(nil, crdt.Attributes{"proofComment": mark}))
	add("inline-block-id", "", false, inline)
	add("order-negative-zero", "", false, ordered)
	return inputs
}

func readCapturedColspan(t *testing.T, fullJSON string) string {
	t.Helper()
	// Read the body cell's number from the tree JSON, without comparing its Go spelling.
	type spanNode struct {
		Content    []spanNode `json:"content"`
		Attributes struct {
			Colspan *float64 `json:"colspan"`
		} `json:"attrs"`
	}
	var tree spanNode
	if err := json.Unmarshal([]byte(fullJSON), &tree); err != nil {
		t.Fatal(err)
	}
	cell := tree.Content[0].Content[1].Content[0]
	if cell.Attributes.Colspan == nil {
		t.Fatal("missing colspan from the in-memory tree")
	}
	return attributeJSON(t, *cell.Attributes.Colspan)
}

type capturedColspan struct {
	AnyTag byte `json:"any_tag"`
	Number any  `json:"number"`
}

func appendedTableColspans(t *testing.T, doc *crdt.Doc, before crdt.StateVector) []capturedColspan {
	t.Helper()
	client := doc.ClientID()
	// Only the table append is in this update. The decoder matches each cell's
	// colspan item to the cell's own ID rather than finding a key in an older table.
	update := crdt.EncodeStateAsUpdateV1(doc, before)
	tags := tableColspanWireTags(t, update, client, before[client])
	peer := crdt.New(crdt.WithClientID(3))
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(doc, nil), nil); err != nil {
		t.Fatal(err)
	}
	blocks := peer.GetXmlFragment("prosemirror").Children()
	table := blocks[len(blocks)-1].(*crdt.YXmlElement)
	if table.NodeName != "table" {
		t.Fatalf("last element is %s, want the appended table", table.NodeName)
	}
	var out []capturedColspan
	for _, child := range table.Children() {
		for _, child := range child.(*crdt.YXmlElement).Children() {
			cell := child.(*crdt.YXmlElement)
			tag := tags[cell.NodeName]
			value, _ := cell.GetAttributeValue("colspan")
			if tag != 125 || value != int64(1) {
				t.Errorf("appended %s: colspan Any tag = %d and read-back value = %#v, want 125 and 1", cell.NodeName, tag, value)
			}
			out = append(out, capturedColspan{AnyTag: tag, Number: value})
		}
	}
	if len(out) != 2 || len(tags) != 2 {
		t.Fatalf("appended table has %d cells and %d wire tags, want 2 of each", len(out), len(tags))
	}
	return out
}

// The third update only adds the two-row table. Walk its V1 item headers and contents
// to read the Any tag from each cell's own colspan item, before ygo decodes that value.
func tableColspanWireTags(t *testing.T, update []byte, client crdt.ClientID, firstClock uint64) map[string]byte {
	t.Helper()
	r := bytes.NewReader(update)
	uvarint := func() uint64 {
		n, err := binary.ReadUvarint(r)
		if err != nil {
			t.Fatalf("table update varUint: %v", err)
		}
		return n
	}
	octet := func() byte {
		b, err := r.ReadByte()
		if err != nil {
			t.Fatalf("table update byte: %v", err)
		}
		return b
	}
	str := func() string {
		n := uvarint()
		if n > uint64(r.Len()) {
			t.Fatal("truncated table update string")
		}
		buf := make([]byte, int(n))
		if _, err := io.ReadFull(r, buf); err != nil {
			t.Fatal(err)
		}
		return string(buf)
	}
	id := func() crdt.ID { return crdt.ID{Client: crdt.ClientID(uvarint()), Clock: uvarint()} }
	if groups := uvarint(); groups != 1 {
		t.Fatalf("table update contains %d client groups, want 1", groups)
	}
	count, writer, clock := uvarint(), crdt.ClientID(uvarint()), uvarint()
	if writer != client || clock != firstClock {
		t.Fatalf("table update starts at %d:%d, want %d:%d", writer, clock, client, firstClock)
	}
	cells := make(map[crdt.ID]string)
	tags := make(map[string]byte)
	for range count {
		info := octet()
		var parent crdt.ID
		var key string
		const left, right, sub = 0x80, 0x40, 0x20
		if info&left != 0 {
			id()
		}
		if info&right != 0 {
			id()
		}
		if info&(left|right) == 0 {
			if octet() == 1 {
				str() // Root name instead of a parent item ID.
			} else {
				parent = id()
			}
			if info&sub != 0 {
				key = str()
			}
		}
		switch info & 31 {
		case 4: // ContentString occupies one clock per UTF-16 code unit.
			clock += uint64(len(utf16.Encode([]rune(str()))))
		case 7: // ContentType: YXmlElement or YXmlText.
			switch kind := octet(); kind {
			case 3:
				name := str()
				if (clock == firstClock) != (name == "table") {
					t.Fatalf("unexpected %s at clock %d; table must start the append at %d", name, clock, firstClock)
				}
				if name == "table_header" || name == "table_cell" {
					cells[crdt.ID{Client: client, Clock: clock}] = name
				}
			case 6:
			default:
				t.Fatalf("unexpected table content type %d", kind)
			}
			clock++
		case 8: // ContentAny: a new element attribute is a single value.
			if n := uvarint(); n != 1 || key == "" {
				t.Fatalf("table update contains %d Any values at key %q, want one named value", n, key)
			}
			tag := octet()
			if cell, ok := cells[parent]; ok && key == "colspan" {
				if _, ok := tags[cell]; ok {
					t.Fatalf("multiple colspan items for %s", cell)
				}
				tags[cell] = tag
			}
			switch tag {
			case 125: // lib0 varInt: the high bit is the continuation bit.
				uvarint()
			case 124:
				for range 4 {
					octet()
				}
			case 123, 122:
				for range 8 {
					octet()
				}
			case 119:
				str()
			default:
				t.Fatalf("unexpected Any tag %d in table attribute %q", tag, key)
			}
			clock++
		default:
			t.Fatalf("unexpected V1 item info byte %#x at clock %d in table update %s", info, clock, base64.StdEncoding.EncodeToString(update))
		}
	}
	return tags
}

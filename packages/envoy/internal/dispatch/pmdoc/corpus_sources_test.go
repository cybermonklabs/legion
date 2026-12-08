package pmdoc

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode/utf16"
)

type corpusSourceCharacter struct {
	top, offset int
	char        rune
	drawn       DisplaySourceRange
}

func TestEveryLiveCharacterReachesTheServedCharacterItDraws(t *testing.T) {
	t.Parallel()
	// These fixtures are for showing Markdown no writer stores. Other files
	// must be mapped whole unless their display difference is named below.
	refused := map[string]string{
		"corpus-display/directive-opener-inside-32-directives.md": "opens a typed block inside 32 typed blocks",
		"corpus-display/html-block.md":                            "block HTML is not accepted by Proof",
		"corpus-display/typed-block-the-schema-refuses.md":        `got "bogus"`,
		"corpus-display/unknown-directive.md":                     "mystery",
		"corpus-display/unknown-directive-crlf.md":                "malformed directives are not supported",
		"corpus-display/unsupported-directive-lines.md":           "leaf directives (::name) are not supported",
	}
	drawnOtherwise := map[string]string{
		"corpus/empty.md": "the display reader supplies one empty paragraph, which draws no byte and keeps no ID",
		"corpus-display/unknown-directive-lone-cr.md": "ParseRendering reads the CR-separated lines as one paragraph; display normalizes the line endings and draws the directive's fence lines separately",
	}
	// Keep the missing-ID result to one line per inventory, without losing the
	// names of documents or suppressing any independent character failures.
	var withoutIDs []string
	for _, dir := range []string{"corpus", "corpus-display"} {
		paths, err := filepath.Glob(filepath.Join("testdata", dir, "*.md"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("%s: %d Markdown documents, %v", dir, len(paths), err)
		}
		for _, path := range paths {
			name := dir + "/" + filepath.Base(path)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if dir == "corpus-display" {
				doc, _ := ReadForDisplayWithSources(string(raw), DisplayLatest)
				got, err := json.Marshal(doc.toDisplayJSON())
				if err != nil {
					t.Fatal(err)
				}
				if want := displayReading(t, string(raw), DisplayLatest); !bytes.Equal(got, want) {
					t.Errorf("%s: display JSON with sources differs byte for byte from the plain read", name)
				}
			}
			live, err := ParseRendering(string(raw))
			if reason, known := refused[name]; known {
				delete(refused, name)
				if !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), reason) {
					t.Errorf("%s: ParseRendering = %v, want schema refusal containing %q", name, err, reason)
				}
				continue
			}
			if err != nil {
				t.Errorf("%s: unclassified ParseRendering refusal: %v", name, err)
				continue
			}
			EnsureBlockIDs(live)
			var wants []RenderSourceSegment
			var liveChars []corpusSourceCharacter
			walkCorpusCharacters(live, func(top, ordinal, unit int, char rune) {
				wants = append(wants, RenderSourceSegment{Textblock: ordinal, From: unit, To: unit + utf16.RuneLen(char)})
				liveChars = append(liveChars, corpusSourceCharacter{top: top, offset: unit, char: char})
			})
			markdown, _, offsets, ranges, err := RenderWithSources(live, wants)
			if err != nil || len(ranges) != len(wants) {
				t.Errorf("%s: RenderWithSources returned %d ranges for %d characters: %v", name, len(ranges), len(wants), err)
				continue
			}
			served, sources := ReadForDisplayWithSources(markdown, DisplayLatest)
			if reason, known := drawnOtherwise[name]; known {
				delete(drawnOtherwise, name)
				StampTopLevelBlockIDs(served, sources, offsets, nil)
				switch name {
				case "corpus/empty.md":
					if markdown != "" || len(offsets) != 0 || len(served.Children) != 1 || served.Children[0].Type != "paragraph" || TextContent(served.Children[0]) != "" || servedStampIDs(served)[0] != "" {
						t.Errorf("%s: expected %s, got markdown %q, offsets %v, tree %+v", name, reason, markdown, offsets, served)
					}
				case "corpus-display/unknown-directive-lone-cr.md":
					fenceWithoutSources := len(served.Children) > 1 && len(sources.Textblocks) > 1 &&
						len(sources.Textblocks[1]) == 0 && strings.HasPrefix(TextContent(served.Children[1]), ":::mystery")
					if len(live.Children) != 1 || live.Children[0].Type != "paragraph" || !fenceWithoutSources {
						t.Errorf("%s: expected %s; live blocks: %s; served blocks: %s; source-less fence: %t", name, reason, BlockNames(live.Children), BlockNames(served.Children), fenceWithoutSources)
					}
					for i, id := range servedStampIDs(served) {
						if id != "" {
							t.Errorf("%s: split paragraph's served block %d kept ID %q, want none", name, i, id)
						}
					}
				}
				continue
			}
			liveIDs := servedStampIDs(live)
			if len(offsets) != len(liveIDs) {
				t.Errorf("%s: %d live top-level source blocks, want %d", name, len(offsets), len(liveIDs))
			}
			for i, offset := range offsets {
				if i >= len(liveIDs) || offset.ID != liveIDs[i] || offset.Type != live.Children[i].Type {
					t.Errorf("%s: live top-level source block %d does not describe the corresponding live child: %+v", name, i, offset)
				}
			}
			StampTopLevelBlockIDs(served, sources, offsets, nil)
			servedIDs := servedStampIDs(served)
			counts := make(map[string]int, len(servedIDs))
			for _, id := range servedIDs {
				counts[id]++
			}
			var missing []int
			for i, id := range liveIDs {
				if id == "" || counts[id] != 1 {
					missing = append(missing, i)
				}
			}
			if len(missing) != 0 {
				withoutIDs = append(withoutIDs, fmt.Sprintf("%s blocks %v", name, missing))
			}
			servedChars := drawnCorpusCharacters(served, sources)
			byByte := make(map[int][]corpusSourceCharacter, len(servedChars))
			for _, char := range servedChars {
				for at := char.drawn.From; at < char.drawn.To; at++ {
					byByte[at] = append(byByte[at], char)
				}
			}
			for i, span := range ranges {
				if !span.OK { // The renderer has no bytes for an unwritten character.
					continue
				}
				unit, liveChar := wants[i], liveChars[i]
				var drawn corpusSourceCharacter
				matches := 0
				for _, char := range byByte[span.From] {
					if span.To <= char.drawn.To {
						matches++
						drawn = char
					}
				}
				label := fmt.Sprintf("%s textblock %d UTF-16 %d %q at Markdown [%d,%d)", name, unit.Textblock, unit.From, liveChar.char, span.From, span.To)
				if matches != 1 {
					t.Errorf("%s: %d served characters hold its bytes, want one", label, matches)
					continue
				}
				want := liveChar.char
				if want == '\r' {
					want = '\n'
				}
				if drawn.char != want {
					t.Errorf("%s: draws %q, want %q", label, drawn.char, want)
				}
				if id := liveIDs[liveChar.top]; id != "" && counts[id] == 1 && servedIDs[drawn.top] != id {
					t.Errorf("%s: draws at served block %d UTF-16 offset %d, which does not carry its live block %d's ID", label, drawn.top, drawn.offset, liveChar.top)
				}
			}
		}
	}
	if len(refused) != 0 || len(drawnOtherwise) != 0 {
		t.Errorf("corpus classifications name missing files: refused %v; drawn otherwise %v", refused, drawnOtherwise)
	}
	if len(withoutIDs) != 0 {
		t.Errorf("%d corpus documents did not serve exactly one node per top-level live ID:\n%s", len(withoutIDs), strings.Join(withoutIDs, "\n"))
	}
}

func walkCorpusCharacters(doc *Node, visit func(top, ordinal, unit int, char rune)) {
	ordinal := 0
	for top, block := range doc.Children {
		Walk(block, func(n *Node) bool {
			if !IsTextblock(n.Type) {
				return true
			}
			unit := 0
			for _, char := range TextContent(n) {
				visit(top, ordinal, unit, char)
				unit += utf16.RuneLen(char)
			}
			ordinal++
			return true
		})
	}
}

func drawnCorpusCharacters(doc *Node, sources DisplaySources) []corpusSourceCharacter {
	var characters []corpusSourceCharacter
	walkCorpusCharacters(doc, func(top, ordinal, unit int, char rune) {
		if ordinal >= len(sources.Textblocks) {
			return
		}
		runs := sources.Textblocks[ordinal]
		i := sort.Search(len(runs), func(i int) bool { return runs[i].Offset > unit }) - 1
		if i < 0 {
			return
		}
		run := runs[i]
		delta := unit - run.Offset
		if run.Single && delta == 0 {
			characters = append(characters, corpusSourceCharacter{top, unit, char, DisplaySourceRange{run.ByteFrom, run.ByteFrom + run.ByteLen}})
		} else if !run.Single && delta < run.ByteLen {
			from := run.ByteFrom + delta
			characters = append(characters, corpusSourceCharacter{top, unit, char, DisplaySourceRange{from, from + 1}})
		}
	})
	return characters
}

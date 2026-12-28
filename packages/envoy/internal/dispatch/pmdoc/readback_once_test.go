package pmdoc

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/parser"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type countedMarkdown struct {
	goldmark.Markdown
	readings *atomic.Int64
}

func (m countedMarkdown) Parser() parser.Parser {
	m.readings.Add(1)
	return m.Markdown.Parser()
}

const (
	decisionHoldingOnlyAReading = "::::decision{#d1 replaced=\"false\"}\n\n\n:::reading{#r1}\nWe read it as Friday.\n:::\n::::\n"
	askInItsStoredForm          = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich database?\n\n- Postgres\n- SQLite\n:::\n"
	taskOfNinetyMinutes         = ":::plan_task{#t1 steps=\"implementer\" size=\"90\"}\nBuild it.\n:::\n"
)

var writes = []struct {
	name  string
	read  func(markdown string) (*Node, WrittenReadBack, error)
	tree  func(markdown string) (*Node, error)
	keeps bool
}{
	{"a new document", func(markdown string) (*Node, WrittenReadBack, error) { return ParseWritten(markdown, nil) }, parseNew, true},
	{"the check of a new document", onlyRendered(ParseWrittenToRender), parseNew, false},
	{"the check of a replacement", onlyRendered(ParseWrittenAsReplacement), parseReplacement, false},
}

func parseNew(markdown string) (*Node, error) { return parseForWrite(markdown, nil, NewWriteBudget()) }

func onlyRendered(read func(markdown string) (*Node, WrittenRendering, error)) func(markdown string) (*Node, WrittenReadBack, error) {
	return func(markdown string) (*Node, WrittenReadBack, error) {
		doc, rendering, err := read(markdown)
		return doc, WrittenReadBack{WrittenRendering: rendering}, err
	}
}

//nolint:paralleltest // it counts the readings that the package's one reader of renderings makes.
func TestAWriteReadsItsRenderingAgainOnlyWhereItDiffersFromTheText(t *testing.T) {
	reader := blockReader
	t.Cleanup(func() { blockReader = reader })
	for _, row := range []struct {
		name, markdown string
		again          int64
	}{
		{"a text that renders to itself", "# Title\n\nOne *word*.\n\n- a\n- b\n", 0},
		{"one with a byte order mark", text.ByteOrderMark + "One.\n", 0},
		{"one with CR LF line ends", "One.\r\n\r\nTwo.\r\n", 0},
		{"one with no final line feed", "One.\n\nTwo.", 0},
		{"one that ends in empty lines", "One.\n\n\n", 0},
		{"one that holds an ask as Dispatch writes it", askInItsStoredForm, 0},
		{"one that holds a size in minutes", taskOfNinetyMinutes, 0},
		{"one refused for its own shape", decisionHoldingOnlyAReading, 0},
		{"a list Dispatch writes with another marker", "* a\n* b\n", 1},
		{"a typed block with no id", ":::requirement{}\nOne.\n:::\n", 1},
		{"a table whose cells Dispatch pads", "|a|b|\n|-|-|\n|c|d|\n", 1},
	} {
		for _, write := range writes {
			var readings atomic.Int64
			blockReader = markdownReader{md: countedMarkdown{reader.md, &readings}}
			_, _, err := write.read(row.markdown)
			blockReader = reader
			if refused := row.markdown == decisionHoldingOnlyAReading; refused != errors.Is(err, ErrMisreadRendering) || !refused && err != nil {
				t.Errorf("%s of %s: %v", write.name, row.name, err)
			}
			if got := readings.Load(); got != row.again {
				t.Errorf("%s of %s read its rendering %d times, want %d", write.name, row.name, got, row.again)
			}
		}
	}
}

func TestAWriteThatReadsItsTextOnceAnswersAsTwoReadingsDo(t *testing.T) {
	t.Parallel()
	texts := corpusMarkdown(t)
	for name, markdown := range map[string]string{
		"a decision that holds only a reading": decisionHoldingOnlyAReading,
		"an ask as Dispatch writes it":         askInItsStoredForm,
		"a size of 90 minutes":                 taskOfNinetyMinutes,
		"a size spelled with a unit":           strings.Replace(taskOfNinetyMinutes, `"90"`, `"90m"`, 1),
		"a size with a leading zero":           strings.Replace(taskOfNinetyMinutes, `"90"`, `"090"`, 1),
		"a table past a write's padding":       "| a |" + strings.Repeat(" a |", 199) + "\n|" + strings.Repeat(" --- |", 200) + "\n" + strings.Repeat("| b |\n", 60),
		"two byte order marks":                 text.ByteOrderMark + text.ByteOrderMark + "One.\n",
		"a NUL":                                "One\x00two.\n",
		"a lone CR":                            "One\rtwo.\n",
		"a rendering that reads otherwise":     "2. [^N]:\n       12. *\n       --\n",
	} {
		texts = append(texts, namedMarkdown{name: name, markdown: markdown})
	}
	equal := 0
	for _, one := range texts {
		forms := []namedMarkdown{one}
		if doc, err := Parse(one.markdown); err == nil {
			if rendering, err := Render(doc); err == nil {
				forms = append(forms,
					namedMarkdown{name: one.name + ", rendered", markdown: rendering},
					namedMarkdown{name: one.name + ", rendered, with no final line feed", markdown: withoutFinalLineFeeds(rendering)},
				)
			}
		}
		for _, form := range forms {
			for _, write := range writes {
				doc, read, err := write.read(form.markdown)
				wantDoc, want, wantErr := twoReadings(write.tree, form.markdown)
				if withoutMintedIDs(fmt.Sprint(err), form.markdown) != withoutMintedIDs(fmt.Sprint(wantErr), form.markdown) {
					t.Errorf("%s of %s: %v, and two readings answer %v", write.name, form.name, err, wantErr)
					continue
				}
				if err != nil {
					continue
				}
				if got, want := withoutMintedIDs(read.Markdown, form.markdown), withoutMintedIDs(want.Markdown, form.markdown); got != want {
					t.Errorf("%s of %s stores %q, and two readings store %q", write.name, form.name, got, want)
				}
				if SameRendering(read.Markdown, form.markdown) {
					equal++
				}
				if got, want := withoutMintedIDs(fmt.Sprint(read.Offsets), form.markdown), withoutMintedIDs(fmt.Sprint(want.Offsets), form.markdown); got != want {
					t.Errorf("%s of %s has its blocks at %s, and two readings have them at %s", write.name, form.name, got, want)
				}
				if write.keeps && !namingIDs(read.Tree, doc, form.markdown).EqualWithBlockIDs(namingIDs(want.Tree, wantDoc, form.markdown)) {
					t.Errorf("%s of %s reads back as another tree than two readings give, or with ids from elsewhere", write.name, form.name)
				}
			}
		}
	}
	if equal < len(texts) {
		t.Fatalf("%d writes of %d texts rendered to their own text, too few to hold the shortcut", equal, len(texts))
	}
}

func TestTheReadBackOfATextReadOnceIsATreeOfItsOwn(t *testing.T) {
	t.Parallel()
	const markdown = "One.\n\n:::plan_task{#t1 serves=\"dispatch://DSP-1/spec#b-r1\" steps=\"implementer\" size=\"90\"}\nBuild it.\n:::\n"
	doc, read, err := ParseWritten(markdown, nil)
	if err != nil || read.Markdown != markdown {
		t.Fatalf("the text renders to %q (%v), want itself", read.Markdown, err)
	}
	if first, again := doc.Children[0].ID(), read.Tree.Children[0].ID(); again == "" || again == first {
		t.Errorf("the paragraph reads back with the id %q, want a new one beside the first tree's %q", again, first)
	}
	if again := read.Tree.Children[1].ID(); again != "t1" {
		t.Errorf("the task reads back with the id %q, want the t1 that the text writes", again)
	}
	first, again := doc.Children[1].Attrs.Block["serves"].([]string), read.Tree.Children[1].Attrs.Block["serves"].([]string)
	first[0] = "changed"
	if again[0] != "dispatch://DSP-1/spec#b-r1" {
		t.Errorf("a change of the first tree's list gives the read-back tree the list %q", again)
	}
}

func TestAnUploadSharesNoNodeWithWhatItIsMadeFrom(t *testing.T) {
	t.Parallel()
	texts := append(corpusMarkdown(t), namedMarkdown{name: "an ask as Dispatch writes it", markdown: askInItsStoredForm})
	asStored := 0
	for _, one := range texts {
		doc, read, err := ParseWritten(one.markdown, nil)
		if err != nil {
			continue
		}
		uploaded, unchanged := AsUploaded(doc)
		held := map[*Node]string{}
		for name, tree := range map[string]*Node{"text": doc, "read-back": read.Tree, "upload": uploaded} {
			Walk(tree, func(node *Node) bool {
				if other, shared := held[node]; shared {
					t.Errorf("%s: the %s's tree and the %s's share a %s", one.name, name, other, node.Type)
				}
				held[node] = name
				return true
			})
		}
		toRead, alsoUnchanged := AsUploadedToRead(doc)
		if alsoUnchanged != unchanged || unchanged != (toRead == doc) {
			t.Errorf("%s: an upload leaves the tree as it is: %t, and the form to read says %t and is the tree itself: %t", one.name, unchanged, alsoUnchanged, toRead == doc)
		}
		if unchanged {
			asStored++
		}
		if stored, err := Render(uploaded); err != nil {
			t.Errorf("%s: render the upload: %v", one.name, err)
		} else if checked, err := Render(toRead); err != nil || checked != stored {
			t.Errorf("%s: the form to read renders to %q (%v), and the upload to %q", one.name, checked, err, stored)
		}
	}
	if asStored == 0 || asStored == len(texts) {
		t.Fatalf("%d of %d texts are stored as they stand, too one-sided to hold both forms", asStored, len(texts))
	}
}

func twoReadings(tree func(string) (*Node, error), markdown string) (*Node, WrittenReadBack, error) {
	doc, err := tree(markdown)
	if err != nil {
		return nil, WrittenReadBack{}, err
	}
	read, found, refused, err := documentMisread(doc)
	return doc, read, refuseMisread(found, refused, err)
}

var mintedID = regexp.MustCompile(`[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}`)

func withoutMintedIDs(text, markdown string) string {
	names := map[string]string{}
	return mintedID.ReplaceAllStringFunc(text, func(id string) string {
		if strings.Contains(markdown, id) {
			return id
		}
		if names[id] == "" {
			names[id] = fmt.Sprintf("minted-%d", len(names)+1)
		}
		return names[id]
	})
}

func namingIDs(tree, first *Node, markdown string) *Node {
	ofFirst := map[string]bool{}
	Walk(first, func(node *Node) bool {
		ofFirst[node.ID()] = true
		return true
	})
	named := cloneNode(tree)
	minted := 0
	Walk(named, func(node *Node) bool {
		switch id := node.ID(); {
		case id == "" || strings.Contains(markdown, id):
		case ofFirst[id]:
			node.Attrs.BlockID = Some("of the first tree")
		default:
			minted++
			node.Attrs.BlockID = Some(fmt.Sprintf("new %d", minted))
		}
		return true
	})
	return named
}

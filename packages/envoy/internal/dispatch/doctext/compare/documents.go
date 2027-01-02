package compare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Kind is what differs in a fault. It holds no word of the text.
type Kind string

// The kinds of a fault. The first ones are differences of a reading, and NotWritten and those after it
// of a writing. UnlistedSpelling and AddedMark are faults only where a list of spellings holds.
const (
	AnotherRefusal    Kind = "another refusal"
	AnotherSize       Kind = "another verdict on size"
	AnotherBlock      Kind = "another block"
	AnotherMark       Kind = "another mark"
	AnotherID         Kind = "another id"
	AnotherAttribute  Kind = "another attribute"
	AnotherStart      Kind = "another start"
	AnotherDefinition Kind = "another answer whether there is a link definition"
	AnotherPlace      Kind = "another place of a block"
	AnotherCode       Kind = "another answer whether a reference stands in code"
	AnotherQuestion   Kind = "another place of a question"
	NotWritten        Kind = "a text that one copy cannot write"
	ReadsOtherwise    Kind = "a text that reads as another document"
	OtherWords        Kind = "other words"
	AnotherOffset     Kind = "another place in the written text"
	UnlistedSpelling  Kind = "a spelling that is not on the list"
	AddedMark         Kind = "a mark that only the editor writes"
)

// Fault is one difference of the two copies. Detail can hold words of the text.
type Fault struct {
	Kind   Kind
	Source doctext.Source
	Detail string
}

// Found is what the comparison of one text found. Spellings names what the two written texts spell
// differently, without a word of the text. Refused is the kind of refusal that both copies give the
// text as each Source. Written says that both copies took the text as a stored one and wrote it.
// Counts is what each copy counted in the stored text, Pmdoc's first, and is never compared. Blocks is
// the stored text as Pmdoc reads it. Broken says that both copies name the same typed blocks that break
// the rule of their type, and read the text as other blocks: one of them reads such a block as the
// blocks that it holds, which is no fault. CodeForms names the forms in which the two differ on purpose
// whether a word stands in code, and PlaceForms those in which the Go copy gives a block another end,
// which nobody repairs because that copy goes.
type Found struct {
	Faults     []Fault
	Spellings  []string
	CodeForms  []string
	PlaceForms []string
	Refused    map[doctext.Source]string
	Written    bool
	Counts     [2]doctext.Counts
	Blocks     []*pmdoc.Node
	Broken     bool
}

// Documents compares two copies text by text. Listed is the spellings that may differ: it is set for
// the documents that people wrote. Without it each spelling may differ that both copies read as the
// same document. Projects are the keys of the projects that exist, for the form of code that names an
// issue.
type Documents struct {
	Pmdoc, Editor doctext.Codec
	Listed        []Spelling
	Projects      map[string]bool
}

// Compare gives markdown to both copies as a sent and as a stored text, and has each read what the
// other wrote. Its error is a call that gave no answer.
func (d Documents) Compare(ctx context.Context, markdown string) (Found, error) {
	comparison := comparison{Documents: d, ctx: ctx, markdown: markdown, found: Found{Refused: map[doctext.Source]string{}}}
	err := comparison.run()
	return comparison.found, err
}

type comparison struct {
	Documents
	ctx      context.Context
	markdown string
	source   doctext.Source
	found    Found
}

func (c *comparison) fault(kind Kind, detail string, values ...any) {
	c.found.Faults = append(c.found.Faults, Fault{Kind: kind, Source: c.source, Detail: fmt.Sprintf(detail, values...)})
}

func (c *comparison) run() error {
	sources := []doctext.Source{doctext.Sent, doctext.Stored}
	read, err := c.read(sources, c.markdown)
	if err != nil {
		return err
	}
	same := true
	for index, source := range sources {
		c.source = source
		same = c.compareReadings(read[0][index], read[1][index]) && same
	}
	sent, stored := read[0][0], read[0][1]
	c.found.Counts, c.found.Blocks = [2]doctext.Counts{stored.Counts, read[1][1].Counts}, stored.Blocks
	if err := c.comparePlaces(); err != nil || !same {
		return err
	}
	if sent.Refused == nil && stored.Refused == nil {
		if kind, _ := otherBlocks(sent.Blocks, stored.Blocks, ""); kind != "" {
			c.source = doctext.Sent
			if _, err := c.compareWritings(sent.Blocks); err != nil {
				return err
			}
		}
	}
	if stored.Refused == nil {
		c.source = doctext.Stored
		c.found.Written, err = c.compareWritings(stored.Blocks)
	}
	return err
}

func (c *comparison) read(sources []doctext.Source, texts ...string) (read [2][]doctext.Reading, err error) {
	var pieces []doctext.Piece
	for _, source := range sources {
		for _, text := range texts {
			pieces = append(pieces, doctext.Piece{Markdown: text, Source: source, Place: doctext.Whole})
		}
	}
	for index, codec := range []doctext.Codec{c.Pmdoc, c.Editor} {
		if read[index], err = codec.Read(c.ctx, pieces); err != nil {
			return read, err
		}
	}
	return read, nil
}

func (c *comparison) compareReadings(server, editor doctext.Reading) bool {
	if kind := otherRefusal(server.Refused, editor.Refused); kind != "" {
		c.fault(kind, "%v; the editor: %v", server.Refused, editor.Refused)
		return false
	}
	if !slices.Equal(server.Broken, editor.Broken) {
		c.fault(AnotherRefusal, "the broken typed blocks %+v; the editor: %+v", server.Broken, editor.Broken)
	}
	if server.Refused != nil {
		c.found.Refused[c.source] = RefusalKind(server.Refused)
		if c.source == doctext.Sent {
			return true
		}
	}
	if kind, detail := otherBlocks(server.Blocks, editor.Blocks, ""); kind != "" {
		if len(server.Broken) > 0 && slices.Equal(server.Broken, editor.Broken) {
			c.found.Broken = true
			return false
		}
		c.fault(kind, "%s", detail)
		return false
	}
	if !slices.Equal(server.Starts, editor.Starts) {
		c.fault(AnotherStart, "%v; the editor: %v", server.Starts, editor.Starts)
	}
	if server.Links != editor.Links {
		c.fault(AnotherDefinition, "%v; the editor: %v", server.Links, editor.Links)
	}
	forms, samePlaces := placeFormsIn(c.markdown, server.Source, editor.Source)
	if !samePlaces {
		c.fault(AnotherPlace, "%s; the editor: %s", asJSON(server.Source), asJSON(editor.Source))
	}
	for _, name := range forms {
		if !slices.Contains(c.found.PlaceForms, name) {
			c.found.PlaceForms = append(c.found.PlaceForms, name)
		}
	}
	return true
}

func (c *comparison) comparePlaces() error {
	piece := []doctext.Piece{{Markdown: c.markdown, Source: doctext.Stored, Place: doctext.Whole}}
	server, err := c.Pmdoc.Places(c.ctx, piece)
	if err != nil {
		return err
	}
	editor, err := c.Editor.Places(c.ctx, piece)
	if err != nil {
		return err
	}
	c.source = doctext.Stored
	forms, sameCode := codeFormsIn(c.markdown, server[0], editor[0], c.Projects)
	c.found.CodeForms = forms
	if !sameCode {
		c.fault(AnotherCode, "%v; the editor: %v", server[0].Code, editor[0].Code)
	}
	if !slices.Equal(server[0].Questions, editor[0].Questions) || !slices.Equal(server[0].Answers, editor[0].Answers) ||
		server[0].Decision != editor[0].Decision {
		c.fault(AnotherQuestion, "%v %v %v; the editor: %v %v %v", server[0].Questions, server[0].Answers, server[0].Decision,
			editor[0].Questions, editor[0].Answers, editor[0].Decision)
	}
	return nil
}

func (c *comparison) compareWritings(blocks []*pmdoc.Node) (written bool, err error) {
	minted := 0
	pmdoc.EnsureBlockIDsWith(&pmdoc.Node{Type: "doc", Children: blocks}, func() string {
		minted++
		return "compared-" + strconv.Itoa(minted)
	})
	var writings [2]doctext.Writing
	for index, codec := range []doctext.Codec{c.Pmdoc, c.Editor} {
		answers, err := codec.Write(c.ctx, []doctext.Run{{Blocks: blocks, Place: doctext.Whole}})
		if err != nil {
			return false, err
		}
		writings[index] = answers[0]
	}
	server, editor := writings[0], writings[1]
	if server.Refused != nil || editor.Refused != nil {
		if kind := RefusalKind(server.Refused); kind == RefusalKind(editor.Refused) {
			c.found.Refused[c.source] = kind
			return false, nil
		}
		c.fault(NotWritten, "%v, %q; the editor: %v, %q", server.Refused, server.Markdown, editor.Refused, editor.Markdown)
		return false, nil
	}
	places, same, err := c.readAsTheSame(server.Markdown, editor.Markdown)
	if err != nil || !same {
		return err == nil, err
	}
	if !SameWords(addressOnce(server.Markdown), addressOnce(editor.Markdown)) {
		c.fault(OtherWords, "%q; the editor: %q", server.Markdown, editor.Markdown)
		return true, nil
	}
	c.compareSpelling(server.Markdown, editor.Markdown, places)
	if !samePlaces(server, editor) {
		c.fault(AnotherOffset, "%q %v %v; the editor: %q %v %v", server.Markdown, server.Starts, server.Offsets, editor.Markdown, editor.Starts, editor.Offsets)
	}
	return true, nil
}

func (c *comparison) readAsTheSame(server, editor string) (places [2][]pmdoc.SourceBlock, same bool, err error) {
	texts := []string{server, editor}
	if server == editor {
		texts = texts[:1]
		if server == c.markdown {
			return places, true, nil
		}
	}
	read, err := c.read([]doctext.Source{doctext.Stored}, texts...)
	if err != nil {
		return places, false, err
	}
	for reader, readings := range read {
		for index, reading := range readings {
			kind, detail := otherBlocks(read[0][0].Blocks, reading.Blocks, "")
			if reading.Refused != nil || kind != "" {
				c.fault(ReadsOtherwise, "%q; the editor: %q. Of these, text %d for reader %d: %v %s %s", server, editor, index+1, reader+1, reading.Refused, kind, detail)
				return places, false, nil
			}
			places[index] = reading.Source
		}
	}
	return places, true, nil
}

func (c *comparison) compareSpelling(server, editor string, places [2][]pmdoc.SourceBlock) {
	listed := c.Listed
	if listed == nil {
		listed = Spellings
	}
	var anywhere []Spelling
	for _, spelling := range listed {
		if spelling.From == 0 {
			anywhere = append(anywhere, spelling)
		} else if spelled, used := spelling.inLargeParagraphs(server, editor, places); used {
			editor = spelled
			c.found.Spellings = append(c.found.Spellings, spelling.Name)
		}
	}
	if server == editor {
		return
	}
	names, ok := spelledBy(anywhere, server, editor)
	if !ok {
		names = []string{spellingShape(server, editor)}
		if c.Listed != nil {
			c.fault(UnlistedSpelling, "%s: %q; the editor: %q", names[0], server, editor)
		}
	}
	c.found.Spellings = append(c.found.Spellings, names...)
	if c.Listed != nil && AddsAMark(addressOnce(server), addressOnce(editor)) {
		c.fault(AddedMark, "%q; the editor: %q", server, editor)
	}
}

func samePlaces(server, editor doctext.Writing) bool {
	if server.Markdown == editor.Markdown {
		return slices.Equal(server.Starts, editor.Starts) && slices.EqualFunc(server.Offsets, editor.Offsets, func(a, b pmdoc.BlockOffset) bool {
			return a.ID == b.ID && a.Type == b.Type && a.From == b.From && a.To == b.To
		})
	}
	same := func(a, b string) bool {
		return strings.HasPrefix(a, "\n") == strings.HasPrefix(b, "\n") && SameWords(addressOnce(a), addressOnce(b))
	}
	return slices.EqualFunc(blocksIn(server), blocksIn(editor), same) && slices.EqualFunc(server.Offsets, editor.Offsets, func(a, b pmdoc.BlockOffset) bool {
		return a.ID == b.ID && a.Type == b.Type && same(server.Markdown[a.From:a.To], editor.Markdown[b.From:b.To])
	})
}

func blocksIn(written doctext.Writing) []string {
	blocks := make([]string, len(written.Starts))
	end := len(written.Markdown)
	for index := len(blocks) - 1; index >= 0; index-- {
		blocks[index] = written.Markdown[written.Starts[index]:end]
		end = written.Starts[index]
	}
	return blocks
}

func otherBlocks(server, editor []*pmdoc.Node, path string) (Kind, string) {
	if len(server) != len(editor) {
		return AnotherBlock, fmt.Sprintf("in %q %s; the editor: %s", path, listOf(server), listOf(editor))
	}
	for index, block := range server {
		other, at := editor[index], path+"/"+strconv.Itoa(index)+" "+block.Type
		kind := otherBlock(block, other)
		if kind != "" {
			return kind, fmt.Sprintf("%s: %s; the editor: %s", at, asJSON(withoutChildren(block)), asJSON(withoutChildren(other)))
		}
		if kind, detail := otherBlocks(block.Children, other.Children, at); kind != "" {
			return kind, detail
		}
	}
	return "", ""
}

func listOf(blocks []*pmdoc.Node) string {
	listed := make([]string, len(blocks))
	for index, block := range blocks {
		listed[index] = fmt.Sprintf("%s %.40q", block.Type, pmdoc.TextContent(block))
	}
	return "[" + strings.Join(listed, ", ") + "]"
}

func otherBlock(server, editor *pmdoc.Node) Kind {
	switch {
	case server.Type != editor.Type || server.Text != editor.Text:
		return AnotherBlock
	case !(&pmdoc.Node{Marks: server.Marks}).Equal(&pmdoc.Node{Marks: editor.Marks}):
		return AnotherMark
	case server.ID() != editor.ID():
		return AnotherID
	case !(&pmdoc.Node{Type: server.Type, Attrs: server.Attrs}).Equal(&pmdoc.Node{Type: editor.Type, Attrs: editor.Attrs}):
		return AnotherAttribute
	}
	return ""
}

func withoutChildren(block *pmdoc.Node) *pmdoc.Node {
	return &pmdoc.Node{Type: block.Type, Text: block.Text, Attrs: block.Attrs, Marks: block.Marks}
}

func asJSON(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

var refusalKinds = []struct {
	err  error
	kind string
}{
	{pmdoc.ErrTooManyElements, "size"},
	{pmdoc.ErrBlockHTML, "block HTML"},
	{pmdoc.ErrAttributeValue, "the value of an attribute"},
	{pmdoc.ErrUnknownElement, "an unknown element"},
	{pmdoc.ErrBlockPointer, "a pointer to a block"},
	{pmdoc.ErrMisreadRendering, "a text that reads back otherwise"},
	{pmdoc.ErrRenderingRefused, "a text that cannot be read back"},
	{pmdoc.ErrPanic, "a panic"},
	{pmdoc.ErrSchema, "the schema"},
}

// RefusalKind is the kind of a refusal, without a word of the text that is refused.
func RefusalKind(err error) string {
	if err == nil {
		return ""
	}
	for _, known := range refusalKinds {
		if errors.Is(err, known.err) {
			return known.kind
		}
	}
	return "another refusal"
}

func otherRefusal(server, editor error) Kind {
	size := errors.Is(server, pmdoc.ErrTooManyElements)
	switch {
	case size != errors.Is(editor, pmdoc.ErrTooManyElements):
		return AnotherSize
	case RefusalKind(server) != RefusalKind(editor):
		return AnotherRefusal
	case server == nil:
		return ""
	}
	words, others := server.Error(), editor.Error()
	if size {
		words, others = withoutNumbers(words), withoutNumbers(others)
	}
	if words != others {
		return AnotherRefusal
	}
	return ""
}

func withoutNumbers(text string) string {
	return strings.Map(func(character rune) rune {
		if character >= '0' && character <= '9' {
			return -1
		}
		return character
	}, text)
}

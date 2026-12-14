// Package mdengine reads and writes Markdown with the editor's own engine: the headless engine of
// packages/proof-editor (src/engine-host.ts), bundled into engine.js from the same checkout by
// that package's `bun run build:engine` (`go generate` runs it) and run here in V8, so the server
// parses and writes a document with the parser and writer the browser runs. engine.js is a build
// output, never committed: a cgo build without it fails to compile at its go:embed.
//
// A cgo build runs the bundle in a pool of V8 isolates (engine_v8.go). A build without cgo has no
// V8: New and every method answer ErrUnavailable (engine_nocgo.go), so a binary that never parses
// still builds with CGO_ENABLED=0. Available says which this build is.
//
// Each call runs under a limit of CPU time (Config.CPULimit) and of heap (Config.HeapLimit), and a
// call past either answers ErrCPULimit or ErrMemoryLimit; the isolate it ran in is replaced, and the
// next call answers as ever.
package mdengine

//go:generate sh -c "cd ../../../../proof-editor && bun scripts/build-engine-bundle.ts"

import (
	"encoding/json"
	"errors"
	"sort"
	"time"
)

var (
	// ErrUnavailable is every answer of a build without cgo, which holds no V8.
	ErrUnavailable = errors.New("the Markdown engine needs a cgo build")
	// ErrCPULimit is the answer of a call whose CPU time passed Config.CPULimit.
	ErrCPULimit = errors.New("mdengine: the call passed its CPU time limit")
	// ErrMemoryLimit is the answer of a call whose isolate's heap passed Config.HeapLimit.
	ErrMemoryLimit = errors.New("mdengine: the call passed its heap limit")
	// ErrClosed is the answer of a call after Close.
	ErrClosed = errors.New("mdengine: the engine is closed")
)

// The default limits, each a stated multiple of one measurement: pmdoc's 225 corpus files
// (testdata/corpus), concatenated in name order with a blank line after each until they held
// 1,048,625 bytes, read strictly with ids minted, then written back, in one isolate that had read a
// small document first, under `go test` in a shared gVisor pod of 2 CPUs (2026-12-12). The read
// took 10.68 s of CPU time and left the isolate a heap of 489,652,224 bytes (438,615,468 used); the
// write took 5.73 s, and its isolate held 238,551,040 bytes.
const (
	// DefaultCPULimit is three times the read's 10.68 s, the costlier call, rounded up to 33 s:
	// room for costlier Markdown and runtime variation, while a runaway call is stopped.
	DefaultCPULimit = 33 * time.Second
	// DefaultHeapLimit is twice the heap the read left, rounded up to 934 MiB: room for a 1 MiB
	// read with a garbage collection behind, while an isolate that grows past the limit stops.
	DefaultHeapLimit = 934 << 20
)

// Config sets up an Engine. A zero field takes its default.
type Config struct {
	// Instances is how many isolates run calls at once, each one call at a time. It defaults to
	// runtime.GOMAXPROCS(0), but to no more isolates than hold HeapLimit each within the 4 GiB of
	// heap every isolate of the process shares, and New refuses more than that. An isolate is made
	// when a call finds none free and that heap has room for its HeapLimit, and kept.
	Instances int
	// CPULimit is the CPU time one call may take; it defaults to DefaultCPULimit.
	CPULimit time.Duration
	// HeapLimit is the heap, in bytes, an isolate may grow to; it defaults to DefaultHeapLimit.
	HeapLimit uint64
}

// SoftBreaks is what a read reads a soft line break as.
type SoftBreaks string

const (
	// SoftBreaksSpace reads it as a space: a document's lines are one paragraph.
	SoftBreaksSpace SoftBreaks = "space"
	// SoftBreaksLine reads it as a line break.
	SoftBreaksLine SoftBreaks = "line"
	// SoftBreaksInline reads it as the live editor reads it: a break drawn as a space and written
	// back as a line ending.
	SoftBreaksInline SoftBreaks = "inline"
)

// RawHTML is what a read reads raw HTML as.
type RawHTML string

const (
	// RawHTMLRefuse keeps an HTML comment as the characters written, as a document does.
	RawHTMLRefuse RawHTML = "refuse"
	// RawHTMLText draws an HTML comment as nothing, as a comment or a message body does.
	RawHTMLText RawHTML = "text"
)

// TypedBlocks is how a read reads typed blocks.
type TypedBlocks string

const (
	// TypedBlocksStrict refuses what the document service refuses (a Refusal).
	TypedBlocksStrict TypedBlocks = "strict"
	// TypedBlocksReadOnly draws a refused typed block as its lines, for display.
	TypedBlocksReadOnly TypedBlocks = "readOnly"
	// TypedBlocksNone reads with no block schema.
	TypedBlocksNone TypedBlocks = "none"
)

// ReadPolicy is what a read reads a document as.
type ReadPolicy struct {
	SoftBreaks  SoftBreaks  `json:"softBreaks"`
	RawHTML     RawHTML     `json:"rawHtml"`
	TypedBlocks TypedBlocks `json:"typedBlocks"`
	// MintIDs mints a block id for each block that names none; without it a block keeps only the
	// id its Markdown names.
	MintIDs bool `json:"mintIds"`
	// Inline reads one textblock's inline Markdown: no construct that opens a block opens, so a
	// leading list marker, heading marker, fence, quote marker or directive is text. pmdoc's
	// ParseInline, an edit's inline text, reads with it.
	Inline bool `json:"inline,omitempty"`
	// Stored reads a stored version's own bytes: under the strict reader, a bare opening line of a
	// typed block the block schema declares (`:::requirement`) reads as that block holding no
	// attributes. pmdoc's VersionSource reads with it.
	Stored bool `json:"stored,omitempty"`
	// DisplayHTML leaves a block of HTML's terminal line feeds out of its drawn atom for stored-text
	// Latest and Version display, without changing Body, strict reads or live editor loads.
	DisplayHTML bool `json:"displayHTML,omitempty"`
	// DisplayMisplaced preserves the server display's independent top-level-span reads after a
	// typed block stands outside its declared parent; browser imports leave it unset.
	DisplayMisplaced bool `json:"displayMisplaced,omitempty"`
	// SyntaxOnly answers the syntax tree the parse's remark steps left, and the question blocks it
	// declares, before any node of the schema is built, so it answers for markdown no document
	// holds. pmdoc's ParseTypedDirectiveOpen and QuestionBlocks read with it, and typed blocks
	// read as `none`.
	SyntaxOnly bool `json:"syntaxOnly,omitempty"`
	// Within is the typed block whose children the Markdown's top-level blocks are (pmdoc's
	// ParseFragmentInto), or "" for a document's own blocks: a typed block whose schema parents
	// name it may stand at the top level.
	Within string `json:"within,omitempty"`
	// Elements is the read's share of its write's element budget: the read weighs the syntax tree
	// against it before it builds the document, refuses markdown past it (a Refusal of the kind
	// "elements" whose Message is {"at": the byte offset that passed it}), and answers the weight
	// (ReadResult.Elements). A strict read also counts the blocks, lines, inline nodes, marks and
	// table cells its parse makes as it goes, beside the nodes the write's earlier reads counted
	// (ElementBudget.Nodes), stops the parse where that count passes twice the write's limit
	// (ElementBudget.Limit), and otherwise answers its own count (ReadResult.GuardNodes). A stopped
	// read answers an earlier block-nesting refusal from its parse; if typed or potentially nested
	// inline syntax requires another read, it reads only the relevant prefix, except where a typed
	// block needs the whole Markdown, and answers an earlier nesting refusal. A stop at an attention
	// match whose nesting may pass the bound needs the whole Markdown too, so the parse reads on
	// past it, counting nothing more, in place of that second read. Otherwise it answers a
	// Refusal whose Message is {"at": the byte offset where the parse stopped, "stopped": true}.
	// A read whose tables would pad their short rows with more empty cells than the write may
	// still add (ElementBudget.Padding) is refused once it is weighed, before its document is built
	// and ahead of a schema refusal: a Refusal of the kind "tablePadding" whose Message is
	// {"tables": the tables read up to the last one past it, "cells": the cells all of them would
	// add, "written" and "implied": that last table's written cells and its cells once padded}.
	// pmdoc's write budget reads with it.
	Elements *ElementBudget `json:"elements,omitempty"`
}

// ElementBudget is how many elements a read may make, how many bytes its Markdown opens with that
// the server wrote ahead of the caller's text (which make none), the write's whole element limit,
// how many nodes the write's earlier parses already counted against the parse guard, and how many
// empty cells the write's tables may still add to their short rows. A table whose padding passes
// Padding counts nothing toward the guard, nor does any table after it, so the read refuses the
// padding (the "tablePadding" refusal of ReadPolicy.Elements) unless the guard stops the parse
// elsewhere.
type ElementBudget struct {
	Remaining int `json:"remaining"`
	Server    int `json:"server"`
	Limit     int `json:"limit"`
	Nodes     int `json:"nodes"`
	Padding   int `json:"padding"`
}

// BlockSpan is where the block at Path, the child indices from the document down to it, stands
// in the Markdown, in byte offsets.
type BlockSpan struct {
	Path       []int              `json:"path"`
	From       int                `json:"from"`
	To         int                `json:"to"`
	Attributes []WrittenAttribute `json:"attributes,omitempty"`
}

// WrittenAttribute is an attribute a typed block's opening line wrote, before quoting and escaping.
type WrittenAttribute struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ReadResult is what a read answers.
type ReadResult struct {
	// Doc is the ProseMirror document, as its JSON.
	Doc json.RawMessage `json:"doc"`
	// Blocks holds each block, in document order, that the parse built from an mdast node with a
	// place in the Markdown, at that node's place.
	Blocks []BlockSpan `json:"blocks"`
	// Syntax is the mdast tree the parse's remark plugins left, when the read asked for it.
	Syntax *SyntaxNode `json:"syntax,omitempty"`
	// AskBlocks is each question block the syntax tree declares, in document order, the first of
	// each id, when the read asked for the syntax tree: the one ask-block reader's answer
	// (readAskBlocks of @legion/proof-editor/headless), which pmdoc's QuestionBlocks answers.
	AskBlocks []AskBlock `json:"askBlocks,omitempty"`
	// Elements is what the syntax tree weighs, when the read had an element budget.
	Elements int `json:"elements,omitempty"`
	// GuardNodes is how many nodes the parse guard counted while reading, when the read had a budget.
	GuardNodes int `json:"guardNodes,omitempty"`
}

// AskBlock is one question block of a read: its id, and the uuid its copied_from names in its
// canonical spelling, or "" where it names none.
type AskBlock struct {
	ID         string `json:"id"`
	CopiedFrom string `json:"copiedFrom"`
}

// WriteLimits bounds an intermediate writing in UTF-16 units and a second writing's final Markdown
// in UTF-8 bytes. Cap is checked before reading that writing to decide whether to keep it.
// A zero field sets no bound.
type WriteLimits struct {
	Ceiling int
	Cap     int
}

// WriteResult is what a write answers.
type WriteResult struct {
	Markdown string `json:"markdown"`
	// Blocks holds every block of the document except unidentified descendants of a table,
	// in document order, at the place its own output stands in Markdown: after the container
	// markers and indentation before its first line, to the end of its last line. Table padding
	// can produce many unidentified cells and paragraphs whose spans no caller needs. A table
	// descendant with a nonempty string blockId is always included, even under an unidentified
	// row or cell. A block that wrote nothing of its own stands empty where its next sibling
	// begins, else where its previous sibling ends, else where its parent begins.
	Blocks []BlockSpan `json:"blocks"`
}

type HTMLCommentResult struct {
	Value    string `json:"value"`
	ScanWork uint64 `json:"scanWork"`
}

// TableCodePipeFact uses the unexpanded document's table order and cell indexes, so a caller can
// point at the same cell its row and column edits address.
type TableCodePipeFact struct {
	Table  int    `json:"table"`
	Row    int    `json:"row"`
	Column int    `json:"column"`
	Code   string `json:"code"`
}

// SyntaxNode is a node of the mdast tree a read's remark plugins left. From and To are its place in
// byte offsets, both -1 where it has none. The other fields are the node's own where it has them:
// Value is the characters of a text, a code block, a code span, raw HTML or front matter, and Data
// the facts of the syntax the parse recorded on it that mdast's own fields do not keep.
type SyntaxNode struct {
	Type       string             `json:"type"`
	From       int                `json:"from"`
	To         int                `json:"to"`
	Children   []SyntaxNode       `json:"children,omitempty"`
	Depth      *int               `json:"depth,omitempty"`
	Ordered    *bool              `json:"ordered,omitempty"`
	Start      *int               `json:"start,omitempty"`
	Spread     *bool              `json:"spread,omitempty"`
	Checked    *bool              `json:"checked,omitempty"`
	Lang       *string            `json:"lang,omitempty"`
	Meta       *string            `json:"meta,omitempty"`
	URL        *string            `json:"url,omitempty"`
	Alt        *string            `json:"alt,omitempty"`
	Title      *string            `json:"title,omitempty"`
	Name       *string            `json:"name,omitempty"`
	Attributes map[string]*string `json:"attributes,omitempty"`
	Label      *string            `json:"label,omitempty"`
	Identifier *string            `json:"identifier,omitempty"`
	Align      []*string          `json:"align,omitempty"`
	Value      *string            `json:"value,omitempty"`
	Data       *SyntaxFacts       `json:"data,omitempty"`
	// The facts of a typed block's container directive: TypedOpening says its opening line is
	// `:::name{…}`, the form the document service writes, and Closed that a fence of its own
	// closes it. pmdoc's ParseTypedDirectiveOpen, VersionSource and RenderingOutline read them.
	TypedOpening bool `json:"typedOpening,omitempty"`
	Closed       bool `json:"closed,omitempty"`
}

// SyntaxFacts are the facts of the syntax a parse records on a node from the tokens it read
// (packages/proof-editor/src/syntax-facts.ts), each place in byte offsets and each column a count
// of columns: Resource on a link or a picture written with an address, Fence and FenceLines on a
// fenced code block, CodeSpan on a code span, Marker on a list item, Directive on a container
// directive, Label on a footnote definition and a footnote reference (its `[^label]`),
// CellDelimiters on a table row, ContentRuns on containers, ValueStarts and ValueLeads on a code
// block and a code span, and QuotePrefixes on the root.
type SyntaxFacts struct {
	Resource   *ResourceFacts   `json:"resource,omitempty"`
	Fence      *FenceFacts      `json:"fence,omitempty"`
	FenceLines *FenceLinesFacts `json:"fenceLines,omitempty"`
	CodeSpan   *CodeSpanFacts   `json:"codeSpan,omitempty"`
	Marker     *ListMarkerFacts `json:"marker,omitempty"`
	Directive  *DirectiveFacts  `json:"directive,omitempty"`
	Label      *SyntaxSpan      `json:"label,omitempty"`
	// Escapes is each character escape's backslash, recorded on the root by the tokenizer.
	Escapes               []int                       `json:"escapes,omitempty"`
	InlineSource          []InlineSourceFact          `json:"inlineSource,omitempty"`
	ParagraphContinuation *ParagraphContinuationFacts `json:"paragraphContinuation,omitempty"`
	// CellDelimiters is where each `|` of a table row's line stands that the parser reads as a
	// delimiter of the row's cells, in order: the header row's and each body row's, none for a row
	// whose line holds no such `|`. The row's own place is the node's From and To.
	CellDelimiters []int `json:"cellDelimiters,omitempty"`
	// The bundle and its Go reader ship together; no stored or deployed client reads these runs.
	// Keeping them compressed avoids repeating one start and column per blank line per ancestor.
	ContentRuns   ContentRuns        `json:"contentRuns,omitempty"`
	QuotePrefixes []QuotePrefixFacts `json:"quotePrefixes,omitempty"`
	// ValueStarts is where each run of a code block's or a code span's characters that the parser
	// reads as one token (a line of a code block's code past its indentation, a code span's
	// characters up to a line ending or backticks) and that starts with spaces or tabs starts, in
	// order, and ValueLeads how each starts, one for one.
	ValueStarts []int            `json:"valueStarts,omitempty"`
	ValueLeads  []ValueLeadFacts `json:"valueLeads,omitempty"`
}

// ContentRun is [start, count, step, column]: count line starts at start+i*step, each with column
// as counted by micromark's preprocessed codes, not as an offset.
type ContentRun [4]int

type ContentRuns []ContentRun

func (runs ContentRuns) AtOrAfter(offset int) (start, column int, found bool) {
	index := sort.Search(len(runs), func(index int) bool {
		run := runs[index]
		return run[0]+(run[1]-1)*run[2] >= offset
	})
	if index == len(runs) {
		return 0, 0, false
	}
	run := runs[index]
	start = run[0]
	if start < offset && run[2] > 0 {
		start += ((offset-start-1)/run[2] + 1) * run[2]
	}
	return start, run[3], true
}

func (runs *ContentRuns) appendStart(start, column int) {
	if len(*runs) > 0 {
		last := &(*runs)[len(*runs)-1]
		step := start - (last[0] + (last[1]-1)*last[2])
		if last[3] == column && (last[1] == 1 || step == last[2]) {
			last[1]++
			last[2] = step
			return
		}
	}
	*runs = append(*runs, ContentRun{start, 1, 0, column})
}

func (runs *ContentRuns) movePlaces(move func(int) int) {
	if len(*runs) == 0 {
		return
	}
	mapped := make(ContentRuns, 0, len(*runs))
	// MovePlaces accepts arbitrary callbacks; equal endpoint deltas do not imply an affine map.
	for _, run := range *runs {
		for index := range run[1] {
			mapped.appendStart(move(run[0]+index*run[2]), run[3])
		}
	}
	*runs = mapped
}

// ValueLeadFacts say how a run of a code block's or a code span's characters starts: Lead, the
// columns of spaces and tabs it starts with as the parser counts them, and Rest, how many of those
// are the virtual spaces left of a tab the containers or the code's indentation took only part
// of, which the code holds as spaces.
// Both are column counts, not offsets.
type ValueLeadFacts struct {
	Lead int `json:"lead"`
	Rest int `json:"rest"`
}

// ParagraphContinuationFacts retains the paragraph scope EOF would otherwise erase.
type ParagraphContinuationFacts struct {
	Start     int  `json:"start"`
	End       int  `json:"end"`
	LineEnded bool `json:"lineEnded"`
}

// ResourceFacts place an inline link's or picture's syntax: LabelEnd is the `]` its words end at,
// and Destination its address, without the angle brackets it may stand in.
type ResourceFacts struct {
	LabelEnd    int        `json:"labelEnd"`
	Destination SyntaxSpan `json:"destination"`
}

// SyntaxSpan is a place [Start, End) in byte offsets.
type SyntaxSpan struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// InlineSourceFact is a tokenizer's unresolved inline construct or attempted resource, including
// attempts that produced no syntax node. All places count UTF-8 bytes.
type InlineSourceFact struct {
	Type     string `json:"type"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
	Marker   string `json:"marker,omitempty"`
	Open     bool   `json:"open,omitempty"`
	Close    bool   `json:"close,omitempty"`
	Kind     string `json:"kind,omitempty"`
	Image    bool   `json:"image,omitempty"`
	LabelEnd *int   `json:"labelEnd,omitempty"`
	Closed   bool   `json:"closed,omitempty"`
	Defined  bool   `json:"defined,omitempty"`
}

// FenceFacts say whether a fenced code block's fence was closed.
type FenceFacts struct {
	Closed bool `json:"closed"`
}

// FenceLinesFacts place a fenced code block's fence lines: Opening, and Closing where a fence of
// its own closes the block.
type FenceLinesFacts struct {
	Opening FenceLineFacts  `json:"opening"`
	Closing *FenceLineFacts `json:"closing,omitempty"`
}

// FenceLineFacts place one fence line: Start at its first backtick or tilde, End at the end of
// the line's content (its info string and the whitespace after it included, its line ending not),
// and Width the length of its run.
type FenceLineFacts struct {
	Start int `json:"start"`
	End   int `json:"end"`
	Width int `json:"width"`
}

// CodeSpanFacts place a code span's backticks: OpenerEnd past its opening run, and CloserStart at
// its closing one.
type CodeSpanFacts struct {
	OpenerEnd   int `json:"openerEnd"`
	CloserStart int `json:"closerStart"`
}

// ListMarkerFacts place a list item's marker: Start at its first character, End past the bullet
// or the `.` or `)`, and ContentStart past the spaces or tabs after it that its content column
// counts.
type ListMarkerFacts struct {
	Start        int `json:"start"`
	End          int `json:"end"`
	ContentStart int `json:"contentStart"`
}

// DirectiveFacts place a container directive's fence lines, each from its first colon to the end
// of its line's content: Opening, and Closing where a fence of its own closes the directive.
type DirectiveFacts struct {
	Opening SyntaxSpan  `json:"opening"`
	Closing *SyntaxSpan `json:"closing,omitempty"`
}

// QuotePrefixFacts place one line's prefix of one block quote: Start at its `>`, MarkerEnd past
// it, and End past the space or tab after it that the prefix takes.
type QuotePrefixFacts struct {
	Start     int `json:"start"`
	MarkerEnd int `json:"markerEnd"`
	End       int `json:"end"`
}

// Refusal is a strict read's refusal of its Markdown, in the reader's words, with the 1-based line
// it names, or 0 where it names none, or a bounded write's refusal (WriteWithin), whose Kind is
// RefusalPastCeiling.
type Refusal struct {
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
	// Kind identifies the refusal independently of its words, so pmdoc preserves its sentinels.
	Kind string `json:"kind,omitempty"`
}

func (r *Refusal) Error() string { return r.Message }

// RefusalPastCeiling is the Kind of WriteWithin's Refusal: one writing the serializer assembled
// passed the write's ceiling, and the write stopped there.
const RefusalPastCeiling = "ceiling"

// ScriptError is a throw of the engine that is no refusal: a defect, or a request it cannot answer.
type ScriptError struct {
	Message string `json:"message"`
	Stack   string `json:"stack"`
}

func (e *ScriptError) Error() string { return "mdengine: " + e.Message }

// MovePlaces moves every place r holds by move: each block's span, and each syntax node's place
// and every place of the facts its parse recorded on it. A node's place of -1, which names none,
// stays -1. A column count or a fence's width is no place and stays as it is.
func (r *ReadResult) MovePlaces(move func(int) int) {
	for index := range r.Blocks {
		r.Blocks[index].From = move(r.Blocks[index].From)
		r.Blocks[index].To = move(r.Blocks[index].To)
	}
	if r.Syntax != nil {
		r.Syntax.movePlaces(move)
	}
}

func (node *SyntaxNode) movePlaces(move func(int) int) {
	if node.From >= 0 {
		node.From, node.To = move(node.From), move(node.To)
	}
	if node.Data != nil {
		node.Data.movePlaces(move)
	}
	for index := range node.Children {
		node.Children[index].movePlaces(move)
	}
}

func (facts *SyntaxFacts) movePlaces(move func(int) int) {
	span := func(span *SyntaxSpan) {
		span.Start, span.End = move(span.Start), move(span.End)
	}
	each := func(places []int) {
		for index := range places {
			places[index] = move(places[index])
		}
	}
	if resource := facts.Resource; resource != nil {
		resource.LabelEnd = move(resource.LabelEnd)
		span(&resource.Destination)
	}
	if lines := facts.FenceLines; lines != nil {
		lines.Opening.Start, lines.Opening.End = move(lines.Opening.Start), move(lines.Opening.End)
		if closing := lines.Closing; closing != nil {
			closing.Start, closing.End = move(closing.Start), move(closing.End)
		}
	}
	if code := facts.CodeSpan; code != nil {
		code.OpenerEnd, code.CloserStart = move(code.OpenerEnd), move(code.CloserStart)
	}
	if marker := facts.Marker; marker != nil {
		marker.Start, marker.End, marker.ContentStart = move(marker.Start), move(marker.End), move(marker.ContentStart)
	}
	if directive := facts.Directive; directive != nil {
		span(&directive.Opening)
		if directive.Closing != nil {
			span(directive.Closing)
		}
	}
	if facts.Label != nil {
		span(facts.Label)
	}
	each(facts.Escapes)
	if paragraph := facts.ParagraphContinuation; paragraph != nil {
		paragraph.Start, paragraph.End = move(paragraph.Start), move(paragraph.End)
	}
	for index := range facts.InlineSource {
		source := &facts.InlineSource[index]
		source.Start, source.End = move(source.Start), move(source.End)
		if source.LabelEnd != nil {
			end := move(*source.LabelEnd)
			source.LabelEnd = &end
		}
	}
	each(facts.CellDelimiters)
	facts.ContentRuns.movePlaces(move)
	for index := range facts.QuotePrefixes {
		prefix := &facts.QuotePrefixes[index]
		prefix.Start, prefix.MarkerEnd, prefix.End = move(prefix.Start), move(prefix.MarkerEnd), move(prefix.End)
	}
	each(facts.ValueStarts)
}

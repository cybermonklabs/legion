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
	// Instances is how many isolates run calls at once, each one call at a time; it defaults to
	// runtime.GOMAXPROCS(0). An isolate is made when a call finds none free, and kept.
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
}

// BlockSpan is where the block at Path, the child indices from the document down to it, stands
// in the Markdown, in byte offsets.
type BlockSpan struct {
	Path []int `json:"path"`
	From int   `json:"from"`
	To   int   `json:"to"`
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
}

// WriteResult is what a write answers.
type WriteResult struct {
	Markdown string `json:"markdown"`
	// Blocks holds every block of the document, in document order, at the place its own output
	// stands in Markdown: after the container markers and indentation before its first line, to
	// the end of its last line. A block that wrote nothing of its own stands empty where its next
	// sibling begins, else where its previous sibling ends, else where its parent begins.
	Blocks []BlockSpan `json:"blocks"`
}

// SyntaxNode is a node of the mdast tree a read's remark plugins left. From and To are its place in
// byte offsets, both -1 where it has none. The other fields are the node's own where it has them;
// Value is set for code, inlineCode, html and yaml alone.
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
	Name       *string            `json:"name,omitempty"`
	Attributes map[string]*string `json:"attributes,omitempty"`
	Label      *string            `json:"label,omitempty"`
	Identifier *string            `json:"identifier,omitempty"`
	Align      []*string          `json:"align,omitempty"`
	Value      *string            `json:"value,omitempty"`
}

// Refusal is a strict read's refusal of its Markdown, in the reader's words, with the 1-based line
// it names, or 0 where it names none.
type Refusal struct {
	Message string `json:"message"`
	Line    int    `json:"line,omitempty"`
}

func (r *Refusal) Error() string { return r.Message }

// ScriptError is a throw of the engine that is no refusal: a defect, or a request it cannot answer.
type ScriptError struct {
	Message string `json:"message"`
	Stack   string `json:"stack"`
}

func (e *ScriptError) Error() string { return "mdengine: " + e.Message }

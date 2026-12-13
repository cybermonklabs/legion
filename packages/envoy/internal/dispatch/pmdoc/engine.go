package pmdoc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// This file is the package's one way to the editor's Markdown engine: the bundle of
// @legion/proof-editor/headless that mdengine runs in V8. Every reading of Markdown into a tree and
// every writing of a tree as Markdown goes through engineRead and engineWrite; the tree model, the
// Yjs code and the tree edits stay in Go.

var (
	engineSchemaMu sync.Mutex
	// engineSchema is the manifest whose block schema the engine holds.
	engineSchema *compiledManifest
)

// engine returns the process's one engine (mdengine.Shared) with the installed manifest's block
// schema in it: a call after the manifest changed (an install, or a test's schema hook) installs
// the new schema first.
func engine() (*mdengine.Engine, error) {
	e, err := mdengine.Shared()
	if err != nil {
		return nil, err
	}
	current := active.Load()
	engineSchemaMu.Lock()
	defer engineSchemaMu.Unlock()
	if engineSchema != current {
		// The reader's manifest can differ from the JSON served to clients in a compatibility
		// test. Install what this process reads, not the manifest a route serves.
		raw, err := json.Marshal(current.schema)
		if err != nil {
			return nil, fmt.Errorf("pmdoc: encode the engine's block schema: %w", err)
		}
		if err := e.Install(raw); err != nil {
			return nil, fmt.Errorf("pmdoc: install the block schema in the Markdown engine: %w", err)
		}
		engineSchema = current
	}
	return e, nil
}

// engineRead reads markdown under policy into a tree, with each block's span and, where syntax is
// asked for, the parser's syntax tree with its places. A refusal of the strict reader answers
// ErrSchema with the reader's words (engineRefusal).
func engineRead(markdown string, policy mdengine.ReadPolicy, syntax bool) (*Node, mdengine.ReadResult, error) {
	e, err := engine()
	if err != nil {
		return nil, mdengine.ReadResult{}, err
	}
	result, err := e.Read(context.Background(), markdown, policy, syntax)
	if err != nil {
		return nil, mdengine.ReadResult{}, engineRefusal(err)
	}
	doc, err := decodeEngineTree(result.Doc, "", nil)
	if err != nil {
		return nil, result, err
	}
	return doc, result, nil
}

// engineWrite writes doc as Markdown, with the span each block's own output takes in it, and counts
// the bytes it wrote in RenderWork.
func engineWrite(doc *Node) (mdengine.WriteResult, error) {
	e, err := engine()
	if err != nil {
		return mdengine.WriteResult{}, err
	}
	raw, err := engineWriteJSON(doc)
	if err != nil {
		return mdengine.WriteResult{}, err
	}
	result, err := writeShared(e, raw)
	if err != nil {
		return mdengine.WriteResult{}, err
	}
	renderWork.Add(uint64(len(result.Markdown)))
	return result, nil
}

// engineReadRefusal is a strict read's refusal: the reader's refusal, with its line and kind, and
// the error it is to this package, ErrSchema or the sentinel its kind names, which errors.Is finds
// through it.
type engineReadRefusal struct {
	refusal *mdengine.Refusal
	err     error
}

func (e *engineReadRefusal) Error() string { return e.err.Error() }

func (e *engineReadRefusal) Unwrap() []error { return []error{e.err, e.refusal} }

// The strict reader's refusals of an element this build does not know, by their words
// (block-schema.ts), and the names UnknownElements gives each: the unknown type, the undeclared
// attributes, or an enum value's block and attribute (Element.unknownName).
var (
	unknownTypedBlock    = regexp.MustCompile(`^unknown typed block "([^"]*)"`)
	undeclaredAttribute  = regexp.MustCompile(`^typed block "[^"]*" does not declare attributes? (.*)$`)
	unlistedEnumValue    = regexp.MustCompile(`^typed block "([^"]*)" attribute "([^"]*)" must be one of `)
	quotedAttributeNames = regexp.MustCompile(`"([^"]*)"`)
	// typedNestingRefusal is the strict reader's refusal of a typed block opened past
	// maxTypedNesting (block-schema.ts), which this package answers as its nestingError.
	typedNestingRefusal = regexp.MustCompile(`^line \d+: a typed block opens inside \d+ typed blocks`)
	// paragraphLineRefusal is the strict reader's refusal of a paragraph line (paragraph-lines.ts):
	// `line <n>: ` and the reason.
	paragraphLineRefusal = regexp.MustCompile(`^line (\d+): `)
	// continuedTypedOpening is that refusal's reason for a typed block's opening that continues a
	// paragraph, which quotes the opening as JSON quotes a string.
	continuedTypedOpening = regexp.MustCompile(`^("(?:[^"\\]|\\.)*") continues a paragraph, so it is the paragraph's text rather than a typed block: `)
)

// continuedOpeningReason is why a typed block's opening that continues a paragraph is refused,
// after its line and the opening.
const continuedOpeningReason = "continues a paragraph, so it is the paragraph's text rather than a typed block: a typed block opens on a line of its own, indented less than four columns past the lines around it, and inline text holds no block; put it in code to write it as text"

// paragraphLineWords is message, the strict reader's refusal of a paragraph line
// (paragraphLineRefusal), in the words this package refuses the line in: a typed block's opening
// that continues a paragraph by its line and the opening, quoted as Go quotes it; a malformed
// directive, a leaf or a text directive by its reason alone, which names no line.
func paragraphLineWords(message string) string {
	line := paragraphLineRefusal.FindStringSubmatch(message)
	reason := message[len(line[0]):]
	opening := continuedTypedOpening.FindStringSubmatch(reason)
	if opening == nil {
		return reason
	}
	var written string
	if err := json.Unmarshal([]byte(opening[1]), &written); err != nil {
		return message
	}
	return fmt.Sprintf("line %s, %q, %s", line[1], written, continuedOpeningReason)
}

// engineRefusal answers a strict read's refusal as the error this package refuses such markdown
// with: ErrBlockHTML for an HTML block, ErrUnknownElement as well as ErrSchema for an element this
// build does not know, and ErrSchema with the reader's words for every other. Any other error
// answers as it came.
func engineRefusal(err error) error {
	var refusal *mdengine.Refusal
	if !errors.As(err, &refusal) {
		return err
	}
	var refused error = fmt.Errorf("%w: %s", ErrSchema, refusal.Message)
	switch {
	case refusal.Kind == "blockHtml":
		refused = ErrBlockHTML
	case refusal.Kind == "nesting" && refusal.Line > 0:
		refused = nestingError{line: refusal.Line - 1}
	case refusal.Kind == "inlineNesting" && refusal.Line > 0:
		refused = nestingError{line: refusal.Line - 1, inline: true}
	case refusal.Line > 0 && typedNestingRefusal.MatchString(refusal.Message):
		refused = nestingError{line: refusal.Line - 1, typed: true}
	case unknownTypedBlock.MatchString(refusal.Message):
		refused = unknownElement(refused, unknownTypedBlock.FindStringSubmatch(refusal.Message)[1])
	case undeclaredAttribute.MatchString(refusal.Message):
		var names []string
		for _, name := range quotedAttributeNames.FindAllStringSubmatch(undeclaredAttribute.FindStringSubmatch(refusal.Message)[1], -1) {
			names = append(names, name[1])
		}
		refused = unknownElement(refused, names...)
	case unlistedEnumValue.MatchString(refusal.Message):
		match := unlistedEnumValue.FindStringSubmatch(refusal.Message)
		// The service has always named the attribute with a colon before the value's refusal.
		words := fmt.Errorf("%w: %s: %s", ErrSchema, strings.TrimSuffix(match[0], " must be one of "), refusal.Message[len(match[0])-len("must be one of "):])
		refused = unknownElement(words, Element{Kind: ChoiceElement, Block: match[1], Attribute: match[2]}.unknownName())
	case paragraphLineRefusal.MatchString(refusal.Message):
		refused = fmt.Errorf("%w: %s", ErrSchema, paragraphLineWords(refusal.Message))
	}
	return &engineReadRefusal{refusal: refusal, err: refused}
}

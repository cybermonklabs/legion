package pmdoc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sync"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// This file is the package's one way to the editor's Markdown engine: the bundle of
// @legion/proof-editor/headless that mdengine runs in V8. Every reading of Markdown into a tree and
// every writing of a tree as Markdown goes through engineRead and engineWrite; the tree model, the
// Yjs code and the tree edits stay in Go.

// theEngine is the process's engine, made on its first use.
var theEngine = sync.OnceValues(func() (*mdengine.Engine, error) {
	return mdengine.New(mdengine.Config{})
})

var (
	engineSchemaMu sync.Mutex
	// engineSchema is the manifest whose block schema the engine holds.
	engineSchema *compiledManifest
)

// engine returns the process's engine with the installed manifest's block schema in it: a call
// after the manifest changed (an install, or a test's schema hook) installs the new schema first.
func engine() (*mdengine.Engine, error) {
	e, err := theEngine()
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

// engineWrite writes doc as Markdown, with the span each block's own output takes in it.
func engineWrite(doc *Node) (mdengine.WriteResult, error) {
	e, err := engine()
	if err != nil {
		return mdengine.WriteResult{}, err
	}
	raw, err := doc.JSON()
	if err != nil {
		return mdengine.WriteResult{}, err
	}
	return e.Write(context.Background(), raw)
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
)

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
		refused = unknownElement(refused, Element{Kind: ChoiceElement, Block: match[1], Attribute: match[2]}.unknownName())
	}
	return &engineReadRefusal{refusal: refusal, err: refused}
}

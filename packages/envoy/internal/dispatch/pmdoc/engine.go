package pmdoc

import (
	"context"
	"errors"
	"fmt"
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
		if err := e.Install(current.json); err != nil {
			return nil, fmt.Errorf("pmdoc: install the block schema in the Markdown engine: %w", err)
		}
		engineSchema = current
	}
	return e, nil
}

// engineRead reads markdown under policy into a tree, with each block's span and, where syntax is
// asked for, the parser's syntax tree with its places. A refusal of the strict reader answers
// ErrSchema with the reader's words.
func engineRead(markdown string, policy mdengine.ReadPolicy, syntax bool) (*Node, mdengine.ReadResult, error) {
	e, err := engine()
	if err != nil {
		return nil, mdengine.ReadResult{}, err
	}
	result, err := e.Read(context.Background(), markdown, policy, syntax)
	if err != nil {
		return nil, mdengine.ReadResult{}, engineRefusal(err)
	}
	doc, err := FromJSON(result.Doc)
	if err != nil {
		return nil, mdengine.ReadResult{}, fmt.Errorf("pmdoc: decode the Markdown engine's tree: %w", err)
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

// engineRefusal answers a strict read's refusal as ErrSchema with the reader's words, and any other
// error as it came.
func engineRefusal(err error) error {
	var refusal *mdengine.Refusal
	if !errors.As(err, &refusal) {
		return err
	}
	return fmt.Errorf("%w: %s", ErrSchema, refusal.Message)
}

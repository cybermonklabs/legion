package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type part struct {
	Markdown  string   `json:"markdown"`
	Opens     bool     `json:"opens"`
	Footnotes []string `json:"footnotes,omitempty"`
	Find      string   `json:"find,omitempty"`
	With      string   `json:"with,omitempty"`
	Whole     bool     `json:"whole,omitempty"`
	From      int      `json:"from,omitempty"`
	To        int      `json:"to,omitempty"`
	Inside    *inside  `json:"inside,omitempty"`
}

type request struct {
	Op       string          `json:"op"`
	Markdown string          `json:"markdown"`
	Doc      json.RawMessage `json:"doc,omitempty"`
	IDs      []string        `json:"ids,omitempty"`
	Parts    []part          `json:"parts,omitempty"`
	Blocks   []changedBlock  `json:"blocks,omitempty"`
}

type writtenPart struct {
	Markdown string            `json:"markdown"`
	Lines    []int             `json:"lines"`
	Content  []json.RawMessage `json:"content"`
	Open     bool              `json:"open"`
	Same     bool              `json:"same"`
	// Why says what keeps a stretch from standing for its part of the block.
	Why string `json:"why"`
}

type answer struct {
	Parts    []writtenPart      `json:"parts"`
	Doc      json.RawMessage    `json:"doc"`
	Markdown string             `json:"markdown"`
	Lines    []int              `json:"lines"`
	Steps    map[string]float64 `json:"steps"`
	Error    *struct {
		Message string `json:"message"`
		Stack   string `json:"stack"`
	} `json:"error"`
}

// encodeRequest gives the request the ids that its new blocks may need.
func encodeRequest(r request) []byte {
	r.IDs = idsFor(r)
	return encode(r)
}

func encode(value any) []byte {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	check(encoder.Encode(value))
	return out.Bytes()
}

// writersSize is the size from which the engine writes a paragraph with every backslash, in its file.
const writersSize = "=4096,"

// everyEscapeFrom gives the engine another such size, so that small texts are compared as large ones.
// A file whose writer has one spelling for texts of any size has no such size.
func everyEscapeFrom(size int) func(string) string {
	if size == 4096 {
		return nil
	}
	said := sync.Once{}
	return func(text string) string {
		found := strings.Count(text, writersSize)
		said.Do(func() { fmt.Printf("SIZE from=%d places=%d\n", size, found) })
		if found > 1 {
			panic("the size of the engine's writer stands in the file several times")
		}
		return strings.Replace(text, writersSize, fmt.Sprintf("=%d,", size), 1)
	}
}

func newEngine(config mdengine.Config) *mdengine.Engine {
	engine, err := mdengine.New(config)
	check(err)
	check(engine.Install(pmdoc.SchemaJSON()))
	check(engine.Warm(context.Background()))
	return engine
}

var minted atomic.Int64

// idsFor gives as many ids as the texts can open blocks without one: no more than they hold runs of
// three colons.
func idsFor(r request) []string {
	opened := strings.Count(r.Markdown, ":::")
	for _, p := range r.Parts {
		opened += strings.Count(p.Markdown, ":::") + strings.Count(p.With, ":::")
	}
	for _, b := range r.Blocks {
		for _, change := range b.Changes {
			opened += strings.Count(change.With, ":::")
		}
	}
	ids := make([]string, opened)
	for index := range ids {
		ids[index] = "e-" + strconv.FormatInt(minted.Add(1), 10)
	}
	return ids
}

func ask(engine *mdengine.Engine, r request) (answer, error) {
	text, err := engine.Call(context.Background(), encodeRequest(r))
	if err != nil {
		return answer{}, err
	}
	return decodeAnswer(text)
}

func decodeAnswer(text string) (answer, error) {
	var got answer
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		return answer{}, err
	}
	if got.Error != nil {
		return answer{}, errors.New(got.Error.Message + "\n" + got.Error.Stack)
	}
	return got, nil
}

func blocksOf(content []json.RawMessage) []*pmdoc.Node {
	if len(content) == 0 {
		return nil
	}
	var doc bytes.Buffer
	doc.WriteString(`{"type":"doc","content":[`)
	for index, block := range content {
		if index > 0 {
			doc.WriteByte(',')
		}
		doc.Write(block)
	}
	doc.WriteString("]}")
	tree, err := pmdoc.JSONTreeDecoder{}.FromJSON(doc.Bytes())
	check(err)
	return tree.Children
}

func check(err error) {
	if err != nil && private {
		panic("an error, whose words stay here")
	}
	if err != nil {
		panic(fmt.Sprintf("%+v", err))
	}
}

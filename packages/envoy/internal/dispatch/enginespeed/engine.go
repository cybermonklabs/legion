package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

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
}

type request struct {
	Op       string          `json:"op"`
	Markdown string          `json:"markdown,omitempty"`
	Doc      json.RawMessage `json:"doc,omitempty"`
	Parts    []part          `json:"parts,omitempty"`
	Blocks   []changedBlock  `json:"blocks,omitempty"`
}

type writtenPart struct {
	Markdown string            `json:"markdown"`
	Lines    []int             `json:"lines"`
	Content  []json.RawMessage `json:"content"`
	Open     bool              `json:"open"`
	Same     bool              `json:"same"`
	Piece    *cutPiece         `json:"piece"`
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

func encode(value any) []byte {
	var out bytes.Buffer
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	check(encoder.Encode(value))
	return out.Bytes()
}

func newEngine(config mdengine.Config) *mdengine.Engine {
	engine, err := mdengine.New(config)
	check(err)
	check(engine.Install(pmdoc.SchemaJSON()))
	check(engine.Warm(context.Background()))
	return engine
}

func ask(engine *mdengine.Engine, r request) (answer, error) {
	text, err := engine.Call(context.Background(), encode(r))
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

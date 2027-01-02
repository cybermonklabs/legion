package editorcode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

var (
	sourceNames = map[doctext.Source]string{doctext.Sent: "sent", doctext.Stored: "stored"}
	placeNames  = map[doctext.Place]string{doctext.Whole: "whole", doctext.Opening: "opening", doctext.Inside: "inside"}
)

type wireRequest struct {
	Op     string      `json:"op"`
	Pieces []wirePiece `json:"pieces,omitempty"`
	Runs   []wireRun   `json:"runs,omitempty"`
}

type wirePiece struct {
	Markdown  string   `json:"markdown"`
	Source    string   `json:"source"`
	Place     string   `json:"place"`
	Footnotes []string `json:"footnotes,omitempty"`
	WriteBack bool     `json:"writeBack,omitempty"`
}

type wireRun struct {
	Blocks    json.RawMessage `json:"blocks"`
	Before    json.RawMessage `json:"before,omitempty"`
	Place     string          `json:"place"`
	Footnotes []string        `json:"footnotes,omitempty"`
}

type wireAnswer struct {
	Readings []wireReading `json:"readings"`
	Writings []wireWriting `json:"writings"`
	Error    *wireError    `json:"error"`
}

type wireError struct {
	Message string `json:"message"`
	Stack   string `json:"stack"`
}

type wireReading struct {
	Kind    string            `json:"kind"`
	Blocks  []json.RawMessage `json:"blocks"`
	Starts  []int             `json:"starts"`
	Links   bool              `json:"links"`
	Counts  *wireCounts       `json:"counts"`
	Source  []wireSourceBlock `json:"source"`
	Broken  []wireBrokenBlock `json:"broken"`
	Written *wireWriting      `json:"written"`
	Refused *wireRefusal      `json:"refused"`
}

type wireCounts struct {
	Elements int `json:"elements"`
	Nodes    int `json:"nodes"`
	Cells    int `json:"cells"`
}

type wireSourceBlock struct {
	Path       string            `json:"path"`
	Type       string            `json:"type"`
	ID         *string           `json:"id"`
	From       int               `json:"from"`
	To         int               `json:"to"`
	Attributes map[string]string `json:"attributes"`
}

type wireBrokenBlock struct {
	Type  string  `json:"type"`
	ID    *string `json:"id"`
	Line  int     `json:"line"`
	Rule  string  `json:"rule"`
	Broke string  `json:"broke"`
}

type wireRefusal struct {
	Kind   string            `json:"kind"`
	Reason string            `json:"reason"`
	Row    *wireWideRow      `json:"row"`
	Typed  *wireTypedBlock   `json:"typed"`
	Block  *wireRefusedPlace `json:"block"`
}

type wireWideRow struct {
	Cells   int    `json:"cells"`
	Width   int    `json:"width"`
	Opening string `json:"opening"`
}

type wireTypedBlock struct {
	Name       string            `json:"name"`
	Attributes map[string]string `json:"attributes"`
	Line       int               `json:"line"`
}

type wireRefusedPlace struct {
	Index int `json:"index"`
	From  int `json:"from"`
	To    int `json:"to"`
}

type wireWriting struct {
	Kind       string            `json:"kind"`
	Reason     string            `json:"reason"`
	Markdown   string            `json:"markdown"`
	Starts     []int             `json:"starts"`
	Offsets    []wireBlockOffset `json:"offsets"`
	Same       bool              `json:"same"`
	Misread    string            `json:"misread"`
	Unreadable string            `json:"unreadable"`
	Counts     *wireCounts       `json:"counts"`
}

type wireBlockOffset struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	From int    `json:"from"`
	To   int    `json:"to"`
}

func encode(request wireRequest) ([]byte, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(request); err != nil {
		return nil, err
	}
	return encoded.Bytes(), nil
}

func decode(answer string) (wireAnswer, error) {
	var decoded wireAnswer
	decoder := json.NewDecoder(bytes.NewReader([]byte(answer)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil {
		return wireAnswer{}, fmt.Errorf("decode the answer: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return wireAnswer{}, errors.New("more stands after the answer")
	}
	if decoded.Error != nil {
		return wireAnswer{}, fmt.Errorf("the editor's code ended with %q", decoded.Error.Message)
	}
	return decoded, nil
}

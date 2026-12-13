// Package readingcensus is the Go half of scripts/dispatch/reading-change-census.ts, which counts
// the stored texts whose reading a change to Dispatch's Markdown readers changes. The census runs
// TestReadingCensusDump once in a tree of the base and once in a tree with the change applied, over
// the same input, and compares the two outputs text by text; so this file calls only readers every
// such tree has, and judges nothing itself. A reader's refusal of a text is part of its reading:
// it is recorded where the reading would be, so the census compares it between the trees too. A
// read the engine did not answer is no reading of the text, and is recorded apart (Unread).
package readingcensus

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/text/plain"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// dumpInput is one stored text: Markdown, or for a live document the doc_updates rows a room load
// folds (docs.PgVersioned.loadStored: every update at or below the head, in version order).
type dumpInput struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	MD      string   `json:"md"`
	Updates []string `json:"updates"`
}

type outcome struct {
	Tree    json.RawMessage `json:"tree,omitempty"`
	Refused string          `json:"refused,omitempty"`
}

type question struct {
	ID         string `json:"id"`
	CopiedFrom string `json:"copied_from,omitempty"`
}

type questionsOutcome struct {
	Blocks  []question `json:"blocks,omitempty"`
	Refused string     `json:"refused,omitempty"`
}

type splitBlock struct {
	Type string `json:"type"`
	From int    `json:"from"`
	To   int    `json:"to"`
	Hash string `json:"hash"`
}

type splitOutcome struct {
	Blocks  []splitBlock `json:"blocks,omitempty"`
	Refused string       `json:"refused,omitempty"`
}

// shownRef is a reference or mention a reader is shown in one display tree, and whether that tree
// shows it inside code, where no reader links it; or, where the extraction refused the text, its
// refusal in the reference's place.
type shownRef struct {
	Ref     string `json:"ref,omitempty"`
	Code    bool   `json:"code"`
	Refused string `json:"refused,omitempty"`
}

type dumpOutput struct {
	ID      string            `json:"id"`
	Display json.RawMessage   `json:"display,omitempty"`
	Parse   *outcome          `json:"parse,omitempty"`
	Write   *outcome          `json:"write,omitempty"`
	Asks    *questionsOutcome `json:"asks,omitempty"`
	Split   *splitOutcome     `json:"split,omitempty"`
	Check   string            `json:"check,omitempty"`
	Shown   []shownRef        `json:"shown,omitempty"`
	// Unresolved counts what the display tree's mention reads asked to resolve and the census does
	// not (resolver): one for each of its texts that holds a `#id`, and one for each short id.
	Unresolved int      `json:"unresolved,omitempty"`
	Live       *outcome `json:"live,omitempty"`
	// Unread names each reader the engine did not answer for this text, with why; that reader's
	// reading is not recorded.
	Unread map[string]string `json:"unread,omitempty"`
	Panic  string            `json:"panic,omitempty"`
}

var itemKinds = map[string]bool{
	"comment": true, "message": true, "ask-question": true, "ask-option-label": true,
	"ask-option-description": true, "ask-answer": true, "ask-resolution": true,
}

func TestReadingCensusDump(t *testing.T) {
	in, out := os.Getenv("READING_CENSUS_IN"), os.Getenv("READING_CENSUS_OUT")
	if in == "" || out == "" {
		t.Skip("READING_CENSUS_IN and READING_CENSUS_OUT name the census's input and output")
	}
	// An engine that reads nothing reads every text alike in both trees, and the census would
	// count no change, so the engine must read a list as a list before any text is read.
	const list = "- a\n- b\n"
	if parsed, err := pmdoc.Parse(list); err != nil || !twoItemList(parsed) {
		t.Fatalf("Parse(%q) answered no two-item list (%v): the engine does not read Markdown in this build, which needs cgo and the engine bundle", list, err)
	}
	if !twoItemList(pmdoc.ReadForDisplay(list, pmdoc.DisplayLatest)) {
		t.Fatalf("ReadForDisplay(%q) answered no two-item list: the engine does not read Markdown in this build, which needs cgo and the engine bundle", list)
	}
	display := &displayLog{other: slog.NewTextHandler(os.Stderr, nil)}
	previous := slog.Default()
	slog.SetDefault(slog.New(display))
	t.Cleanup(func() { slog.SetDefault(previous) })
	keys, err := issueKeys(os.Getenv("READING_CENSUS_ISSUES"))
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(in)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	sink, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	written := bufio.NewWriter(sink)
	reader := bufio.NewReader(source)
	origins := text.NewOrigins("https://dispatch.example")
	for {
		line, err := reader.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var input dumpInput
			if jerr := json.Unmarshal(line, &input); jerr != nil {
				t.Fatalf("read %s: %v", in, jerr)
			}
			encoded, jerr := json.Marshal(dump(input, origins, keys, display))
			if jerr != nil {
				t.Fatal(jerr)
			}
			if _, werr := written.Write(append(encoded, '\n')); werr != nil {
				t.Fatal(werr)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := written.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}
}

func twoItemList(doc *pmdoc.Node) bool {
	return doc != nil && len(doc.Children) == 1 && doc.Children[0].Type == "bullet_list" && len(doc.Children[0].Children) == 2
}

func dump(input dumpInput, origins text.Origins, keys knownKeys, display *displayLog) (record dumpOutput) {
	record.ID = input.ID
	defer func() {
		if recovered := recover(); recovered != nil {
			record = dumpOutput{ID: input.ID, Panic: fmt.Sprint(recovered)}
		}
	}()
	if input.Kind == "live-document" {
		record.Live = liveTree(input.Updates)
		return record
	}
	// The strict reads of one text share the engine's answer while a hold stands, so a reader
	// that makes a read the harness made first takes that read's answer.
	release := pmdoc.HoldSharedReads()
	defer release()
	md := input.MD
	// Each kind is read in the mode its readers are shown it in: a body in the body mode, every
	// other text in the latest mode (texttrees.ModeOfKind), and a version as the version route
	// reads it (api/artifacts.go).
	mode := texttrees.ModeOfKind(input.Kind)
	if input.Kind == "document-version" {
		mode = pmdoc.DisplayVersion
	}
	tree, failure, panicked := display.read(md, mode)
	switch {
	case panicked != "":
		record.Panic = panicked
	case failure != "":
		record.unread("display", failure)
	default:
		record.Display = treeJSON(tree)
		names := &resolver{keys: keys}
		shown, err := shownRefs(tree, origins, names)
		if record.verdict("mentions", err) {
			record.Shown = shown
		}
		record.Unresolved = names.asked
	}
	if parsed, err := pmdoc.Parse(md); record.verdict("parse", err) {
		record.Parse = result(parsed, err)
	}
	if input.Kind == "document-version" {
		if written, err := pmdoc.ParseForWrite(md, nil); record.verdict("write", err) {
			record.Write = result(written, err)
		}
		if blocks, err := pmdoc.QuestionBlocks(md); record.verdict("question blocks", err) {
			record.Asks = &questionsOutcome{}
			if err != nil {
				record.Asks.Refused = err.Error()
			}
			for _, block := range blocks {
				record.Asks.Blocks = append(record.Asks.Blocks, question{ID: block.ID, CopiedFrom: block.CopiedFrom})
			}
		}
	}
	var parseErr error
	if itemKinds[input.Kind] {
		// Split takes a parse the engine did not answer for a refusal and cuts the body at its
		// syntax tree instead, so its answer does not say whether the engine answered. Its parse
		// is made here first, and Split's own takes this one's answer.
		_, _, parseErr = pmdoc.ParseWithSourceStarts(md)
		answered := record.verdict("split", parseErr)
		if blocks, err := itemblocks.Split(md); record.verdict("split", err) && answered {
			record.Split = &splitOutcome{}
			if err != nil {
				record.Split.Refused = err.Error()
			}
			for _, block := range blocks {
				record.Split.Blocks = append(record.Split.Blocks, splitBlock{Type: block.Type, From: block.From, To: block.To, Hash: block.Hash})
			}
		}
	}
	if input.Kind == "comment" || input.Kind == "message" {
		// Check makes Split's parse, reads a refused body's decision card (FindDecisionCard, the
		// read QuestionBlocks makes) and reads the body again where the browser's reader reads it
		// otherwise, and takes any of those reads the engine did not answer as a body holding no
		// card; so each is made here too, and a failure of any is Check's.
		_, cardErr := pmdoc.QuestionBlocks(md)
		reads := []error{parseErr, cardErr}
		if again, differs := readerCopy(md); differs {
			_, againErr := pmdoc.Parse(again)
			_, againCardErr := pmdoc.QuestionBlocks(again)
			reads = append(reads, againErr, againCardErr)
		}
		answered := true
		for _, err := range reads {
			answered = record.verdict("check", err) && answered
		}
		if err := itemblocks.Check("body", md); record.verdict("check", err) && answered {
			record.Check = "ok"
			if err != nil {
				record.Check = reflect.TypeOf(err).String() + ": " + err.Error()
			}
		}
	}
	return record
}

// verdict reports whether err, a reader's answer for the text, is a reading of it: no error, or a
// refusal that production answers too. A panic pmdoc recovered is the record's Panic, and a read
// the engine did not answer is the reader's entry in Unread; neither is a reading.
func (r *dumpOutput) verdict(reader string, err error) bool {
	if errors.Is(err, pmdoc.ErrPanic) {
		if r.Panic == "" {
			r.Panic = err.Error()
		}
		return false
	}
	if failure := engineFailure(err); failure != "" {
		r.unread(reader, failure)
		return false
	}
	return true
}

func (r *dumpOutput) unread(reader, why string) {
	if r.Unread == nil {
		r.Unread = map[string]string{}
	}
	if _, held := r.Unread[reader]; !held {
		r.Unread[reader] = why
	}
}

// engineFailure is why err is no reading of the text, or "" where err is nil or a verdict on the
// text. pmdoc.EngineFailed names the failures mdengine exports: a build without the engine, a
// closed engine, a call past its CPU time or heap limit, a throw of its script. mdengine answers
// its other failures, a throw out of the bundle or an answer that is no JSON among them, in its own
// words, which begin "mdengine: ", where its one verdict, a *mdengine.Refusal, is in the reader's.
func engineFailure(err error) string {
	if err == nil {
		return ""
	}
	if _, refused := errors.AsType[*mdengine.Refusal](err); refused {
		return ""
	}
	if pmdoc.EngineFailed(err) || inEngineWords(err) {
		return err.Error()
	}
	return ""
}

func inEngineWords(err error) bool {
	if strings.HasPrefix(err.Error(), "mdengine: ") {
		return true
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		inner := wrapped.Unwrap()
		return inner != nil && inEngineWords(inner)
	case interface{ Unwrap() []error }:
		for _, inner := range wrapped.Unwrap() {
			if inEngineWords(inner) {
				return true
			}
		}
	}
	return false
}

// readerCopy is itemblocks' readerCopy (bounds.go): the body Check parses again as the browser's
// reader reads it, and whether Check does.
func readerCopy(body string) (string, bool) {
	if !strings.Contains(strings.ReplaceAll(body, "\r\n", ""), "\r") {
		return body, strings.HasPrefix(body, plain.ByteOrderMark)
	}
	return pmdoc.LineFeeds(body), true
}

// displayLog takes what pmdoc logs of a display read. ReadForDisplay answers the text's literal
// characters for every read it cannot draw, and says only in its log which of those is no verdict
// on the text: a read past a limit, a throw, a panic it recovered, where a refusal production
// shows too is not logged (engine_display.go, readForDisplay). The harness reads one text at a
// time, so what is logged during one read is that read's. Every other record goes to other.
type displayLog struct {
	mu      sync.Mutex
	failure string
	panic   string
	other   slog.Handler
}

func (l *displayLog) Enabled(context.Context, slog.Level) bool { return true }

func (l *displayLog) Handle(ctx context.Context, record slog.Record) error {
	var failure error
	var panicked any
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "error":
			failure, _ = attr.Value.Any().(error)
		case "panic":
			panicked = attr.Value.Any()
		}
		return true
	})
	l.mu.Lock()
	defer l.mu.Unlock()
	switch record.Message {
	case "pmdoc: the display read panicked":
		l.panic = fmt.Sprint(panicked)
	case "pmdoc: the display read fell back to the literal text":
		if errors.Is(failure, pmdoc.ErrPanic) {
			l.panic = failure.Error()
		} else {
			l.failure = fmt.Sprint(failure)
		}
	default:
		if l.other.Enabled(ctx, record.Level) {
			return l.other.Handle(ctx, record)
		}
	}
	return nil
}

func (l *displayLog) WithAttrs([]slog.Attr) slog.Handler { return l }

func (l *displayLog) WithGroup(string) slog.Handler { return l }

// read is ReadForDisplay of markdown in mode, with why the tree is no reading of the text where
// the engine did not answer the read, and the panic the read recovered where it did.
func (l *displayLog) read(markdown string, mode pmdoc.DisplayMode) (tree *pmdoc.Node, failure, panicked string) {
	l.take()
	tree = pmdoc.ReadForDisplay(markdown, mode)
	failure, panicked = l.take()
	return tree, failure, panicked
}

func (l *displayLog) take() (failure, panicked string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	failure, panicked = l.failure, l.panic
	l.failure, l.panic = "", ""
	return failure, panicked
}

func result(tree *pmdoc.Node, err error) *outcome {
	if err != nil {
		return &outcome{Refused: err.Error()}
	}
	return &outcome{Tree: treeJSON(tree)}
}

// liveTree folds a live document's stored updates into one document, as a room load does
// (docs.fold, docs.decodeStoredState), with no format cleanup as every copy of a room replays
// (docs.documentCopyOptions), and reads its tree from the fragment rooms keep it in.
func liveTree(updates []string) *outcome {
	if len(updates) == 0 {
		return &outcome{Refused: "no stored update"}
	}
	doc := crdt.New(crdt.WithFormatCleanup(false))
	for index, encoded := range updates {
		update, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return &outcome{Refused: fmt.Sprintf("update %d: %v", index, err)}
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return &outcome{Refused: fmt.Sprintf("apply update %d: %v", index, err)}
		}
	}
	tree, err := pmdoc.Read(doc.GetXmlFragment("prosemirror"))
	if err != nil {
		return &outcome{Refused: err.Error()}
	}
	return &outcome{Tree: treeJSON(tree)}
}

// treeJSON is a tree as the census compares it: Node.JSON with every block id dropped, since each
// read mints its own; nil where Node.JSON refuses the tree.
func treeJSON(tree *pmdoc.Node) json.RawMessage {
	if tree == nil {
		return nil
	}
	encoded, err := tree.JSON()
	if err != nil {
		return nil
	}
	var generic any
	if err := json.Unmarshal(encoded, &generic); err != nil {
		return nil
	}
	dropBlockIDs(generic)
	stripped, err := json.Marshal(generic)
	if err != nil {
		return nil
	}
	return stripped
}

func dropBlockIDs(value any) {
	switch node := value.(type) {
	case map[string]any:
		if attrs, ok := node["attrs"].(map[string]any); ok {
			delete(attrs, "blockId")
		}
		for _, child := range node {
			dropBlockIDs(child)
		}
	case []any:
		for _, child := range node {
			dropBlockIDs(child)
		}
	}
}

// shownRefs is every reference and mention each text of the display tree holds, in document order,
// each with whether the tree shows it in code: a code block's text or a run with the inline code
// mark. The text of one node is read alone, as a reader sees it, by the extraction Dispatch indexes
// mentions with, under names. The error is the first read of a node's text that is no verdict on
// it (verdict), where no reading of the tree's mentions is whole.
func shownRefs(tree *pmdoc.Node, origins text.Origins, names *resolver) ([]shownRef, error) {
	var shown []shownRef
	var failed error
	var walk func(node *pmdoc.Node, code bool)
	walk = func(node *pmdoc.Node, code bool) {
		if node == nil || failed != nil {
			return
		}
		inCode := code || node.Type == "code_block"
		if node.Type == "text" && node.Text != "" {
			marked := inCode
			for _, mark := range node.Marks {
				if mark.Type == "inlineCode" {
					marked = true
				}
			}
			located, err := mentions.Mentions(node.Text, origins, names)
			if errors.Is(err, pmdoc.ErrPanic) || engineFailure(err) != "" {
				failed = err
				return
			}
			if err != nil {
				shown = append(shown, shownRef{Code: marked, Refused: err.Error()})
			}
			for _, one := range located {
				shown = append(shown, shownRef{Ref: text.TargetID(one.Ref), Code: marked})
			}
		}
		for _, child := range node.Children {
			walk(child, inCode)
		}
	}
	walk(tree, false)
	return shown, failed
}

// knownKeys is every issue key the census read in the same snapshot as the texts.
type knownKeys map[string]bool

// resolver resolves the bare issue keys a text writes against keys, and counts the `#id`s and
// short ids it is asked about, which it resolves to nothing: what those name depends on the
// document's question map and on every item's id, which the census does not read.
type resolver struct {
	keys  knownKeys
	asked int
}

func (r *resolver) Issues(keys []string) (map[string]bool, error) {
	found := make(map[string]bool, len(keys))
	for _, key := range keys {
		found[key] = r.keys[key]
	}
	return found, nil
}

func (r *resolver) Questions() (map[string]text.Ref, error) {
	r.asked++
	return nil, nil
}

func (r *resolver) Items(prefixes []mentions.Prefix) (map[int]string, error) {
	r.asked += len(prefixes)
	return nil, nil
}

func issueKeys(path string) (knownKeys, error) {
	keys := knownKeys{}
	if path == "" {
		return keys, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	for _, key := range strings.Fields(string(data)) {
		keys[key] = true
	}
	return keys, nil
}

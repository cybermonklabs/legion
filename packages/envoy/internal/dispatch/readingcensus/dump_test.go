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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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
// Latest marks a document's newest version.
type dumpInput struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	MD      string   `json:"md"`
	Latest  bool     `json:"latest"`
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
	ID      string          `json:"id"`
	Display json.RawMessage `json:"display,omitempty"`
	// DisplayLatest is a document's newest version read as the document's head, which a reader is
	// shown in the latest mode (api/artifacts.go, api/v2_documents.go).
	DisplayLatest json.RawMessage   `json:"display_latest,omitempty"`
	Parse         *outcome          `json:"parse,omitempty"`
	Write         *outcome          `json:"write,omitempty"`
	Asks          *questionsOutcome `json:"asks,omitempty"`
	Split         *splitOutcome     `json:"split,omitempty"`
	Check         string            `json:"check,omitempty"`
	Shown         []shownRef        `json:"shown,omitempty"`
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
	// displayLog tells a display read the engine did not answer by two records alone, so a tree
	// whose pmdoc logs them in other words would have every such read counted as a reading. The
	// source beside this package is the one this test is built from.
	logging, err := os.ReadFile(filepath.Join("..", "pmdoc", "engine_display.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range []string{displayFellBack, displayPanicked} {
		if !bytes.Contains(logging, []byte(strconv.Quote(message))) {
			t.Fatalf("this tree's pmdoc/engine_display.go logs its display fallbacks in other words than %q, which the harness reads them by", message)
		}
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
	display := &displayLog{other: os.Stderr}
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
		tree, err := liveTree(input.Updates)
		if err != nil {
			record.unread("live", err.Error())
		} else if encoded, ok := record.encode("live", tree); ok {
			record.Live = &outcome{Tree: encoded}
		}
		return record
	}
	// The strict reads of one text share the engine's answer while a hold stands, so a reader
	// that makes a read the harness made first takes that read's answer.
	release := pmdoc.HoldSharedReads()
	defer release()
	md := input.MD
	first, lone := firstRead(md)
	// answered makes read of first, the text as pmdoc's first read takes it, where md holds a
	// lone carriage return, and reports whether the engine answered it: pmdoc answers a first
	// read the engine did not answer with a second reading and no error (firstRead).
	answered := func(reader string, read func(string) error) bool {
		return !lone || record.verdict(reader, read(first))
	}
	parse := func(text string) error {
		_, err := pmdoc.Parse(text)
		return err
	}
	questionBlocks := func(text string) error {
		_, err := pmdoc.QuestionBlocks(text)
		return err
	}
	// Each kind is read in the mode its readers are shown it in: a body in the body mode, every
	// other text in the latest mode (texttrees.ModeOfKind), and a version as the version route
	// reads it (api/artifacts.go).
	mode := texttrees.ModeOfKind(input.Kind)
	if input.Kind == "document-version" {
		mode = pmdoc.DisplayVersion
	}
	if tree := record.readDisplay("display", md, mode, display); tree != nil {
		if encoded, ok := record.encode("display", tree); ok {
			record.Display = encoded
			names := &resolver{keys: keys}
			shown, err := shownRefs(tree, origins, names)
			if record.verdict("mentions", err) {
				record.Shown = shown
			}
			record.Unresolved = names.asked
		}
	}
	if input.Kind == "document-version" && input.Latest {
		if tree := record.readDisplay("display latest", md, pmdoc.DisplayLatest, display); tree != nil {
			record.DisplayLatest, _ = record.encode("display latest", tree)
		}
	}
	if answered("parse", parse) {
		if parsed, err := pmdoc.Parse(md); record.verdict("parse", err) {
			record.Parse = record.outcome("parse", parsed, err)
		}
	}
	if input.Kind == "document-version" {
		write := func(text string) error {
			_, err := pmdoc.ParseForWrite(text, nil)
			return err
		}
		if answered("write", write) {
			if written, err := pmdoc.ParseForWrite(md, nil); record.verdict("write", err) {
				record.Write = record.outcome("write", written, err)
			}
		}
		if answered("question blocks", questionBlocks) {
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
	}
	if !itemKinds[input.Kind] {
		return record
	}
	// Split takes a parse the engine did not answer for a refusal and cuts the body at its
	// syntax tree instead, so its answer does not say whether the engine answered. Its parse is
	// made here first, as pmdoc's first read of the body takes it, and Split's own takes this
	// one's answer.
	_, _, firstErr := pmdoc.ParseWithSourceStarts(first)
	parsed, _, _ := pmdoc.ParseWithSourceStarts(md)
	split := record.verdict("split", firstErr)
	cut, err := itemblocks.Split(md)
	if record.verdict("split", err) && split {
		record.Split = &splitOutcome{}
		if err != nil {
			record.Split.Refused = err.Error()
		}
		for _, block := range cut {
			record.Split.Blocks = append(record.Split.Blocks, splitBlock{Type: block.Type, From: block.From, To: block.To, Hash: block.Hash})
		}
	}
	if input.Kind != "comment" && input.Kind != "message" {
		return record
	}
	// Check takes a decision-card read the engine did not answer for a body that holds no card,
	// and that read is no strict read, so no answer of it is shared. Each read Check makes of this
	// body beyond Split's parse is made here as well (checkReads), which tells a read the engine
	// cannot answer for this text; and Check is called twice, since a limit of CPU time or heap
	// can stop one call and not the next, and two calls that answer otherwise show it did.
	answer := itemblocks.Check("body", md)
	again := itemblocks.Check("body", md)
	check := record.verdict("check", firstErr)
	for _, read := range checkReads(md, parsed, len(cut), answer, lone, first) {
		check = record.verdict("check", read) && check
	}
	if checkAnswer(answer) != checkAnswer(again) {
		record.unread("check", "two calls of Check answered otherwise")
		check = false
	}
	if record.verdict("check", answer) && check {
		record.Check = checkAnswer(answer)
	}
	return record
}

func checkAnswer(err error) string {
	if err == nil {
		return "ok"
	}
	return reflect.TypeOf(err).String() + ": " + err.Error()
}

// checkReads is each read itemblocks.Check makes of body after Split's parse, in its order
// (bounds.go, Check and decisionCard), given that parse's tree (doc, nil where it was refused),
// the count of Split's blocks and Check's answer: the decision-card read of a body its parse
// refused, and, where no card is found and the browser's reader reads the body otherwise
// (readerCopy), the parse of that reading and, where it is refused, its decision-card read. A
// decision-card read is FindDecisionCard's, which answers no error; QuestionBlocks makes the same
// read and answers it. Where body holds a lone carriage return, its card read is made of first,
// as pmdoc's first read of it takes it (firstRead). Each read answers its error.
func checkReads(body string, doc *pmdoc.Node, blocks int, answer error, lone bool, first string) []error {
	if _, counted := errors.AsType[*itemblocks.CountExceeded](answer); counted {
		return nil
	}
	if _, capped := errors.AsType[*itemblocks.CapExceeded](answer); capped {
		return nil
	}
	if doc == nil && blocks == 0 {
		return nil
	}
	var reads []error
	card := false
	if doc == nil {
		read := body
		if lone {
			read = first
		}
		_, err := pmdoc.QuestionBlocks(read)
		reads = append(reads, err)
		_, card = pmdoc.FindDecisionCard(body)
	} else {
		for _, child := range doc.Children {
			card = card || pmdoc.HoldsAskBlock(child)
		}
	}
	again, differs := readerCopy(body)
	if card || !differs {
		return reads
	}
	_, err := pmdoc.Parse(again)
	reads = append(reads, err)
	if err != nil {
		_, err := pmdoc.QuestionBlocks(again)
		reads = append(reads, err)
	}
	return reads
}

// firstRead is markdown as pmdoc's first read of it takes it (engine_read.go, readMarkdown and
// loneCRsToLineFeeds): each lone carriage return, one no line feed follows, written as a line
// feed; and whether markdown held one. Where that first read fails, pmdoc reads the text again
// with each lone carriage return as text and answers that reading with no error, so a reader's
// own answer does not say whether the engine answered its first read.
func firstRead(markdown string) (string, bool) {
	var written []byte
	for index := range len(markdown) {
		if markdown[index] == '\r' && (index+1 == len(markdown) || markdown[index+1] != '\n') {
			if written == nil {
				written = []byte(markdown)
			}
			written[index] = '\n'
		}
	}
	if written == nil {
		return markdown, false
	}
	return string(written), true
}

// readDisplay is ReadForDisplay of markdown in mode where the engine answered the read, and nil
// where it did not, which names reader in Unread, or where the read recovered a panic, which is
// the record's Panic.
func (r *dumpOutput) readDisplay(reader, markdown string, mode pmdoc.DisplayMode, display *displayLog) *pmdoc.Node {
	tree, failure, panicked := display.read(markdown, mode)
	switch {
	case panicked != "":
		if r.Panic == "" {
			r.Panic = panicked
		}
		return nil
	case failure != "":
		r.unread(reader, failure)
		return nil
	}
	return tree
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
// closed engine, a call past its CPU time or heap limit, a throw of its script. The engine's other
// failures, a throw out of the bundle or an answer that is no JSON among them, and its readers'
// words for an answer they cannot read, are told by their wording (engineWords), where its one
// verdict, a *mdengine.Refusal, is in the reader's words.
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

// engineWords begins each error that says the engine did not answer, or answered what its reader
// cannot read: mdengine's own failures, and pmdoc's, text's and mentions' words for a malformed
// answer (pmdoc/engine.go, pmdoc/engine_read.go, pmdoc/syntax_facts.go, text/syntax.go,
// text/mentions/written_head.go).
var engineWords = []string{
	"mdengine: ",
	"pmdoc: encode the engine's block schema",
	"pmdoc: install the block schema in the Markdown engine",
	"pmdoc: decode the Markdown engine's tree",
	"pmdoc: the Markdown engine answered no syntax tree",
	"text: start the Markdown engine",
	"text: build the Markdown engine",
	"text: the Markdown engine answered no syntax tree",
	"text: the Markdown engine placed no backticks",
	"mentions: decode the Markdown engine's tree",
}

func inEngineWords(err error) bool {
	for _, words := range engineWords {
		if strings.HasPrefix(err.Error(), words) {
			return true
		}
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

// The words pmdoc's display read logs a fallback in that is no verdict on the text
// (engine_display.go, readForDisplay); TestReadingCensusDump checks the tree's source holds them.
const (
	displayFellBack = "pmdoc: the display read fell back to the literal text"
	displayPanicked = "pmdoc: the display read panicked"
)

// displayLog takes what pmdoc logs of a display read. ReadForDisplay answers the text's literal
// characters for every read it cannot draw, and says only in its log which of those is no verdict
// on the text: a read past a limit, a throw, a panic it recovered, where a refusal production
// shows too is not logged (engine_display.go, readForDisplay). The harness reads one text at a
// time, so what is logged during one read is that read's. Every other record is written to other
// as its level, its message and its error's class alone: an attribute's value, such as a panic's
// recovered value or its stack, can quote the text.
type displayLog struct {
	mu      sync.Mutex
	failure string
	panic   string
	other   io.Writer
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
	case displayPanicked:
		l.panic = fmt.Sprint(panicked)
	case displayFellBack:
		if errors.Is(failure, pmdoc.ErrPanic) {
			l.panic = failure.Error()
		} else {
			l.failure = fmt.Sprint(failure)
		}
	default:
		line := record.Level.String() + " " + record.Message
		if failure != nil {
			line += " (" + errorClass(failure) + ")"
		}
		_, err := fmt.Fprintln(l.other, line)
		return err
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

// errorClass names err without its words, which can quote the text: the refusal class pmdoc
// names it by, else whether the engine did not answer, else its Go type.
func errorClass(err error) string {
	if class := pmdoc.RefusalClass(err); class != "" {
		return class
	}
	if pmdoc.EngineFailed(err) {
		return "the engine did not answer"
	}
	return reflect.TypeOf(err).String()
}

// outcome is a parse's answer as the census records it: its refusal, or its tree (encode), nil
// where the tree does not encode.
func (r *dumpOutput) outcome(reader string, tree *pmdoc.Node, err error) *outcome {
	if err != nil {
		return &outcome{Refused: err.Error()}
	}
	encoded, ok := r.encode(reader, tree)
	if !ok {
		return nil
	}
	return &outcome{Tree: encoded}
}

// encode is tree as the census compares it (treeJSON), or false where Node.JSON refuses it, which
// names reader in Unread: the reader drew a tree, and the census cannot compare it.
func (r *dumpOutput) encode(reader string, tree *pmdoc.Node) (json.RawMessage, bool) {
	encoded, err := treeJSON(tree)
	if err != nil {
		r.unread(reader, "encode its tree: "+err.Error())
		return nil, false
	}
	return encoded, true
}

// liveTree folds a live document's stored updates into one document, as a room load does
// (docs.fold, docs.decodeStoredState), with no format cleanup as every copy of a room replays
// (docs.documentCopyOptions), and reads its tree from the fragment rooms keep it in. A document
// whose stored state does not load has no tree to read in that census tree.
func liveTree(updates []string) (*pmdoc.Node, error) {
	if len(updates) == 0 {
		return nil, errors.New("no stored update")
	}
	doc := crdt.New(crdt.WithFormatCleanup(false))
	for index, encoded := range updates {
		update, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil, fmt.Errorf("update %d: %w", index, err)
		}
		if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
			return nil, fmt.Errorf("apply update %d: %w", index, err)
		}
	}
	return pmdoc.Read(doc.GetXmlFragment("prosemirror"))
}

// treeJSON is a tree as the census compares it: Node.JSON with every block id dropped, since each
// read mints its own.
func treeJSON(tree *pmdoc.Node) (json.RawMessage, error) {
	encoded, err := tree.JSON()
	if err != nil {
		return nil, err
	}
	var generic any
	if err := json.Unmarshal(encoded, &generic); err != nil {
		return nil, err
	}
	dropBlockIDs(generic)
	return json.Marshal(generic)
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

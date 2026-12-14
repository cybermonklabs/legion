//go:build engineparity

package pmdoc

// The engine-parity dump (scripts/engine-parity/README.md): one revision's answer to every input
// of the side-by-side run, one JSON line per input, in input order. run.sh copies this file, the
// files of api/ and a list of the revision's sentinel errors into an archive of the revision's
// packages/envoy and builds the package's test binary with the tag engineparity. Each api file
// registers the calls of one part of pmdoc's exported API; one that does not compile at a revision
// is left out there, so this file runs unchanged at every revision, and what a revision lacks is
// absent from its records rather than a failed build. This file names nothing of pmdoc but Node,
// Node.JSON, FromJSON and the cache release of callers/pmdoc/chunk_cache.go.
//
// A text input is read under every registered read policy, every registered fact is asked of it,
// and the tree "parse" reads is written and its rendering read back. A tree input is written and
// read back, with the facts of a write of a tree a client built besides. Each call is recovered: a
// panic is the call's refusal, marked as one. A block id the text a tree was read from does not
// hold is dropped from that tree, since no two readers mint ids alike (canonical.ts,
// dropMintedIds).
//
// With ENGINE_PARITY_SERVE=1 the test answers requests instead of one input file: the production
// read's long-lived step (serve.ts). It prints `engine-parity-ready <usage>`, then for each line
// {"in", "out"} of standard input dumps that file, drops what the chunk left in pmdoc's caches
// (callers/pmdoc/chunk_cache.go) and prints `engine-parity-done <usage>`, where <usage> is the
// process's CPU time in microseconds, its peak memory in bytes and the bytes the caches held.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"
)

// parityReaders read Markdown into a tree, one read policy each.
var parityReaders = map[string]func(markdown string) (*Node, error){}

// parityFacts answer one source fact of Markdown each.
var parityFacts = map[string]func(markdown string) (any, error){}

// parityResult calls fn with args and answers its first result, or its last where that is a
// non-nil error, so a fact whose function gained an error result at one revision compiles at both.
func parityResult(fn any, args ...any) (any, error) {
	in := make([]reflect.Value, len(args))
	for index, arg := range args {
		in[index] = reflect.ValueOf(arg)
	}
	out := reflect.ValueOf(fn).Call(in)
	if last := out[len(out)-1]; len(out) > 1 && last.Type() == reflect.TypeOf((*error)(nil)).Elem() && !last.IsNil() {
		return nil, last.Interface().(error)
	}
	return out[0].Interface(), nil
}

// parityRender writes a tree as Markdown; parityWriteFacts answer what a writing records beside
// its bytes (block offsets, layout), and parityTreeWriteFacts what a write of a tree input alone
// answers: a write of a tree a client built, which no stored text reaches.
var (
	parityRender         func(tree *Node) (string, error)
	parityWriteFacts     = map[string]func(tree *Node) (any, error){}
	parityTreeWriteFacts = map[string]func(tree *Node) (any, error){}
)

// parityResetIDs makes the block ids a parse mints start again from one counter, so two runs of
// one revision answer the same bytes.
var parityResetIDs = func() {}

// parityErrs is each exported sentinel error of the revision by its name; run.sh writes it.
var parityErrs = map[string]error{}

type parityRefusal struct {
	Classes []string `json:"classes,omitempty"`
	// Types is the Go type of the error and of each error it wraps, outermost first, the kind a
	// counts-only report names a refusal by where it names no sentinel.
	Types   []string `json:"types,omitempty"`
	Message string   `json:"message"`
	Panic   bool     `json:"panic,omitempty"`
}

type parityRead struct {
	Tree    json.RawMessage `json:"tree,omitempty"`
	Refusal *parityRefusal  `json:"refusal,omitempty"`
}

type parityFact struct {
	Value   json.RawMessage `json:"value,omitempty"`
	Refusal *parityRefusal  `json:"refusal,omitempty"`
}

type parityWrite struct {
	Markdown *string               `json:"markdown,omitempty"`
	Refusal  *parityRefusal        `json:"refusal,omitempty"`
	Facts    map[string]parityFact `json:"facts,omitempty"`
	ReadBack *parityRead           `json:"read_back,omitempty"`
	// RewritesSame is whether writing the read-back tree again gives the same bytes.
	RewritesSame bool `json:"rewrites_same"`
}

type parityRecord struct {
	ID     string                `json:"id"`
	Source string                `json:"source"`
	Reads  map[string]parityRead `json:"reads,omitempty"`
	Facts  map[string]parityFact `json:"facts,omitempty"`
	// Write is the writing of the tree "parse" read (a text input) or of the input (a tree).
	Write *parityWrite `json:"write,omitempty"`
	// Decode is FromJSON's refusal of a tree input.
	Decode *parityRefusal `json:"decode,omitempty"`
}

type parityInput struct {
	ID     string          `json:"id"`
	Source string          `json:"source"`
	MD     *string         `json:"md"`
	Tree   json.RawMessage `json:"tree"`
}

// parityCall runs call with fresh block ids, answering its error or its panic as a refusal.
func parityCall(call func() error) (refusal *parityRefusal) {
	defer func() {
		if recovered := recover(); recovered != nil {
			refusal = &parityRefusal{Message: fmt.Sprint(recovered), Panic: true}
		}
	}()
	parityResetIDs()
	if err := call(); err != nil {
		return parityRefusalOf(err)
	}
	return nil
}

func parityRefusalOf(err error) *parityRefusal {
	refusal := &parityRefusal{Message: err.Error()}
	for name, sentinel := range parityErrs {
		if errors.Is(err, sentinel) {
			refusal.Classes = append(refusal.Classes, name)
		}
	}
	sort.Strings(refusal.Classes)
	for wrapped := err; wrapped != nil; wrapped = errors.Unwrap(wrapped) {
		refusal.Types = append(refusal.Types, fmt.Sprintf("%T", wrapped))
	}
	return refusal
}

// parityTree is tree's JSON without each block id source does not hold.
func parityTree(tree *Node, source string) (json.RawMessage, error) {
	raw, err := tree.JSON()
	if err != nil {
		return nil, err
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var node map[string]any
	if err := decoder.Decode(&node); err != nil {
		return nil, err
	}
	parityDropMintedIDs(node, source)
	return json.Marshal(node)
}

func parityDropMintedIDs(node map[string]any, source string) {
	if attrs, ok := node["attrs"].(map[string]any); ok {
		if id, held := attrs["blockId"]; held {
			if text, isText := id.(string); !isText || !strings.Contains(source, text) {
				delete(attrs, "blockId")
			}
		}
		if len(attrs) == 0 {
			delete(node, "attrs")
		}
	}
	children, _ := node["content"].([]any)
	for _, child := range children {
		if inner, ok := child.(map[string]any); ok {
			parityDropMintedIDs(inner, source)
		}
	}
}

func parityReadOf(read func() (*Node, error), source string) parityRead {
	var tree *Node
	if refusal := parityCall(func() (err error) { tree, err = read(); return err }); refusal != nil {
		return parityRead{Refusal: refusal}
	}
	var raw json.RawMessage
	if refusal := parityCall(func() (err error) { raw, err = parityTree(tree, source); return err }); refusal != nil {
		return parityRead{Refusal: refusal}
	}
	return parityRead{Tree: raw}
}

func parityFactOf(fact func() (any, error)) parityFact {
	var raw json.RawMessage
	refusal := parityCall(func() error {
		value, err := fact()
		if err != nil {
			return err
		}
		raw, err = json.Marshal(value)
		return err
	})
	if refusal != nil {
		return parityFact{Refusal: refusal}
	}
	return parityFact{Value: raw}
}

func paritySorted[V any](registry map[string]V) []string {
	names := make([]string, 0, len(registry))
	for name := range registry {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// parityWriteOf writes tree, with each writing fact of registries, reads the bytes back under the
// policy "parse" and writes that read-back again.
func parityWriteOf(tree *Node, registries ...map[string]func(tree *Node) (any, error)) *parityWrite {
	if parityRender == nil {
		return nil
	}
	var markdown string
	if refusal := parityCall(func() (err error) { markdown, err = parityRender(tree); return err }); refusal != nil {
		return &parityWrite{Refusal: refusal}
	}
	write := &parityWrite{Markdown: &markdown, Facts: map[string]parityFact{}}
	for _, registry := range registries {
		for _, name := range paritySorted(registry) {
			write.Facts[name] = parityFactOf(func() (any, error) { return registry[name](tree) })
		}
	}
	read := parityReaders["parse"]
	if read == nil {
		return write
	}
	back := parityReadOf(func() (*Node, error) { return read(markdown) }, markdown)
	write.ReadBack = &back
	var again string
	refusal := parityCall(func() error {
		backTree, err := read(markdown)
		if err != nil {
			return err
		}
		again, err = parityRender(backTree)
		return err
	})
	write.RewritesSame = refusal == nil && again == markdown
	return write
}

func parityRecordOf(input parityInput) parityRecord {
	record := parityRecord{ID: input.ID, Source: input.Source}
	if input.MD == nil {
		var tree *Node
		if refusal := parityCall(func() (err error) { tree, err = FromJSON(input.Tree); return err }); refusal != nil {
			record.Decode = refusal
			return record
		}
		record.Write = parityWriteOf(tree, parityWriteFacts, parityTreeWriteFacts)
		return record
	}
	markdown := *input.MD
	record.Reads = map[string]parityRead{}
	for _, name := range paritySorted(parityReaders) {
		record.Reads[name] = parityReadOf(func() (*Node, error) { return parityReaders[name](markdown) }, markdown)
	}
	record.Facts = map[string]parityFact{}
	for _, name := range paritySorted(parityFacts) {
		record.Facts[name] = parityFactOf(func() (any, error) { return parityFacts[name](markdown) })
	}
	if read := parityReaders["parse"]; read != nil {
		var tree *Node
		if parityCall(func() (err error) { tree, err = read(markdown); return err }) == nil {
			record.Write = parityWriteOf(tree, parityWriteFacts)
		}
	}
	return record
}

// parityDump writes the record of every input of inputPath to outPath. An error names a line
// number alone: an input's text is never printed, nor a decoder's message, which can quote a
// character of it.
func parityDump(inputPath, outPath string) error {
	in, err := os.Open(inputPath)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	writer := bufio.NewWriterSize(out, 1<<20)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 1<<20), 1<<30)
	line := 0
	for scanner.Scan() {
		line++
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var input parityInput
		if err := json.Unmarshal(scanner.Bytes(), &input); err != nil {
			return fmt.Errorf("%s: line %d is no input", inputPath, line)
		}
		encoded, err := json.Marshal(parityRecordOf(input))
		if err != nil {
			return fmt.Errorf("%s: line %d: the record does not encode", inputPath, line)
		}
		if _, err := writer.Write(append(encoded, '\n')); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if err := writer.Flush(); err != nil {
		return err
	}
	return out.Close()
}

// parityUsage is this process's CPU time in microseconds and its peak memory in bytes.
func parityUsage() string {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	cpu := (usage.Utime.Nano() + usage.Stime.Nano()) / 1000
	return fmt.Sprintf(`{"cpu":%d,"rss":%d}`, cpu, int64(usage.Maxrss)*1024)
}

// parityServe answers each request line of standard input until its end (serve.ts).
func parityServe(t *testing.T) {
	fmt.Printf("engine-parity-ready %s\n", parityUsage())
	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 1<<16), 1<<20)
	for scanner.Scan() {
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var request struct {
			In  string `json:"in"`
			Out string `json:"out"`
		}
		if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
			t.Fatal("a request is no JSON object")
		}
		if err := parityDump(request.In, request.Out); err != nil {
			t.Fatal(err)
		}
		held := EngineParityReleaseChunkCaches()
		fmt.Printf("engine-parity-done %s,\"held\":%d}\n", strings.TrimSuffix(parityUsage(), "}"), held)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestEngineParityDump(t *testing.T) {
	if os.Getenv("ENGINE_PARITY_SERVE") == "1" {
		parityServe(t)
		return
	}
	inputPath, outPath := os.Getenv("ENGINE_PARITY_INPUT"), os.Getenv("ENGINE_PARITY_OUT")
	if inputPath == "" || outPath == "" {
		t.Skip("ENGINE_PARITY_INPUT or ENGINE_PARITY_OUT unset; scripts/engine-parity/run.sh runs this")
	}
	if err := parityDump(inputPath, outPath); err != nil {
		t.Fatal(err)
	}
}

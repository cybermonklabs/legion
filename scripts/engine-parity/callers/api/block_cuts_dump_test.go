//go:build engineparity

package api

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type parityCutInput struct {
	ID     string  `json:"id"`
	Source string  `json:"source"`
	MD     *string `json:"md"`
}

type parityCutBlock struct {
	Context       string          `json:"context"`
	ID            string          `json:"blockID,omitempty"`
	From          int             `json:"from"`
	To            int             `json:"to"`
	Content       string          `json:"content"`
	Refusal       string          `json:"refusal,omitempty"`
	Body          json.RawMessage `json:"body,omitempty"`
	Latest        json.RawMessage `json:"latest,omitempty"`
	ParsedBody    json.RawMessage `json:"parsed_body,omitempty"`
	ParsedLatest  json.RawMessage `json:"parsed_latest,omitempty"`
	InPlaceBody   json.RawMessage `json:"in_place_body,omitempty"`
	InPlaceLatest json.RawMessage `json:"in_place_latest,omitempty"`
}

type parityCutRecord struct {
	ID              string           `json:"id"`
	Source          string           `json:"source"`
	Refusal         string           `json:"refusal,omitempty"`
	DocumentRefusal string           `json:"documentRefusal,omitempty"`
	Blocks          []parityCutBlock `json:"blocks"`
}

// The baseline takes a prefix string; the head takes parser cuts and can refuse.
func parityCutCall(fn reflect.Value, args ...reflect.Value) (first reflect.Value, refusal string) {
	defer func() {
		if recover() != nil {
			refusal = "panic"
		}
	}()
	out := fn.Call(args)
	if len(out) > 1 {
		if err, ok := out[len(out)-1].Interface().(error); ok && err != nil {
			return out[0], fmt.Sprintf("%T", err)
		}
	}
	return out[0], ""
}

func parityCutInPlace(markdown string, mode pmdoc.DisplayMode) (items []json.RawMessage, ids map[string]json.RawMessage) {
	root := pmdoc.ReadForDisplay(markdown, mode)
	ids = map[string]json.RawMessage{}
	for _, node := range root.Children {
		if pmdoc.IsTypedBlock(node.Type) {
			items = append(items, pmdoc.EngineParityDisplayContent(node))
		}
	}
	pmdoc.Walk(root, func(node *pmdoc.Node) bool {
		if pmdoc.IsTypedBlock(node.Type) && node.ID() != "" {
			if _, held := ids[node.ID()]; !held {
				ids[node.ID()] = pmdoc.EngineParityDisplayContent(node)
			}
		}
		return true
	})
	return items, ids
}

func parityParsedCut(markdown string, mode pmdoc.DisplayMode, source blockTreeSource, shown json.RawMessage) json.RawMessage {
	if shown != nil {
		return shown
	}
	parse := func(text string) json.RawMessage {
		return pmdoc.EngineParityDisplayTree(pmdoc.ReadForDisplay(text, mode))
	}
	if len(source.labels) == 0 {
		return parse(markdown)
	}
	tree := parse(pmdoc.WithStandInDefinitions(markdown, source.labels))
	if shown, ok := withoutStandInDefinitions(tree, len(source.labels)); ok {
		return shown
	}
	return parse(markdown)
}

func parityItemCuts(input parityCutInput, record *parityCutRecord) {
	blocks, refusal := parityCutCall(reflect.ValueOf(itemblocks.Split), reflect.ValueOf(*input.MD))
	if refusal != "" {
		record.Refusal = refusal
		return
	}
	body, _ := parityCutInPlace(*input.MD, pmdoc.DisplayBody)
	latest, _ := parityCutInPlace(*input.MD, pmdoc.DisplayLatest)
	cut := reflect.ValueOf(blockTextContent)
	at := 0
	for _, block := range blocks.Interface().([]itemblocks.Block) {
		if !pmdoc.IsTypedBlock(block.Type) {
			continue
		}
		answer := parityCutBlock{Context: "item", From: block.From, To: block.To}
		content, refused := parityCutCall(cut, reflect.ValueOf(block.Text), reflect.ValueOf(false), reflect.Zero(cut.Type().In(2)))
		answer.Refusal = refused
		if refused == "" {
			answer.Content = content.String()
			answer.Body = pmdoc.DisplayJSON(answer.Content, pmdoc.DisplayBody)
			answer.Latest = pmdoc.DisplayJSON(answer.Content, pmdoc.DisplayLatest)
			answer.ParsedBody = parityParsedCut(answer.Content, pmdoc.DisplayBody, blockTreeSource{}, answer.Body)
			answer.ParsedLatest = parityParsedCut(answer.Content, pmdoc.DisplayLatest, blockTreeSource{}, answer.Latest)
		}
		if at < len(body) {
			answer.InPlaceBody = body[at]
		}
		if at < len(latest) {
			answer.InPlaceLatest = latest[at]
		}
		at++
		record.Blocks = append(record.Blocks, answer)
	}
}

func parityDocumentCuts(input parityCutInput, record *parityCutRecord) {
	markdown, blocks, err := docs.VersionRenderingBlocks(*input.MD)
	if err != nil {
		record.DocumentRefusal = fmt.Sprintf("%T", err)
		return
	}
	texts := map[string]string{}
	ranges := map[string]model.ArtifactBlock{}
	var kinds []string
	for _, block := range blocks {
		if !pmdoc.IsTypedBlock(block.Type) || block.ID == "" {
			continue
		}
		if _, held := ranges[block.ID]; held {
			continue
		}
		ranges[block.ID] = block
		texts[block.ID] = sliceMarkdown(markdown, block.From, block.To)
		seen := false
		for _, kind := range kinds {
			if kind == block.Type {
				seen = true
				break
			}
		}
		if !seen {
			kinds = append(kinds, block.Type)
		}
	}
	_, latest := parityCutInPlace(markdown, pmdoc.DisplayLatest)
	for _, kind := range kinds {
		err := visitTypedBlocks("", kind, markdown, texts, true, func(_ *pmdoc.Node, id string, tree typedBlockTree) {
			block, held := ranges[id]
			if !held {
				return
			}
			var shown displaymodel.DisplayTree
			shapeBuilt(true, func(reader *displayTreeReader) {
				registerBlockTree(reader, pmdoc.DisplayLatest, &shown, tree.markdown, tree.source)
			})
			record.Blocks = append(record.Blocks, parityCutBlock{Context: "document", ID: id, From: block.From, To: block.To, Content: tree.markdown, Latest: json.RawMessage(shown), ParsedLatest: parityParsedCut(tree.markdown, pmdoc.DisplayLatest, tree.source, json.RawMessage(shown)), InPlaceLatest: latest[id]})
		})
		if err != nil {
			record.DocumentRefusal = fmt.Sprintf("%T", err)
		}
	}
}

func parityCutsOf(input parityCutInput) (record parityCutRecord) {
	record = parityCutRecord{ID: input.ID, Source: input.Source, Blocks: []parityCutBlock{}}
	defer func() {
		if recover() != nil {
			record.Refusal = "panic"
		}
	}()
	if input.MD == nil {
		return record
	}
	parityItemCuts(input, &record)
	parityDocumentCuts(input, &record)
	return record
}

func parityCutsDump(inPath, outPath string) error {
	in, err := os.Open(inPath)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(outPath)
	if err != nil {
		return err
	}
	defer out.Close()
	writer := bufio.NewWriter(out)
	encoder := json.NewEncoder(writer)
	encoder.SetEscapeHTML(false)
	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 1<<20), 1<<30)
	line := 0
	for scanner.Scan() {
		line++
		if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
			continue
		}
		var input parityCutInput
		if json.Unmarshal(scanner.Bytes(), &input) != nil {
			return fmt.Errorf("input line %d is no JSON object", line)
		}
		if encoder.Encode(parityCutsOf(input)) != nil {
			return fmt.Errorf("record line %d does not encode", line)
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

func parityCutsUsage() string {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return fmt.Sprintf(`{"cpu":%d,"rss":%d}`, (usage.Utime.Nano()+usage.Stime.Nano())/1000, int64(usage.Maxrss)*1024)
}

func TestEngineParityBlockCuts(t *testing.T) {
	if os.Getenv("ENGINE_PARITY_SERVE") == "1" {
		fmt.Printf("engine-parity-ready %s\n", parityCutsUsage())
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			var request struct{ In, Out string }
			if json.Unmarshal(scanner.Bytes(), &request) != nil {
				t.Fatal("request is no JSON object")
			}
			if err := parityCutsDump(request.In, request.Out); err != nil {
				t.Fatal(err)
			}
			fmt.Printf("engine-parity-done %s\n", parityCutsUsage())
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		return
	}
	in, out := os.Getenv("ENGINE_PARITY_INPUT"), os.Getenv("ENGINE_PARITY_OUT")
	if in == "" || out == "" {
		t.Skip("the parity driver supplies input and output paths")
	}
	if err := parityCutsDump(in, out); err != nil {
		t.Fatal(err)
	}
}

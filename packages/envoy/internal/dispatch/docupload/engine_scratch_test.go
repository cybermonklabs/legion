package docupload_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type bunCodec struct {
	mu     sync.Mutex
	in     *bufio.Writer
	out    *bufio.Reader
	minted int
}

var theBun = sync.OnceValues(func() (*bunCodec, error) {
	dir := os.Getenv("ENGINE_DIR")
	if dir == "" {
		return nil, errors.New("no ENGINE_DIR")
	}
	schema := dir + "/schema.json"
	if err := os.WriteFile(schema, pmdoc.SchemaJSON(), 0o600); err != nil {
		return nil, err
	}
	process := exec.Command("bun", dir+"/serve.ts", dir+"/engine.js", schema)
	process.Stderr = os.Stderr
	in, err := process.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := process.StdoutPipe()
	if err != nil {
		return nil, err
	}
	return &bunCodec{in: bufio.NewWriter(in), out: bufio.NewReaderSize(out, 1<<20)}, process.Start()
})

func bunOf(t testing.TB) *bunCodec {
	codec, err := theBun()
	if err != nil {
		t.Skip(err)
	}
	return codec
}

func (*bunCodec) Writer() int { return 1001 }

func (c *bunCodec) Editor() (doctext.Editor, bool) { return c, true }

func (c *bunCodec) Edit(_ context.Context, request []byte) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	answered, err := c.call(json.RawMessage(request))
	var given struct{ Blocks []wordsGiven }
	var answer struct {
		Parts []struct{ Pieces []json.RawMessage }
	}
	if err != nil || json.Unmarshal(request, &given) != nil || json.Unmarshal(answered, &answer) != nil {
		return answered, err
	}
	for index, one := range given.Blocks {
		kind := "refused"
		if index < len(answer.Parts) && len(answer.Parts[index].Pieces) > 0 {
			kind = "taken"
		} else if refusals++; refusals <= 40 {
			fmt.Printf("refused %+v\n", one)
		}
		tally[kind]++
	}
	return answered, nil
}

type wordsGiven struct {
	Markdown string
	Changes  []struct {
		From, To int
		With     string
	}
	Inside struct{ Starts, Ends, Nested bool }
}

var refusals int

var tally = map[string]int{}

func (c *bunCodec) Write(_ context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
	out := make([]doctext.Writing, len(runs))
	for index, run := range runs {
		lead := len(run.Before)
		text, starts := c.writeBlocks(append(run.Before[:lead:lead], run.Blocks...))
		if len(run.Blocks) == 0 || len(starts) == 0 {
			out[index].Same = len(run.Blocks) == 0
			continue
		}
		from := starts[lead]
		out[index] = doctext.Writing{Markdown: text[from:], Same: true}
		for _, start := range starts[lead:] {
			out[index].Starts = append(out[index].Starts, start-from)
		}
	}
	return out, nil
}

func (c *bunCodec) call(request any) ([]byte, error) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	c.in.Write(encoded)
	c.in.WriteByte('\n')
	if err := c.in.Flush(); err != nil {
		return nil, err
	}
	return c.out.ReadBytes('\n')
}

func (c *bunCodec) writeBlocks(blocks []*pmdoc.Node) (string, []int) {
	doc, err := pmdoc.ValidDocument{}.BlockJSON(&pmdoc.Node{Type: "doc", Children: blocks})
	if err != nil {
		return "", nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	line, err := c.call(map[string]any{"op": "write", "doc": json.RawMessage(doc), "ids": []string{}})
	if err != nil {
		return "", nil
	}
	var got struct {
		Markdown string `json:"markdown"`
		Lines    []int  `json:"lines"`
	}
	if json.Unmarshal(line, &got) != nil || len(got.Lines) != len(blocks) {
		return "", nil
	}
	return got.Markdown, startsOf(got.Markdown, got.Lines)
}

func startsOf(text string, lines []int) []int {
	starts := []int{0}
	for at, letter := range []byte(text) {
		if letter == '\n' || letter == '\r' && !strings.HasPrefix(text[at+1:], "\n") {
			starts = append(starts, at+1)
		}
	}
	out := make([]int, len(lines))
	for index, line := range lines {
		if out[index] = len(text); line < len(starts) {
			out[index] = starts[line]
		}
	}
	return out
}

func (c *bunCodec) offsets(block *pmdoc.Node, text string, from, to int, out []pmdoc.BlockOffset) []pmdoc.BlockOffset {
	out = append(out, pmdoc.BlockOffset{ID: block.ID(), Type: block.Type, From: from, To: to})
	if !pmdoc.IsTypedBlock(block.Type) || len(block.Children) == 0 || !strings.HasPrefix(text[from:to], ":::") {
		return out
	}
	inner, starts := c.writeBlocks(block.Children)
	head := from + strings.IndexByte(text[from:to], '\n') + 1
	if len(starts) == 0 || !strings.HasPrefix(text[head:to], inner+"\n") {
		return out
	}
	for index, child := range block.Children {
		end := len(inner)
		if index+1 < len(starts) {
			end = starts[index+1]
		}
		out = c.offsets(child, text, head+starts[index], head+end, out)
	}
	return out
}

func (c *bunCodec) Read(_ context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	type part struct {
		Markdown  string   `json:"markdown"`
		Opens     bool     `json:"opens"`
		Footnotes []string `json:"footnotes,omitempty"`
		Whole     bool     `json:"whole,omitempty"`
	}
	request := struct {
		Op    string   `json:"op"`
		IDs   []string `json:"ids"`
		Parts []part   `json:"parts"`
	}{Op: "upload", IDs: []string{}}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, piece := range pieces {
		request.Parts = append(request.Parts, part{piece.Markdown, piece.Place != doctext.Inside, piece.Footnotes, piece.Place == doctext.Whole})
		for range strings.Count(piece.Markdown, ":::") {
			c.minted++
			request.IDs = append(request.IDs, "e-"+strconv.Itoa(c.minted))
		}
	}
	line, err := c.call(request)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Parts []struct {
			Markdown string            `json:"markdown"`
			Lines    []int             `json:"lines"`
			Content  []json.RawMessage `json:"content"`
			Open     bool              `json:"open"`
			Same     bool              `json:"same"`
		} `json:"parts"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(line, &answer); err != nil {
		return nil, err
	}
	readings := make([]doctext.Reading, len(pieces))
	if answer.Error != nil {
		for index := range readings {
			if len(pieces) == 1 {
				readings[0].Refused = errors.New(answer.Error.Message)
				return readings, nil
			}
			c.mu.Unlock()
			one, err := c.Read(context.Background(), pieces[index:index+1])
			c.mu.Lock()
			if err != nil {
				return nil, err
			}
			readings[index] = one[0]
		}
		return readings, nil
	}
	for index, got := range answer.Parts {
		r := &readings[index]
		if pieces[index].Source == doctext.Sent {
			if other, err := doctext.Go().Read(context.Background(), pieces[index:index+1]); err == nil {
				r.Broken = other[0].Broken
				if other[0].Refused != nil && strings.Contains(other[0].Refused.Error(), "typed block") {
					r.Refused = other[0].Refused
				}
			}
		}
		if r.Open = got.Open; r.Open {
			continue
		}
		if !got.Same {
			r.Refused = pmdoc.ErrMisreadRendering
			continue
		}
		if r.Refused != nil {
			continue
		}
		if len(got.Content) > 0 {
			var doc bytes.Buffer
			doc.WriteString(`{"type":"doc","content":[`)
			for at, block := range got.Content {
				if at > 0 {
					doc.WriteByte(',')
				}
				doc.Write(block)
			}
			doc.WriteString("]}")
			tree, err := pmdoc.JSONTreeDecoder{}.FromJSON(doc.Bytes())
			if err != nil {
				r.Refused = err
				continue
			}
			r.Blocks = tree.Children
		}
		written := &doctext.Writing{Markdown: got.Markdown, Same: true}
		written.Starts = startsOf(got.Markdown, got.Lines)
		r.Written = written
		for _, block := range r.Blocks {
			pmdoc.Walk(block, func(node *pmdoc.Node) bool {
				if pmdoc.IsTypedBlock(node.Type) && strings.HasPrefix(node.ID(), "e-") {
					node.SetID("")
					r.Written = nil
				}
				return true
			})
		}
	}
	return readings, nil
}

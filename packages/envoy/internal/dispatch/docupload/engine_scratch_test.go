package docupload_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type bunCodec struct {
	mu  sync.Mutex
	in  *bufio.Writer
	out *bufio.Reader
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
	var given struct{ Paragraphs [][]json.RawMessage }
	var answer struct{ Paragraphs [][]json.RawMessage }
	if err != nil || json.Unmarshal(request, &given) != nil || json.Unmarshal(answered, &answer) != nil {
		return answered, err
	}
	for index, one := range given.Paragraphs {
		kind := "refused"
		if index < len(answer.Paragraphs) && answer.Paragraphs[index] != nil {
			kind = "taken"
		} else if refusals++; refusals <= 40 {
			fmt.Printf("refused %s\n", one)
		}
		tally[kind]++
	}
	return answered, nil
}

var refusals int

var tally = map[string]int{}

type writtenText struct {
	Kind       string              `json:"kind"`
	Reason     string              `json:"reason"`
	Markdown   string              `json:"markdown"`
	Starts     []int               `json:"starts"`
	Offsets    []pmdoc.BlockOffset `json:"offsets"`
	Same       bool                `json:"same"`
	Unreadable string              `json:"unreadable"`
}

func (w writtenText) writing() doctext.Writing {
	switch {
	case w.Kind != "written":
		return doctext.Writing{Refused: errors.New(w.Reason)}
	case w.Same:
		return doctext.Writing{Markdown: w.Markdown, Starts: w.Starts, Offsets: w.Offsets, Same: true}
	case w.Unreadable != "":
		return doctext.Writing{Markdown: w.Markdown, Starts: w.Starts, Offsets: w.Offsets, Refused: pmdoc.ErrRenderingRefused}
	}
	return doctext.Writing{Markdown: w.Markdown, Starts: w.Starts, Offsets: w.Offsets, Refused: pmdoc.ErrMisreadRendering}
}

var places = map[doctext.Place]string{doctext.Whole: "whole", doctext.Opening: "opening", doctext.Inside: "inside"}

func jsonOf(blocks []*pmdoc.Node) (json.RawMessage, error) {
	return pmdoc.ValidDocument{}.BlockJSON(&pmdoc.Node{Type: "doc", Children: blocks})
}

func (c *bunCodec) Write(_ context.Context, runs []doctext.Run) ([]doctext.Writing, error) {
	type run struct {
		Doc       json.RawMessage `json:"doc"`
		Before    json.RawMessage `json:"before"`
		Place     string          `json:"place"`
		Footnotes []string        `json:"footnotes,omitempty"`
	}
	request := struct {
		Op   string `json:"op"`
		Runs []run  `json:"runs"`
	}{Op: "write runs"}
	for _, one := range runs {
		doc, err := jsonOf(one.Blocks)
		if err != nil {
			return nil, err
		}
		before, err := jsonOf(one.Before)
		if err != nil {
			return nil, err
		}
		request.Runs = append(request.Runs, run{doc, before, places[one.Place], one.Footnotes})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	line, err := c.call(request)
	if err != nil {
		return nil, err
	}
	var answer struct{ Written []writtenText }
	if err := json.Unmarshal(line, &answer); err != nil {
		return nil, err
	}
	if len(answer.Written) != len(runs) {
		return nil, fmt.Errorf("the engine answers %s", line)
	}
	out := make([]doctext.Writing, len(runs))
	for index, one := range answer.Written {
		out[index] = one.writing()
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

func (c *bunCodec) Read(ctx context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	readings, err := c.read(ctx, pieces)
	if err != nil {
		return nil, err
	}
	var again []doctext.Piece
	var of []*doctext.Writing
	for index := range readings {
		if written := readings[index].Written; written != nil && written.Same {
			piece := pieces[index]
			piece.Markdown, piece.Source, piece.WriteBack = written.Markdown, doctext.Stored, false
			again, of = append(again, piece), append(of, written)
		}
	}
	if len(again) == 0 {
		return readings, nil
	}
	counted, err := c.read(ctx, again)
	for index := range counted {
		of[index].Counts = counted[index].Counts
	}
	return readings, err
}

func (c *bunCodec) read(_ context.Context, pieces []doctext.Piece) ([]doctext.Reading, error) {
	type piece struct {
		Markdown  string   `json:"markdown"`
		Source    string   `json:"source"`
		Place     string   `json:"place"`
		Footnotes []string `json:"footnotes,omitempty"`
		WriteBack bool     `json:"writeBack"`
	}
	request := struct {
		Op     string  `json:"op"`
		Pieces []piece `json:"pieces"`
	}{Op: "read pieces"}
	for _, one := range pieces {
		source := "sent"
		if one.Source == doctext.Stored {
			source = "stored"
		}
		request.Pieces = append(request.Pieces, piece{one.Markdown, source, places[one.Place], one.Footnotes, one.WriteBack})
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	line, err := c.call(request)
	if err != nil {
		return nil, err
	}
	var answer struct {
		Readings []struct {
			Kind   string          `json:"kind"`
			Reason string          `json:"reason"`
			Doc    json.RawMessage `json:"doc"`
			Starts []int           `json:"starts"`
			Links  bool            `json:"links"`
			Counts doctext.Counts  `json:"counts"`
			Broken []struct {
				Type  string `json:"type"`
				ID    string `json:"id"`
				Line  int    `json:"line"`
				Rule  string `json:"rule"`
				Broke string `json:"broke"`
			} `json:"broken"`
			Written *writtenText `json:"written"`
		} `json:"readings"`
	}
	if err := json.Unmarshal(line, &answer); err != nil {
		return nil, err
	}
	if len(answer.Readings) != len(pieces) {
		return nil, fmt.Errorf("the engine answers %s", line)
	}
	readings := make([]doctext.Reading, len(pieces))
	for index, got := range answer.Readings {
		r := &readings[index]
		r.Open, r.Links, r.Counts, r.Starts = got.Kind == "open", got.Links, got.Counts, got.Starts
		for _, broken := range got.Broken {
			r.Broken = append(r.Broken, doctext.BrokenBlock(broken))
		}
		if pieces[index].Source == doctext.Sent && got.Kind == "answered" {
			if other, err := doctext.Go().Read(context.Background(), pieces[index:index+1]); err == nil && other[0].Refused != nil && len(r.Broken) == 0 {
				refusedByGoAlone[other[0].Refused.Error()]++
				r.Refused = other[0].Refused
				continue
			}
		}
		if got.Kind == "refused" {
			r.Refused = errors.New(got.Reason)
			continue
		}
		tree, err := pmdoc.JSONTreeDecoder{}.FromJSON(got.Doc)
		if err != nil {
			r.Refused = err
			continue
		}
		r.Blocks = tree.Children
		if got.Written != nil {
			written := got.Written.writing()
			r.Written = &written
		}
	}
	return readings, nil
}

var refusedByGoAlone = map[string]int{}

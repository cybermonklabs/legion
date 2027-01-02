//go:build testhooks

package editcompare

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/editorcode"
	"github.com/sjawhar/envoy/internal/dispatch/editorengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type secondSide struct {
	name   string
	engine editorcode.Caller
	codec  doctext.Codec
	text   textCopy
	ruled  []string
}

func (s secondSide) rules(operation string) bool { return slices.Contains(s.ruled, operation) }

func (r run) secondSide(t *testing.T) secondSide {
	t.Helper()
	if r.with == "go" {
		return secondSide{name: "the server's rules in Go", codec: doctext.Go(), text: goCopy{}, ruled: operations}
	}
	var engine editorcode.Caller
	name := "the editor's code in Bun"
	switch r.with {
	case "bun":
		engine = startPeers(t, runtime.GOMAXPROCS(0))
	case "v8":
		if !editorengine.Linked {
			t.Fatal("this build holds no V8")
		}
		v8, err := editorengine.New(editorengine.Config{Instances: runtime.GOMAXPROCS(0)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(v8.Close)
		engine, name = v8, "the editor's code in V8"
	default:
		t.Fatalf("EDITS_WITH is %q, and is one of bun, v8 and go", r.with)
	}
	codec := editorcode.New(engine, pmdoc.ServedSchema)
	return secondSide{name: name, engine: engine, codec: codec, text: codecCopy{t.Context(), codec}, ruled: ruledOperations(t)}
}

func ruledOperations(t *testing.T) []string {
	t.Helper()
	encoded, err := os.ReadFile("testdata/ruled.json")
	if err != nil {
		t.Fatal(err)
	}
	var ruled []string
	if err := json.Unmarshal(encoded, &ruled); err != nil {
		t.Fatal(err)
	}
	return ruled
}

type peers struct {
	all  []*doctexttest.Peer
	free chan *doctexttest.Peer
}

func startPeers(t *testing.T, count int) *peers {
	t.Helper()
	started := &peers{free: make(chan *doctexttest.Peer, count)}
	for range count {
		peer := doctexttest.StartPeer(t)
		started.all = append(started.all, peer)
		started.free <- peer
	}
	return started
}

func (p *peers) Install(blockSchemaJSON []byte) error {
	installed := make([]error, len(p.all))
	inParallel(len(p.all), func(index int) { installed[index] = p.all[index].Install(blockSchemaJSON) })
	return errors.Join(installed...)
}

func (p *peers) Call(ctx context.Context, request []byte) (string, error) {
	peer := <-p.free
	defer func() { p.free <- peer }()
	return peer.Call(ctx, request)
}

type codecCopy struct {
	ctx   context.Context
	codec doctext.Codec
}

func (c codecCopy) Read(markdown string) string {
	readings, err := c.codec.Read(c.ctx, []doctext.Piece{{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole}})
	if err != nil || readings[0].Refused != nil {
		return ""
	}
	tree, minted := &pmdoc.Node{Type: "doc", Children: readings[0].Blocks}, 0
	pmdoc.EnsureBlockIDsWith(tree, func() string {
		minted++
		return strconv.Itoa(minted)
	})
	encoded, err := pmdoc.NodeJSONForTest(tree)
	if err != nil {
		return ""
	}
	return canonical(encoded)
}

func (c codecCopy) Same(blocks []json.RawMessage) bool {
	tree, err := documentOf(blocks)
	if err != nil {
		return false
	}
	writings, err := c.codec.Write(c.ctx, []doctext.Run{{Blocks: tree.Children, Place: doctext.Whole}})
	return err == nil && writings[0].Refused == nil && writings[0].Same
}

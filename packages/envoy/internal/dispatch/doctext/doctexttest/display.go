package doctexttest

import (
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
)

// Display is a doctext.DisplayCodec that answers with the function a test sets, or else with the
// server's Go code. Its Writer is WriterNumber, and the document editor's where that is 0, so that the
// limits of a doctext.Display hold for it.
type Display struct {
	WriterNumber int
	TreesFunc    func(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error)
}

var _ doctext.DisplayCodec = Display{}

// Writer is WriterNumber, or the document editor's where that is 0.
func (d Display) Writer() int {
	if d.WriterNumber == 0 {
		return doctext.EditorWriter
	}
	return d.WriterNumber
}

func (d Display) Trees(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
	if d.TreesFunc == nil {
		return doctext.GoDisplay().Trees(ctx, texts)
	}
	return d.TreesFunc(ctx, texts)
}

// FailingDisplay gives no answer: each call ends in err.
func FailingDisplay(err error) Display {
	return Display{TreesFunc: func(context.Context, []doctext.DisplayText) ([]json.RawMessage, error) { return nil, err }}
}

// GatedDisplay answers as the server's Go code does, and holds each call at the gate first.
func GatedDisplay() (Display, *Gate) {
	gate := NewGate()
	return Display{TreesFunc: func(ctx context.Context, texts []doctext.DisplayText) ([]json.RawMessage, error) {
		gate.Hold()
		return doctext.GoDisplay().Trees(ctx, texts)
	}}, gate
}

// Gate holds calls until a test lets them go. A test that uses testing/synctest makes it in its bubble.
type Gate struct {
	open    chan struct{}
	running atomic.Int64
}

// NewGate is a closed gate.
func NewGate() *Gate { return &Gate{open: make(chan struct{})} }

// Hold returns once the test lets the call go.
func (g *Gate) Hold() {
	g.running.Add(1)
	defer g.running.Add(-1)
	<-g.open
}

// Running is how many calls the gate holds now.
func (g *Gate) Running() int { return int(g.running.Load()) }

// LetOneGo lets go the call that the gate holds the longest. It waits for one where the gate holds
// none.
func (g *Gate) LetOneGo() { g.open <- struct{}{} }

// Open lets every call go, now and later.
func (g *Gate) Open() { close(g.open) }

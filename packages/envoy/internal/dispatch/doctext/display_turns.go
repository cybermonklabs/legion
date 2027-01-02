package doctext

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime"
	"runtime/debug"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type displayTurns chan struct{}

func (t displayTurns) take(ctx context.Context) bool {
	select {
	case t <- struct{}{}:
		return true
	default:
	}
	select {
	case t <- struct{}{}:
		return true
	case <-ctx.Done():
		return false
	}
}

func (t displayTurns) give() { <-t }

func inTurn[Answer any](ctx context.Context, r *DisplayReads, limited bool, call func(ctx context.Context) (Answer, error)) (Answer, error) {
	var none Answer
	if r.ended != nil {
		return none, r.ended
	}
	if limited && r.asker != askedByWrite {
		give, err := r.takeTurn(ctx)
		if err != nil {
			return none, r.end(err)
		}
		defer give()
	}
	answer, err := call(context.WithoutCancel(ctx))
	if err != nil {
		return none, r.end(err)
	}
	return answer, nil
}

func (r *DisplayReads) end(err error) error {
	if r.answers() {
		r.ended = err
	}
	return err
}

func (r *DisplayReads) takeTurn(ctx context.Context) (give func(), err error) {
	d := r.display
	if r.asker != askedLater {
		return d.turns.give, r.await(ctx, d.turns.take)
	}
	if err := r.await(ctx, d.later.take); err != nil {
		return nil, err
	}
	if err := r.await(ctx, d.turns.take); err != nil {
		d.later.give()
		return nil, err
	}
	return func() { d.turns.give(); d.later.give() }, nil
}

func (r *DisplayReads) await(ctx context.Context, came func(ctx context.Context) bool) error {
	until := ctx
	if r.answers() {
		began := time.Now()
		var stop context.CancelFunc
		until, stop = context.WithTimeout(ctx, r.wait)
		defer stop()
		defer func() { r.wait = max(r.wait-time.Since(began), 0) }()
	}
	switch {
	case came(until):
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return fmt.Errorf("%w: no turn came in time", ErrUnavailable)
}

type treeKey struct {
	schema uint64
	mode   pmdoc.DisplayMode
	sum    [32]byte
}

type askedTree struct {
	text DisplayText
	key  treeKey
	at   []int
	from *treeCall
	tree json.RawMessage
}

func (t *askedTree) size() int { return len(t.text.Markdown) }

func askedTrees(schema pmdoc.Schema, texts []DisplayText) []*askedTree {
	asked := make([]*askedTree, 0, len(texts))
	of := make(map[treeKey]*askedTree, len(texts))
	for index, text := range texts {
		if text.Markdown == "" {
			continue
		}
		key := treeKey{schema: schema.Serial(), mode: text.Mode, sum: pmdoc.TextSum(text.Markdown)}
		if of[key] == nil {
			of[key] = &askedTree{text: text, key: key}
			asked = append(asked, of[key])
		}
		of[key].at = append(of[key].at, index)
	}
	return asked
}

type treeCall struct {
	done  chan struct{}
	trees map[treeKey]json.RawMessage
	err   error
}

func newTreeCall() *treeCall {
	return &treeCall{
		done: make(chan struct{}), trees: map[treeKey]json.RawMessage{},
		err: fmt.Errorf("%w: the call that read the text ended without an answer", ErrUnavailable),
	}
}

func (c *treeCall) ended(ctx context.Context) bool {
	select {
	case <-c.done:
		return true
	default:
	}
	select {
	case <-c.done:
		return true
	case <-ctx.Done():
		return false
	}
}

type runningTrees struct {
	mu sync.Mutex
	of map[treeKey]*treeCall
}

func (r *DisplayReads) join(texts []*askedTree, call *treeCall) (left []*askedTree) {
	running := &r.display.trees
	running.mu.Lock()
	defer running.mu.Unlock()
	for _, text := range texts {
		if text.tree != nil {
			continue
		}
		if r.asker != askedByWrite {
			if text.from = running.of[text.key]; text.from != nil {
				continue
			}
			if call != nil {
				if running.of == nil {
					running.of = map[treeKey]*treeCall{}
				}
				running.of[text.key] = call
			}
		}
		left = append(left, text)
	}
	return left
}

func (t *runningTrees) end(call *treeCall, texts []*askedTree) {
	t.mu.Lock()
	for _, text := range texts {
		if t.of[text.key] == call {
			delete(t.of, text.key)
		}
	}
	t.mu.Unlock()
	close(call.done)
}

func (r *DisplayReads) keep(schema pmdoc.Schema, text *askedTree, tree json.RawMessage) {
	text.tree = tree
	if r.asker != askedLater {
		pmdoc.PutStoredDisplayTreeUnder(schema, text.key.sum, text.key.mode, tree)
	}
}

type heldConnections struct{ logged sync.Map }

func (h *heldConnections) log() {
	var callers [24]uintptr
	runtime.Callers(4, callers[:])
	if _, seen := h.logged.LoadOrStore(callers, struct{}{}); !seen {
		slog.Error("dispatch: an answer asks for the display of its texts while it holds a database connection, and goes out without it", "stack", string(debug.Stack()))
	}
}

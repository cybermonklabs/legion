//go:build testhooks

package inbox

import (
	"context"
	"sync"
)

type importFirstKey struct{}

// WithImportFirst is ctx for a test that pins the statements of the list's import shape: Read holds
// its ask statement until the importer holds its connection, so the importer always imports the
// snapshot and reads the thread statement. On a pool whose every connection a read already holds,
// the ask half would wait for an importer that cannot get one.
func WithImportFirst(ctx context.Context) context.Context {
	return context.WithValue(ctx, importFirstKey{}, true)
}

type importHooks struct {
	held     chan struct{}
	heldOnce sync.Once
}

func importHooksOf(ctx context.Context) *importHooks {
	if first, _ := ctx.Value(importFirstKey{}).(bool); !first {
		return nil
	}
	return &importHooks{held: make(chan struct{})}
}

func (h *importHooks) runAfterImporterHeld() {
	if h != nil {
		h.heldOnce.Do(func() { close(h.held) })
	}
}

func (h *importHooks) runBeforeAskStatement() {
	if h != nil {
		<-h.held
	}
}

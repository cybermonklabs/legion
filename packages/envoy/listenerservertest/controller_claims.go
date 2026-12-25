package listenerservertest

import (
	"context"
	"sync/atomic"
)

// The old claim's replay cannot prove that its replacement woke the client; only a later
// notification on the same uninterrupted watch can establish that cause.
type ControllerClaimWatch struct {
	project         string
	initialConsumed chan struct{}
	watchers        atomic.Int32
}

func AfterInitialControllerClaim(project string) *ControllerClaimWatch {
	return &ControllerClaimWatch{project: project, initialConsumed: make(chan struct{})}
}

func (w *ControllerClaimWatch) InitialConsumed() <-chan struct{} { return w.initialConsumed }

func (w *ControllerClaimWatch) Watchers() int32 { return w.watchers.Load() }

func (w *ControllerClaimWatch) Watch(ctx context.Context, watch func(context.Context, func(string)) error, wake func(string)) error {
	w.watchers.Add(1)
	return watch(ctx, func(project string) {
		if project == w.project {
			select {
			case <-w.initialConsumed:
			default:
				close(w.initialConsumed)
				return
			}
		}
		wake(project)
	})
}

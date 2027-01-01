package duty

import (
	"context"
	"sync"
)

// Group runs functions on goroutines it counts on a Work of its own, as errgroup.Group runs them:
// the first function to return an error cancels the group's context, and Wait returns that error.
type Group struct {
	work   Work
	cancel context.CancelCauseFunc
	slots  chan struct{}
	failed sync.Once
	err    error
}

// NewGroup returns a Group and a context derived from ctx that the group cancels when one of its
// functions returns an error or when Wait returns. With a limit above zero, at most limit of the
// group's functions run at once.
func NewGroup(ctx context.Context, limit int) (*Group, context.Context) {
	ctx, cancel := context.WithCancelCause(ctx)
	g := &Group{cancel: cancel}
	if limit > 0 {
		g.slots = make(chan struct{}, limit)
	}
	return g, ctx
}

// Go waits until fewer than the group's limit of its functions run, then runs f.
func (g *Group) Go(f func() error) {
	if g.slots != nil {
		g.slots <- struct{}{}
	}
	g.work.Go(func() {
		if g.slots != nil {
			defer func() { <-g.slots }()
		}
		if err := f(); err != nil {
			g.failed.Do(func() {
				g.err = err
				g.cancel(err)
			})
		}
	})
}

// Wait waits until every function Go ran has returned, cancels the group's context, and returns
// the first error one of them returned.
func (g *Group) Wait() error {
	g.work.Wait()
	g.cancel(g.err)
	return g.err
}

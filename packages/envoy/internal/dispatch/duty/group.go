package duty

import (
	"context"
	"sync"
)

// Group runs functions on goroutines counted on one Work, as errgroup.Group runs them: the first
// function to return an error cancels the group's context, and Wait returns that error.
type Group struct {
	work    *Work
	cancel  context.CancelCauseFunc
	slots   chan struct{}
	running sync.WaitGroup
	failed  sync.Once
	err     error
}

// Group returns a Group whose functions run through w.Go, and a context derived from ctx that the
// group cancels when one of its functions returns an error or when Wait returns. With a limit above
// zero, at most limit of the group's functions run at once.
func (w *Work) Group(ctx context.Context, limit int) (*Group, context.Context) {
	ctx, cancel := context.WithCancelCause(ctx)
	g := &Group{work: w, cancel: cancel}
	if limit > 0 {
		g.slots = make(chan struct{}, limit)
	}
	return g, ctx
}

// Go waits until fewer than the group's limit of its functions run, then runs f through the
// group's Work. It returns false, and runs nothing, once that Work is stopped.
func (g *Group) Go(f func() error) bool {
	if g.slots != nil {
		g.slots <- struct{}{}
	}
	g.running.Add(1)
	if g.work.Go(func() {
		defer g.done()
		if err := f(); err != nil {
			g.failed.Do(func() {
				g.err = err
				g.cancel(err)
			})
		}
	}) {
		return true
	}
	g.done()
	return false
}

func (g *Group) done() {
	if g.slots != nil {
		<-g.slots
	}
	g.running.Done()
}

// Wait waits until every function Go ran has returned, cancels the group's context, and returns
// the first error one of them returned.
func (g *Group) Wait() error {
	g.running.Wait()
	g.cancel(g.err)
	return g.err
}

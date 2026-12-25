// Package errgroup stands in for golang.org/x/sync/errgroup: a Group runs each function its Go is
// given on a goroutine of its own, and Wait answers the first error one of them returns.
package errgroup

import "sync"

type Group struct {
	wait sync.WaitGroup
	once sync.Once
	err  error
}

func (g *Group) Go(f func() error) {
	g.wait.Add(1)
	go func() {
		defer g.wait.Done()
		if err := f(); err != nil {
			g.once.Do(func() { g.err = err })
		}
	}()
}

func (g *Group) Wait() error {
	g.wait.Wait()
	return g.err
}

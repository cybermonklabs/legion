// Package going stands in for the answerer of a run of the command bar: it calls the functions
// its request's fields hold.
package going

import "context"

// Request is what a run hands the answerer.
type Request struct {
	Search func(ctx context.Context, q string) error
	Bodies func(ctx context.Context, id string) error
}

// Answerer answers a run.
type Answerer struct{}

// Run searches and reads the bodies of what it found.
func (Answerer) Run(ctx context.Context, request Request) error {
	if err := request.Search(ctx, "q"); err != nil {
		return err
	}
	return request.Bodies(ctx, "id")
}

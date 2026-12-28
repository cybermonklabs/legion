// Package docs stands in for the document service: its transactions begin on the contexts api
// hands it or that its own goroutines make, and two of its functions answer a context.
package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Service is the document service.
type Service struct{ pool *store.Pool }

// Apply begins and commits a transaction on ctx, which api hands it made from nothing.
func (s *Service) Apply(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Save begins and commits a transaction on ctx, which api hands it from the request.
func (s *Service) Save(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Derive is ctx without its cancel.
func (s *Service) Derive(ctx context.Context) context.Context {
	return context.WithoutCancel(ctx)
}

// Detach is a context of its own.
func (s *Service) Detach() context.Context {
	return context.Background()
}

// RefuseAppend closes a room after a refused append.
func (s *Service) RefuseAppend() {
	s.closeRefusedAppend()
	s.closeElsewhere()
}

// closeRefusedAppend makes the context of its close from nothing, in a goroutine it starts, which
// fencewrite.Allowed names it for.
func (s *Service) closeRefusedAppend() {
	go func() {
		s.closeRoom(context.Background())
	}()
}

// closeElsewhere makes its context from nothing in a goroutine too, but Allowed names it not.
func (s *Service) closeElsewhere() {
	go func() {
		s.removeRoom(context.Background())
	}()
}

func (s *Service) closeRoom(ctx context.Context) {
	if tx, err := s.pool.Begin(ctx); err == nil {
		_ = tx.Commit(ctx)
	}
}

func (s *Service) removeRoom(ctx context.Context) {
	if tx, err := s.pool.Begin(ctx); err == nil {
		_ = tx.Commit(ctx)
	}
}

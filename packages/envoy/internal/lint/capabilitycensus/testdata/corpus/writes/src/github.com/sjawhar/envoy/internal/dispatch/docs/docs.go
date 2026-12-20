// Package docs stands in for the server's document service and its settlement ledger, whose
// calls the capability route's walk reads as writes unless the census table names them reads.
package docs

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Service reads and records the server's documents.
type Service struct {
	pool *pgxpool.Pool
}

// errNoDocument is a call's answer for a key that names no document.
var errNoDocument = errors.New("no document has that key")

// ReadDocument reads the current body of the document key names.
func (s *Service) ReadDocument(ctx context.Context, key string) (string, error) {
	var body string
	err := s.pool.QueryRow(ctx, `select body from documents where key = $1`, key).Scan(&body)
	return body, err
}

// RecordReview records a review of the document key names.
func (s *Service) RecordReview(ctx context.Context, key string) error {
	if key == "" {
		return errNoDocument
	}
	return nil
}

// WriteStep is one write a settlement queues.
type WriteStep struct {
	Key string
}

// Ledger queues the writes of a document's settlement for its write phase.
type Ledger struct {
	steps []WriteStep
}

// errEmptyStep is Queue's answer for a step that names no key.
var errEmptyStep = errors.New("a write step names no key")

// Queue queues step for the ledger's write phase.
func (l *Ledger) Queue(step WriteStep) error {
	if step.Key == "" {
		return errEmptyStep
	}
	l.steps = append(l.steps, step)
	return nil
}

// Package pgx stands in for pgx: a batch queues statements to send at once.
package pgx

// Batch is statements queued to send at once.
type Batch struct{}

// Queue queues one statement.
func (*Batch) Queue(sql string, args ...any) {}

// BatchResults are the answers of a batch sent.
type BatchResults interface{ Close() error }

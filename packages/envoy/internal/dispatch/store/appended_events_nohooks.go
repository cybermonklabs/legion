//go:build !testhooks

package store

import "github.com/jackc/pgx/v5"

type appendedEvents struct{}

type batchEvents struct{}

func (batchEvents) sentIn(pgx.Tx) {}

// NoteEvent records that the batch stored the event id, for AppendedIn.
func (*WriteBatch) NoteEvent(int64) {}

// AppendedIn is the events that the transaction of tx appended, in a test build alone.
func AppendedIn(pgx.Tx) []int64 { return nil }

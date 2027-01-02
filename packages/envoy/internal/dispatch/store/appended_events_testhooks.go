//go:build testhooks

package store

import (
	"slices"

	"github.com/jackc/pgx/v5"
)

type appendedEvents struct{ ids []int64 }

type batchEvents struct{ tx pgx.Tx }

func (e *batchEvents) sentIn(tx pgx.Tx) { e.tx = tx }

// NoteEvent records that the batch stored the event id, for AppendedIn.
func (b *WriteBatch) NoteEvent(id int64) {
	state := stateOf(b.events.tx)
	state.appended.ids = append(state.appended.ids, id)
}

// AppendedIn is the events that the transaction of tx appended, in a test build alone.
func AppendedIn(tx pgx.Tx) []int64 { return slices.Clone(stateOf(tx).appended.ids) }

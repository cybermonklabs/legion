// Package store has lost the constant of its lock and the writers the census names: the one
// it still declares writes nothing.
package store // want `^searchitemswriters: store's lockSearchItemsQuery, the statement of the lock every writer of search_items takes, is gone` `^searchitemswriters: searchitemswriters\.Writers names upsertSearchItems, which the rule no longer sees write search_items`

import "context"

type tx interface {
	Exec(ctx context.Context, sql string) error
}

// Store is the store.
type Store struct{ Tx tx }

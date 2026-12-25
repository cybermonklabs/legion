package store

import "context"

func (s *Store) DrainSearchItemsQueue(ctx context.Context) error { // want `^searchitemswriters: searchitemswriters\.Writers names Store\.DrainSearchItemsQueue, which the rule no longer sees write search_items`
	return s.Tx.Exec(ctx, "select kind, id from search_items_queue")
}

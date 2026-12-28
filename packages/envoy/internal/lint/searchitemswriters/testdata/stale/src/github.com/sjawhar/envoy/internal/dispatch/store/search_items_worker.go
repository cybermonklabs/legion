package store

import "context"

func DrainSearchItemsQueueIn(ctx context.Context, t tx) error { // want `^searchitemswriters: searchitemswriters\.Writers names DrainSearchItemsQueueIn, which the rule no longer sees write search_items`
	return t.Exec(ctx, "select kind, id from search_items_queue")
}

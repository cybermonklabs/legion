package store

import "context"

func writeTakenSearchItems(ctx context.Context, t tx) error { // want `^searchitemswriters: searchitemswriters\.Writers names writeTakenSearchItems, which the rule no longer sees write search_items`
	return t.Exec(ctx, "select kind, id from search_items_queue")
}

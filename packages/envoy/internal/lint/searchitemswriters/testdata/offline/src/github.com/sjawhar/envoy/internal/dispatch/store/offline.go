package store // want `^searchitemswriters: searchitemswriters.LockExemptions names Gone, which the rule no longer sees write search_items` `^searchitemswriters: searchitemswriters.LockExemptions names OtherWrite, which the rule no longer sees write search_items`

import "context"

const lockSearchItemsQuery = `select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)`

type Tx interface {
	Exec(context.Context, string) error
}

func OfflineCopy(ctx context.Context, tx Tx) error {
	return tx.Exec(ctx, "insert into search_items (kind, id) values ('issue', 'A-1')")
}

func OtherWrite(ctx context.Context, tx Tx) error {
	return tx.Exec(ctx, "delete from search_items") // want `^searchitemswriters: OtherWrite writes search_items outside the search items lock`
}

func NoWrite() {} // want `^searchitemswriters: searchitemswriters.LockExemptions names NoWrite, which the rule no longer sees write search_items` `^searchitemswriters: searchitemswriters.Writers names NoWrite, which the rule no longer sees write search_items`

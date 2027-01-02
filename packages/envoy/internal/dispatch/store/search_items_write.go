package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// WriteSearchItemsIn writes the rows of the items of kind with these ids in tx, as a batch of the search
// items worker writes them (DrainSearchItemsQueueIn), and takes neither the search items lock nor a row of
// the queue. So several transactions can write at once, each other items. Only a program that alone writes
// the database may call it, as loadgen does on a copy: without the lock, a row read before a save can land
// over the one read after it.
func WriteSearchItemsIn(ctx context.Context, tx pgx.Tx, form versions.Form, fileText bool, kind string, ids []string) error {
	var items []searchItem
	for _, source := range searchItemSourcesOf(form) {
		if source.kind != kind || source.fileText && !fileText {
			continue
		}
		read, err := readSearchItems(ctx, tx, source, ids)
		if err != nil {
			return err
		}
		items = append(items, read...)
	}
	_, err := upsertSearchItems(ctx, tx, items)
	return err
}

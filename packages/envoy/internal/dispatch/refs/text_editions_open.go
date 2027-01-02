package refs

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// openTextBuiltWithin ends the build of an open text in a save, which then fails as a whole. The edition
// that the save would write otherwise takes a number that the old tables gave away.
const openTextBuiltWithin = 30 * time.Second

// buildOpenEditions makes the editions of a comment or a question right that stands in table_copy_open for
// why, before a save of it numbers the next one. tx holds the owner of the text. A text that the copy
// cannot build stays as it stands.
func buildOpenEditions(ctx context.Context, tx pgx.Tx, kind ItemKind, itemID, why string) error {
	return store.AsOwner(ctx, tx, store.OwnerBuildsOpenEditions, func(tx pgx.Tx) error {
		var limit string
		if err := tx.QueryRow(ctx, `select current_setting('statement_timeout')`).Scan(&limit); err != nil {
			return fmt.Errorf("read how long a statement may take before the editions of %s %s are built: %w", kind, itemID, err)
		}
		copies := TextEditions{hold: openTextBuiltWithin}
		if _, err := copies.Again(ctx, tx, store.OpenTableCopyItem{Kind: string(kind), ID: itemID, Why: why}); err != nil {
			return fmt.Errorf("build the editions of %s %s before its next one: %w", kind, itemID, err)
		}
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', $1, true)`, limit); err != nil {
			return fmt.Errorf("let a statement take as long as before the editions of %s %s were built: %w", kind, itemID, err)
		}
		return nil
	})
}

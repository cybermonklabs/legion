package vectorsets

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// markBatch is how many owners of one kind one statement of the backfill marks
// (refs.MarkSetWindowOwners): a page writes at most this many rows of embedding_windows_owed, each
// a probe of its primary key, and commits as it ends, so a window write that meets one of its
// marks waits for that page alone.
const markBatch = 1000

// unmarkedSets is every live set of the new store whose owners are not all marked yet
// (embedding_sets.marked_at null), in the order of their ids.
const unmarkedSets = selectSets + ` s
	where s.store = 'embedding_set_rows' and s.dropped_at is null and s.marked_at is null
	order by s.id`

// MarkOwners marks, for every live set of the new store not yet marked, every owner the window
// arm would take for it (refs.MarkSetWindowOwners), whatever the set's text version, and then
// sets the set's marked_at. It is the backfill a set takes at its registration: a new set holds no
// window, and the marks of the trigger on the state tables reach only the owners written after its
// catalog row, so without it the set would never be whole. The window arm then writes each marked
// owner's windows in the set (refs.DocumentsMarkedWindows, refs.ItemsMarkedWindows).
//
// It covers every unmarked set rather than this process's own, as BuildIndexes does, so a set
// another process registered and stopped before marking is marked too. Two processes marking one
// set at once mark each owner once (on conflict do nothing) and set marked_at once. cmd/dispatch
// runs it at boot beside the rest of the boot, since a backfill over a deployment's owners takes a
// page per markBatch owners.
func MarkOwners(ctx context.Context, database *store.Store) error {
	rows, err := database.Pool.Query(ctx, unmarkedSets)
	if err != nil {
		return fmt.Errorf("read the vector sets whose owners are not marked: %w", err)
	}
	sets, err := pgx.CollectRows(rows, scanSet)
	if err != nil {
		return fmt.Errorf("read the vector sets whose owners are not marked: %w", err)
	}
	for _, set := range sets {
		started := time.Now()
		marked, err := refs.MarkSetWindowOwners(ctx, database.Pool, set.ID, markBatch)
		if err != nil {
			return fmt.Errorf("mark the owners of %s owed their windows: %w", set, err)
		}
		if _, err := database.Pool.Exec(ctx,
			`update public.embedding_sets set marked_at = now() where id = $1 and marked_at is null`, set.ID); err != nil {
			return fmt.Errorf("record that every owner of %s is marked: %w", set, err)
		}
		slog.Info("dispatch vectorsets: marked every owner of a vector set owed its windows", "set", set.ID,
			"marked", marked, "elapsed_ms", time.Since(started).Milliseconds())
	}
	return nil
}

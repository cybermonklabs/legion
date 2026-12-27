package deliverystore

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SessionTitles reads stored session titles directly from session_titles by primary key,
// without scanning events; sessions without a stored title produce no row.
var SessionTitles = store.NewStatement("delivery.sessionTitles", `select session_id, title from session_titles where session_id = any($1)`, store.Read)
var populationSessionIDs = store.NewStatement("delivery.populationSessionIDs", `select distinct unnest(sessions) from delivery_pull_requests order by 1`, store.Read)

// ResolveSessionTitles returns the newest non-empty title each session stamped.
// Titles are recorded durably in session_titles when an event with a session title commits,
// so they survive session expiry and are not cleared by later writes that stamp no title.
// Sessions that never stamped a title are absent from the returned map and are not backfilled;
// callers fall back to the bare session ID.
func ResolveSessionTitles(ctx context.Context, db store.Queryer, sessionIDs []string) (map[string]string, error) {
	titles := make(map[string]string, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return titles, nil
	}
	rows, err := store.RunOn(db).QueryStatement(ctx, SessionTitles, sessionIDs)
	if err != nil {
		return nil, err
	}
	if err := collectSessionTitles(rows, titles); err != nil {
		return nil, err
	}
	return titles, nil
}

// QueueSessionTitles reads the same stored titles as ResolveSessionTitles in a caller's batch.
// The returned map is populated when the batch runs and can be read after the batch closes.
func QueueSessionTitles(batch *pgx.Batch, sessionIDs []string) (map[string]string, error) {
	if len(sessionIDs) == 0 {
		return nil, nil
	}
	queued, err := SessionTitles.QueueRead(batch, sessionIDs)
	if err != nil {
		return nil, err
	}
	titles := make(map[string]string, len(sessionIDs))
	queued.Query(func(rows pgx.Rows) error { return collectSessionTitles(rows, titles) })
	return titles, nil
}

func collectSessionTitles(rows pgx.Rows, titles map[string]string) error {
	_, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (struct{}, error) {
		var id, title string
		err := row.Scan(&id, &title)
		if err == nil {
			titles[id] = title
		}
		return struct{}{}, err
	})
	return err
}

// ListPopulationSessionIDs returns distinct session IDs referenced by stored delivery pull requests in ascending order.
func ListPopulationSessionIDs(ctx context.Context, db store.Queryer) ([]string, error) {
	rows, err := store.RunOn(db).QueryStatement(ctx, populationSessionIDs)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if ids == nil && err == nil {
		ids = []string{}
	}
	return ids, err
}

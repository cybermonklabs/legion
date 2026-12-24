package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ResolveSessionTitlesQuery = `select session_id, title from session_titles where session_id = any($1)`

func ResolveSessionTitles(ctx context.Context, q store.Queryer, sessionIDs []string) (map[string]string, error) {
	titles := make(map[string]string, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return titles, nil
	}
	rows, err := q.Query(ctx, ResolveSessionTitlesQuery, sessionIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanSessionTitles(rows, titles)
}

func QueueSessionTitles(batch *pgx.Batch, sessionIDs []string) map[string]string {
	if len(sessionIDs) == 0 {
		return nil
	}
	titles := make(map[string]string, len(sessionIDs))
	batch.Queue(ResolveSessionTitlesQuery, sessionIDs).Query(func(rows pgx.Rows) error {
		_, err := scanSessionTitles(rows, titles)
		return err
	})
	return titles
}

func scanSessionTitles(rows pgx.Rows, titles map[string]string) (map[string]string, error) {
	for rows.Next() {
		var sessionID, title string
		if err := rows.Scan(&sessionID, &title); err != nil {
			return nil, err
		}
		titles[sessionID] = title
	}
	return titles, rows.Err()
}

func SessionTitle(titles map[string]string, session string) string {
	if title, ok := titles[session]; ok {
		return title
	}
	return session
}

func ListPopulationSessionIDs(ctx context.Context, q store.Queryer) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct unnest(sessions) from delivery_pull_requests order by 1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

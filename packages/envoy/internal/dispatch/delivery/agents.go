package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// ResolveSessionTitlesQuery answers, for each id it is given, that session's stored title: one
// read of session_titles_pkey for the whole list, and no row for a session that has none. It
// reads no events, since the trigger on events writes session_titles where a title is stamped.
const ResolveSessionTitlesQuery = `select session_id, title from session_titles where session_id = any($1)`

// ResolveSessionTitles answers the newest title each session stamped, which a reader shows the
// session by.
//
// Every write stamps a model.Actor (including its ActorOrigin.SessionTitle) as JSONB onto the row
// it wrote and onto the matching events row, and the trigger on events (migration
// 20261117100015) records the title of each such event in session_titles, in the event's own
// transaction; this reads that table by primary key. The name is the newest title the session stamped,
// not the title on its newest event: a later write carrying none -- a delivery reply stamps no
// origin at all (postDeliveryReply) -- does not take the name away (INFRA-1368). It is durable --
// it survives the session ending, unlike Envoy's live, TTL-expiring session registry -- for any
// session that ever claimed an issue, posted a message/comment/ask, or wrote a document under a
// title. A session that never stamped one is simply absent from the returned map, and nothing
// here backfills a name for it; SessionTitle falls back to its bare id.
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

// QueueSessionTitles reads the same stored titles as ResolveSessionTitles in a caller's batch.
// The returned map is populated when the batch runs and can be read after the batch closes. It
// queues the statement for an empty list too, so a page's batch holds the same statements
// whatever the number of sessions it names.
func QueueSessionTitles(batch *pgx.Batch, sessionIDs []string) map[string]string {
	if sessionIDs == nil {
		sessionIDs = []string{}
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

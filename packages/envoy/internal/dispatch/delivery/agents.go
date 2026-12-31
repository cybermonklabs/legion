package delivery

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// resolveSessionTitlesQuery answers, for each id it is given, that session's stored title: one
// read of session_titles_pkey (migration 20261117100008) for the whole list, and no row for a
// session that has none. It reads no events. Each title used to be resolved out of events on
// every page read: the read before cybermonklabs/legion#3517, a `distinct on` that sorted every
// event of the listed sessions, cost 42 to 133 ms a read of the delivery timeline over three
// projects and 812,386 events (dispatch://INFRA-2916, R13), and #3517's ordered read a session of
// events_session_actor_created_at_idx, which has no measurement at that size, still read events
// on each one. The table is written where the title is stamped instead (20261117100015's
// trigger). The plan test of this package holds the read there (session_titles_plan_test.go).
const ResolveSessionTitlesQuery = `select session_id, title from session_titles where session_id = any($1)`

// ResolveSessionTitles answers the newest title each session stamped, which the delivery
// timeline shows a session by (LEGION-567): a subagent's own commit trailer carries no parent-session
// reference, so a pull request's Parent agent is the first session its Omp-Session trailers name,
// shown by that title, unless a session group holds it (ParentAgents, parent_agent.go; LEGION-682).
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

// ResolveSessionTitlesWithProtection reads each visible title and its stored protection in the
// same statement, so a consumer can preserve that protection when it copies the title. The
// protection says whether the title's row has its keys; this read fills none.
func ResolveSessionTitlesWithProtection(ctx context.Context, q store.Queryer, sessionIDs []string) (map[string]string, map[string]displaymodel.SearchProtection, error) {
	titles := make(map[string]string, len(sessionIDs))
	protection := make(map[string]displaymodel.SearchProtection, len(sessionIDs))
	if len(sessionIDs) == 0 {
		return titles, protection, nil
	}
	rows, err := q.Query(ctx, `select session_id, title, project_key, owner, parties
		from session_titles where session_id = any($1)`, sessionIDs)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, title string
		var source displaymodel.SearchProtection
		if err := rows.Scan(&id, &title, &source.Project, &source.Owner, &source.Parties); err != nil {
			return nil, nil, err
		}
		titles[id], protection[id] = title, store.SourceOf("session_titles", id, source)
	}
	return titles, protection, rows.Err()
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

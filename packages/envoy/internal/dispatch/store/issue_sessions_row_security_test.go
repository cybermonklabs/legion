package store

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARequestWriteOfASessionEventKeepsIssueSessionsWhenItsIssueTurnsHiddenBeforeItCommits
// (20261204124955): a request's write of a session's event on an issue its viewer sees commits,
// and leaves issue_sessions equal to the owner's group by over events, whatever its viewer sees
// at the commit, since recompute_issue_session and the four functions of events' triggers that
// keep issue_sessions run as their owner. events' triggers on insert, update and delete are
// constraint triggers deferred to the commit (20261204124951), so their statements on
// issue_sessions run at the commit, not at the write, and meet issue_sessions' policy (class I,
// the issue the row names) as the issue stands then.
//
// PRIV is private, so dave, an open viewer whose list names no project, reads by the rules and
// not by the fast path. SHUT is public, and its issue SHUT-1 holds, written on the system pool,
// two events of the session s-early (made-2h and made-1h) and one of s-other (made), which the
// triggers store as two pairs. In each row a transaction of the request role under dave's viewer
// writes one event row of SHUT-1, which SHUT's public visibility lets dave write: it inserts an
// event of s-new, moves s-early's later event to made-3h, or deletes s-early's earlier event.
// Then the system pool makes SHUT private, which hides SHUT-1 from dave, and the transaction
// commits, which runs the triggers. The commit succeeds, and issue_sessions holds the pairs of
// the owner's group by over events: s-new's added, s-early's first_at moved to made-3h or to
// made-1h.
//
// Negative control: with the five functions run as their invoker, as 20261204124951 made them,
// the triggers' statements on issue_sessions run as dave, SHUT-1 no longer passes
// dispatch_issue_visible, and each commit fails on issue_sessions' policy.
func TestARequestWriteOfASessionEventKeepsIssueSessionsWhenItsIssueTurnsHiddenBeforeItCommits(t *testing.T) {
	t.Parallel()
	made := time.Now().Add(-24 * time.Hour).UTC().Truncate(time.Microsecond)
	session := func(id string) []byte {
		t.Helper()
		encoded, err := json.Marshal(model.Actor{Kind: "session", ID: id})
		if err != nil {
			t.Fatalf("encode session %s: %v", id, err)
		}
		return encoded
	}
	dave := model.Viewer{Person: "dave@example.com", Open: true, AnyPrivate: true}
	for _, row := range []struct {
		name  string
		write string
		args  []any
	}{
		{"an insert of a new session's event", `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			values ('SHUT-1', 103, 'comment.created', $1, '{}', false, $2)`, []any{session("s-new"), made.Add(time.Hour)}},
		{"an update of the created_at of a session's event", `update events set created_at = $1 where issue_key = 'SHUT-1' and seq = 101`,
			[]any{made.Add(-3 * time.Hour)}},
		{"a delete of a session's earliest event", `delete from events where issue_key = 'SHUT-1' and seq = 100`, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			system := openMigratedTestStore(t, latestVersion)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := system.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatalf("seed (%s): %v", sql, err)
				}
			}
			exec(`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('dave@example.com', 'full')`)
			seedRequestPoolProject(t, ctx, system, "PRIV", model.ProjectPrivate, "2", made)
			seedRequestPoolProject(t, ctx, system, "SHUT", model.ProjectPublic, "3", made)
			for _, event := range []struct {
				seq     int
				session string
				at      time.Time
			}{{100, "s-early", made.Add(-2 * time.Hour)}, {101, "s-early", made.Add(-time.Hour)}, {102, "s-other", made}} {
				exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
					values ('SHUT-1', $1, 'comment.created', $2, '{}', false, $3)`, event.seq, session(event.session), event.at)
			}
			requireSameIssueSessions(t, "issue_sessions after the system pool's writes, against the owner's group by",
				readIssueSessions(t, ctx, system), readMainIssueSessions(t, ctx, system))

			request, err := OpenRequestPoolForTest(ctx, system.Pool)
			if err != nil {
				t.Fatalf("open the request pool beside the system pool: %v", err)
			}
			t.Cleanup(request.Close)
			viewed := WithViewer(ctx, dave)
			tx, err := request.Begin(viewed)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if tag, err := tx.Exec(viewed, row.write, row.args...); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("dave's write of SHUT-1's event while SHUT is public: %v, %d rows, want 1", err, tag.RowsAffected())
			}
			exec(`update projects set visibility = 'private' where key = 'SHUT'`)
			var seen int
			if err := request.QueryRow(viewed, `select count(*) from issues where key = 'SHUT-1'`).Scan(&seen); err != nil || seen != 0 {
				t.Fatalf("dave's read of SHUT-1 after SHUT turned private: %v, %d rows, want 0", err, seen)
			}
			if err := tx.Commit(viewed); err != nil {
				t.Fatalf("commit dave's write, which runs events' deferred triggers on issue_sessions after SHUT-1 turned hidden from him: %v", err)
			}
			requireSameIssueSessions(t, "issue_sessions after dave's write committed, against the owner's group by",
				readIssueSessions(t, ctx, system), readMainIssueSessions(t, ctx, system))
		})
	}
}

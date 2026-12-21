package store

import "testing"

// The hiding trigger migrations: 20261221014941 creates the functions and alters the owner repair
// queue alone, and 20261221014942 to 20261221014947 create the hiding triggers of issues,
// artifacts, comments, messages, asks and artifact_deletions, one table each.
const (
	hidingTriggersFirstVersion = 20261221014941
	hidingTriggersLastVersion  = 20261221014947
	hidingTriggersCount        = 7
)

// TestTheHidingTriggerMigrationsApplyBesideWritesInBothLockOrders proves that the hiding trigger
// migrations apply beside writes that lock an owner table and its issue in opposite orders, that
// neither write ever waits on a session that waits on it, and that no migration of the set locks
// both tables (requireMigrationsApplyBesideWritesInBothLockOrders says how), for the two pairs whose
// writes close such a cycle:
//
//   - comments and issues: a comment write, which inserts a comment on an issue and then appends the
//     issue's event (`update issues … where issues.key = $1`, events/broker.go), beside an issue
//     write, which inserts an issue and then a comment on it;
//   - asks and issues: an ask write and an issue write of the same two shapes.
//
// Each migration locks at most one existing owner table, so a write waits behind a migration for at
// most the runner's lock_timeout, the structure store/issue_resolved_test.go states for its own
// migrations.
//
// Negative control: the six triggers back in one migration (20261221014942 to 20261221014947's
// statements moved into 20261221014941 and those files removed, hidingTriggersCount 1, the last
// version 20261221014941). The two-table check fails it on every machine, naming 20261221014941,
// comments and issues (and asks and issues), since it reads the migration's statements and no
// timing.
func TestTheHidingTriggerMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	t.Parallel()
	setup := func(project string) []lockOrderStatement {
		return []lockOrderStatement{
			{"the project", `insert into projects (key, name, default_assignee) values ('` + project + `', 'Lock order', 'alice@d.example')`, nil},
			{"the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('` + project + `-1', '` + project + `', 1, 'Parent', '{"kind":"user","id":"alice"}', '00000001')`, nil},
		}
	}
	event := `update issues set last_seq = last_seq + 1 where issues.key = $1`
	newIssue := func(project string) lockOrderStatement {
		return lockOrderStatement{"issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('` + project + `-2', '` + project + `', 2, 'Another', '{"kind":"user","id":"alice"}', '00000002')`, nil}
	}
	t.Run("comments and issues", func(t *testing.T) {
		t.Parallel()
		const insertComment = `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Lock order')`
		requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
			projection: "meaning_vectors hiding triggers (comments)",
			first:      hidingTriggersFirstVersion,
			last:       hidingTriggersLastVersion,
			count:      hidingTriggersCount,
			tables:     [2]string{"issues", "comments"},
			setup:      setup("HTLC"),
			held: lockOrderWrite{name: "comment write",
				first:     lockOrderStatement{"comment", insertComment, []any{"HTLC-1"}},
				second:    lockOrderStatement{"event", event, []any{"HTLC-1"}},
				committed: `select exists (select from comments where issue_key = 'HTLC-1')`},
			other: lockOrderWrite{name: "issue write",
				first:     newIssue("HTLC"),
				second:    lockOrderStatement{"comment", insertComment, []any{"HTLC-2"}},
				committed: `select exists (select from issues where key = 'HTLC-2') and exists (select from comments where issue_key = 'HTLC-2')`},
		})
	})
	t.Run("asks and issues", func(t *testing.T) {
		t.Parallel()
		const insertAsk = `insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Lock order?')`
		requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
			projection: "meaning_vectors hiding triggers (asks)",
			first:      hidingTriggersFirstVersion,
			last:       hidingTriggersLastVersion,
			count:      hidingTriggersCount,
			tables:     [2]string{"issues", "asks"},
			setup:      setup("HTLA"),
			held: lockOrderWrite{name: "ask write",
				first:     lockOrderStatement{"ask", insertAsk, []any{"HTLA-1"}},
				second:    lockOrderStatement{"event", event, []any{"HTLA-1"}},
				committed: `select exists (select from asks where issue_key = 'HTLA-1')`},
			other: lockOrderWrite{name: "issue write",
				first:     newIssue("HTLA"),
				second:    lockOrderStatement{"ask", insertAsk, []any{"HTLA-2"}},
				committed: `select exists (select from issues where key = 'HTLA-2') and exists (select from asks where issue_key = 'HTLA-2')`},
		})
	})
}

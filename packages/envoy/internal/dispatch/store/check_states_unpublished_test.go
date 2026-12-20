package store

import "testing"

// The two migrations of the indexes of the check-state rows no check.state_changed event carried:
// check_states_unpublished, then check_state_sets_unpublished.
const (
	checkStatesUnpublishedVersion    = 20261217070053
	checkStateSetsUnpublishedVersion = 20261217070054
)

// TestTheCheckStatesUnpublishedMigrationsApplyBesideSettlesInBothLockOrders proves that the two
// migrations of the unpublished-row indexes apply beside two settles that write check_state_sets
// and check_states in opposite orders, that neither settle ever waits on a session that waits on
// it, and that neither migration locks both tables, as
// TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders proves of priority_members'
// (requireMigrationsApplyBesideWritesInBothLockOrders says how). The two settles, each as a settle
// of either build writes (api/check_states.go, publish):
//
//   - a set-first settle, which upserts a head's row of check_state_sets, as it does for a head
//     whose set of checks moved, and then writes check_states, as it does for a later head's state
//     or for the row of a check the head no longer holds;
//   - a state-first settle, which upserts a check's row of check_states and then its head's set.
//
// 20261217070053 takes SHARE on check_states and 20261217070054 SHARE on check_state_sets, each in
// a migration of its own, so neither holds one table while it waits for the other: the first waits
// only for the state-first settle's commit and the set-first settle waits only behind it, and the
// second waits only for the set-first settle's commit.
//
// Negative control: 20261217070054's create index moved into 20261217070053, 20261217070054
// removed, and count set to 1. The two-table check fails it on every machine, naming
// 20261217070053, check_states and check_state_sets, since it reads the migration's statements
// and no timing. The scenario fails it as well: once the state-first settle commits, the
// migration builds check_states_unpublished, holds that table's SHARE lock and waits for the
// set-first settle's lock on check_state_sets, while that settle waits for its SHARE lock, and
// Postgres ends the cycle with 40P01 after deadlock_timeout, 1 s, which is shorter than the
// runner's lock_timeout, so no lock timeout ends the attempt first.
func TestTheCheckStatesUnpublishedMigrationsApplyBesideSettlesInBothLockOrders(t *testing.T) {
	t.Parallel()
	const (
		head      = "1111111111111111111111111111111111111111"
		upsertSet = `
		insert into check_state_sets (issue_key, repo, head_sha, check_artifact_id, checks, pull_requests, event_seq)
		values ($1, 'acme/app', '` + head + `', null, '{k1}', '{70}', 0)
		on conflict (issue_key, repo, head_sha) do update set checks = excluded.checks, event_seq = 0`
		upsertState = `
		insert into check_states (issue_key, repo, head_sha, check_block_id, check_artifact_id, check_version, state, reason, event_seq)
		values ($1, 'acme/app', '` + head + `', 'k1', '0a3f6c1e-5b2d-4e8a-9c7f-1d2e3f4a5b6c', 1, 'no', 'fail', 0)
		on conflict (issue_key, repo, head_sha, check_block_id) do update set state = excluded.state, reason = excluded.reason, event_seq = 0`
	)
	requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
		projection: "check_states_unpublished",
		first:      checkStatesUnpublishedVersion,
		last:       checkStateSetsUnpublishedVersion,
		count:      2,
		tables:     [2]string{"check_states", "check_state_sets"},
		setup: []lockOrderStatement{
			{"the project", `insert into projects (key, name, default_assignee) values ('CSLO', 'Lock order', 'alice@d.example')`, nil},
			{"the issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('CSLO-1', 'CSLO', 1, 'Set first', '{"kind":"user","id":"alice"}', '00000001'),
		       ('CSLO-2', 'CSLO', 2, 'State first', '{"kind":"user","id":"alice"}', '00000002')`, nil},
		},
		held: lockOrderWrite{name: "set-first settle",
			first:     lockOrderStatement{"set", upsertSet, []any{"CSLO-1"}},
			second:    lockOrderStatement{"state", upsertState, []any{"CSLO-1"}},
			committed: `select exists (select from check_states where issue_key = 'CSLO-1') and exists (select from check_state_sets where issue_key = 'CSLO-1')`},
		other: lockOrderWrite{name: "state-first settle",
			first:     lockOrderStatement{"state", upsertState, []any{"CSLO-2"}},
			second:    lockOrderStatement{"set", upsertSet, []any{"CSLO-2"}},
			committed: `select exists (select from check_states where issue_key = 'CSLO-2') and exists (select from check_state_sets where issue_key = 'CSLO-2')`},
	})
}

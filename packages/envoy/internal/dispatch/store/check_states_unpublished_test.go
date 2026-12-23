package store

import "testing"

const (
	checkStatesUnpublishedVersion    = 20261217070053
	checkStateSetsUnpublishedVersion = 20261217070054
)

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

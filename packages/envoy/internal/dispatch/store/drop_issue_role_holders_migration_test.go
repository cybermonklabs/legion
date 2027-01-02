//go:build testhooks

package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const issueRoleHoldersDropVersion = 20270102050001

// TestTheDropOfIssueRoleHoldersEndsItsKeyFillAndMovesNoHolder drops the table where its step of the key fill has no row,
// waits, and has ended. A row that waits would keep the whole fill from counting as done, and no step is left that could end
// it. Where the migration ends the step, the row has one time as its start and its end, which says that the fill never ran it.
// A holder that stands in the dropped table alone holds the role no more, so none appears in issue_role_session_holders.
func TestTheDropOfIssueRoleHoldersEndsItsKeyFillAndMovesNoHolder(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		name, row string
		hadEnded  bool
	}{
		{"no row", ``, false},
		{"a row that waits", `insert into key_fills (table_name) values ('issue_role_holders')`, false},
		{"a row that has ended", `insert into key_fills (table_name, started_at, done_at) values ('issue_role_holders', '2027-01-01T00:00:00Z', '2027-01-01T01:00:00Z')`, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			database := openMigratedTestStore(t, issueRoleHoldersDropVersion-2)
			seedContentProjects(t, database)
			changeRow(t, database, `insert into issue_role_session_holders (issue_key, role, session) values ('KEYCASE-1', 'tester', 'ses-new')`)
			if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				return inReplicaRole(ctx, tx, `insert into issue_role_holders (issue_key, role, session) values ('KEYCASE-1', 'tester', 'ses-old'), ('KEYCASE-1', 'reviewer', 'ses-gone')`)
			}); err != nil {
				t.Fatal(err)
			}
			changeRow(t, database, `delete from key_fills where table_name = 'issue_role_holders'`)
			if step.row != "" {
				changeRow(t, database, step.row)
			}
			state := func() []string {
				return readNames(t, database.Pool, `
					select 'holder ' || role || ' ' || session from issue_role_session_holders
					union all select 'revision ' || revision from issue_role_holder_revisions order by 1`)
			}
			before := state()
			if !slices.Contains(before, "holder tester ses-new") {
				t.Fatalf("the fixture holds %v", before)
			}

			if err := database.MigrateThrough(ctx, issueRoleHoldersDropVersion); err != nil {
				t.Fatal(err)
			}

			if after := state(); !slices.Equal(after, before) {
				t.Errorf("the migration changed the role holders from %v to %v", before, after)
			}
			var gone, atOnce, kept bool
			if err := database.Pool.QueryRow(ctx, `select to_regclass('public.issue_role_holders') is null,
				exists (select from key_fills where table_name = 'issue_role_holders' and started_at = done_at),
				exists (select from key_fills where table_name = 'issue_role_holders' and started_at = '2027-01-01T00:00:00Z' and done_at = '2027-01-01T01:00:00Z')`).Scan(&gone, &atOnce, &kept); err != nil {
				t.Fatal(err)
			}
			if !gone || kept != step.hadEnded || atOnce == step.hadEnded {
				t.Errorf("the table is gone: %t, its key fill ended at once: %t, at the times it had: %t", gone, atOnce, kept)
			}
		})
	}
}

package store

import "strings"

const roleHolderRevisions = "issue_role_holder_revisions"

const roleHolderRevisionsHeader = `-- A row of issue_role_holder_revisions stores its issue's project, as the role holders that it counts do.
--
-- The column has no default: an earlier build writes without it. A row from before gets its key from its next write or
-- from the key fill.
--
-- The function comes first, because it locks no table. The rest locks issue_role_holder_revisions alone, which each change
-- of an issue's role holders writes, so such a change waits no longer than the lock_timeout.
set local lock_timeout = '500ms';
`

const roleHolderRevisionsColumn = `alter table public.issue_role_holder_revisions add column project_key text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (project_key) on public.issue_role_holder_revisions to dispatch_reader;
  end if;
end
$$;
`

// RowSecurityRoleHolderRevisionsSQL renders the key of issue_role_holder_revisions.
func RowSecurityRoleHolderRevisionsSQL() (string, error) {
	stamp, err := contentFinalRegistry().stampSQL(roleHolderRevisions)
	if err != nil {
		return "", err
	}
	const trigger = "create or replace trigger "
	function, triggers, _ := strings.Cut(stamp, trigger)
	return roleHolderRevisionsHeader + function + roleHolderRevisionsColumn + trigger + triggers, nil
}

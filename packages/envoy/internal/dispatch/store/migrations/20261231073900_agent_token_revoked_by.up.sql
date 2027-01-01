-- Who revoked each personal agent token: the person whose revoke set revoked_at, on both tables.
-- An administrator revokes any person's token (DELETE /api/v2/agent-tokens/{id}), so the owner's
-- list says who did.
--
-- Null on a token that is not revoked, on one revoked before this migration, and on one that the
-- release before this one revokes while it serves beside this one, since that release sets
-- revoked_at alone. Nothing fills those rows: whoever revoked them was their owner, or an operator's
-- own statement.
--
-- Nullable columns with no default and no constraint are a catalog change that rewrites no row,
-- under each table's ACCESS EXCLUSIVE lock for milliseconds. Every lookup of a personal token reads
-- both tables, and would queue behind this migration while it waited for either lock. So it never
-- waits: it takes both at once or neither, and after a refusal the runner tries it again, for up to
-- three minutes (pgmigrate.LockTimeoutRetryBudget).
--
-- An image rollback leaves the columns in place. dispatch_reader reads them, as it reads
-- revoked_at: neither holds a credential.
set local lock_timeout = '500ms';
lock table agent_tokens, agent_read_tokens in access exclusive mode nowait;
alter table agent_tokens
  add column revoked_by text;
alter table agent_read_tokens
  add column revoked_by text;
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (revoked_by) on public.agent_tokens to dispatch_reader;
  grant select (revoked_by) on public.agent_read_tokens to dispatch_reader;
end
$$;

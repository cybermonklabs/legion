-- 20270102080500_envoy_token_notes.up.sql: the revoke of an agent token reaches the secrets broker.
--
-- agent_tokens.envoy_token_asked_at is when Dispatch last asked the broker for an Envoy token for a session that had shown this
-- agent token, and null where it never did. access_losses.agent_token is the id of an agent token that was revoked after that:
-- a row with one names no person and no project, so the check that a row names a loss takes it as a third form.
--
-- A release before this one writes neither column. A token that it revokes while it serves beside this one leaves no note, and
-- the Envoy tokens that were given for it then last until they expire, an hour at most. An image rollback leaves both columns.
--
-- Locks: ACCESS EXCLUSIVE on both tables until commit, taken at once or not at all. Neither change rewrites a row, and the check
-- is NOT VALID, since each stored row met it in its narrower form.
set local lock_timeout = '500ms';
lock table public.agent_tokens, public.access_losses in access exclusive mode nowait;

alter table public.agent_tokens
    add column envoy_token_asked_at timestamptz;

alter table public.access_losses
    add column agent_token text not null default '',
    -- squawk-ignore ban-drop-constraint
    drop constraint access_losses_check,
    add constraint access_losses_check
        check (person <> '' or project <> '' or agent_token <> '') not valid,
    add constraint access_losses_agent_token_alone
        check (agent_token = '' or (person = '' and project = '')) not valid;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (envoy_token_asked_at) on public.agent_tokens to dispatch_reader;
  grant select (agent_token) on public.access_losses to dispatch_reader;
end
$$;

-- agent_tokens holds every personal token, the read-only ones of agent_read_tokens too.
--
-- The release before this one reads the scopes of a token and not its table, so a row of
-- agent_tokens whose scopes hold read is read only there too. A build older than that takes each row
-- of agent_tokens for a token that writes. So this release goes out only once the rollback floor
-- names one that reads the scopes.
--
-- The check takes read alone or beside person, as agent_read_tokens does, for a token that lists no
-- projects. It is wider than the one it replaces, so each stored row passes it and no row is read.
--
-- The release before this one still makes its read-only tokens in agent_read_tokens.
-- agent_read_tokens_move moves each one in the transaction that makes it, so a token stands in one
-- table at any time: a list shows it once, and a second revoke keeps the time and the person of the
-- first. The release before answers a mint from its own insert, which the move leaves as it is. Once
-- the rollback floor is this release, a migration drops the table with its trigger and function.
--
-- Each request with a personal token reads both tables in the release before. Under both locks no
-- statement sees a token twice or not at all. The migration takes both locks at once or none, so no
-- request queues behind it while it waits, and the runner tries it again after a refusal
-- (pgmigrate.LockTimeoutRetryBudget). A person has a few tokens, so the move takes milliseconds.
set local lock_timeout = '500ms';
lock table agent_tokens, agent_read_tokens in access exclusive mode nowait;
alter table agent_tokens
    -- squawk-ignore ban-drop-constraint
    drop constraint agent_tokens_scopes_check,
    add constraint agent_tokens_scopes_check check (case
        when 'read' = any(scopes) then scopes <@ array['read','person'] and projects = '{}'
        else scopes <@ array['person','approve','p0','settings','issue-create'] and ('approve' <> all(scopes) or 'person' = any(scopes))
    end) not valid;

insert into agent_tokens (id, owner, name, token_hash, prefix, scopes, created_at, last_used_at, revoked_at, revoked_by, expires_at)
select id, owner, name, token_hash, prefix, scopes, created_at, last_used_at, revoked_at, revoked_by, expires_at
from agent_read_tokens;
delete from agent_read_tokens;

create function public.agent_read_tokens_move() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.agent_tokens (id, owner, name, token_hash, prefix, scopes, created_at, last_used_at, revoked_at, revoked_by, expires_at)
    values (new.id, new.owner, new.name, new.token_hash, new.prefix, new.scopes, new.created_at, new.last_used_at, new.revoked_at, new.revoked_by, new.expires_at);
  delete from public.agent_read_tokens where id = new.id;
  return null;
end $$;
revoke execute on function public.agent_read_tokens_move() from public;
create trigger agent_read_tokens_move after insert
  on public.agent_read_tokens for each row execute function public.agent_read_tokens_move();

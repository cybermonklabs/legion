-- Run it before the down file of 20261229060000, which grants EXECUTE on issues_open_notify() and
-- fails while that function is gone.
--
-- A build older than the bridge closes its rooms of an issue only when this trigger notifies it, so
-- run this file before such a build serves again. The bridge and later builds do without it.
--
-- PUBLIC gets no EXECUTE on the function, as 20261229060000 leaves it.
--
-- Writes to issues queue behind the lock that create trigger waits for, so the wait ends after 3
-- seconds. Run the file again when it does.
set local lock_timeout = '3s';

create function public.issues_open_notify() returns trigger language plpgsql as $$
begin
  perform pg_notify('dispatch_issue_open_changed', new.key);
  return null;
end $$;
revoke execute on function public.issues_open_notify() from public;

create trigger issues_open_notify after update of closed_at on public.issues
  for each row when (old.closed_at is distinct from new.closed_at)
  execute function public.issues_open_notify();

delete from public.schema_migrations where version = 20261229101900;

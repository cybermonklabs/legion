-- c-page's eighth control, a scratch worktree of the head that never merges: a trigger outside
-- the issue backlink count's list, on issues, which the status move writes, whose function waits
-- 20 ms on each call.
create function public.zz_issue_audit() returns trigger
language plpgsql as $$
begin
  perform pg_catalog.pg_sleep(0.02);
  return null;
end $$;

create trigger zz_issue_audit after update on public.issues
  for each statement execute function public.zz_issue_audit();

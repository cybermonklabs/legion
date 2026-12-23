-- c-write's fourth control, a scratch worktree of the head that never merges.
create function public.zz_c_write_wait() returns trigger
language plpgsql as $$
begin
  perform pg_catalog.pg_sleep(0.02);
  return null;
end $$;

create trigger zz_c_write_wait_refs after insert or update or delete on public.refs
  for each statement execute function public.zz_c_write_wait();

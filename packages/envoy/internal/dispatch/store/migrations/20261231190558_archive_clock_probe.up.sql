create table public.archive_clock_migration_probe (recorded_at timestamptz not null);
insert into public.archive_clock_migration_probe values (timestamptz '2026-12-31 19:05:58+00');
do $$
begin
  if clock_timestamp() - timestamptz '2026-12-31 19:05:58+00' not between interval '0' and interval '1 day' then
    raise exception 'archive clock probe requires a self-dated migration within its stale check window';
  end if;
end
$$;

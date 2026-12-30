-- Keep the merge controller's unresolved weekly failures and pending submission across restarts.
create table merge_bot_weekly_reds (
    repo text primary key,
    version bigint not null,
    state jsonb not null
);

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (repo, version, state) on public.merge_bot_weekly_reds to dispatch_reader;
    end if;
end
$$;

-- A person's approval mode for new command-bar conversations: ask waits for the person on every
-- plan, auto_review lets a typed judgment pass the rows the person's words ask for. Null is ask.
alter table people
  add column going_mode text check (going_mode in ('ask', 'auto_review'));

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (going_mode) on public.people to dispatch_reader;
    end if;
end
$$;

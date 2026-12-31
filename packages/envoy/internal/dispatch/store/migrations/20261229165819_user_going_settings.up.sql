-- A person's approval mode for new command-bar conversations: ask waits for the person on every
-- plan, auto_review lets a typed judgment pass the rows the person's words ask for.
create table user_going_settings (
  login text primary key,
  mode text not null check (mode in ('ask', 'auto_review')),
  updated_at timestamptz not null default now()
);

do $$
begin
    if exists (select 1 from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (login, mode, updated_at) on public.user_going_settings to dispatch_reader;
    end if;
end
$$;

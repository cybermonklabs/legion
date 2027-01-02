-- 20270102043727_user_agents.up.sql: what a person marked on an agent.
--
-- A row holds the time up to which a person read the agent's conversation, the time up to which they cleared it, and the time
-- of their pin. login is the one spelling that user_threads_login gives, so a person has one row for an agent. A row with no
-- mark does not stand.
--
-- This release reads and writes user_agents alone. The release before it reads and writes user_agent_read, user_agent_state
-- and user_agent_pin, and can run beside this one. So a trigger of each side writes each mark to the other side. A trigger
-- writes only a row that differs, which ends the turn from one side to the other.
--
-- Locks: SHARE ROW EXCLUSIVE on the three older tables, so that no mark comes between the copy and the triggers. The file
-- takes all three at once or none, and the runner tries it again. The new table takes ACCESS EXCLUSIVE, and the row of its
-- fill takes ROW EXCLUSIVE on key_fills.
set local lock_timeout = '500ms';
lock table public.user_agent_read, public.user_agent_state, public.user_agent_pin in share row exclusive mode nowait;

create table public.user_agents (
  login text not null,
  session_id text not null,
  read_through timestamptz,
  cleared_before timestamptz,
  pinned_at timestamptz,
  primary key (login, session_id),
  constraint user_agents_marked check (num_nonnulls(read_through, cleared_before, pinned_at) > 0),
  constraint user_agents_login check (login = public.user_threads_login(login))
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (login, session_id, read_through, cleared_before, pinned_at) on public.user_agents to dispatch_reader;
  end if;
end $$;

-- Each row belongs to the person who made the marks.
alter table "public"."user_agents" add column if not exists "project_key" text, add column if not exists "owner" text, add column if not exists "parties" text[];
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("project_key", "owner", "parties") on "public"."user_agents" to dispatch_reader;
  end if;
end
$$;
create or replace function public.user_agents_row_security_stamp() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  t public.user_agents%rowtype;
  k record;
  recorded_writer record;
  replacing boolean := false; copy_replacing boolean := false; was_unfilled boolean := true; copy_pending boolean := false;
source_scan boolean;

begin
if tg_op = 'UPDATE' then replacing := false; copy_replacing := false; was_unfilled := old.project_key is null and old.owner is null; end if;
t := new;
t := new;
select * into k from (select home.project as key_project_key, case when home.project is null then home.owner end as key_owner, case when home.project is null then home.parties end as key_parties from (values (0)) one left join lateral (
		select * from (select 0 as place, (null::text)::text as project, ('person:' || t.login)::text as owner, (array(select distinct person from unnest(array[('person:' || t.login)::text]) person where person like 'person:%'))::text[] as parties ) homes
		order by homes.place, homes.project limit 1) home on true) expected;
new.project_key := k.key_project_key;
new.owner := k.key_owner;
new.parties := k.key_parties;
return new;
end
$$;
revoke all on function public.user_agents_row_security_stamp() from public;
create or replace trigger zz_row_security_stamp before insert or update of "login", "owner", "parties", "project_key" on public.user_agents for each row execute function public.user_agents_row_security_stamp();
create or replace trigger zz_row_security_stamp_unfilled before update on public.user_agents for each row when ((old.project_key is null and old.owner is null) and (new.project_key is null and new.owner is null)) execute function public.user_agents_row_security_stamp();
alter table only "public"."user_agents" enable row level security;
create policy dispatch_row_security on "public"."user_agents" to dispatch_app using ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[]))))) with check ((("project_key" is not null and (select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))) or "project_key" in (select unnest(((select public.dispatch_viewer_projects()))::text[])) or ("project_key" is null and (((select public.dispatch_viewer_open())) or ("owner" is not null and "parties" && ((select public.dispatch_viewer_parties()))::text[])))));
create policy dispatch_other_roles on "public"."user_agents" using (not (select public.dispatch_request_role()));
create policy dispatch_open_role on "public"."user_agents" to dispatch_open using (true) with check (true);

-- A person has two rows where an older build wrote their login in two spellings. The later time wins.
insert into public.user_agents (login, session_id, read_through, cleared_before, pinned_at)
select login, session_id, max(read_through), max(cleared_before), max(pinned_at)
from (
  select public.user_threads_login(login) as login, session_id, read_through,
    null::timestamptz as cleared_before, null::timestamptz as pinned_at from public.user_agent_read
  union all
  select public.user_threads_login(login), session_id, null, cleared_before, null from public.user_agent_state
  union all
  select public.user_threads_login(login), session_id, null, null, pinned_at from public.user_agent_pin
) marks
group by login, session_id;

-- The migration stops unless user_agents holds each mark of the older tables and no other. No trigger stands yet, so the older
-- tables still hold what they held before the copy.
do $$
begin
  if exists (
    select from (
      select public.user_threads_login(login) as login, session_id, 'read' as mark, max(read_through) as marked_at
      from public.user_agent_read group by 1, 2
      union all
      select public.user_threads_login(login), session_id, 'cleared', max(cleared_before)
      from public.user_agent_state group by 1, 2
      union all
      select public.user_threads_login(login), session_id, 'pinned', max(pinned_at)
      from public.user_agent_pin group by 1, 2
    ) older
    full join (
      select kept.login, kept.session_id, marks.mark, marks.marked_at
      from public.user_agents kept
      cross join lateral (values ('read', kept.read_through), ('cleared', kept.cleared_before), ('pinned', kept.pinned_at)) marks (mark, marked_at)
      where marks.marked_at is not null
    ) held using (login, session_id, mark)
    where held.marked_at is distinct from older.marked_at
  ) then
    raise exception 'user_agents does not hold the marks of user_agent_read, user_agent_state and user_agent_pin';
  end if;
end $$;

-- The triggers that carry each mark to the older tables and back.
create function public.user_agents_to_old_tables() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    delete from user_agent_read where login = old.login and session_id = old.session_id;
    delete from user_agent_state where login = old.login and session_id = old.session_id;
    delete from user_agent_pin where login = old.login and session_id = old.session_id;
    return null;
  end if;
  insert into user_agent_read as o (login, session_id, read_through)
  select new.login, new.session_id, new.read_through where new.read_through is not null
  on conflict (login, session_id) do update set read_through = excluded.read_through
    where o.read_through is distinct from excluded.read_through;
  insert into user_agent_state as o (login, session_id, cleared_before)
  select new.login, new.session_id, new.cleared_before where new.cleared_before is not null
  on conflict (login, session_id) do update set cleared_before = excluded.cleared_before
    where o.cleared_before is distinct from excluded.cleared_before;
  if new.pinned_at is null then
    delete from user_agent_pin where login = new.login and session_id = new.session_id;
  else
    insert into user_agent_pin as o (login, session_id, pinned_at) values (new.login, new.session_id, new.pinned_at)
    on conflict (login, session_id) do update set pinned_at = excluded.pinned_at
      where o.pinned_at is distinct from excluded.pinned_at;
  end if;
  return null;
end $$;
revoke all on function public.user_agents_to_old_tables() from public;
create trigger user_agents_to_old_tables after insert or delete or update of read_through, cleared_before, pinned_at
  on public.user_agents for each row execute function public.user_agents_to_old_tables();

-- Where an older table holds a login in another spelling, the trigger above writes the later time to the row in the one
-- spelling. Then the other spellings go.
update public.user_agents held
set read_through = held.read_through, cleared_before = held.cleared_before, pinned_at = held.pinned_at
where exists (
  select from (
    select login, session_id from public.user_agent_read
    union all
    select login, session_id from public.user_agent_state
    union all
    select login, session_id from public.user_agent_pin
  ) older
  where older.login <> held.login and public.user_threads_login(older.login) = held.login and older.session_id = held.session_id
);
delete from public.user_agent_read where login <> public.user_threads_login(login);
delete from public.user_agent_state where login <> public.user_threads_login(login);
delete from public.user_agent_pin where login <> public.user_threads_login(login);

create function public.user_agents_from_old_table() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    delete from user_agents where login = user_threads_login(old.login) and session_id = old.session_id
      and num_nonnulls(read_through, cleared_before) = 0;
    update user_agents set pinned_at = null
    where login = user_threads_login(old.login) and session_id = old.session_id and pinned_at is not null;
  elsif tg_table_name = 'user_agent_read' then
    insert into user_agents as n (login, session_id, read_through)
    values (user_threads_login(new.login), new.session_id, new.read_through)
    on conflict (login, session_id) do update set read_through = excluded.read_through
      where n.read_through is null or n.read_through < excluded.read_through;
  elsif tg_table_name = 'user_agent_state' then
    insert into user_agents as n (login, session_id, cleared_before)
    values (user_threads_login(new.login), new.session_id, new.cleared_before)
    on conflict (login, session_id) do update set cleared_before = excluded.cleared_before
      where n.cleared_before is distinct from excluded.cleared_before;
  else
    insert into user_agents as n (login, session_id, pinned_at)
    values (user_threads_login(new.login), new.session_id, new.pinned_at)
    on conflict (login, session_id) do update set pinned_at = excluded.pinned_at
      where n.pinned_at is distinct from excluded.pinned_at;
  end if;
  return null;
end $$;
revoke all on function public.user_agents_from_old_table() from public;
create trigger user_agents_from_old_table after insert or update of read_through
  on public.user_agent_read for each row execute function public.user_agents_from_old_table();
create trigger user_agents_from_old_table after insert or update of cleared_before
  on public.user_agent_state for each row execute function public.user_agents_from_old_table();
create trigger user_agents_from_old_table after insert or delete or update of pinned_at
  on public.user_agent_pin for each row execute function public.user_agents_from_old_table();

-- Every row gets its keys with its first write, so there is no earlier row for the key fill.
insert into public.key_fills as fill (table_name, started_at, done_at, unsourced) values ('user_agents', now(), now(), 0)
		on conflict (table_name) do update set started_at = coalesce(fill.started_at, now()), done_at = coalesce(fill.done_at, now()),
			next_block = 0, stale = 0, unsourced = 0;

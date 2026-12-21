-- The native removal step's turn-on record: one row at most, written once the step turns on, after
-- which every follow removal of the stack takes the native path, whatever DISPATCH_NATIVE_REMOVAL_STEP
-- says. It holds when the step turned on, the commit of the release that wrote it and the value of
-- the setting that release saw, which can only be on.
--
-- No write of Dispatch changes or removes the row but the turn-off command's delete
-- (api.TurnOffNativeRemoval): native_removal_latch_kept refuses an update and every other delete of
-- it, and native_removal_latch_not_truncated a truncate of the table, which no row trigger sees.
-- The trigger admits a delete only where its transaction holds the command's mark, the
-- transaction-local setting dispatch.native_removal_turn_off at on, and only while two facts hold,
-- each read again in a statement of its own: the turn-off record exists, and no live row of
-- server_processes reports a native_removal_setting other than off. A null there is a build from
-- before that report, so it counts as not off. A row is live as processes.Live counts it, its
-- heartbeat within 15 seconds of the transaction's now(): the window is written here, so no
-- transaction can narrow it, and it is processes.LiveWindow wherever the command runs, since a
-- subcommand runs and exits before the one write of that variable, a test boot's shorter heartbeat
-- (cmd/dispatch's prepareStartup). The command reads the same facts under the registry's lock and
-- the step's gate first, so no process registers or returns a lapsed row between its read and its
-- delete. The trigger reads server_processes.native_removal_setting, which
-- 20261221105739_native_removal_protocol adds; PL/pgSQL resolves it only when the function runs,
-- after every migration of the start.
--
-- native_removal_turn_off is the turn-off record: one row at most, the time of its first write and
-- the commit of the release that wrote it. A process whose setting is off writes it, where it is
-- absent, at its start and on each latch tick, only in a statement that finds the turn-on record;
-- the transaction that writes a turn-on record deletes it.
--
-- native_removal_turn_offs is append-only: one row for each run of the turn-off command that
-- deleted a record, with who approved it, the link to that approval, the time, and the deleted
-- record's time and commit, so a later turn-on, which deletes the turn-off record, keeps the
-- approval. native_removal_turn_offs_kept refuses each update and delete of a row, and
-- native_removal_turn_offs_not_truncated a truncate.
--
-- Every name is written with its schema, and every function it calls with pg_catalog: a trigger's
-- function runs under the caller's search_path, and a login that can create objects in schema
-- public must not be able to put a name of its own ahead of these.
--
-- The release before this one reads and writes nothing of these tables, so it rolls beside this
-- one, and a rollback of the image needs no down migration. None ships: a down migration would drop
-- the table and the record with it, which only the turn-off command may remove, and that deletes
-- the row, not the table.
--
-- Locks: it creates three tables and their triggers, and every lock it takes is on those tables,
-- which no transaction of the release before reads or writes, so it waits for no other session.
create table public.native_removal_latch (
    id boolean primary key default true check (id),
    turned_on_at timestamptz not null default now(),
    build_commit text not null,
    setting_seen text not null check (setting_seen = 'on')
);

create table public.native_removal_turn_off (
    id boolean primary key default true check (id),
    written_at timestamptz not null default now(),
    build_commit text not null
);

create table public.native_removal_turn_offs (
    id bigint generated always as identity primary key,
    approved_by text not null check (pg_catalog.btrim(approved_by) <> ''),
    approval text not null check (pg_catalog.btrim(approval) <> ''),
    turned_off_at timestamptz not null default now(),
    record_turned_on_at timestamptz not null,
    record_commit text not null
);

create function public.native_removal_latch_kept() returns trigger
language plpgsql as $$
begin
  if tg_op = 'DELETE' and pg_catalog.current_setting('dispatch.native_removal_turn_off', true) = 'on' then
    if exists (select from public.native_removal_turn_off) then
      if not exists (
        select from public.server_processes
        where heartbeat_at > pg_catalog.now() - interval '15 seconds'
          and native_removal_setting is distinct from 'off'
      ) then
        return old;
      end if;
    end if;
  end if;
  raise exception using
    errcode = 'check_violation',
    message = pg_catalog.format('%s refuses this %s: the native removal step''s turn-on record keeps the step on, and only the turn-off command removes it, while every live server process reports the value off and the turn-off record exists', tg_table_name, tg_op);
end $$;

create trigger native_removal_latch_kept
  before update or delete on public.native_removal_latch
  for each row execute function public.native_removal_latch_kept();

create trigger native_removal_latch_not_truncated
  before truncate on public.native_removal_latch
  for each statement execute function public.native_removal_latch_kept();

create function public.native_removal_turn_offs_kept() returns trigger
language plpgsql as $$
begin
  raise exception using
    errcode = 'check_violation',
    message = pg_catalog.format('%s refuses this %s: each row records a turn-off of the native removal step and the approval it acted on, and is kept', tg_table_name, tg_op);
end $$;

create trigger native_removal_turn_offs_kept
  before update or delete on public.native_removal_turn_offs
  for each row execute function public.native_removal_turn_offs_kept();

create trigger native_removal_turn_offs_not_truncated
  before truncate on public.native_removal_turn_offs
  for each statement execute function public.native_removal_turn_offs_kept();

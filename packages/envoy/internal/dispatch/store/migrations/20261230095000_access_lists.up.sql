-- 20261230095000_access_lists.up.sql: the numbered lists of who may see which project (accesslist), and the note
-- of each change that no list holds yet.
--
-- access_lists has one short row for each number that was given out, and keeps it: only so can Dispatch say later
-- whether its database knows a list that stands outside it. The list itself is not here, only its hash. holds_change
-- marks the first list that holds a change of an owner, an access list or a group. confirmed marks a list that an
-- administrator has confirmed. stored_at is when the list was first seen to stand outside.
--
-- access_list_changes has one row for each note, so that two writes that note a change never wait for each other. The
-- pass that gives the change a number takes the rows away.
--
-- access_list_note_change takes the lock of the lists beside other such writes, and notes one change. The pass takes
-- the same lock alone, so it reads no change that is half written. access calls the function in each write of an owner,
-- an access list or a group, before the first row and after every other lock the write waits for. The triggers of the
-- migrations after this one call it for every other statement that writes one of the four, whoever makes it: a person
-- with psql, a command, or a server of the release before.
--
-- access_list_bound_idle keeps a transaction that was left open from holding up the services that follow the list: the
-- database ends it once it has been idle for a minute. A shorter bound that the session has stays.
--
-- The functions run as their owner with a fixed search_path, so the note does not depend on the rights of whoever
-- writes, and PUBLIC cannot call them. The tables are new, so no lock is held on any other, and a release before this
-- one neither reads nor names them.
create table public.access_lists (
  number bigint primary key check (number between 1 and 9007199254740991),
  hash text not null,
  made_at timestamptz not null,
  holds_change boolean not null,
  confirmed boolean not null default false,
  stored_at timestamptz
);

create table public.access_list_changes (
  id bigint generated always as identity primary key
);

create function public.access_list_bound_idle() returns void
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  longest constant interval := '60 seconds';
  standing constant interval := current_setting('idle_in_transaction_session_timeout');
begin
  if standing = '0' or standing > longest then
    perform set_config('idle_in_transaction_session_timeout', (extract(epoch from longest) * 1000)::bigint::text, true);
  end if;
end;
$$;

create function public.access_list_note_change() returns void
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.access_list_bound_idle();
  perform pg_advisory_xact_lock_shared(hashtext('dispatch-access-lists'), 0);
  insert into public.access_list_changes default values;
end;
$$;

create function public.access_list_note_statement() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.access_list_note_change();
  return null;
end;
$$;

revoke execute on function public.access_list_bound_idle() from public;
revoke execute on function public.access_list_note_change() from public;
revoke execute on function public.access_list_note_statement() from public;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (number, hash, made_at, holds_change, confirmed, stored_at) on public.access_lists to dispatch_reader;
    grant select (id) on public.access_list_changes to dispatch_reader;
  end if;
end
$$;

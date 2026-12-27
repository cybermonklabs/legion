-- 20261227153205_event_history_removals.up.sql
--
-- Keeps each of the twelve typed histories (20261214100001 to 20261214100012) to the events that
-- the log holds, when events leave it. Each history has one row for an event's id, and a reset of
-- the log (`truncate events restart identity`, or a delete of every event and a restart of
-- events_id_seq) gives the ids out again from 1. A history row that outlived its event would refuse
-- the new event of its id, and a read at a past time would answer from an event that is gone.
--
-- One function for each history, which writes that table alone, and two statement triggers on
-- events that call it: after a truncate it deletes every row, and after a delete the rows of the
-- deleted events, which that trigger's transition table, removed, holds. An insert of an event
-- fires neither.
--
-- The functions leave the fills' progress rows as they are. A fill under way at a reset goes on to
-- its end_id over events of the new log, whose rows their capture triggers wrote, and it keeps each
-- row it finds (`on conflict (event_id) do nothing`). A truncate waits for the range that a fill is
-- writing, since it takes ACCESS EXCLUSIVE on events. A delete does not: a fill that read an event
-- before the delete committed can write its row afterwards. No Dispatch code deletes an event.
--
-- Only functions and triggers, so the migration holds the lock of events alone: create trigger
-- takes SHARE ROW EXCLUSIVE on events, which waits for the transactions that have inserted an event
-- and holds back new inserts for as long as it waits. The migration gives up that wait after 500 ms,
-- and the runner then tries the whole migration again. A statement that runs past 1 s ends the
-- try as well, and the runner makes three tries of that kind in all, since the file asks for them.
--
-- A rollback to the release before leaves the functions and the triggers in place: that release
-- reads no history, and the capture triggers, which a rollback leaves too, go on writing them.

-- pgmigrate:repeat-after-statement-timeout
set local lock_timeout = '500ms';
set local statement_timeout = '1s';

create or replace function public.issues_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.issues_history;
  else
    delete from public.issues_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.issue_links_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.issue_links_history;
  else
    delete from public.issue_links_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.issue_external_links_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.issue_external_links_history;
  else
    delete from public.issue_external_links_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.issue_components_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.issue_components_history;
  else
    delete from public.issue_components_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.projects_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.projects_history;
  else
    delete from public.projects_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.asks_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.asks_history;
  else
    delete from public.asks_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.ask_followers_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.ask_followers_history;
  else
    delete from public.ask_followers_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.comments_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.comments_history;
  else
    delete from public.comments_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.messages_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.messages_history;
  else
    delete from public.messages_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.comment_deliveries_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.comment_deliveries_history;
  else
    delete from public.comment_deliveries_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.message_deliveries_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.message_deliveries_history;
  else
    delete from public.message_deliveries_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create or replace function public.artifacts_history_remove() returns trigger language plpgsql as $$
begin
  if tg_op = 'TRUNCATE' then
    delete from public.artifacts_history;
  else
    delete from public.artifacts_history h using removed where h.event_id = removed.id;
  end if;
  return null;
end;
$$;

create trigger issues_history_remove_truncated after truncate on public.events
  for each statement execute function public.issues_history_remove();
create trigger issues_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.issues_history_remove();

create trigger issue_links_history_remove_truncated after truncate on public.events
  for each statement execute function public.issue_links_history_remove();
create trigger issue_links_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.issue_links_history_remove();

create trigger issue_external_links_history_remove_truncated after truncate on public.events
  for each statement execute function public.issue_external_links_history_remove();
create trigger issue_external_links_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.issue_external_links_history_remove();

create trigger issue_components_history_remove_truncated after truncate on public.events
  for each statement execute function public.issue_components_history_remove();
create trigger issue_components_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.issue_components_history_remove();

create trigger projects_history_remove_truncated after truncate on public.events
  for each statement execute function public.projects_history_remove();
create trigger projects_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.projects_history_remove();

create trigger asks_history_remove_truncated after truncate on public.events
  for each statement execute function public.asks_history_remove();
create trigger asks_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.asks_history_remove();

create trigger ask_followers_history_remove_truncated after truncate on public.events
  for each statement execute function public.ask_followers_history_remove();
create trigger ask_followers_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.ask_followers_history_remove();

create trigger comments_history_remove_truncated after truncate on public.events
  for each statement execute function public.comments_history_remove();
create trigger comments_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.comments_history_remove();

create trigger messages_history_remove_truncated after truncate on public.events
  for each statement execute function public.messages_history_remove();
create trigger messages_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.messages_history_remove();

create trigger comment_deliveries_history_remove_truncated after truncate on public.events
  for each statement execute function public.comment_deliveries_history_remove();
create trigger comment_deliveries_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.comment_deliveries_history_remove();

create trigger message_deliveries_history_remove_truncated after truncate on public.events
  for each statement execute function public.message_deliveries_history_remove();
create trigger message_deliveries_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.message_deliveries_history_remove();

create trigger artifacts_history_remove_truncated after truncate on public.events
  for each statement execute function public.artifacts_history_remove();
create trigger artifacts_history_remove_deleted after delete on public.events
  referencing old table as removed
  for each statement execute function public.artifacts_history_remove();

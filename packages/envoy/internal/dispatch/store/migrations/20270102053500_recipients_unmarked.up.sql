-- 20270102053500_recipients_unmarked.up.sql
-- A write no longer records in event_recipients_written that it stored its event's recipients: the rows of event_recipients
-- say alone who the event goes to. The marks that stand stay until their table goes, and no program reads them.
--
-- A controller.feed records its one recipient whatever the event that caused it recorded. The role's name is
-- contracts.ControllerRoleToken of the lower-cased key, and the row is the one that arm 8 of internal/dispatch/recipients
-- gives. first_try_unknown is false, because no build tried the copy before its row stood: the outbox then counts
-- model.RoleMaxTryAge from its own first try. One statement writes the feed and its row, as the owner of both tables,
-- whatever role the writer's session has.
--
-- Only the three functions' bodies change. Their triggers and grants stay, and no table is locked.
create or replace function public.append_controller_feed(
  p_project text, p_event bigint, p_type text, p_actor jsonb, p_changes jsonb, p_words text
) returns void language plpgsql set search_path = pg_catalog, public, pg_temp as $$
declare
  next_seq integer;
begin
  update public.projects set last_seq = last_seq + 1 where key = p_project returning last_seq into next_seq;
  if not found then
    return;
  end if;
  with feed as (
    insert into public.events (project_key, seq, type, actor, payload, notify)
    values (p_project, next_seq, 'controller.feed', '{"kind": "system", "id": "controller-feed"}'::jsonb,
      jsonb_build_object(
        'project', p_project,
        'write', jsonb_build_object('event_type', p_type, 'event_id', p_event, 'actor', p_actor),
        'changes', p_changes,
        'text', p_words),
      true)
    returning id, created_at
  )
  insert into public.event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, first_try_unknown)
  select feed.id, 'role', 'legion-' || lower(p_project collate "C") || '-controller', 'controller', 1, false, true, feed.created_at, false
  from feed;
end;
$$;

create or replace function public.event_recipients_deleted() returns trigger
    language plpgsql
    as $$
begin
  delete from public.event_recipients where event_id = old.id;
  return null;
end;
$$;

create or replace function public.event_recipients_truncated() returns trigger
    language plpgsql
    as $$
begin
  delete from public.event_recipients;
  return null;
end;
$$;

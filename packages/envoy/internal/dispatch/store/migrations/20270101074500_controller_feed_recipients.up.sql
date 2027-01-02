-- 20270101074500_controller_feed_recipients.up.sql: a controller.feed whose cause has recorded
-- recipients (event_recipients_written) records its own: its mark and its one row, the project's
-- controller role, as the write of any other event does. A feed of an unmarked cause gets neither,
-- and the outbox names the role itself. The cause's mark tells what its writer does: this function
-- cannot see DISPATCH_RECIPIENTS_AT_COMMIT, and during a roll servers with either setting write.
--
-- One statement writes the feed, its mark and its row, so none of the mark and the row is ever there
-- alone: a marked event with no row reaches nobody. It runs in events_controller_feed, as the owner
-- of the three tables, whatever role the writer's session has.
--
-- The role's name is contracts.ControllerRoleToken of the lower-cased key, and the row is the one
-- that arm 8 of internal/dispatch/recipients gives. first_try_unknown is false, because no build tried
-- the copy before its row stood: the outbox then counts model.RoleMaxTryAge from its own first try.
-- This replacement takes no table lock and keeps the function's grants.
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
  ), marked as (
    insert into public.event_recipients_written (event_id)
    select feed.id from feed
    where exists (select from public.event_recipients_written cause where cause.event_id = p_event)
    returning event_id
  )
  insert into public.event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at, first_try_unknown)
  select feed.id, 'role', 'legion-' || lower(p_project collate "C") || '-controller', 'controller', 1, false, true, feed.created_at, false
  from feed join marked on marked.event_id = feed.id;
end;
$$;

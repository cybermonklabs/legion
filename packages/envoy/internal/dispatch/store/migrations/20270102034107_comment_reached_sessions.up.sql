-- 20270102034107_comment_reached_sessions.up.sql: the sessions that each comment reached, as the records of its deliveries
-- say it, and the functions that note one for person_nodes. The next file gives them their triggers.
--
-- comment_reached_sessions holds the one rule. A comment reached a session where event_recipients has the session for an
-- event about the comment and published_destinations of that event names it, or where an attempt of the comment says that
-- it reached the session it names. A sent or a queued attempt says so by its state, and reached_at says it of each other
-- one. A pair can stand in the view more than once.
--
-- A note names the session and the comment without a look at the other record, and person_nodes_settle asks the view at the
-- commit. No function here fails for a comment or an event that no longer stands, because an outbox whose record fails
-- sends the event again. None asks for the lock of a row. A direct post, a comment on no issue and on no document, is on no
-- list, so they pass over it.
create view public.comment_reached_sessions with (security_invoker = true) as
select r.comment_id, r.addressee as session_id
from public.event_recipients r
where r.addressee_kind = 'session' and r.comment_id is not null and exists (
  select from public.event_delivery_state s cross join lateral unnest(s.published_destinations) topic(subject)
  where s.id = r.event_id and public.subject_session(topic.subject) = r.addressee
)
union all
select d.comment_id, d.session_id
from public.comment_deliveries d
where d.session_id is not null and (d.reached_at is not null or d.state in ('sent', 'queued'));

create function public.person_nodes_note_reached(p_comment uuid, p_sessions text[]) returns void
  language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
begin
  insert into public.person_node_notes (session_id, kind, id)
  select reached.session_id, 'comment', p_comment::text from unnest(p_sessions) reached(session_id)
  where not exists (select from public.comments c where c.id = p_comment and c.issue_key is null and c.artifact_id is null);
end;
$$;

create function public.person_nodes_note_recipient() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.person_nodes_note_reached(new.comment_id, array[new.addressee]);
  return null;
end;
$$;

create function public.person_nodes_note_published() returns trigger
  language plpgsql security definer
  set search_path = pg_catalog, public, pg_temp set plan_cache_mode = force_generic_plan set enable_seqscan = off as $$
declare
  sessions text[];
  comment uuid;
begin
  select array_agg(distinct public.subject_session(topic.subject)) into sessions
  from unnest(new.published_destinations) topic(subject)
  where topic.subject <> all (coalesce(old.published_destinations, '{}')) and public.subject_session(topic.subject) is not null;
  if sessions is not null then
    select public.event_comment_id(e.type, e.payload) into comment from public.events e where e.id = new.id;
    if comment is not null then
      perform public.person_nodes_note_reached(comment, sessions);
    end if;
  end if;
  return null;
end;
$$;

create function public.person_nodes_note_attempt() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.person_nodes_note_reached(new.comment_id, array[new.session_id]);
  return null;
end;
$$;

revoke execute on function public.person_nodes_note_reached(uuid, text[]) from public;
revoke execute on function public.person_nodes_note_recipient() from public;
revoke execute on function public.person_nodes_note_published() from public;
revoke execute on function public.person_nodes_note_attempt() from public;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (comment_id, session_id) on public.comment_reached_sessions to dispatch_reader;
  end if;
end
$$;

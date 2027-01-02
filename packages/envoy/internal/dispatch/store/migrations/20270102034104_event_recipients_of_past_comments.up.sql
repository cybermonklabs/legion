-- 20270102034104_event_recipients_of_past_comments.up.sql: event_recipients holds each session that an event about a
-- comment reached, with the id of the comment.
--
-- subject_session reads the session that a subject of an agent names, and null where it names none. It is the rule of
-- subjectnames.AgentSessionSQL.
--
-- The first statement gives their comment_id to the rows of a person's words that 20270101061119 passed over. The second
-- writes a row for each session that published_destinations names and that has none: older builds wrote none for an
-- agent's comment, nor for an edit, an end or a deletion. Its reason is published, as that of the catch-up pass, because
-- nothing stored why the event went there. Since 20270101061117 the outbox writes such a row with each copy, so no later
-- event needs this.
--
-- Each event is looked up by its id from a subquery. With a join the planner can read the whole of events, which holds
-- millions of rows.
--
-- This locks no row that a save or the outbox still changes: each is of an event that was published before.
create function public.subject_session(subject text) returns text
language sql immutable parallel safe as $$
  select (case
		when starts_with(subject, 'notifications.agent.') then case
			when split_part(substr(subject, 21), '.', -1) in ('', '*', '>') then null
			when strpos(substr(subject, 21), '.') = 0 then substr(subject, 21)
			when substr(subject, 21) ~ '^([A-Z][A-Z0-9]{1,9}|_|\*)\.[^.]+$' then split_part(substr(subject, 21), '.', -1)
		end
		when starts_with(subject, 'notifications.dispatch.agent.') then (case when subject ~ '^notifications\.dispatch\.agent\.(?:_|[A-Z][A-Z0-9]{1,9})\.[-/_=A-Za-z0-9]+$' and octet_length(split_part(subject, '.', -1)) <= 1905 then split_part(subject, '.', -1) end)
	end)
$$;

with about as materialized (
  select unnamed.event_id, event.comment_id
  from (select distinct r.event_id from public.event_recipients r where r.comment_id is null) unnamed
  cross join lateral (
    select public.event_comment_id(e.type, e.payload) as comment_id from public.events e where e.id = unnamed.event_id offset 0
  ) event
  where event.comment_id is not null
)
update public.event_recipients r
set comment_id = about.comment_id
from about
where r.event_id = about.event_id and r.comment_id is null;

with named as materialized (
  select s.id as event_id, public.subject_session(topic.subject) as session_id, min(topic.place) as place
  from public.event_delivery_state s
  cross join lateral unnest(s.published_destinations) with ordinality topic(subject, place)
  where s.published_destinations <> '{}' and public.subject_session(topic.subject) is not null
  group by 1, 2
), missing as materialized (
  select named.* from named
  where octet_length(named.session_id) <= 1905 and not exists (
    select from public.event_recipients r
    where r.event_id = named.event_id and r.addressee_kind = 'session' and r.addressee = named.session_id
  )
)
insert into public.event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
select missing.event_id, 'session', missing.session_id, 'published', missing.place, event.person_words, false, event.created_at
from missing
cross join lateral (
  select e.created_at, public.event_comment_id(e.type, e.payload) as comment_id,
         (e.actor->>'kind' = 'user' and e.type in ('ask.answered', 'comment.created', 'message.created', 'message.answered', 'ask.resolved')) is true as person_words
  from public.events e where e.id = missing.event_id offset 0
) event
where event.comment_id is not null
order by missing.event_id, missing.session_id
on conflict (event_id, addressee_kind, md5(addressee)) do nothing;

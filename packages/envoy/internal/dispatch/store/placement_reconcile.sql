-- Run only under the placement transaction's write-blocking locks. Re-read
-- nonnull keys as well as unfilled keys without advancing fill cursors or
-- reconstructing writer attribution.
create temporary table dark_message_keys on commit drop as
select m.id, k.* from public.messages m
cross join lateral public.dispatch_message_owner(m.id) k where m.issue_key is null;
alter table dark_message_keys add primary key (id);

create temporary table dark_session_keys on commit drop as
select s.id, k.* from (
  select session_id as id from public.session_owners
  union select session_id from public.session_titles
  union select session_id from public.user_agent_pin
  union select session_id from public.user_agent_read
  union select session_id from public.user_agent_reply_read
  union select session_id from public.user_agent_state
  union select session_id from public.delivery_session_group_members
) s cross join lateral public.dispatch_session_owner(s.id) k;
alter table dark_session_keys add primary key (id);

update public.messages m set project_key = k.project_key, owner = k.owner, parties = k.parties
from dark_message_keys k where m.id = k.id
  and (m.project_key, m.owner, m.parties) is distinct from (k.project_key, k.owner, k.parties);

-- A parent can already be correct while a child still has the overlap key.
do $reconcile$
declare relation text;
begin
  foreach relation in array array['message_blocks', 'message_block_state', 'message_block_refs',
      'message_deliveries', 'message_send_request_keys', 'user_agent_thread_dismissed', 'post_body_history'] loop
    execute format('update public.%I t set project_key = k.project_key, owner = k.owner, parties = k.parties
      from pg_temp.dark_message_keys k where t.message_id = k.id
      and (t.project_key, t.owner, t.parties) is distinct from (k.project_key, k.owner, k.parties)', relation);
  end loop;
  foreach relation in array array['session_owners', 'session_titles', 'user_agent_pin', 'user_agent_read',
      'user_agent_reply_read', 'user_agent_state', 'delivery_session_group_members'] loop
    execute format('update public.%I t set project_key = k.project_key, owner = k.owner, parties = k.parties
      from pg_temp.dark_session_keys k where t.session_id = k.id
      and (t.project_key, t.owner, t.parties) is distinct from (k.project_key, k.owner, k.parties)', relation);
  end loop;
end $reconcile$;

update public.kept_delivery_expiries x set project_key = k.project_key, owner = k.owner, parties = k.parties
from dark_message_keys k where x.post_kind = 'message' and x.post_id = k.id
  and (x.project_key, x.owner, x.parties) is distinct from (k.project_key, k.owner, k.parties);

with wanted as materialized (
  select b.id, o.*, public.dispatch_broadcast_targets(b.id) targets from public.broadcasts b
  cross join lateral public.dispatch_broadcast_owner(b.author,
    case when b.writer_generation is not null then b.writer_person end) o
)
update public.broadcasts b set project_key = w.project_key, owner = w.owner, parties = w.parties,
  target_project_keys = w.targets from wanted w where b.id = w.id
  and (b.project_key, b.owner, b.parties, b.target_project_keys)
    is distinct from (w.project_key, w.owner, w.parties, w.targets);

with wanted as materialized (
  select e.id, k.* from public.events e
  join dark_message_keys m on m.id = public.dispatch_message_event_id(e.type, e.payload)
  cross join lateral public.dispatch_subject_of_event(e.project_key, e.issue_key, e.artifact_id, e.type, e.payload) k
)
update public.events e set subject_project = w.subject_project, subject_owner = w.subject_owner,
  subject_parties = w.subject_parties from wanted w where e.id = w.id
  and (e.subject_project, e.subject_owner, e.subject_parties)
    is distinct from (w.subject_project, w.subject_owner, w.subject_parties);

update public.outbox_role_copy_expiries x set project_key = e.subject_project, owner = e.subject_owner, parties = e.subject_parties
from public.events e join dark_message_keys m on m.id = public.dispatch_message_event_id(e.type, e.payload)
where x.event_id = e.id and (x.project_key, x.owner, x.parties)
  is distinct from (e.subject_project, e.subject_owner, e.subject_parties);

with wanted as materialized (
  select q.id, k.* from public.search_term_queue q join dark_message_keys m on m.id = q.item_id
  cross join lateral public.dispatch_search_term_queue_owner(q.kind, q.issue_key, q.artifact_id, q.item_id) k
  where q.kind = 'message'
)
update public.search_term_queue q set project_key = w.project_key, owner = w.owner, parties = w.parties
from wanted w where q.id = w.id and (q.project_key, q.owner, q.parties)
  is distinct from (w.project_key, w.owner, w.parties);

-- The message citation table includes targets of every kind. Other citation
-- tables got their normal document/issue updates, so only their message arm is owed.
do $reconcile$
declare refs record;
begin
  for refs in select * from (values ('block_refs', 'artifact_id'), ('ask_block_refs', 'ask_id'),
      ('comment_block_refs', 'comment_id'), ('message_block_refs', 'message_id')) r(relation, source_id)
  loop
    execute format('with wanted as materialized (
        select %1$I, block_id, to_kind, to_id, kind, public.dispatch_project_of_item(to_kind, to_id) target
        from public.%2$I where $1 or to_kind in (''message'', ''message_block''))
      update public.%2$I b set target_project_key = w.target from wanted w
      where (b.%1$I, b.block_id, b.to_kind, b.to_id, b.kind) = (w.%1$I, w.block_id, w.to_kind, w.to_id, w.kind)
        and b.target_project_key is distinct from w.target', refs.source_id, refs.relation)
      using refs.relation = 'message_block_refs';
  end loop;
end $reconcile$;

with wanted as materialized (
  select id, public.dispatch_project_of_item(suggested_kind, suggested_id) target
  from public.write_suggestions where suggested_kind in ('message', 'message_block')
)
update public.write_suggestions w set target_project_key = k.target from wanted k
where w.id = k.id and w.target_project_key is distinct from k.target;

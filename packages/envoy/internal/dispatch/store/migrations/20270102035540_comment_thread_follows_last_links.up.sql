-- 20270102035540_comment_thread_follows_last_links.up.sql: gives each row of comment_thread_follows that has no link its link, before
-- the next migration drops the table.
--
-- The trigger of the table gives each row its link, so only a row that was written past the trigger, as a restore of single
-- tables writes it, can lack one. A row whose pair has a newer link stays without one: a link that is added now would be the
-- newest and turn that later command around. Each release that writes a follow reads the clock once it holds the lock of its
-- issue or document, so a later command has a later time.
--
-- A session can follow or leave while this runs, and its link must stay the newest. The command holds the row of its issue or
-- document from its event to its commit. So each row of the list takes that row first, and then asks again for a newer link.
--
-- A link takes its writer from the event of its command. Where that event is missing, says the opposite, or has a link of another
-- time already, the link is made from the row alone: no event stands behind it, and its writer is Dispatch, because the row does
-- not say who gave the command. So each row gets its link, unless its session id is too long for the indexes of graph_tuples,
-- which hold each id of up to 2600 bytes. The check at the end guards against a fault of this file alone.
--
-- The key fill left the table in an earlier release, and no release after this one knows its row in key_fills: a restore that
-- opens every step again would find nothing that ends it. So the row goes too. A line of waits_for about a row of this table
-- goes with it: the walk over that row would take it out, and no walk comes there any more.
--
-- All of this stands before the drop, because the drop locks comments, and nothing else may run under that lock. The trigger
-- stands until the drop, so a row that is written between the two files gets its link too.
set local lock_timeout = '500ms';
do $$
declare
  held record;
  dispatch constant jsonb := '{"kind": "system", "id": "dispatch-thread-follows"}';
begin
  for held in select stored.comment_id, stored.session_id, stored.since, stored.follows, comment.issue_key, comment.artifact_id
    from public.comment_thread_follows stored join public.comments comment on comment.id = stored.comment_id
    where not exists (select from public.graph_tuples link
      where link.from_kind = 'comment' and link.from_id = stored.comment_id::text and link.kind = 'followed_by'
        and link.to_kind = 'session' and link.to_id = stored.session_id
        and (link.at > stored.since or link.at = stored.since and link.asserted = stored.follows))
    order by comment.issue_key, comment.artifact_id, stored.comment_id, stored.session_id loop
    perform from public.issues where key = held.issue_key for no key update;
    perform from public.artifacts where id = held.artifact_id for no key update;
    continue when exists (select from public.graph_tuples link
      where link.from_kind = 'comment' and link.from_id = held.comment_id::text and link.kind = 'followed_by'
        and link.to_kind = 'session' and link.to_id = held.session_id and link.at > held.since);
    begin
      perform public.link_comment_thread_follow(held.comment_id, held.session_id);
    exception when raise_exception or unique_violation then
      insert into public.graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
      select 'session', held.session_id, 'session', 'project', 'live', '{}', held.since, dispatch, 0
       where octet_length(held.session_id) <= 1024
      on conflict (kind, id) do nothing;
      if found then
        insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
        values ('session', held.session_id, 'visibility', 'value', 'project', held.since, dispatch, 0),
               ('session', held.session_id, 'state', 'value', 'live', held.since, dispatch, 0);
      end if;
      insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
      values ('comment', held.comment_id::text, 'followed_by', 'session', held.session_id, held.since, dispatch, 0, held.follows);
    end;
  end loop;
  for held in select stored.comment_id, stored.session_id
    from public.comment_thread_follows stored join public.comments comment on comment.id = stored.comment_id
    where not exists (select from public.graph_tuples link
      where link.from_kind = 'comment' and link.from_id = stored.comment_id::text and link.kind = 'followed_by'
        and link.to_kind = 'session' and link.to_id = stored.session_id
        and (link.at > stored.since or link.at = stored.since and link.asserted = stored.follows)) loop
    raise exception 'the row of session % and the thread of comment % has no link', held.session_id, held.comment_id;
  end loop;
end
$$;
delete from public.key_fills where table_name = 'comment_thread_follows';
update public.key_fill_control set waits_for = (
    select string_agg(line, E'\n' order by place) from unnest(string_to_array(waits_for, E'\n')) with ordinality held(line, place)
    where not starts_with(line, 'a row of comment_thread_follows, ('))
  where strpos(waits_for, 'a row of comment_thread_follows, (') <> 0;

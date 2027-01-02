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
-- A row that no event explains, or whose event has a link of another time already, stops this migration. The message holds all
-- that an operator needs, because Dispatch logs no hint.
--
-- The key fill left the table in an earlier release, and no release after this one knows its row in key_fills: a restore that
-- opens every step again would find nothing that ends it. So the row goes too.
--
-- All of this stands before the drop, because the drop locks comments, and nothing else may run under that lock. The trigger
-- stands until the drop, so a row that is written between the two files gets its link too.
set local lock_timeout = '500ms';
do $$
declare
  held record;
  unlinked bigint := 0;
begin
  for held in select stored.comment_id, stored.session_id, stored.since, comment.issue_key, comment.artifact_id
    from public.comment_thread_follows stored join public.comments comment on comment.id = stored.comment_id
    where not exists (select from public.graph_tuples link
      where link.from_kind = 'comment' and link.from_id = stored.comment_id::text and link.kind = 'followed_by'
        and link.to_kind = 'session' and link.to_id = stored.session_id
        and (link.at > stored.since or link.at = stored.since and link.asserted = stored.follows))
    order by comment.issue_key, comment.artifact_id loop
    perform from public.issues where key = held.issue_key for no key update;
    perform from public.artifacts where id = held.artifact_id for no key update;
    continue when exists (select from public.graph_tuples link
      where link.from_kind = 'comment' and link.from_id = held.comment_id::text and link.kind = 'followed_by'
        and link.to_kind = 'session' and link.to_id = held.session_id and link.at > held.since);
    begin
      perform public.link_comment_thread_follow(held.comment_id, held.session_id);
    exception when raise_exception or unique_violation then
      unlinked := unlinked + 1;
    end;
  end loop;
  if unlinked <> 0 then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('rows of comment_thread_follows that have no link and cannot get one: %s. Nothing changed, and the release before goes on. Take the steps of "A follow without its link" in the guide "Running Dispatch"', unlinked);
  end if;
end
$$;
delete from public.key_fills where table_name = 'comment_thread_follows';

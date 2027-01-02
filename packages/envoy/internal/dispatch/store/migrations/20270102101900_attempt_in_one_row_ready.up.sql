-- 20270102101900_attempt_in_one_row_ready.up.sql: stops the run where the release before this one still has work to do.
--
-- It comes ahead of the files that give an attempt its one row, reads alone and takes no lock that a write waits for. So a run that
-- stops here leaves the queue to the servers of the release before, which go on as they are and finish that work.
--
-- Each of its four reasons is a loss that the files after it would make:
--
-- - Without one of the five indexes of 20270102101010 to 20270102101050, each pass of the sender reads all of comment_deliveries.
-- - This release reads no old message. One that the copy has not made a comment yet would reach nobody.
-- - An attempt has one place in the queue, and the earliest row of delivery_intents fills it. A later row that waits
--   would never be sent. A later row that ended loses nothing.
-- - An older build tried a message, and nobody knows whether it arrived. The next send tells the listener's answer. Only the
--   release before writes on the receipt that the session has it as a message, and an agent with an older plugin reads that
--   there. Without it, that agent shows the post a second time.
--
-- The first three do not come back while the release before runs. The fourth can: that release notes with each try that it tried
-- the post as a comment, and takes the note of a first try back where it could not send. An agent with an older plugin can then
-- see that one post twice. So the step asks once.
--
-- It passes over what loses nothing:
--
-- - An index that is missing while comment_deliveries has no row. The job builds it beside the servers of this release.
-- - A row that waits for an attempt that is gone. The release before ends it as refused and sends nothing, and this one never
--   reads it.
-- - A row whose addressee, mode or connected_only is not that of its attempt. The release before sends by the attempt's target,
--   mode and connected_only, as this one does. It also reads the row's addressee, and each of its writers takes that one from
--   the attempt's target. A Retry leaves connected_only out of its row.
-- - An end of a kept copy whose post has no attempt. It stands for good, and nothing asks for it.
--
-- An empty database passes: it has no attempt, and its copy counts as done from the start.
do $ready$
declare
  open_work text;
begin
  select string_agg(reason, '; ' order by place) into open_work
  from (
    select 1 as place, 'comment_deliveries has no valid index ' || string_agg(needed.name, ', ' order by needed.name)
      || ' (the job "owed index build" of that release builds it)' as reason
    from unnest(array['comment_deliveries_send_due', 'comment_deliveries_send_event', 'comment_deliveries_send_key',
      'comment_deliveries_send_target', 'comment_deliveries_queued_no_session']) as needed(name)
    where exists (select from public.comment_deliveries)
      and not exists (select from pg_catalog.pg_index i join pg_catalog.pg_class c on c.oid = i.indexrelid
        where i.indrelid = 'public.comment_deliveries'::regclass and c.relname = needed.name and i.indisvalid and i.indisready)
    having count(*) > 0
    union all
    select 2, 'the copy of the old messages to comments has not ended (the release pass moved-posts-copy of that release)'
    where not exists (select from public.moved_posts_copy where done)
    union all
    select 3, count(*) || ' row(s) of delivery_intents wait behind an earlier row of the same attempt, such as one of post ' || min(i.post_id::text)
    from public.delivery_intents i
    where i.state = 'pending' and i.post_kind in ('comment', 'message', 'broadcast')
      and exists (select from public.comment_deliveries d where d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt)
      and exists (select from public.delivery_intents earlier
        where earlier.post_kind in ('comment', 'message', 'broadcast') and earlier.post_id = i.post_id and earlier.target = i.target
          and earlier.attempt = i.attempt and (earlier.created_at, earlier.id) < (i.created_at, i.id))
    having count(*) > 0
    union all
    select 4, count(*) || ' old message(s) wait that an older release tried as a message, and none as a comment since, such as post ' || min(i.post_id::text)
    from public.delivery_intents i
    where i.state = 'pending' and i.post_kind in ('message', 'broadcast') and i.first_tried_at is not null and i.comment_relay_first_tried_at is null
      and exists (select from public.comment_deliveries d where d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt)
    having count(*) > 0
  ) needed;
  if open_work is not null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = 'the release before this one still has work to do on this database: ' || open_work
        || '. This run has left the queue as it was. Let the servers of the release before run on until that is done, then migrate again';
  end if;
end
$ready$;

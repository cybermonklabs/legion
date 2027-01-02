-- 20270102034103_comment_deliveries_reached_failed.up.sql: each failed attempt with the link delivered_to from its comment to
-- its session gets reached_at, the link's time.
--
-- It is a file of its own, so that it does not run under the lock of 20270102034101, and it comes before the functions of
-- person_nodes read the mark. The other attempts say by themselves that they reached their session: a sent or a queued one
-- by its state, one that its own session refused by the author of its error, and one that was sent and then failed by the
-- receipt of its sending. The release pass person-nodes-from-records gives those their time in small batches, because a send
-- waits for a row that this locks.
update public.comment_deliveries d
set reached_at = (
  select min(t.at) from public.graph_tuples t
  where t.to_kind = 'session' and t.to_id = d.session_id and t.kind = 'delivered_to'
    and t.from_kind = 'comment' and t.from_id = d.comment_id::text and t.asserted
)
where d.state = 'failed' and d.session_id is not null and d.reached_at is null
  and exists (
    select from public.graph_tuples t
    where t.to_kind = 'session' and t.to_id = d.session_id and t.kind = 'delivered_to'
      and t.from_kind = 'comment' and t.from_id = d.comment_id::text and t.asserted
  );

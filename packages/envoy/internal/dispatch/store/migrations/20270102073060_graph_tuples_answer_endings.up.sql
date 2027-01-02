-- pgmigrate:non-transactional
-- Tell whether a short answer has ended without a read of its parts.
--
-- Each pass of the sweep asks this of every answer of the last hour (RunEndedSQL). The condition is the one of the view
-- going_request_parts with the two names that end an answer, and Postgres uses the index only while the two are the same.
-- The view reads each part as JSON too, so the index refuses no part that the view can read.
create index concurrently if not exists graph_tuples_answer_endings
    on public.graph_tuples (from_id)
    where from_kind = 'interaction' and kind = 'frame' and to_kind = 'value' and asserted
      and (to_id::jsonb ->> 'name') in ('end', 'error');

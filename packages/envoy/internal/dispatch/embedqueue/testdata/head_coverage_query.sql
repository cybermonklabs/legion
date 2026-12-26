-- Count source rows, with no coverage base, state rows, or age indexes. For an issue
-- whose text mark has not reached the queue, the route uses the mark's time rather
-- than the stale queue's time; tests of mark replay check that age separately.
with window_inputs as (
    select coalesce(q.kind, e.kind) as kind,
           coalesce(q.text_snapshot, e.text_snapshot) as body,
           coalesce(e.embedding is not null and e.embedded_hash = coalesce(q.content_hash, e.content_hash), false) as matched,
           e.model, coalesce(q.dead, false) as dead, q.pending_since, e.pending_since as stored_since
    from (select * from embeddings where kind in ('document_block', 'comment_block', 'message_block', 'ask_part')) e
    full join (select * from embedding_queue where kind in ('document_block', 'comment_block', 'message_block', 'ask_part')) q
      using (kind, id)
), items as (
    select kind, coalesce(matched and $1::text <> '' and model = $1::text, false) as current,
           dead, coalesce(pending_since, case when matched then stored_since end) as waited_since
    from window_inputs where body ~ '[^[:space:]]'
    union all
    select 'issue', matched and $1::text <> '' and model = $1::text, dead, waited_since
    from search_upkeep_issue_classes(null) where has_text
)
select kind, true, count(*), count(*) filter (where current), count(*) filter (where dead and not current),
       floor(extract(epoch from now() - min(waited_since) filter (where not current and not dead)))::bigint
from items group by kind
union all select 'component', false, (select count(*) from components), 0, 0, null::bigint
union all select 'session', false, coalesce((select jsonb_array_length(sessions) from route_roster), 0), 0, 0, null::bigint
union all select 'document_version', false, (select count(*) from artifact_versions), 0, 0, null::bigint
union all select 'result', false, (select count(*) from check_results), 0, 0, null::bigint
union all select 'handoff', false, (select count(*) from handoffs), 0, 0, null::bigint

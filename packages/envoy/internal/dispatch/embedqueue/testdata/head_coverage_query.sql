with window_inputs as (
    select coalesce(q.kind, e.kind) as kind,
           coalesce(q.text_snapshot, e.text_snapshot) as body,
           coalesce(e.embedding is not null and e.embedded_hash = coalesce(q.content_hash, e.content_hash), false) as matched,
           e.model, coalesce(q.dead, false) as dead, q.pending_since, e.pending_since as stored_since
    from (select * from embeddings where kind in ('document_block', 'comment_block', 'message_block', 'ask_part')) e
    full join (select * from embedding_queue where kind in ('document_block', 'comment_block', 'message_block', 'ask_part')) q
      using (kind, id)
), pending_issue_texts as materialized (
    select m.key, m.id, m.written_at, row_number() over (partition by m.key order by m.id) as ordinal,
           encode(sha256(convert_to(case when m.title is not null then issue_embedding_text(
               m.title, case when kept.mark_id is not null then kept.markdown
                   when v.markdown is not null then v.markdown
                   else artifact_version_text(v.artifact_id, v.number) end) end, 'UTF8')), 'hex') as hash
    from search_upkeep_marks m
    left join search_upkeep_mark_texts kept on kept.mark_id = m.id
    left join artifact_versions v on v.id = m.version_id
    where m.source = 'issue_text'
), issue_wait_changes as (
    select m.key, max(m.id) as last_change
    from pending_issue_texts m
    left join embedding_queue q on q.kind = 'issue' and q.id = m.key
    left join embeddings e on e.kind = 'issue' and e.id = m.key
    left join pending_issue_texts previous on previous.key = m.key and previous.ordinal = m.ordinal - 1
    where m.hash is distinct from case when previous.id is null then coalesce(q.content_hash, e.embedded_hash) else previous.hash end
    group by m.key
), items as (
    select kind, coalesce(matched and $1::text <> '' and model = $1::text, false) as current,
           dead, coalesce(pending_since, case when matched then stored_since end) as waited_since
    from window_inputs where body ~ '[^[:space:]]'
    union all
    select 'issue', c.matched and $1::text <> '' and c.model = $1::text, c.dead,
           case when changed.id is null then c.waited_since else greatest(i.created_at, changed.written_at) end
    from search_upkeep_issue_classes(null) c
    join issues i on i.key = c.key
    left join issue_wait_changes change on change.key = c.key
    left join pending_issue_texts changed on changed.id = change.last_change
    where c.has_text
)
select kind, true, count(*), count(*) filter (where current), count(*) filter (where dead and not current),
       floor(extract(epoch from now() - min(waited_since) filter (where not current and not dead)))::bigint
from items group by kind
union all select 'component', false, (select count(*) from components), 0, 0, null::bigint
union all select 'session', false, coalesce((select jsonb_array_length(sessions) from route_roster), 0), 0, 0, null::bigint
union all select 'document_version', false, (select count(*) from artifact_versions), 0, 0, null::bigint
union all select 'result', false, (select count(*) from check_results), 0, 0, null::bigint
union all select 'handoff', false, (select count(*) from handoffs), 0, 0, null::bigint

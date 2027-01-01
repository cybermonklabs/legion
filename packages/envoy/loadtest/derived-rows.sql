select 'document_search' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, d.artifact_id is null from artifacts a left join document_search d on d.artifact_id = a.id where a.kind = 'doc' and exists (select from artifact_versions v where v.artifact_id = a.id and (v.markdown is not null or exists (select from artifact_version_forms f where f.version_id = v.id and f.text_form is not null)))) s(project, lacks);

select 'document_search, newest version' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, d.number is distinct from (select v.number from artifact_versions v where v.artifact_id = a.id and (v.markdown is not null or exists (select from artifact_version_forms f where f.version_id = v.id and f.text_form is not null)) order by v.number desc limit 1) from document_search d join artifacts a on a.id = d.artifact_id) s(project, lacks);

select 'search_items issue' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, s.id is null and q.item_id is null from issues i left join search_items s on s.kind = 'issue' and s.id = i.key left join (select distinct item_id from search_items_queue where kind = 'issue') q on q.item_id = i.key) s(project, lacks);

select 'search_items document' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, s.id is null and q.item_id is null from artifacts a join projects p on p.key = a.project_key left join search_items s on s.kind = 'document' and s.id = a.id::text left join (select distinct item_id from search_items_queue where kind = 'document') q on q.item_id = a.id::text where a.kind = 'doc' and exists (select from artifact_versions v where v.artifact_id = a.id and (v.markdown is not null or exists (select from artifact_version_forms f where f.version_id = v.id and f.text_form is not null)))) s(project, lacks);

select 'search_items file' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, s.id is null and q.item_id is null from artifacts a join projects p on p.key = a.project_key join file_text f on f.artifact_id = a.id and f.state = 'text' left join search_items s on s.kind = 'document' and s.id = a.id::text left join (select distinct item_id from search_items_queue where kind = 'document') q on q.item_id = a.id::text where a.kind = 'file') s(project, lacks);

select 'search_items comment' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), s.id is null and q.item_id is null from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id left join search_items s on s.kind = 'comment' and s.id = c.id::text left join (select distinct item_id from search_items_queue where kind = 'comment') q on q.item_id = c.id::text) s(project, lacks);

select 'search_items ask' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), s.id is null and q.item_id is null from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id) left join search_items s on s.kind = 'ask' and s.id = k.id::text left join (select distinct item_id from search_items_queue where kind = 'ask') q on q.item_id = k.id::text) s(project, lacks);

select 'search_items message' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, s.id is null and q.item_id is null from messages m join issues i on i.key = m.issue_key left join search_items s on s.kind = 'message' and s.id = m.id::text left join (select distinct item_id from search_items_queue where kind = 'message') q on q.item_id = m.id::text) s(project, lacks);

select 'search_items_bm25_terms' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select s.project_key, t.id is null from search_items s left join search_items_bm25_terms t on (t.kind, t.id) = (s.kind, s.id) where octet_length(s.text) > search_items_bm25_min_bytes()) s(project, lacks);

select 'search_coverage_issues' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, c.key is null from issues i left join search_coverage_issues c on c.key = i.key) s(project, lacks);

select 'embeddings issue' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, w.owner is null from issues i left join (select distinct split_part(x.id, '#', 1) as owner from (select id from embeddings where kind = 'issue' union all select id from embedding_queue where kind = 'issue') x) w on w.owner = i.key) s(project, lacks);

select 'embeddings document_block' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, w.owner is null from artifacts a left join (select distinct split_part(x.id, '#', 1) as owner from (select id from embeddings where kind = 'document_block' union all select id from embedding_queue where kind = 'document_block') x) w on w.owner = a.id::text where a.kind = 'doc' and a.project_key is not null and exists (select from document_blocks b where b.artifact_id = a.id and b.excerpt ~ '[^[:space:]]')) s(project, lacks);

select 'embeddings comment_block' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), w.owner is null from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id left join (select distinct split_part(x.id, '#', 1) as owner from (select id from embeddings where kind = 'comment_block' union all select id from embedding_queue where kind = 'comment_block') x) w on w.owner = 'comment/' || c.id where c.deleted_at is null and c.body ~ '[^[:space:]]' and coalesce(i.project_key, a.project_key) is not null) s(project, lacks);

select 'embeddings message_block' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, w.owner is null from messages m join issues i on i.key = m.issue_key left join (select distinct split_part(x.id, '#', 1) as owner from (select id from embeddings where kind = 'message_block' union all select id from embedding_queue where kind = 'message_block') x) w on w.owner = 'message/' || m.id where m.deleted_at is null and m.body ~ '[^[:space:]]') s(project, lacks);

select 'embeddings ask_part' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), w.owner is null from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id) left join (select distinct split_part(x.id, '#', 1) as owner from (select id from embeddings where kind = 'ask_part' union all select id from embedding_queue where kind = 'ask_part') x) w on w.owner = 'ask/' || k.id where coalesce(i.project_key, a.project_key) is not null) s(project, lacks);

select 'embeddings, vector or queued' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select e.project_key, e.embedding is null and q.id is null from embeddings e left join embedding_queue q on (q.kind, q.id) = (e.kind, e.id) where e.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')) s(project, lacks);

select 'embeddings.project_key' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select e.kind, e.project_key is null from embeddings e where e.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')) s(project, lacks);

select 'meaning_vectors' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select e.project_key, m.id is null and exists (select from meaning_vectors_owner(e.kind, e.id)) from embeddings e left join meaning_vectors m on (m.project_key, m.kind, m.id) = (e.project_key, e.kind, e.id) where e.kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') and e.embedding is not null and e.model is not null) s(project, lacks);

select 'document_blocks' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, not exists (select from document_blocks b where b.artifact_id = a.id) from artifacts a where a.kind = 'doc' and exists (select from artifact_versions v where v.artifact_id = a.id and (v.markdown is not null or exists (select from artifact_version_forms f where f.version_id = v.id and f.text_form is not null)))) s(project, lacks);

select 'document_indexed_versions' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, not exists (select from document_indexed_versions n where n.artifact_id = a.id and n.version = (select v.number from artifact_versions v where v.artifact_id = a.id and (v.markdown is not null or exists (select from artifact_version_forms f where f.version_id = v.id and f.text_form is not null)) order by v.number desc limit 1)) from artifacts a where a.kind = 'doc' and exists (select from artifact_versions v where v.artifact_id = a.id and (v.markdown is not null or exists (select from artifact_version_forms f where f.version_id = v.id and f.text_form is not null)))) s(project, lacks);

select 'comment_blocks' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), not exists (select from comment_blocks b where b.comment_id = c.id) from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id where c.deleted_at is null and c.body ~ '[^[:space:]]') s(project, lacks);

select 'graph_nodes issue' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, n.id is null from issues i left join graph_nodes n on n.kind = 'issue' and n.id = i.key) s(project, lacks);

select 'graph_nodes artifact' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, n.id is null from artifacts a left join graph_nodes n on n.kind = 'artifact' and n.id = a.ref_key) s(project, lacks);

select 'graph_nodes comment' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), n.id is null from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id left join graph_nodes n on n.kind = 'comment' and n.id = c.id::text) s(project, lacks);

select 'graph_nodes ask' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), n.id is null from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id) left join graph_nodes n on n.kind = 'ask' and n.id = k.id::text) s(project, lacks);

select 'graph_nodes message' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, n.id is null from messages m join issues i on i.key = m.issue_key left join graph_nodes n on n.kind = 'message' and n.id = m.id::text) s(project, lacks);

select 'file_text' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, f.artifact_id is null from artifacts a left join file_text f on f.artifact_id = a.id where a.kind = 'file' and a.session_id is null) s(project, lacks);

select 'artifact_version_counts' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, c.artifact_id is null from artifacts a left join artifact_version_counts c on c.artifact_id = a.id where exists (select from artifact_versions v where v.artifact_id = a.id)) s(project, lacks);

select 'artifact_versions.search' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, v.search is null from artifact_versions v join artifacts a on a.id = v.artifact_id where v.markdown is not null) s(project, lacks);

select 'issues.search' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select project_key, search is null from issues) s(project, lacks);

select 'comments.search' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), c.search is null from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id) s(project, lacks);

select 'asks.search' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), k.search is null from asks k left join issues i on i.key = k.issue_key left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)) s(project, lacks);

select 'messages.search' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, m.search is null from messages m join issues i on i.key = m.issue_key) s(project, lacks);

select 'issue_resolved' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, r.issue_key is null from issues i left join issue_resolved r on r.issue_key = i.key) s(project, lacks);

select 'issue_folds' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, r.key is null from issues i left join issue_folds r on r.key = i.key) s(project, lacks);

select 'issue_list_times' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, r.key is null from issues i left join issue_list_times r on r.key = i.key) s(project, lacks);

select 'issue_last_event' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, r.key is null from issues i left join issue_last_event r on r.key = i.key where exists (select from events e where e.issue_key = i.key)) s(project, lacks);

select 'issues_never_appended' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, r.key is null from issues i left join issues_never_appended r on r.key = i.key where i.last_seq = 0) s(project, lacks);

select 'issue_facts' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, not exists (select from issue_facts r where r.issue_key = i.key) from issues i where i.project_key in (select p.key from projects p where exists (select from legion_settings l where l.project = p.key) or exists (select from legion_observations o where o.project = p.key) or exists (select from issue_facts f where f.project_key = p.key))) s(project, lacks);

select 'issue_filings' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, not exists (select from issue_filings r where r.issue_key = i.key) from issues i where i.project_key in (select p.key from projects p where exists (select from legion_settings l where l.project = p.key) or exists (select from legion_observations o where o.project = p.key) or exists (select from issue_facts f where f.project_key = p.key))) s(project, lacks);

select 'issue_sessions' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, s.issue_key is null from (select distinct issue_key, actor->>'id' as id from events where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null) e join issues i on i.key = e.issue_key left join issue_sessions s on (s.issue_key, s.session_id) = (e.issue_key, e.id)) s(project, lacks);

select 'session_titles' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select null::text, t.session_id is null from (select distinct actor->>'id' as id from events where actor->>'kind' = 'session' and nullif(actor->'origin'->>'session_title', '') is not null) e left join session_titles t on t.session_id = e.id) s(project, lacks);

select 'priority_members' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, m.issue_key is null from ( with recursive above (issue_key, at, depth) as ( select key, key, 0 from issues union all select a.issue_key, i.parent_key, a.depth + 1 from above a join issues i on i.key = a.at where i.parent_key is not null and a.depth < 32), newest as materialized (select distinct on (from_id, to_id) from_id, to_id, asserted from priority_tuples where from_kind = 'issue' and kind = 'advances' and to_kind = 'priority' order by from_id, to_id, seq desc) select distinct a.issue_key, n.to_id from above a join newest n on n.from_id = a.at and n.asserted) w join issues i on i.key = w.issue_key left join priority_members m on (m.issue_key, m.priority_id) = (w.issue_key, w.to_id)) s(project, lacks);

select 'workflow_task_attempt_keys' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, k.id is null from workflow_task_attempts t left join issues i on i.key = t.issue_key left join workflow_task_attempt_keys k on (k.issue_key, k.id) = (t.issue_key, t.id)) s(project, lacks);

select 'comment_watermarks' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), not exists (select from comment_watermarks w where w.issue_key = o.issue_key) and not exists (select from comment_watermarks w where w.artifact_id = o.artifact_id) from (select distinct issue_key, case when issue_key is null then artifact_id end as artifact_id from comments) o left join issues i on i.key = o.issue_key left join artifacts a on a.id = o.artifact_id) s(project, lacks);

select 'comment_list_marks' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select coalesce(i.project_key, a.project_key), not exists (select from comment_list_marks w where w.comment_id = c.id and w.issue_key = c.issue_key) and not exists (select from comment_list_marks w where w.comment_id = c.id and w.artifact_id = c.artifact_id) from comments c left join issues i on i.key = c.issue_key left join artifacts a on a.id = c.artifact_id) s(project, lacks);

select 'question_document_revisions' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, not exists (select from question_document_revisions r where r.artifact_id = a.id) from artifacts a where a.kind = 'doc') s(project, lacks);

select 'question_owner_revisions' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select i.project_key, not exists (select from question_owner_revisions r where r.issue_key = i.key) from issues i where exists (select from artifacts a where a.issue_key = i.key)) s(project, lacks);

select 'question_version_revisions' as derived, count(*) as source_rows, count(*) filter (where s.lacks) as lacking
from (select a.project_key, not exists (select from question_version_revisions r where r.artifact_id = v.artifact_id and r.number = v.number) from artifact_versions v join artifacts a on a.id = v.artifact_id where v.markdown is not null) s(project, lacks);

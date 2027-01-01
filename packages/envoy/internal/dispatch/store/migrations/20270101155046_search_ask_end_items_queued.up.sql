-- 20270101155046_search_ask_end_items_queued.up.sql
-- Queues the search item of each issue, document and uploaded file whose indexed text the rule of
-- the migration before changes, so that the search items worker writes its text and vector again in
-- its usual batches. The earlier rule is written out here to compare: an item's text and vector are
-- made from search_document_text alone, beside its key, title, name and slug, so an item whose text
-- both rules read alike is not queued. Only a text that holds :::ask is read with both. A document
-- of a session has no project and no search item, and stays out. A file whose item the search table
-- does not hold stays out, as at DISPATCH_FILE_SEARCH=uploads before Dispatch reads it; at off, the
-- worker takes the item of a queued file out, as the next change of the file would.
--
-- It runs in a file of its own, after the rule is committed. The worker alone writes search items,
-- and it reads each item's text in a statement of its own (readSearchItems); one that read the
-- earlier rule began before that commit, so the text it read was committed before this file reads
-- it, and this file queues its item again. It takes no lock that a read or a write waits for. Its
-- one statement reads every text that holds :::ask, so it has a bound of its own.
--
-- The vector that each version stored (artifact_versions.search, and its copy in document_search),
-- the keyword history (search_text_versions) and issues.search keep the earlier rule until they are
-- next written, which for a version or a history row is never; only a search at a past time reads
-- them. A search of the present, the related-item and near-copy checks and the reranker read
-- search_items, the word counts the worker keeps from them, or the function itself.
--
-- The way back is an image rollback alone: the worker of the release before takes these rows too.
set local statement_timeout = '20min';

insert into public.search_items_queue (kind, item_id)
select 'issue', i.key
  from public.issues i
 cross join lateral (select public.issue_embedding_spec(i.key) as markdown offset 0) t
 where strpos(t.markdown, ':::ask') > 0
   and public.search_document_text(t.markdown) is distinct from
       public.search_text(regexp_replace(t.markdown, '(?s):::ask\{.*?:::', '', 'g'))
union all
select 'document', a.id::text
  from public.artifacts a
  join public.document_search d on d.artifact_id = a.id
  join public.artifact_versions v on v.artifact_id = a.id and v.number = d.number
 cross join lateral (select coalesce(v.markdown, public.artifact_version_text(v.artifact_id, v.number)) as markdown offset 0) t
 where a.kind = 'doc' and a.project_key is not null
   and strpos(t.markdown, ':::ask') > 0
   and public.search_document_text(t.markdown) is distinct from
       public.search_text(regexp_replace(t.markdown, '(?s):::ask\{.*?:::', '', 'g'))
union all
select 'document', f.artifact_id::text
  from public.file_text f
 where f.state = 'text'
   and strpos(f.text, ':::ask') > 0
   and exists (select from public.search_items s where s.kind = 'document' and s.id = f.artifact_id::text)
   and public.search_document_text(f.text) is distinct from
       public.search_text(regexp_replace(f.text, '(?s):::ask\{.*?:::', '', 'g'));

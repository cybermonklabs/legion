-- 20270101155046_search_ask_end_items_queued.up.sql
-- Queues the search item of each issue, document and uploaded file whose text holds :::ask{, so that
-- the search items worker writes its text and vector again under the rule of the migration before,
-- in its usual batches. Only such a text can change: search_document_text returns any other one
-- before its pattern runs, under either rule. The worker writes an item only where its text or
-- vector changes, so an item whose asks close as both rules read them is left as it is. A file whose
-- item the search table does not hold stays out, as at DISPATCH_FILE_SEARCH=uploads before Dispatch
-- reads it; at off, the worker takes the item of a queued file out, as the next change of the file
-- would.
--
-- It runs in a file of its own, after the rule is committed. The worker alone writes search items,
-- and it reads each item's text in a statement of its own (readSearchItems); one that read the
-- earlier rule began before that commit, so the text it read was committed before this file reads
-- it, and this file queues its item again. It takes no lock that a read or a write waits for.
--
-- The vectors that each version stored (artifact_versions.search, and document_search.search, its
-- copy), the keyword history (search_text_versions) and issues.search keep the rule they were written
-- under until the next write of their text. A search of the present, the related-item and near-copy
-- checks and the reranker read search_items or the function itself; a search at a past time reads
-- the versions and the history, and the related-item check counts words in document_search and
-- issues. Writing a spec version's vector again would also change the history rows that the keyword
-- table's pass narrowed against it, which that pass reports at ERROR.
insert into public.search_items_queue (kind, item_id)
select 'issue', i.key
  from public.issues i
 where strpos(coalesce(public.issue_embedding_spec(i.key), ''), ':::ask{') > 0
union all
select 'document', a.id::text
  from public.artifacts a
  join public.document_search d on d.artifact_id = a.id
  join public.artifact_versions v on v.artifact_id = a.id and v.number = d.number
 where a.kind = 'doc'
   and strpos(coalesce(case when v.markdown is not null then v.markdown
                            else public.artifact_version_text(v.artifact_id, v.number) end, ''), ':::ask{') > 0
union all
select 'document', f.artifact_id::text
  from public.file_text f
 where f.state = 'text'
   and strpos(f.text, ':::ask{') > 0
   and exists (select from public.search_items s where s.kind = 'document' and s.id = f.artifact_id::text);

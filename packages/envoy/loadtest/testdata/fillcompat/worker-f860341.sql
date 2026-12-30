select 'issue'::text, i.key::text, i.project_key::text, i.key::text, i.created_by, i.created_at,
       'issue'::text, i.key::text, regexp_replace(lower(i.key || ' ' || i.title), '[-_.[:space:]]+', ' ', 'g'),
       search_text(i.key) || ' ' || search_text(i.title) || E'\n' || search_document_text(coalesce(issue_embedding_spec(i.key), '')),
       issue_search_vector(i.key, i.title, issue_embedding_spec(i.key))
  from issues i
union all
select 'document', a.id::text, a.project_key, a.issue_key, a.created_by, d.created_at,
       'artifact', a.ref_key, 'harbour crane ' || replace(a.slug, '-', ' '),
       search_text(a.name) || ' ' || search_text(a.slug) || E'\n' || search_document_text(coalesce(case when v.markdown is not null then v.markdown else artifact_version_text(v.artifact_id, v.number) end, '')),
       search_vector('', search_document_text(coalesce(case when v.markdown is not null then v.markdown else artifact_version_text(v.artifact_id, v.number) end, '')))
  from artifacts a
  join projects p on p.key = a.project_key
  join document_search d on d.artifact_id = a.id
  join artifact_versions v on v.artifact_id = a.id and v.number = d.number
 where a.kind = 'doc'
union all
select 'comment', c.id::text, coalesce(i.project_key, a.project_key), c.issue_key, c.author,
       coalesce(c.edited_at, c.created_at), 'comment', c.id::text, '',
       search_text(c.body), search_vector('', search_text(c.body))
  from comments c
  left join issues i on i.key = c.issue_key
  left join artifacts a on a.id = c.artifact_id
union all
select 'ask', k.id::text, coalesce(i.project_key, a.project_key), k.issue_key, k.author,
       coalesce(k.edited_at, k.created_at), 'ask', k.id::text, '',
       search_text(k.question || ' ' || ask_search_suffix(k.options, k.answer)),
       search_vector('', search_text(k.question || ' ' || ask_search_suffix(k.options, k.answer)))
  from asks k
  left join issues i on i.key = k.issue_key
  left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
union all
select 'message', m.id::text, i.project_key, m.issue_key, m.author,
       coalesce(m.edited_at, m.created_at), 'message', m.id::text, '',
       search_text(m.body), search_vector('', search_text(m.body))
  from messages m
  join issues i on i.key = m.issue_key

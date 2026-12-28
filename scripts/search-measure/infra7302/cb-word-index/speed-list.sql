-- The values and texts of cb-word-index's fixed list of answers, chosen on the seed in the session
-- that ran subjects.sql, whose word_candidates it reads. It writes one JSON object to :list_file,
-- which the Go measurement reads (speedList) and makes the list's requests from.
--
-- Its first three texts are words that no item holds, each given the vector of a stored window: an
-- issue's, a question's and a message's of the largest project. So what a search of one finds, it
-- finds by meaning alone, and the nearest is that window's own item. The others are a word of about
-- 500 items, an issue's key, and another issue's key among words.
--
-- The past time is the one at which the seed's vectors were embedded, all at the end of its year: a
-- search at an earlier time reads no vector, since a window must have been embedded by then.
--
-- The related check's items are two issues and two answered questions of the largest project and as
-- many of the small one, where it has them, each checked with its own title or question and its own
-- window's vector.
\set ON_ERROR_STOP on
set statement_timeout = 0;
create temp table list_projects as
  select key, place from (
    (select project_key as key, 1 as place from issues group by 1 order by count(*) desc, 1 limit 1)
    union all
    (select i.project_key, 2 from issues i join projects p on p.key = i.project_key
      where p.visibility = 'public' group by 1 having count(*) >= 10 order by count(*), 1 limit 1)) chosen;
create temp table list_items as
  select e.kind as window_kind, e.id as window_id, p.key as project, btrim(i.title) as text, i.key as item
    from embeddings e join issues i on i.key = e.id join list_projects p on p.key = i.project_key
   where e.kind = 'issue' and e.embedding is not null
  union all
  select e.kind, e.id, p.key, btrim(k.question), k.id::text
    from asks k join issues i on i.key = k.issue_key join list_projects p on p.key = i.project_key
    join lateral (select w.kind, w.id from embeddings w
                   where w.kind = 'ask_part' and w.embedding is not null and split_part(w.id, '#', 1) = 'ask/' || k.id
                   order by w.id limit 1) e on true
   where k.kind = 'question' and k.state = 'answered'
  union all
  select e.kind, e.id, p.key, null, m.id::text
    from messages m join issues i on i.key = m.issue_key join list_projects p on p.key = i.project_key and p.place = 1
    join lateral (select w.kind, w.id from embeddings w
                   where w.kind = 'message_block' and w.embedding is not null and split_part(w.id, '#', 1) = 'message/' || m.id
                   order by w.id limit 1) e on true;
create temp table list_texts as
  select place, text, true as wordless, window_kind, window_id
    from (values (1, 'zqxvarnishkeelzq', 'issue'), (2, 'zqxlanternkeelzq', 'ask_part'), (3, 'zqxharbourkeelzq', 'message_block')) w(place, text, kind)
    left join lateral (select window_kind, window_id from list_items
                        where window_kind = w.kind and project = (select key from list_projects where place = 1)
                        order by md5(window_id) limit 1) nearest on true
  union all
  select 4, (select word from word_candidates order by abs(ndoc - 500), word limit 1), false, null, null
  union all
  select 4 + place, case place when 1 then key else (select word from word_candidates order by abs(ndoc - 5000), word limit 1) || ' ' || key end, false, null, null
    from (select key, row_number() over (order by md5(key)) as place from issues
           where project_key = (select key from list_projects where place = 1) order by md5(key) limit 2) k;
do $$ begin
  if exists (select from list_texts t join search_items s on s.search @@ websearch_to_tsquery('english', t.text) where t.wordless) then
    raise exception 'an item holds a text of the list that no item is to hold';
  end if;
  if (select count(*) from list_projects) <> 2 or exists (select from list_texts where text is null or wordless and window_id is null) then
    raise exception 'the seed holds no second project, or no window of an issue, a question and a message for the list';
  end if;
end $$;
\o :list_file
select jsonb_pretty(jsonb_build_object(
  'projects', (select jsonb_agg(key order by place) from list_projects),
  'status', (select status from issues group by 1 order by count(*) desc, 1 limit 1),
  'author', (select author ->> 'id' from (select created_by as author from issues union all select author from asks union all select author from messages) a
              where author ->> 'id' is not null group by 1 order by count(*) desc, 1 limit 1),
  'since', to_char((select percentile_disc(0.5) within group (order by created_at) from asks) at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
  'until', to_char((select percentile_disc(0.8) within group (order by created_at) from asks) at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
  'as_of', to_char((select max(embedded_at) from embeddings where embedding is not null) at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
  'texts', (select jsonb_agg(jsonb_build_object('text', text, 'wordless', wordless, 'window_kind', window_kind, 'window_id', window_id) order by place) from list_texts),
  'related', (select jsonb_agg(jsonb_build_object('project', project, 'item', item, 'text', text, 'window_kind', window_kind, 'window_id', window_id)
                               order by project, window_kind, item)
                from (select *, row_number() over (partition by project, window_kind order by md5(window_id)) as place
                        from (select distinct on (text) * from list_items where text <> '' order by text, window_id) each_text) picked
               where place <= 2)));
\o

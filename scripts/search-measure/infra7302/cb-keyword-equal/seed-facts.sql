-- Prints what the replacement rule (replace.py) reads of the seed, as one JSON object: how many
-- items each project, issue status, author and word has, the written times at every hundredth of the
-- items, and up to 100 items of each kind in each project with their texts, the shortest texts
-- first, then in the order of a hash of their ids. A word counts only where search reads it as
-- itself, and its count is that of search_word_counts, which the head's walk filled.
\set ON_ERROR_STOP on
set statement_timeout = 0;
set client_min_messages = error;
create temp table facts_items as
  select s.kind, s.id, s.project_key as project, i.status, s.author->>'id' as author,
         case when s.kind = 'issue' then i.updated_at else s.written_at end as written, octet_length(s.text) as bytes
    from search_items s left join issues i on i.key = s.issue_key
   where s.project_key is not null;
with words as (
  select word, sum(items) as items from search_word_counts where word ~ '^[a-z]{2,}$' group by word
), kept_words as (
  select word, items from words where plainto_tsquery('english', word)::text = quote_literal(word)
), anchors as (
  select f.*, row_number() over (partition by f.project, f.kind order by f.bytes > 4000, md5(f.id)) as place
    from facts_items f
)
select jsonb_build_object(
  'items', (select count(*) from facts_items),
  'words', (select jsonb_agg(jsonb_build_array(word, items) order by word) from kept_words),
  'projects', (select jsonb_agg(jsonb_build_array(project, n) order by project) from (select project, count(*) as n from facts_items group by 1) p),
  'statuses', (select jsonb_agg(jsonb_build_array(status, n) order by status) from (select status, count(*) as n from facts_items where status is not null group by 1) s),
  'authors', (select jsonb_agg(jsonb_build_array(author, n) order by author) from (select author, count(*) as n from facts_items where author is not null group by 1) a),
  'written', (select to_jsonb(percentile_disc(array(select g / 100.0 from generate_series(0, 100) g)::float8[]) within group (order by written)) from facts_items),
  'anchors', (select jsonb_agg(jsonb_build_object('kind', a.kind, 'id', a.id, 'project', a.project, 'status', a.status,
                'author', a.author, 'written', a.written, 'text', left(s.text, 4000)) order by a.project, a.kind, a.place)
                from anchors a join search_items s on s.kind = a.kind and s.id = a.id where a.place <= 100));

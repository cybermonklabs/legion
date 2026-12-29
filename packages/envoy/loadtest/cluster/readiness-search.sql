with names as (
  select unnest(array['search_items_kind_written_at', 'search_items_search']) as name
  union all
  select unnest(array['search_items_name_bm25_issue', 'search_items_name_bm25_document', 'search_items_name_bm25',
    'search_items_bm25_ask', 'search_items_bm25_message', 'search_items_bm25_issue',
    'search_items_bm25_comment', 'search_items_bm25_document', 'search_items_bm25'])
  where exists (select from pg_extension where extname = 'pg_textsearch')
  union all
  select unnest(array['search_items_project_kind_author', 'search_items_project_kind_written_at', 'search_items_project_kind_issue_key'])
  where exists (select from pg_attribute where attrelid = to_regclass('public.meaning_vectors')
    and attname = 'document_bits' and not attisdropped)
), missing as (
  select name from names n where not exists (select from pg_index i join pg_class x on x.oid = i.indexrelid
    where i.indrelid = to_regclass('public.search_items') and x.relname = n.name
      and i.indisvalid and i.indisready and i.indislive
      and (n.name != 'search_items_search' or
        array(select pg_get_indexdef(x.oid, k, true) from generate_series(1, i.indnkeyatts) k) =
          case when exists (select from pg_attribute where attrelid = to_regclass('public.meaning_vectors')
            and attname = 'document_bits' and not attisdropped)
          then array['project_key', 'kind', 'search'] else array['search'] end))
  union
  select x.relname from names n join pg_class x on x.relnamespace = 'public'::regnamespace
    and x.relname in (n.name || '_next', n.name || '_old')
)
select case when count(*) = 0 then 'ready' else 'pending:' || string_agg(name, ', ' order by name) end from missing

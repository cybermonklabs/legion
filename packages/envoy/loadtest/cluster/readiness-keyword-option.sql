select case when count(*) = 0 then 'ready' else 'pending:compaction is not manual on ' || string_agg(x.relname, ', ' order by x.relname) end
from pg_index i join pg_class x on x.oid = i.indexrelid join pg_am a on a.oid = x.relam
where i.indrelid = to_regclass('public.search_items') and a.amname = 'bm25'
  and not coalesce('compaction=manual' = any(x.reloptions), false)

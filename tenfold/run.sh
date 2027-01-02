at() { python3 -I -c 'import sys, urllib.parse as u; print(u.urlunsplit(u.urlsplit(sys.argv[1])._replace(path="/" + sys.argv[2])))' "$LEGION_TEST_PG_DSN" "$1"; }
for t in events event_delivery_state artifact_versions artifact_version_forms artifact_version_counts artifacts document_indexed_versions document_block_versions question_version_revisions question_document_revisions document_scope_questions embeddings embedding_window_states embedding_queue search_upkeep_window_ages search_upkeep_window_slots search_word_counts search_term_stats search_text_versions search_text_versions_spec search_items search_items_unwritten search_items_bm25_terms comments file_text issue_sessions doc_updates doc_room_state reference_excerpt_freshness document_search document_version_totals write_suggestions event_recipients event_recipients_written event_delivery_queue issues agent_sessions session_projects; do
  echo "SHAPE|$t"
  psql "$(at tenfold)" -XAtq -F'|' -v t="$t" <<'SQL'
select 'ROWS', count(*), (select relkind::text from pg_class where oid = :'t'::regclass) from :"t";
select 'SIZE', pg_table_size(:'t'::regclass), pg_indexes_size(:'t'::regclass);
select 'COLUMN', attname, format_type(atttypid, atttypmod), case when attnotnull then 'not null' else '' end, attstorage::text, case when attgenerated <> '' then 'generated' when attidentity <> '' then 'identity' else '' end, left(coalesce(pg_get_expr(d.adbin, d.adrelid), ''), 80) from pg_attribute a left join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum where attrelid = :'t'::regclass and attnum > 0 and not attisdropped order by attnum;
select 'INDEX', pg_get_indexdef(indexrelid) from pg_index where indrelid = :'t'::regclass;
select 'CHECK', conname, left(pg_get_constraintdef(oid), 200) from pg_constraint where conrelid = :'t'::regclass and contype = 'c';
select 'ALWAYS', tgname from pg_trigger where tgrelid = :'t'::regclass and tgenabled = 'A' and not tgisinternal;
select 'ROW', left(to_jsonb(x)::text, 500) from (select * from :"t" limit 2) x;
SQL
done

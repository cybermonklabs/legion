package refs

// backlinkCatalogRowsSQL renders the catalog-row stamp (G2) over the build's three dependency
// lists. Its oid/xmin stamp is database-local, not part of the definition identity. It covers the
// listed relations' columns, views' columns and rewrite rules, listed functions, public
// issue_backlink_mark_* triggers and their functions, and the fingerprint function itself, without
// deparsing definitions. It omits pg_class.xmin, which moves on changes the count does not read,
// but reads relnamespace to scope triggers. The callers render their statements once, not on each
// read or identity refresh.
func backlinkCatalogRowsSQL(relations, views, functions string) string {
	return `select pg_catalog.md5(pg_catalog.concat_ws(E'\n',
  (select pg_catalog.string_agg(r.rel_name || ' ' || coalesce(r.rel_oid::text || coalesce((
      select pg_catalog.string_agg(' ' || col || ' ' || coalesce((select a.xmin::text || ' ' || a.atttypid::text
        from pg_catalog.pg_attribute a where a.attrelid = r.rel_oid and a.attname = col and a.attnum > 0 and not a.attisdropped), 'missing'), '' order by col collate "C")
      from pg_catalog.unnest(r.rel_columns) col), ''), 'missing'), E'\n' order by r.rel_name collate "C")
   from (select pg_catalog.split_part(e, ':', 1) as rel_name, pg_catalog.string_to_array(pg_catalog.split_part(e, ':', 2), ',') as rel_columns,
           pg_catalog.to_regclass('public.' || pg_catalog.quote_ident(pg_catalog.split_part(e, ':', 1)))::oid as rel_oid
         from pg_catalog.unnest(` + relations + `::text[]) e) r),
  (select pg_catalog.string_agg(v.view_name || ' ' || coalesce(v.view_oid::text
      || coalesce((select pg_catalog.string_agg(' ' || a.attnum || ' ' || a.xmin::text, '' order by a.attnum)
                   from pg_catalog.pg_attribute a where a.attrelid = v.view_oid and a.attnum > 0 and not a.attisdropped), '')
      || coalesce((select pg_catalog.string_agg(' rewrite ' || w.oid || ' ' || w.xmin::text, '' order by w.oid)
                   from pg_catalog.pg_rewrite w where w.ev_class = v.view_oid), ''), 'missing'), E'\n' order by v.view_name collate "C")
   from (select n as view_name, pg_catalog.to_regclass('public.' || pg_catalog.quote_ident(n))::oid as view_oid from pg_catalog.unnest(` + views + `::text[]) n) v),
  (select pg_catalog.string_agg(f.fn_name || ' ' || coalesce((select p.oid::text || ' ' || p.xmin::text from pg_catalog.pg_proc p
      where p.oid = pg_catalog.to_regprocedure('public.' || f.fn_name)), 'missing'), E'\n' order by f.fn_name collate "C")
   from pg_catalog.unnest(` + functions + `::text[]) f (fn_name)),
  (select pg_catalog.string_agg(t.oid || ' ' || t.xmin::text || ' ' || coalesce((select p.oid || ' ' || p.xmin::text from pg_catalog.pg_proc p
      where p.oid = t.tgfoid), 'missing'), E'\n' order by t.oid)
   from pg_catalog.pg_trigger t
   where t.tgname like 'issue\_backlink\_mark\_%' and not t.tgisinternal
     and (select c.relnamespace from pg_catalog.pg_class c where c.oid = t.tgrelid) = (select n.oid from pg_catalog.pg_namespace n where n.nspname = 'public')),
  (select 'self ' || p.oid || ' ' || p.xmin::text from pg_catalog.pg_proc p
   where p.oid = pg_catalog.to_regprocedure('public.issue_backlink_count_fingerprint_of(text[], text[], text[])'))))`
}

-- counts= must stay last: the script compares what follows it between two readings.
select concat_ws(' ',
  coalesce((select string_agg('worker=' || a.pid || ':' || coalesce(a.datname, '-') || ':' || replace(coalesce(a.query, ''), ' ', '_'), ' ' order by a.pid)
    from pg_catalog.pg_stat_activity a where a.backend_type = 'autovacuum worker'), 'worker=none'),
  (select string_agg(s.relname || '=' || s.autovacuum_count || '@' || coalesce(to_char(s.last_autovacuum at time zone 'UTC', 'HH24:MI:SS.MS'), '-')
      || '/' || s.autoanalyze_count || '@' || coalesce(to_char(s.last_autoanalyze at time zone 'UTC', 'HH24:MI:SS.MS'), '-'), ' ' order by s.relname)
    from pg_catalog.pg_stat_user_tables s
    where s.schemaname = 'public' and s.relname in ('issue_backlink_count_definitions', 'issue_backlink_mark_queue', 'issue_backlink_count_reports',
      'issue_backlink_counts', 'issue_backlink_issue_marks', 'issue_backlink_count_claims', 'issue_backlink_marks', 'duty_passes')),
  'counts=' || (select coalesce(sum(s.autovacuum_count + s.autoanalyze_count), 0)
    from pg_catalog.pg_stat_user_tables s
    where s.schemaname = 'public' and s.relname in ('issue_backlink_count_definitions', 'issue_backlink_mark_queue', 'issue_backlink_count_reports',
      'issue_backlink_counts', 'issue_backlink_issue_marks', 'issue_backlink_count_claims', 'issue_backlink_marks', 'duty_passes')));

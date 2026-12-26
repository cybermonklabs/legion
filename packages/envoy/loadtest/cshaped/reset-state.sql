select concat_ws(' ',
  'issue_backlink_count_definitions=' || (select count(*) from public.issue_backlink_count_definitions),
  'issue_backlink_mark_queue=' || (select count(*) from public.issue_backlink_mark_queue),
  'issue_backlink_count_reports=' || (select count(*) from public.issue_backlink_count_reports),
  'issue_backlink_counts=' || (select count(*) from public.issue_backlink_counts),
  'issue_backlink_issue_marks=' || (select count(*) from public.issue_backlink_issue_marks),
  'issue_backlink_count_claims=' || (select count(*) from public.issue_backlink_count_claims),
  'issue_backlink_marks=' || (select count(*) from public.issue_backlink_marks),
  'duty_passes_of_the_sweep=' || (select count(*) from public.duty_passes p where p.lease = 'backlink-count-sweep' or p.lease like 'backlink-count-sweep/%'),
  'definition=' || coalesce((select string_agg(d.id
      || '{registered_at=' || to_char(d.registered_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"')
      || ',fill_started_at=' || coalesce(to_char(d.fill_started_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), 'none')
      || ',fill_ended_at=' || coalesce(to_char(d.fill_ended_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), 'none')
      || ',first_sweep_started_at=' || coalesce(to_char(d.first_sweep_started_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), 'none')
      || ',last_sweep_ended_at=' || coalesce(to_char(d.last_sweep_ended_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), 'none')
      || '}', ',' order by d.id) from public.issue_backlink_count_definitions d), 'absent'),
  'sweep_lease=' || coalesce((select string_agg(p.lease || '@' || to_char(p.boundary at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"')
      || '/' || p.period_ns, ',' order by p.lease)
    from public.duty_passes p where p.lease = 'backlink-count-sweep' or p.lease like 'backlink-count-sweep/%'), 'absent'));

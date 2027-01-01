\pset tuples_only on
\pset format unaligned
\pset fieldsep ' | '
set max_parallel_workers_per_gather = 4;
create temp table z_b as select v.kind, v.body_from, v.event_seq, (v.ended_at is not null and v.ended_at < 'infinity') as ended, length(v.search) as words, (select count(*) from unnest(v.search) u where u.positions is null) as bare, pg_column_size(v.search) as size, v.spec_artifact_id is not null as spec, v.started_at from public.search_text_versions v where abs(hashtext(v.kind || ' ' || v.id || ' ' || v.event_seq)) % 40 = 0;
select 'BARE', kind, body_from, 'spec', spec, 'versions', count(*), 'all words with places', count(*) filter (where bare = 0), 'no word with places', count(*) filter (where bare = words), 'some', count(*) filter (where bare > 0 and bare < words), 'words', round(avg(words)), 'of them without', round(avg(bare)), 'size', round(avg(size)) from z_b group by kind, body_from, spec order by kind, body_from, spec;
select 'BARE', kind, case when bare = 0 then 'whole' when bare = words then 'bare' else 'mixed' end as sort, 'versions', count(*), 'ended', count(*) filter (where ended), 'middle words', percentile_disc(.5) within group (order by words), 'first and last start', min(started_at)::date, max(started_at)::date, 'middle event_seq', percentile_disc(.5) within group (order by event_seq) from z_b group by 1, 2, 3 order by 2, 3;

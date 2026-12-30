set maintenance_work_mem = '2GB';
set max_parallel_maintenance_workers = 4;

create table public.search_text_versions_ended (
  like public.search_text_versions including defaults including constraints including storage including compression,
  ended_at timestamptz not null
);

-- ended_at is the smallest start among the later versions of the item: the version stood at each time
-- from started_at on that lies before it.
insert into public.search_text_versions_ended
select v.*, coalesce((select min(l.started_at) from public.search_text_versions l
                       where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq), 'infinity')
  from public.search_text_versions v;

alter table public.search_text_versions_ended add primary key (kind, id, event_seq);
create index on public.search_text_versions_ended (kind, id, started_at) include (event_seq);
create index on public.search_text_versions_ended using gin (search) with (fastupdate = off);
analyze public.search_text_versions_ended;

reset maintenance_work_mem;
reset max_parallel_maintenance_workers;

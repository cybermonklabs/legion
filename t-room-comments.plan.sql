-- t-room-comments: for each search whose matching texts move from asks to comments, the comments that stand in its own scope and do not match it. Reads only.
/*
beside nothing: it only reads
*/
\pset pager off
\pset tuples_only on
\pset format unaligned
\pset fieldsep ' '
\connect z_base_Rt
select 'ADDED', count(*) from corpus.added;
with asked (n, project, cut, matching, moves) as (values
  (6, 'SOMUVO', '2026-11-24T13:40:47.812227Z'::timestamptz, 986, 0),
  (11, 'SOMUVO', '2026-11-24T13:40:26.812227Z'::timestamptz, 1006, 0),
  (22, 'SOMUVO', '2026-11-24T13:35:45.812227Z'::timestamptz, 28, 5),
  (27, 'SOMUVO', '2026-11-24T13:39:57.812227Z'::timestamptz, 39, 3),
  (33, 'SOMUVO', '2026-11-24T09:35:18.812227Z'::timestamptz, 37, 10),
  (35, 'SOMUVO', '2026-11-24T13:36:55.812227Z'::timestamptz, 8120, 1263),
  (48, 'LOBOGU', '2026-11-24T13:36:58.812227Z'::timestamptz, 1, 1),
  (87, 'LOBOGU', '2026-11-24T13:38:35.812227Z'::timestamptz, 63, 11),
  (92, 'SOMUVO', '2026-11-24T13:38:03.812227Z'::timestamptz, 1294, 0),
  (93, 'SOMUVO', '2026-11-24T13:40:29.812227Z'::timestamptz, 457, 32),
  (98, 'SOMUVO', '2026-11-24T13:36:48.812227Z'::timestamptz, 25, 10),
  (103, 'SOMUVO', '2026-11-24T13:35:34.812227Z'::timestamptz, 293, 35),
  (112, 'SOMUVO', '2026-11-24T13:37:29.812227Z'::timestamptz, 137, 19),
  (128, 'SOMUVO', '2026-11-23T13:41:25.812227Z'::timestamptz, 26, 4),
  (129, 'SOMUVO', '2026-11-23T13:41:25.812227Z'::timestamptz, 26, 4),
  (130, 'SOMUVO', '2026-11-23T13:41:25.812227Z'::timestamptz, 26, 4),
  (131, 'SOMUVO', '2026-11-23T13:41:25.812227Z'::timestamptz, 26, 4),
  (132, 'SOMUVO', '2026-11-23T13:41:25.812227Z'::timestamptz, 26, 4),
  (133, 'SOMUVO', '2026-11-23T13:41:25.812227Z'::timestamptz, 26, 4))
select 'ROOM', a.n, a.project = '' as every_project, c.standing, a.matching, c.standing - c.added - a.matching as free, a.moves, case when c.standing - c.added - a.matching >= a.moves then 'ENOUGH' else 'TOO FEW' end
from asked a cross join lateral (select count(*) as standing, count(x.id) as added from public.search_text_versions s left join corpus.added x on x.id::text = s.id
  where s.kind = 'comment' and s.started_at <= a.cut and (a.project = '' or s.project_key = a.project)
  and not exists (select from public.search_text_versions n where n.kind = s.kind and n.id = s.id and n.event_seq > s.event_seq and n.started_at <= a.cut) and not (s.kind = 'issue' and exists (select from public.search_text_versions_spec p where p.id = s.id)) and not (s.kind = 'comment' and exists (select from public.comments x where x.id = s.id::uuid and x.deleted_at is not null)) and not (s.kind = 'message' and exists (select from public.messages x where x.id = s.id::uuid and x.deleted_at is not null))) c order by a.n;
select 'ROOM is over';

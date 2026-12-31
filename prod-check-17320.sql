-- Does pull request #17320 (INFRA-4896) work in production? Read-only. It selects no query words.
-- Run: psql <read login> -v since='<UTC time>' -v until='<UTC time>' -f prod-check-17320.sql
-- Never beside the rebuild or an update. If a window ends at the limit, read it one day at a time.
-- The ids in its output stay out of comments, logs and pull requests.
\set ON_ERROR_STOP on
begin transaction read only;
set local statement_timeout = '30s';
set local lock_timeout = '1s';
with step as (
  select r.id, r.searched_at, r.status, r.http_status, r.total, r.broadened, r.degraded, r.fallback_reason,
         r.caller_kind, r.filters ? 'author' as by_author, b.read_us, b.outcome, b.path
    from public.search_records r
    cross join lateral (
      select (s.step->>'us')::bigint as read_us, s.step->>'outcome' as outcome, s.step->>'path' as path
        from jsonb_array_elements(r.steps) with ordinality as s(step, place)
       where s.step->>'name' = 'bm25_read'
       order by s.place limit 1) b
   where r.searched_at >= :'since' and r.searched_at < :'until' and not r.keywords_only
), sorted as (
  select *, case
      when status = 'ok' and total = 0 and read_us >= 7000000 then 'A empty after a long read'
      when outcome = 'timed_out' and http_status = 503 then 'C read out of time, 503'
      when outcome = 'timed_out' and degraded = 'meaning_timeout' then 'D read out of time, marked'
      when outcome = 'timed_out' then 'E read out of time, other'
      when status = 'ok' and broadened and total > 0 and read_us >= 7500000 then 'B found after a long read'
      else 'F all other' end as class
    from step)
select class, count(*) as searches, round(min(read_us) / 1e6, 1) as shortest_s, round(max(read_us) / 1e6, 1) as longest_s,
       case when class ~ '^[AE]' then array_agg(id order by searched_at) end as ids
  from sorted group by class order by class;
commit;

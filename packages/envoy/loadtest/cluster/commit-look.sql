-- How long commits take on this PostgreSQL's volume while the look itself writes at the load's own rate. It runs in the
-- database postgres, and its tables go at the end: dropping a database would force a checkpoint right before the load.
--   psql -X -q -At -v ON_ERROR_STOP=1 -v seconds=180 -v per_second=10 -v kib=100 -v p99_ms=50 -v max_ms=250 -f commit-look.sql
-- It prints one line of JSON. Its "start" says whether the load may start: enough commits, and p99 and slowest within their bounds.
set statement_timeout = 0;
set synchronous_commit = on;
set client_min_messages = warning;
drop table if exists commit_look, commit_look_load;
create table commit_look (at timestamptz not null, ms double precision not null);
create table commit_look_load (body text not null);
alter table commit_look_load alter column body set storage external;
select pg_current_wal_lsn() as wal_from \gset
select set_config('look.seconds', :'seconds', false), set_config('look.per_second', :'per_second', false), set_config('look.kib', :'kib', false) \g /dev/null
do $$
declare
  ends timestamptz := clock_timestamp() + make_interval(secs => current_setting('look.seconds')::double precision);
  every double precision := 1 / current_setting('look.per_second')::double precision;
  body text := (select string_agg(md5(random()::text), '') from generate_series(1, current_setting('look.kib')::int * 32));
  began timestamptz;
  before timestamptz;
  took double precision;
begin
  commit;
  while clock_timestamp() < ends loop
    began := clock_timestamp();
    if took is not null then
      insert into commit_look values (before, took);
    end if;
    insert into commit_look_load values (body);
    before := clock_timestamp();
    commit;
    took := extract(epoch from clock_timestamp() - before) * 1000;
    perform pg_sleep(greatest(0, every - extract(epoch from clock_timestamp() - began)));
  end loop;
  insert into commit_look values (before, took);
end $$;
select json_build_object(
  'from', min(at), 'to', max(at), 'commits', count(*),
  'p50_ms', round((percentile_disc(0.5) within group (order by ms))::numeric, 2),
  'p99_ms', round((percentile_disc(0.99) within group (order by ms))::numeric, 2),
  'slowest_ms', round(max(ms)::numeric, 2),
  'over_100_ms', count(*) filter (where ms > 100),
  'wal_mb_per_s', round(pg_wal_lsn_diff(pg_current_wal_lsn(), :'wal_from') / 1e6 / greatest(extract(epoch from max(at) - min(at)), 1), 2),
  'bound_p99_ms', :p99_ms, 'bound_slowest_ms', :max_ms,
  'start', count(*) >= 0.5 * :seconds * :per_second
    and percentile_disc(0.99) within group (order by ms) <= :p99_ms and max(ms) <= :max_ms)
from commit_look;
drop table commit_look, commit_look_load;

-- The readings of cb-word-index's probe (job.sh, INFRA7302_WI_PROBE), as functions of this session
-- alone. Where psql sets :reading (before or after) it prints one JSON line, phase :phase's reading;
-- the sampler feeds this file to one session and then a pg_temp.wi_sample call every 5 s. Each
-- file or view that cannot be read is recorded with its error as a gap.
\set ON_ERROR_STOP on

create function pg_temp.wi_read(path text, keep text default null) returns json language plpgsql as $$
declare
  body text;
begin
  body := pg_read_file(path);
  if keep is not null then
    select string_agg(line, e'\n') into body from regexp_split_to_table(body, e'\n') as line where line ~ keep;
  end if;
  return json_build_object('text', body);
exception when others then
  return json_build_object('gap', sqlerrm);
end $$;

-- The sidecar's cgroup (v2, and v1's files where the node has no v2), the node's CPU lines,
-- load and CPU pressure, and the CPUs this backend may run on.
create function pg_temp.wi_files() returns json language sql as $$
  select json_object_agg(path, pg_temp.wi_read(path, keep) order by n)
    from (values
      (1, '/sys/fs/cgroup/cpu.stat', null),
      (2, '/sys/fs/cgroup/cpu.pressure', null),
      (3, '/sys/fs/cgroup/cpu.max', null),
      (4, '/sys/fs/cgroup/memory.current', null),
      (5, '/sys/fs/cgroup/cpu/cpu.stat', null),
      (6, '/sys/fs/cgroup/cpuacct/cpuacct.usage', null),
      (7, '/sys/fs/cgroup/memory/memory.usage_in_bytes', null),
      (8, '/proc/stat', '^cpu'),
      (9, '/proc/loadavg', null),
      (10, '/proc/pressure/cpu', null),
      (11, '/proc/self/status', '^Cpus_allowed_list')) as f(n, path, keep)
$$;

create function pg_temp.wi_rows(query text) returns json language plpgsql as $$
declare
  result json;
begin
  execute format('select coalesce(json_agg(row_to_json(r)), ''[]'') from (%s) r', query) into result;
  return result;
exception when others then
  return json_build_object('gap', sqlerrm);
end $$;

create function pg_temp.wi_stats() returns json language sql as $$
  select json_build_object(
    'database', pg_temp.wi_rows('select * from pg_stat_database where datname = current_database()'),
    'io', pg_temp.wi_rows('select * from pg_stat_io'),
    'checkpointer', pg_temp.wi_rows('select * from pg_stat_checkpointer'),
    'bgwriter', pg_temp.wi_rows('select * from pg_stat_bgwriter'),
    'tables', pg_temp.wi_rows('select * from pg_stat_user_tables'))
$$;

-- wi_calibrate times a statement that reads no buffer and writes no temporary file (its set
-- function runs in the target list, so nothing is materialized) $1 times, each with this
-- backend's time on a CPU and waiting for one over the run (/proc/self/schedstat).
create function pg_temp.wi_calibrate(runs int) returns json language plpgsql as $$
declare
  timed json[] := '{}';
  started timestamptz;
  took interval;
  stat_before text;
  stat_after text;
  gap text;
  counted bigint;
begin
  perform set_config('jit', 'off', true);
  perform set_config('max_parallel_workers_per_gather', '0', true);
  for run in 1..runs loop
    begin
      stat_before := pg_read_file('/proc/self/schedstat');
    exception when others then
      stat_before := null;
      gap := sqlerrm;
    end;
    started := clock_timestamp();
    select count(*) into counted from (select generate_series(1, 5000000)) as s;
    took := clock_timestamp() - started;
    begin
      stat_after := pg_read_file('/proc/self/schedstat');
    exception when others then
      stat_after := null;
      gap := sqlerrm;
    end;
    timed := timed || json_build_object('ms', extract(epoch from took) * 1000, 'schedstat_before', stat_before, 'schedstat_after', stat_after);
  end loop;
  return json_build_object('statement', 'select count(*) from (select generate_series(1, 5000000)) as s',
    'runs', array_to_json(timed), 'schedstat_gap', gap);
end $$;

-- wi_settle waits up to $1 seconds for every other client backend of this database to leave, so a
-- phase's last statements' counts are flushed, and answers how many stayed.
create function pg_temp.wi_settle(seconds int) returns int language plpgsql as $$
declare
  deadline timestamptz := clock_timestamp() + make_interval(secs => seconds);
  others int;
begin
  loop
    perform pg_stat_clear_snapshot();
    select count(*) into others from pg_stat_activity
     where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid();
    exit when others = 0 or clock_timestamp() >= deadline;
    perform pg_sleep(0.1);
  end loop;
  perform pg_stat_clear_snapshot();
  return others;
end $$;

-- wi_reading is phase $1's reading $2: before a phase the calibration and then the files and the
-- counts; after it the files and the counts and then the calibration, so the counts' deltas hold
-- the phase alone.
create function pg_temp.wi_reading(phase text, moment text) returns json language plpgsql as $$
declare
  calibration json;
  files json;
  stats json;
  others int;
  read_at timestamptz;
begin
  if moment = 'before' then
    calibration := pg_temp.wi_calibrate(5);
  else
    others := pg_temp.wi_settle(30);
  end if;
  read_at := clock_timestamp();
  files := pg_temp.wi_files();
  stats := pg_temp.wi_stats();
  if moment = 'after' then
    calibration := pg_temp.wi_calibrate(5);
  end if;
  return json_build_object('kind', 'reading', 'phase', phase, 'at', moment, 'read_at', read_at,
    'database', current_database(), 'other_client_backends', others,
    'calibration', calibration, 'files', files, 'stats', stats);
end $$;

create function pg_temp.wi_sample(phase text) returns json language sql as $$
  select json_build_object('kind', 'sample', 'phase', phase, 'read_at', clock_timestamp(),
    'autovacuum', (select coalesce(json_agg(json_build_object('pid', pid, 'datname', datname, 'query', query,
                     'state', state, 'xact_start', xact_start) order by pid), '[]')
                     from pg_stat_activity where backend_type = 'autovacuum worker'),
    'active', (select coalesce(json_object_agg(backend, n), '{}')
                 from (select backend_type || coalesce(' in ' || datname, '') as backend, count(*) as n
                         from pg_stat_activity where state = 'active' and pid <> pg_backend_pid() group by 1) as a),
    'files', pg_temp.wi_files())
$$;

\if :{?reading}
select pg_temp.wi_reading(:'phase', :'reading');
\endif

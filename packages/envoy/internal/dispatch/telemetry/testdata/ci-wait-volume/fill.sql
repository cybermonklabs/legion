INSERT INTO events.pull_request_credit_events (project,event_id,issued_at,repo,number,to_issue,written_at)
SELECT concat('P',toString(number % 20)),1000000+number,toDateTime64('2026-12-10 09:00:00',3,'UTC'),concat('zz/noise-repository-',toString(number % 50)),10000+number,concat('P',toString(number % 20),'-',toString(10000+number)),toDateTime64('2026-12-10 09:00:00',3,'UTC')
FROM numbers(20000) SETTINGS max_block_size = 262144, max_insert_block_size = 262144, min_insert_block_size_rows = 262144, max_threads = 1;

INSERT INTO events.pull_request_head_events (repository,number,fact_key,head_sha,received_at)
SELECT concat('zz/noise-repository-',toString(number % 50)),10000+number % 20000,concat('noise-',toString(number)),leftPad(toString(number),40,'0'),toDateTime64('2026-12-10 09:00:00',3,'UTC')
FROM numbers(1000000) SETTINGS max_block_size = 262144, max_insert_block_size = 262144, min_insert_block_size_rows = 262144, max_threads = 1;

ALTER TABLE events.ci_jobs_by_head MODIFY SETTING max_compress_block_size = 65536;

INSERT INTO events.ci_jobs_by_head (repository,head_sha,job_id,run_id,run_attempt,action_rank,status,conclusion,name,created_at,started_at,completed_at,received_at)
SELECT if(number % 50 = 0, 'a/target', concat('zz/noise-repository-',toString(number % 50))),leftPad(toString(number % 1000000),40,'0'),number+1,number+1,1,4,'completed','success','noise',toDateTime64('2026-12-10 09:00:00',3,'UTC'),toDateTime64('2026-12-10 09:01:00',3,'UTC'),toDateTime64('2026-12-10 09:02:00',3,'UTC'),toDateTime64('2026-12-10 09:02:00',3,'UTC')
FROM numbers(2000000) SETTINGS max_block_size = 262144, max_insert_block_size = 262144, min_insert_block_size_rows = 262144, max_threads = 1;

ALTER TABLE events.ci_jobs_by_head RESET SETTING max_compress_block_size;

ALTER TABLE events.ci_runs_by_head MODIFY SETTING max_compress_block_size = 65536;

INSERT INTO events.ci_runs_by_head (repository,head_sha,run_id,run_attempt,action_rank,status,conclusion,name,created_at,run_started_at,updated_at,received_at)
SELECT if(number % 50 = 0, 'a/target', concat('zz/noise-repository-',toString(number % 50))),leftPad(toString(number),40,'0'),number+1,1,3,'completed','success','noise',toDateTime64('2026-12-10 09:00:00',3,'UTC'),toDateTime64('2026-12-10 09:01:00',3,'UTC'),toDateTime64('2026-12-10 09:02:00',3,'UTC'),toDateTime64('2026-12-10 09:02:00',3,'UTC')
FROM numbers(500000) SETTINGS max_block_size = 262144, max_insert_block_size = 262144, min_insert_block_size_rows = 262144, max_threads = 1;

ALTER TABLE events.ci_runs_by_head RESET SETTING max_compress_block_size;

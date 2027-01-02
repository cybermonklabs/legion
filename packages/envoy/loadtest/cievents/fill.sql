-- Fills Dispatch's tables as they stand after an outage of half a day: a receipt for each lost copy, and
-- the rows that the CI intake reads beside them. psql variables: epoch, the copy stream's creation in
-- Unix microseconds, and receipts, how many copies were lost. `ci-webhook-replay answers` names the
-- object of each receipt by the same rule (answerObjectAt).
\set ON_ERROR_STOP on
-- The triggers of these old rows would each judge a pull request again.
set session_replication_role = replica;
insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
    raw_seq, received_at, receipt_seq, raw_stream)
select case when head % 8 = 7 then 'ci-events/other' else 'ci-events/repo' end, case when head % 8 = 7 then 2 else 1 end,
    lpad(to_hex(3238002688::bigint + head), 40, '0'),
    case when slot = 0 then 'workflow_run' when slot < 9 then 'check_suite' when slot % 2 = 1 then 'check_run' else 'workflow_job' end,
    1000000000::bigint + i - case when slot > 9 and slot % 2 = 0 then 1 else 0 end, '', case when slot = 0 then 1 else 0 end,
    'lost-' || i, :epoch, i + 1, now() - interval '1 hour', i + 1, 'ENVOY_CI_COPIES'
from (select i, i / 250 as head, i % 250 as slot from generate_series(0, :receipts - 1) as i) o;

insert into applied_deliveries (delivery_id, effect) select 'old-' || i, 'ci_check_run' from generate_series(1, 484000) as i;

insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status, conclusion,
    html_url, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
select 1000 + i, 1, 'ci-events/repo', lpad(to_hex(3489660928::bigint + i / 100), 40, '0'), 'job', 15368, 'github-actions',
    1000 + i / 10, 'completed', 'success', 'https://github.com/', now(), now(), 1, 1, 'old-' || i
from generate_series(1, 400000) as i;

insert into ci_workflow_jobs (job_id, repo, head_sha, run_id, run_attempt, status, conclusion, first_stored_at, last_message_at,
    stream_seq, stream_epoch, delivery)
select 1000 + i, 'ci-events/repo', lpad(to_hex(3489660928::bigint + i / 100), 40, '0'), 1000 + i / 10, 1, 'completed', 'success',
    now(), now(), 1, 1, 'old-' || i
from generate_series(1, 400000) as i;

insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status, conclusion, latest_check_runs_count,
    lists_pull_request, updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
select 1000 + i, 1, 'ci-events/repo', lpad(to_hex(3489660928::bigint + i / 10), 40, '0'), 15368, 'github-actions', 'completed', 'success',
    10, true, now(), now(), now(), 1, 1, 'old-' || i
from generate_series(0, 40000) as i;

insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, conclusion, run_started_at,
    updated_at, first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
select 1000 + i, 1, 1000 + i, 'ci-events/repo', lpad(to_hex(3489660928::bigint + i / 10), 40, '0'), '.github/workflows/ci.yaml',
    'pull_request', 'completed', 'success', now(), now(), now(), now(), 1, 1, 'old-' || i
from generate_series(0, 40000) as i;

-- Most heads of an outage are superseded before the recovery reads them, so one in twenty is still open.
insert into pull_request_heads (repo, number, head_sha, state, event_at)
select case when head % 8 = 7 then 'ci-events/other' else 'ci-events/repo' end, head + 1,
    lpad(to_hex(3238002688::bigint + head), 40, '0'), case when head % 20 = 0 then 'open' else 'closed' end, now()
from generate_series(0, :receipts / 250) as head;
insert into pull_request_heads (repo, number, head_sha, state, event_at)
select 'ci-events/repo', 1000000 + i, lpad(to_hex(3758096384::bigint + i), 40, '0'), case when i <= 3400 then 'open' else 'closed' end, now()
from generate_series(1, 54400) as i;

analyze ci_receipt_debts;
analyze applied_deliveries;
analyze ci_check_runs;
analyze ci_workflow_jobs;
analyze ci_check_suites;
analyze ci_workflow_runs;
analyze pull_request_heads;

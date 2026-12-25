-- Each staging keeps the tester that started it, so a restart tests the same commit under that
-- tester (INFRA-7964, plan task t-build-tester). Every earlier staging was the GitHub tester's.
alter table merge_bot_stagings add column tester text not null default 'github';
alter table merge_bot_stagings add constraint merge_bot_stagings_tester check (tester in ('github', 'build')) not valid;
alter table merge_bot_stagings validate constraint merge_bot_stagings_tester;

-- The build-service tester's journal: one insert-only row per event. Before each create it
-- holds the Job's name and run token; then the manager UID from the create's answer, the worker
-- copy's UID, Dispatch's witness of each pod and its end, each loss, each delete Dispatch sent,
-- and each delete it refused (R18). A refusal can name no staging.
create table merge_bot_build_journal (
    id bigint generated always as identity primary key,
    repo text not null,
    staging uuid,
    push integer,
    kind text not null check (kind in (
        'job_intent', 'job_created', 'job_create_unknown', 'job_admitted', 'job_worker', 'worker_watch',
        'pod_seen', 'pod_end', 'job_lost', 'job_deleted', 'refusal', 'result', 'evidence'
    )),
    job text not null,
    payload jsonb not null,
    recorded_at timestamptz not null default now()
);

create index merge_bot_build_journal_run on merge_bot_build_journal (repo, staging, push, id);
create index merge_bot_build_journal_job on merge_bot_build_journal (repo, job, id);
-- A staging claim can expire during a worker or manager call. Only the writer of
-- the first intent for a planned Job can submit that Job, even across replicas.
create unique index merge_bot_build_journal_launch_slot on merge_bot_build_journal (
    repo, staging, push, (payload->>'Role'), (coalesce(payload->>'Part', '0'))
) where kind = 'job_intent';

-- A replay may repeat an insert whose commit reached PostgreSQL before its reply was lost.
-- A list and a streamed event can share a resourceVersion and carry different observations.
create unique index merge_bot_build_journal_watch_cursor on merge_bot_build_journal (
    repo, staging, push, job, (coalesce(payload->>'Token', '')), (payload->>'Worker'), (payload->>'WatchResource'),
    (payload#>>'{Watch,version}'), (coalesce(payload#>>'{Watch,snapshot}', 'false')), (coalesce(payload->>'UID', ''))
) where kind = 'worker_watch';

-- Each row is written once: an update or a delete of a journal row is refused.
create function merge_bot_build_journal_append_only() returns trigger language plpgsql as $$
begin
    raise exception 'merge_bot_build_journal is append-only';
end
$$;

create trigger merge_bot_build_journal_append_only
    before update or delete on merge_bot_build_journal
    for each row execute function merge_bot_build_journal_append_only();

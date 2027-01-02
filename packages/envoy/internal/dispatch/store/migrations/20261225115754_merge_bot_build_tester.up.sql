-- replaces: 20261225115754_merge_bot_build_tester.up.sql sha256:2f8d9f8cd396e39393d1d467cf66061059f70bfc5945a7c6ad3ec63822aec3f4
-- Edited before any release ran it (legion-envoy-v76.0.0 holds no copy of this file): the edit adds
-- set local lock_timeout = '500ms', so a try waits at most 500 ms for a lock and holds the reads
-- and writes queued behind its ACCESS EXCLUSIVE request no longer; the runner tries again after
-- its pause. A database that ran the first text holds the same schema.
set local lock_timeout = '500ms';
select from public.search_coverage_counts limit 1;
-- A replacement process must use the same tester for a staging in flight.
alter table merge_bot_stagings add column tester text not null default 'github';
alter table merge_bot_stagings add constraint merge_bot_stagings_tester check (tester in ('github', 'build')) not valid;
grant select (tester) on public.merge_bot_stagings to dispatch_reader;

-- The journal survives a lost response from the build service. A refusal can name no staging.
create table merge_bot_build_journal (
    id bigint generated always as identity primary key,
    repo text not null,
    staging uuid,
    push bigint,
    kind text not null check (kind in (
        'job_intent', 'job_created', 'job_create_unknown', 'job_admitted', 'job_worker',
        'pod_seen', 'pod_end', 'job_lost', 'job_deleted', 'refusal', 'result', 'evidence', 'main_intent'
    )),
    job text not null,
    payload jsonb not null,
    recorded_at timestamptz not null default now()
);

grant select (id, repo, staging, push, kind, job, recorded_at)
    on public.merge_bot_build_journal to dispatch_reader;

create index merge_bot_build_journal_run on merge_bot_build_journal (repo, staging, push, id);
create index merge_bot_build_journal_job on merge_bot_build_journal (repo, job, id);
create unique index merge_bot_build_journal_job_intent
    on merge_bot_build_journal(repo, staging, push, (payload->>'Role'), (coalesce(payload->>'Part', '0')))
    where kind='job_intent';
create unique index merge_bot_build_journal_main_intent
    on merge_bot_build_journal(repo, staging, push)
    where kind='main_intent';

create function merge_bot_build_journal_append_only() returns trigger language plpgsql as $$
begin
    raise exception 'merge_bot_build_journal is append-only';
end
$$;

create trigger merge_bot_build_journal_append_only
    before update or delete on merge_bot_build_journal
    for each row execute function merge_bot_build_journal_append_only();

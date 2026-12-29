-- A later check measurement can explain which earlier measurement it supersedes.
-- Keep the annotation separate so both results and reads before the annotation stay intact.
-- The previous server can keep writing and reading check_results during the rollout.
create table check_result_supersessions (
    later_result_id uuid primary key references check_results (id) on delete cascade,
    earlier_result_id uuid not null references check_results (id) on delete cascade,
    reason text not null,
    earlier_context jsonb not null,
    later_context jsonb not null,
    recorded_by jsonb not null,
    created_at timestamptz not null default now(),
    check (later_result_id <> earlier_result_id)
);

create index check_result_supersessions_earlier on check_result_supersessions (earlier_result_id);

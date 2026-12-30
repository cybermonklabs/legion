-- replaces: 20261125125702_after_merge_states.up.sql sha256:a8befc85b8bc53b6679e2d6f7829ca99018c6492df49baeaeaf04facbd61bd1c
-- replaces: 20261125125702_after_merge_states.up.sql sha256:052b910f1dff9f71554aa536e9f8096eca5b2992d9267b2cbce70f30b43217ef
-- replaces: 20261125125702_after_merge_states.up.sql sha256:05ca4a917f6fbe2495a40ee5c29a5a64dfa2f3ba88018430a3117d859f949d77
-- replaces: 20261125125702_after_merge_states.up.sql sha256:3f542440bbe212e7facf7aed5382ea1d24230fefa0f8b8b1bdba347947542a3c
-- replaces: 20261125125702_after_merge_states.up.sql sha256:6e78f523961a05c2fe511492b86b92ea3962b57cd0aa850fe61400e8475b1b98
-- replaces: 20261125125702_after_merge_states.up.sql sha256:7cf515106ed0e3cb453ea36567684e492b7fa7eb09c340f1917e792a3148809a
-- replaces: 20261125125702_after_merge_states.up.sql sha256:e9ed171d6b68900b0e0aef098749311f430f376d6096b4fee94938420123fb95
-- replaces: 20261125125702_after_merge_states.up.sql sha256:df78c69a04ee06f164d892ad23bb4677ae62c3149d1495a31f878391acbc041d
-- replaces: 20261125125702_after_merge_states.up.sql sha256:f17a7b004113475c1230946f08a8d189451a008013a6c0ead12839a9e50a7195
-- The way back is an image rollback alone. By hand, with no process of this release serving,
-- 20261125125702_after_merge_states.down.sql also takes the schema back: it loses every stored
-- hold, deploy, merge commit, merge time and mark, and it deletes this migration's version row, so
-- the next boot of this release applies this migration again, which then reads each hold from
-- GitHub again, refreshes each merge it must order, and holds no deploy until the next one is
-- recorded. Run that file as it is: it is one statement, so its drops and its delete are one
-- transaction however it is run, and a failure of any part leaves the schema and the version row.
alter table pull_request_heads add column merge_commit_sha text not null default '';
alter table pull_request_heads add column merged_at timestamptz;
alter table delivery_runs add column run_attempt integer;
create index pull_request_heads_merged_head_ref on pull_request_heads (lower(repo), head_ref)
  where state = 'merged';

create table commit_holds (
    repo text not null,
    commit_sha text not null,
    merge_sha text not null,
    holds boolean not null,
    checked_at timestamptz not null,
    primary key (repo, commit_sha, merge_sha)
);

create table deploys (
    id bigserial primary key,
    repo text not null,
    program text not null check (program ~ '^[a-z0-9-]{1,64}$'),
    commit_sha text not null check (commit_sha ~ '^[0-9a-f]{40}$'),
    deployed_at timestamptz not null,
    source text not null check (source in ('delivery_run', 'route')),
    run_id bigint,
    run_attempt integer,
    -- Last source completion observed, which moves even when the same build's deployed_at does not.
    run_completed_at timestamptz,
    url text not null default '',
    recorded_at timestamptz not null default now(),
    recorded_by jsonb not null
);
-- The current deploy of each program of a repository: its newest row first.
create index deploys_newest on deploys (repo, program, deployed_at desc, id desc);
-- One row per production run of the delivery timeline, which a re-run of that run updates.
create unique index deploys_run on deploys (source, run_id) where run_id is not null;

alter table check_results add column check_subject text not null default '';
alter table check_results add column check_program text not null default '';
create index check_results_live on check_results (check_subject) where check_subject <> '';

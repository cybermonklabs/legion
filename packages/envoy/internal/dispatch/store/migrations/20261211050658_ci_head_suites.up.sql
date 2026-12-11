-- 20261211050658_ci_head_suites.up.sql
--
-- The suites of a head's newest applied CI revision, keyed by GitHub's check-suite id. Unlike
-- checks and statuses, suites are replaced as a set under the head's revision guard, so a newer
-- revision that holds no suites deletes the previous set. An unknown workflow path or run id is
-- '' or 0, and unknown attempts are the JSON array [], never SQL null or JSON null.
--
-- This adds a table without scanning or rewriting an existing row. Its foreign key takes
-- SHARE ROW EXCLUSIVE on ci_heads for the catalog write; deleting a head then removes its suites
-- with its checks and statuses. The previous release neither reads nor writes ci_head_suites,
-- and an application rollback leaves the table and its migration version in place.
create table ci_head_suites (
    repo text not null,
    head_sha text not null,
    check_suite_id bigint not null,
    workflow_path text not null default '',
    workflow_run_id bigint not null default 0,
    attempts jsonb not null default '[]'::jsonb,
    revision bigint not null,
    primary key (repo, head_sha, check_suite_id),
    foreign key (repo, head_sha) references ci_heads (repo, head_sha) on delete cascade
);

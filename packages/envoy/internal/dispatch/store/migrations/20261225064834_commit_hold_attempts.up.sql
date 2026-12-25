-- 20261225064834_commit_hold_attempts.up.sql
--
-- The last of the seven migrations that store the facts the results reads rest on
-- (20261225064828 says which): the outcome of each failed attempt at a results read's missing
-- merge-hold pair. It adds:
--
--   commit_hold_attempts one row per failed attempt (attempt, its own id): the pair it read
--                        (repo, commit_sha, merge_sha), how it failed (kind, cause) and when it
--                        ended (ended_at). A request that waited on the attempt reads its
--                        failure here even after another caller has taken the pair's hold.
--   commit_hold_attempts_ended_at
--                        the rows by time, which the next failure's write deletes past ten
--                        minutes.
--
-- The table is new and starts empty, so the statements take no lock on an existing relation. No
-- earlier build reads or writes it: an image rollback leaves it in place, unread. The .down.sql
-- drops it.
create table commit_hold_attempts (
    attempt uuid primary key,
    repo text not null check (repo = lower(repo)),
    commit_sha text not null,
    merge_sha text not null,
    kind text not null,
    cause text not null,
    ended_at timestamptz not null
);

create index commit_hold_attempts_ended_at on commit_hold_attempts (ended_at);

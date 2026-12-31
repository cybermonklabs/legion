-- Record how many other projects a related-item check left out because their vectors were moving.
--
-- The check of a question also reads the answered questions of the other projects. While the vectors
-- of one of them move into or out of its partition of meaning_vectors, the check leaves out that
-- project and offers what the others hold. cross_project_left_out counts the projects that it left
-- out, 0 where it read each of them. It is null where the check read no other project or dropped
-- what it found there (cross_project_dropped, migration 20261223070300).
--
-- The release before names each column that it inserts, so it writes null.
set local lock_timeout = '3s';

alter table related_checks
    -- A count of projects, as related_count beside it is integer.
    -- squawk-ignore prefer-bigint-over-int
    add column cross_project_left_out integer;
grant select (cross_project_left_out) on related_checks to dispatch_reader;

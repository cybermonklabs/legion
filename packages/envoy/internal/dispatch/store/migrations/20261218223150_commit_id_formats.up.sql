-- 20261218223150_commit_id_formats.up.sql — the six commit checks take a full commit id of either
-- object format Legion works: 40 lower-case hex digits (SHA-1) or 64 (SHA-256).
--
-- Each check is replaced under its own name, with commitid.Pattern written out
-- (packages/envoy/commitid, generated from packages/contracts' COMMIT_ID); store's
-- TestEveryPredicateCheckAgreesWithItsGoCode holds each to commitid.Valid with rows built from
-- commitid.Formats().
--
-- Each alter is catalog-only: drop without cascade and add check not valid. No stored row is
-- scanned, and ACCESS EXCLUSIVE on each table lasts only for its catalog write under the runner's
-- lock_timeout. The replaced checks are narrower, so every stored row and every row the release
-- before writes, all of them 40 digits, meets the new check, and no later validation is needed.
-- Rolling back past this migration is an image rollback alone while no row holds a 64-digit id.
alter table check_results
    -- squawk-ignore ban-drop-constraint
    drop constraint check_results_commit_sha_check,
    add constraint check_results_commit_sha_check
        check (commit_sha ~ '^(?:[0-9a-f]{64}|[0-9a-f]{40})$') not valid;

alter table spec_check_results
    -- squawk-ignore ban-drop-constraint
    drop constraint spec_check_results_commit_sha_check,
    add constraint spec_check_results_commit_sha_check
        check (commit_sha ~ '^(?:[0-9a-f]{64}|[0-9a-f]{40})$') not valid;

alter table deploys
    -- squawk-ignore ban-drop-constraint
    drop constraint deploys_commit_sha_check,
    add constraint deploys_commit_sha_check
        check (commit_sha ~ '^(?:[0-9a-f]{64}|[0-9a-f]{40})$') not valid;

alter table spec_check_run_reads
    -- squawk-ignore ban-drop-constraint
    drop constraint spec_check_run_reads_head_sha_check,
    add constraint spec_check_run_reads_head_sha_check
        check (head_sha ~ '^(?:[0-9a-f]{64}|[0-9a-f]{40})$') not valid;

alter table check_states
    -- squawk-ignore ban-drop-constraint
    drop constraint check_states_head_sha_check,
    add constraint check_states_head_sha_check
        check (head_sha ~ '^(?:[0-9a-f]{64}|[0-9a-f]{40})$') not valid;

alter table check_state_sets
    -- squawk-ignore ban-drop-constraint
    drop constraint check_state_sets_head_sha_check,
    add constraint check_state_sets_head_sha_check
        check (head_sha ~ '^(?:[0-9a-f]{64}|[0-9a-f]{40})$') not valid;

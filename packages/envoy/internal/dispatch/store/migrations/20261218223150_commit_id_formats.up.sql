-- 20261218223150_commit_id_formats.up.sql — the six commit checks take a full commit id of either
-- object format Legion works: 40 lower-case hex digits (SHA-1) or 64 (SHA-256).
--
-- Each check is replaced under its own name, with commitid.Pattern written out
-- (packages/envoy/commitid, generated from packages/contracts' COMMIT_ID); store's
-- TestEveryPredicateCheckAgreesWithItsGoCode holds each to commitid.Valid.
--
-- Each alter is catalog-only: drop without cascade and add check not valid. No stored row is
-- scanned, and ACCESS EXCLUSIVE on each table lasts only for its catalog write under the runner's
-- lock_timeout. Each replaced check is narrower, or, for check_states and check_state_sets, which
-- 20261217175329_check_states_sha256_heads widened, takes the same ids spelled another way, so every
-- stored row and every row the release before writes meets the new check, and no later validation
-- is needed. Rolling back past this migration is an image rollback alone while no row of the other
-- four tables holds a 64-digit id.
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

-- 20261228073611_pull_request_heads_task_verification.up.sql
--
-- The head repository and author evidence of a task's original pull request
-- (workflowstore's taskPullRepositoryProof and ReadTaskPullHead read it; delivery's upsertHeadQuery
-- writes it):
--
--   verified_head_repository      the head repository a head write verified.
--   verified_repository_head_sha  the head commit that verification read.
--   verified_repository_event_at  the event time of that head.
--   pull_request_author           the pull request's author, as the first write that named one
--                                 stored it.
--
-- 20261225050738_workflow_task_pull_requests added these columns first. That migration is dated
-- before 20261225111033_pull_request_heads_commit_keys, which the change base already holds, so a
-- database that took the base first added them after read_inputs_digest while a new database added
-- them before commit_keys_head, and the two orders left pull_request_heads with different column
-- orders (TestTheAddedAndMergedMigrationsAgreeInBothOrders). Dated after every migration of the
-- base, they come last in both orders.
--
-- Nullable columns with no default and no constraint are a catalog change that rewrites no row.
alter table pull_request_heads
    add column verified_head_repository text,
    add column verified_repository_head_sha text,
    add column verified_repository_event_at timestamptz,
    add column pull_request_author text;

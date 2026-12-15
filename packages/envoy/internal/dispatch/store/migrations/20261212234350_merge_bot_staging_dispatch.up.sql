-- Record when the merge bot claimed a staging push's CI dispatch in dispatch CI mode
-- (DISPATCH_MERGE_BOT_CI=dispatch). mergebotstore.Store.ClaimStagingDispatch sets it once, in
-- database time, before the bot sends the workflow_dispatch of ci.yaml with merge-bot-staging,
-- so a restarted bot does not send a second dispatch for the same push. An unanswered request
-- remains ambiguous: a run may have started even when no run ID was recorded.
-- Store.RefuseStagingDispatch clears it after GitHub's definite refusal, which started no run.
-- Rollout: add a nullable column before the dispatch writer runs. Production stays off/print
-- until cutover approval.
alter table merge_bot_staging_pushes add column dispatch_started_at timestamptz;

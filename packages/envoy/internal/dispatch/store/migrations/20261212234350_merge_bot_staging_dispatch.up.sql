-- Record when the merge bot claimed a staging push's CI dispatch in dispatch CI mode
-- (DISPATCH_MERGE_BOT_CI=dispatch). mergebotstore.Store.ClaimStagingDispatch sets it once, in
-- database time, before the bot sends the workflow_dispatch of ci.yaml with merge-bot-staging,
-- so a restarted bot never sends a second dispatch for the same push; a claim whose run is still
-- unknown after mergebot.StagingRunGrace is a start that produced no run.
-- Store.RefuseStagingDispatch clears it after GitHub's definite refusal, which started no run.
-- Rollout: add a nullable column before the dispatch writer runs. Production stays off/print
-- until cutover approval.
alter table merge_bot_staging_pushes add column dispatch_started_at timestamptz;

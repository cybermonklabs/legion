-- Count GitHub's definite refusals of a staging push's CI dispatch in dispatch CI mode, with
-- the latest refusal's text. A refusal (a 4xx answer other than a rate limit) started no run:
-- mergebotstore.Store.RefuseStagingDispatch releases the push's dispatch claim and counts it
-- here, so the bot neither counts it as an outside cancel nor sends without bound. The bot
-- ends the staging stalled, naming the refusal, at mergebot.CISendLimit refusals.
-- Rollout: add a defaulted column before the refusal writer runs. Production stays off/print
-- until cutover approval.
-- squawk-ignore prefer-bigint-over-int
alter table merge_bot_staging_pushes add column dispatch_refusals integer not null default 0;
alter table merge_bot_staging_pushes add column dispatch_refusal text;

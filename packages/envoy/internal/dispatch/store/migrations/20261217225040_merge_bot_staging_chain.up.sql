-- A repository may have up to its chain depth of unended stagings, each after the first built on
-- the staging commit of the one ahead (ahead). The depth is a setting of the server, so the bound
-- lives in mergebotstore's StartStaging under its per-repository advisory lock, and the unique
-- index that allowed one unended staging is replaced by a plain index for the chain's reads.
-- Rollout: the release before reads no ahead and still starts one staging at a time under the
-- same lock; a depth above 1 is set only once every server runs this release.
alter table merge_bot_stagings add column ahead uuid;

-- merge_bot_stagings holds one row per staging, so a plain build and drop hold its lock for moments.
-- squawk-ignore require-concurrent-index-creation
create index merge_bot_stagings_unended on merge_bot_stagings (repo, started_at, id) where ended_at is null;

-- squawk-ignore require-concurrent-index-deletion
drop index merge_bot_stagings_in_flight;

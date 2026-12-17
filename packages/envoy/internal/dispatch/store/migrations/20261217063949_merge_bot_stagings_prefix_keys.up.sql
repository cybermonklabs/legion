-- pgmigrate:non-transactional
-- 20261217063949_merge_bot_stagings_prefix_keys.up.sql — the index of each built staging's member
-- prefixes, built concurrently.
--
-- merge_bot_stagings_prefix_keys on merge_bot_stagings (repo, merge_bot_staging_prefix_keys(members))
-- where sha is not null holds what merge_bot_staging_prefixes holds: a staging enters both once its
-- build is stored (merge_bot_index_staging_prefixes fires on the insert or the update of sha), and
-- neither its members nor its sha change after that. The tree check's lookup
-- (mergebotstore.Store.PassedStagingFor) asks it for the stagings of a repository whose prefixes
-- contain one key, `@>`, which btree_gin (20261125125703) lets one GIN index answer with the
-- repository's equality.
--
-- A concurrent build takes SHARE UPDATE EXCLUSIVE on merge_bot_stagings, which no read or write of
-- the table waits on. It is the one statement of this file because pgmigrate admits exactly one
-- concurrent index build in a non-transactional migration. A failed build leaves an INVALID index,
-- which the runner drops concurrently before it builds again (pgmigrate/nontransactional.go). It
-- is a new index read only by this release's lookup; rollback is an image rollback, and the index
-- stays harmless to the release before.
create index concurrently if not exists merge_bot_stagings_prefix_keys
    on merge_bot_stagings using gin (repo, public.merge_bot_staging_prefix_keys(members))
    where sha is not null;

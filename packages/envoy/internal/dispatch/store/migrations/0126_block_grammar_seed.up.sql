-- 0126_block_grammar_seed.up.sql
-- replaces: 0126_block_grammar_seed.up.sql sha256:926f795c7810f4b2c2bddaea27f4cedd490a6c756dcc5c47b6645155828c31c2
-- Owes an index with the block grammar to every comment, ask and issue message already stored
-- whose text holds `#b-`: the texts rebuild-refs indexes (refs.RebuildAll), read with the
-- predicates of 0123-0125's triggers. Those triggers are live by now, so a write that lands while
-- this runs is owed by its trigger, and a row the trigger already wrote keeps its enqueued_at.
-- Reads comments, asks and messages (ACCESS SHARE) and writes only block_grammar_owed.
--
-- A write of a text the seed has already owed still waits until the seed commits, since its trigger
-- meets the `(kind, id)` key the seed has inserted and not yet committed. A writer touching two
-- such texts in the reverse of the seed's order can deadlock with it (`40P01`), which the migration
-- replaces: 0126_block_grammar_seed.up.sql sha256:6cf7238a69c7e93429a50153cb2ed72fb8153a7738a36fa223b22108d9ba6241
-- runner (`internal/pgmigrate`) does not retry. The only table this
-- migration writes is one `0121` creates in the same release, and the rows this migration inserts
-- are new work owed, not a rewrite.
insert into block_grammar_owed (kind, id)
select 'comment', id from comments where body like '%#b-%'
union all
select 'ask', id from asks where question like '%#b-%'
union all
select 'message', id from messages where issue_key is not null and body like '%#b-%'
on conflict (kind, id) do nothing;

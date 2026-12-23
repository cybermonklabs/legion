-- 0128_comments_anchor_block_id_key.up.sql
-- replaces: 0128_comments_anchor_block_id_key.up.sql sha256:14141cff79a149ef53ba6d1b096191286f0278d1b578c02d105a47f93a2a7eba
--
-- comments_anchor_block_id_idx (0023) keys a comment anchor's block id itself, which a B-tree
-- entry cannot hold past 2704 bytes, so a comment fails its write when it is anchored inside a
-- block whose id a browser's edit made that long and that stays that long compressed. It is rebuilt
-- under its name over 0127's block_id_key, as 0127 rebuilds asks_anchor_block_id_idx, keeping its
-- first column, which every read of it leads with. Its own migration, so the transaction holds
-- comments' lock alone (0075's precedent).
--
-- Hashing removes the raw block id's entry-size restriction. The index drop holds `comments`
-- `ACCESS EXCLUSIVE`, so reads and writes wait while the index builds. The rebuild is a plain
-- `create index`, not `concurrently`, which cannot run inside this unmarked migration's transaction
-- (`internal/pgmigrate`). How long the wait lasts under production-scale data is unmeasured, as
-- it is for 0127's rebuilds. It refuses and rewrites no row.
-- replaces: 0128_comments_anchor_block_id_key.up.sql sha256:19554d02192cfee7407c20c4efc61abc4a72890d1e12ce3ec14d3ea26418195b
-- replaces: 0128_comments_anchor_block_id_key.up.sql sha256:23339eff54557d062fffc0ca16003696fb052688f920391a6817b312672d0fe4
drop index comments_anchor_block_id_idx;
create index comments_anchor_block_id_idx
  on comments ((anchor->>'artifact_id'), block_id_key(anchor->>'block_id'))
  where anchor->>'block_id' is not null;

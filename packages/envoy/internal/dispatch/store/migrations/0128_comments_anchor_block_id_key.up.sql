-- replaces: 0128_comments_anchor_block_id_key.up.sql sha256:14141cff79a149ef53ba6d1b096191286f0278d1b578c02d105a47f93a2a7eba
-- replaces: 0128_comments_anchor_block_id_key.up.sql sha256:19554d02192cfee7407c20c4efc61abc4a72890d1e12ce3ec14d3ea26418195b
-- replaces: 0128_comments_anchor_block_id_key.up.sql sha256:23339eff54557d062fffc0ca16003696fb052688f920391a6817b312672d0fe4
drop index comments_anchor_block_id_idx;
create index comments_anchor_block_id_idx
  on comments ((anchor->>'artifact_id'), block_id_key(anchor->>'block_id'))
  where anchor->>'block_id' is not null;

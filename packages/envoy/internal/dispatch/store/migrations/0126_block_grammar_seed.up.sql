-- replaces: 0126_block_grammar_seed.up.sql sha256:926f795c7810f4b2c2bddaea27f4cedd490a6c756dcc5c47b6645155828c31c2
-- replaces: 0126_block_grammar_seed.up.sql sha256:6cf7238a69c7e93429a50153cb2ed72fb8153a7738a36fa223b22108d9ba6241
-- replaces: 0126_block_grammar_seed.up.sql sha256:7bcc0c3a204369c1262174a0d14b91024a202031a43e4c4cb097a691939a8e1d
insert into block_grammar_owed (kind, id)
select 'comment', id from comments where body like '%#b-%'
union all
select 'ask', id from asks where question like '%#b-%'
union all
select 'message', id from messages where issue_key is not null and body like '%#b-%'
on conflict (kind, id) do nothing;

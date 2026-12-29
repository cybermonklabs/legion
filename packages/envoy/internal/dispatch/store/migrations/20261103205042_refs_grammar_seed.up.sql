-- replaces: 20261103205042_refs_grammar_seed.up.sql sha256:b7e0e62840b7d0f659f21f87d7ab0d46d61d03cb93f1d8d19ddfa5b2dff85154
-- replaces: 20261103205042_refs_grammar_seed.up.sql sha256:b834ac9b97f0a29f75285a8035b5f2ff290370351e917366083ffe59fce4bad2
-- replaces: 20261103205042_refs_grammar_seed.up.sql sha256:24119bdc9d4766d8006e6714b8f06bb4b80cbf9fd560da80e8549923a5b3708b
insert into refs_grammar_owed (kind, id)
select 'comment', id from comments
union all
select 'ask', id from asks
union all
select 'message', id from messages where issue_key is not null
union all
select owed.kind, a.id from artifacts a, unnest(array['artifact', 'scope']) as owed(kind)
where exists (select 1 from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
on conflict (kind, id) do nothing;

-- replaces: 20261117025905_refs_forms_seed.up.sql sha256:ec935df9ef135ef5ef45a371cfc324308feaad5ef49944cea01551332782e667
-- replaces: 20261117025905_refs_forms_seed.up.sql sha256:c996b44a49ce179d836a3a27fce7e17be736cf614cf5ce6be868e8a4f6a1b42a
-- replaces: 20261117025905_refs_forms_seed.up.sql sha256:7e00644491e45feb89dc49f57ac5c189302e6ea245c9b8f1ae65428262d26ce0
insert into refs_forms_owed (kind, id)
select 'comment', id from comments
union all
select 'ask', id from asks
union all
select 'message', id from messages where issue_key is not null
union all
select 'artifact', a.id from artifacts a
where exists (select 1 from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
on conflict (kind, id) do nothing;

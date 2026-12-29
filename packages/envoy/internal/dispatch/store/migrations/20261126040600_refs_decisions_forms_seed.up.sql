-- replaces: 20261126040600_refs_decisions_forms_seed.up.sql sha256:690929601415733cdb45bf90c90424491847f7276ced71e568c6984a967574f3
-- replaces: 20261126040600_refs_decisions_forms_seed.up.sql sha256:1f4a0dffa933ed99e6e0aa2da745c1faa6916f0b39ecca821ee44809c02db672
-- replaces: 20261126040600_refs_decisions_forms_seed.up.sql sha256:83ef43a487bf8b64048081dafe895040d3b4971ed6d074701effa4e4ab56f604
-- replaces: 20261126040600_refs_decisions_forms_seed.up.sql sha256:4b610ed8a38528662c69a5d4ac925311b52f1ca4f1def60e27c224dd7d08a6e5
-- kept for one release: decisions-ref-repair
insert into refs_decisions_forms_seed_owed (kind, id)
select 'comment', id from comments
union all
select 'ask', id from asks
union all
select 'message', id from messages where issue_key is not null
union all
select 'artifact', a.id from artifacts a
where exists (select 1 from artifact_versions v where v.artifact_id = a.id and v.markdown is not null)
on conflict (kind, id) do nothing;

-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:2915c466d8cf4094d05071660ca0b9cd58b597fa119c87f7b96f4bcbcb2f35e0
-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:6e999a39fa463b55bf734556b966549191dd97784f6aac6b3566d0eb32995fad
-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:5b7d16ec15cf1ff08186383e517bd0a2c2e1f3db7e0a36664ac873708a298419
-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:c455d64ff97de78f1017a5ce85b7b0cb8d54d6748d0039225bbf8765cb11c848
-- replaces: 20261126040100_refs_forms_decisions_relay_trigger.up.sql sha256:20b8f512a161ed9f6d07999b4dc386b4c4c53487886ace9817ab7f708f9ea18e
-- kept for one release: decisions-ref-repair
create or replace function refs_decisions_forms_relay() returns trigger language plpgsql as $$
begin
  insert into refs_decisions_forms_owed (kind, id)
  select gone.kind, gone.id from gone
  where exists (
    select 1 from artifacts a where gone.kind = 'artifact' and a.id = gone.id
    union all
    select 1 from asks k where gone.kind = 'ask' and k.id = gone.id
    union all
    select 1 from comments c where gone.kind = 'comment' and c.id = gone.id
    union all
    select 1 from messages m where gone.kind = 'message' and m.issue_key is not null and m.id = gone.id
  )
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
-- kept for one release: decisions-ref-repair
create trigger refs_forms_owed_decisions_relay after delete on refs_forms_owed
  referencing old table as gone
  for each statement execute function refs_decisions_forms_relay();

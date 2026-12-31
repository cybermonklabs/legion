-- replaces: 20261211023100_refs_forms_result_relay_trigger.up.sql sha256:3da5722371e425911472e41aa54707d08cda4b26f0ca82b4c58ecd7195b52599
-- replaces: 20261211023100_refs_forms_result_relay_trigger.up.sql sha256:0d2db67f772c34e6dff7eed48ad0b2a5ba62843388d07e9572f4d742efc2b06d
-- replaces: 20261211023100_refs_forms_result_relay_trigger.up.sql sha256:fb90ad49d276e6aae87bdd553acf84630c75168405a631d76794c5d96944b34f
-- replaces: 20261211023100_refs_forms_result_relay_trigger.up.sql sha256:0cda8436d2c45c1a0370197b40ce3106890e4f5415f6bda4cdf862bd42d43276
-- kept for one release: result-forms-ref-repair
create or replace function refs_result_forms_relay() returns trigger language plpgsql as $$
begin
  insert into refs_result_forms_owed (kind, id)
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
create trigger refs_forms_owed_result_relay after delete on refs_forms_owed
  referencing old table as gone
  for each statement execute function refs_result_forms_relay();

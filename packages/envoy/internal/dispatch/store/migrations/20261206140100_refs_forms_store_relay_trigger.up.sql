-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:44f417a0d0ee8b54555f541339ac18c16a27b86253dca24fe3578163d0663e06
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:05ac619f399f213016365f861a54fbc4fa6667a9eb83d2004c8ba5b59120c250
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:4e7c8993d3611a94fc0cecee7073d372e9cb27c351b236e318af253ade7d8fe1
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:0cc8796e0c012655effc2af5fdac1480ad2356172a69a541a05a82f12dbe8176
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:a1e960325d727563e45f84d0c615c7ad3d499437692ef122640151b8ac8a34aa
-- replaces: 20261206140100_refs_forms_store_relay_trigger.up.sql sha256:37daeb3b4858f8a718d4c9b47271a079a3fa311a9ec272c0e4cc22869cebf524
-- kept for one release: store-forms-ref-repair
create or replace function refs_store_forms_relay() returns trigger language plpgsql as $$
begin
  insert into refs_store_forms_owed (kind, id)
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
create trigger refs_forms_owed_store_relay after delete on refs_forms_owed
  referencing old table as gone
  for each statement execute function refs_store_forms_relay();

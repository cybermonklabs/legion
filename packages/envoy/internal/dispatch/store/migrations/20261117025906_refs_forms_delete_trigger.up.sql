-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:d39092aeb5aab1cab0cdb8c07d0ba96b3d8220f4c305657bea339bb08e0ac913
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:ab47fd6045044c969e1b519ce0d1a1a137fe31b9ad5302af1ac54566647d0190
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:80450488d3df474c0c79243070603b5273b54dffde0ae9a5876ceafb78537a81
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:22c4d9d2e911ef6484bdb0ba9504931f8aa95c0395df9cf6fd1d8263d2a2392d
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:c3228fa8c2f995d5380b995133fc8a6213f146c118478c829375886d2ff12aee
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:902332e809c12f6e6ce32866b2c2214a891830a940124420ee532bd9890fbb75
-- replaces: 20261117025906_refs_forms_delete_trigger.up.sql sha256:c62750366a1d8ba061955400d941734a9fa6a15ad5d0dc933a049bfd07b3e938
create or replace function refs_forms_owe_deleted() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct gone.from_kind, gone.from_id::uuid from gone
  where gone.from_kind in ('comment', 'ask', 'message', 'artifact')
    and gone.from_id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger refs_forms_owed_delete after delete on refs
  referencing old table as gone
  for each statement execute function refs_forms_owe_deleted();

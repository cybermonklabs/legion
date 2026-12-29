-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:ff66c0aee9589c0bb3d23b1c1393bea99dba36b74ca57cf62bb0dcb46295cc5f
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:b42d5883071226a43f57cb4bb35f68146cb3516f5d4c70364b659492a6f36865
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:63923418ea70d3158df49d1e16475ad3cf400ab16ec69c5871e61eec8e755a50
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:390c6d6b2d56af6399620ac5396cdf6f9f1aec511e766be131e08000a25206cd
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:00939c278b8aba5648e97fce0a02173a0c38badb50d9cb1526b7258dd1e29443
-- replaces: 20261117025907_block_refs_refs_forms_delete_trigger.up.sql sha256:041a40c4d142bbd3ffe47734ecb6a8309dfeb7d712c637c174bb7e50c2e331dc
create or replace function refs_forms_owe_deleted_block_refs() returns trigger language plpgsql as $$
begin
  insert into refs_forms_owed (kind, id)
  select distinct 'artifact', gone.artifact_id from gone
  where exists (select 1 from artifacts a where a.id = gone.artifact_id)
  on conflict (kind, id) do nothing;
  return null;
end;
$$;
create trigger block_refs_refs_forms_owed_delete after delete on block_refs
  referencing old table as gone
  for each statement execute function refs_forms_owe_deleted_block_refs();

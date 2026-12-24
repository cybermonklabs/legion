-- Use the existing block-index reconciliation to project authored order.
-- Rule 2 owns the mark, so a previous server cannot clear it during a roll.
insert into document_block_versions (artifact_id, store_owed_at, store_owed_rule)
select a.id, now(), 2 from artifacts a where a.kind = 'doc'
  and exists (select from document_blocks d where d.artifact_id=a.id and d.position is null)
on conflict (artifact_id) do update
  set store_owed_at = coalesce(document_block_versions.store_owed_at, excluded.store_owed_at),
      store_owed_rule = greatest(document_block_versions.store_owed_rule, excluded.store_owed_rule);

-- replaces: 20261108070100_document_block_versions_windows_owed_backfill.up.sql sha256:9062e77a827597bfd645104bd9d3794823936c75360786cf31adc6344d7b280d
-- replaces: 20261108070100_document_block_versions_windows_owed_backfill.up.sql sha256:3b1f906e361542bd1db0b1e69d3d5e71c8d9d2db4430301a9ef4c9b02300b991
-- replaces: 20261108070100_document_block_versions_windows_owed_backfill.up.sql sha256:f8b6f30abb95c0150117558b4be77e157894f4b3b56c5c13dcc1675ef919077b
update document_block_versions v set windows_owed_at = now() from (
  select d.artifact_id from document_block_versions d
  left join embedding_window_states w
         on w.kind = 'document_block'
        and w.owner_key = d.artifact_id::text
        and w.block_state = coalesce(d.version::text, '')
  left join (
    select split_part(e.id, '#', 1) as owner_key from embeddings e
    where e.kind = 'document_block'
      and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
    group by 1
  ) e on e.owner_key = d.artifact_id::text
  left join (
    select b.artifact_id from document_blocks b group by 1
  ) held on held.artifact_id = d.artifact_id
  where d.windows_owed_at is null
    and (d.version is not null or held.artifact_id is not null)
    and (w.owner_key is null or e.owner_key is null)
) owed where v.artifact_id = owed.artifact_id;

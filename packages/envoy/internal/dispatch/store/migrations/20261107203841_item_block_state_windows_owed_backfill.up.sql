-- replaces: 20261107203841_item_block_state_windows_owed_backfill.up.sql sha256:54ad9f94d96bc0788f44b6ea446c52778324510a2cf3123982f84de9dc79fe65
-- replaces: 20261107203841_item_block_state_windows_owed_backfill.up.sql sha256:ac2db83844209bd7604ef8693a60cb1c0466110ad3e4645918e8d942942b4ea0
-- replaces: 20261107203841_item_block_state_windows_owed_backfill.up.sql sha256:115a240dad4bb22037d6244939f51e044bd11ea1170d674bc5160bdebb7ba29a
update comment_block_state s set windows_owed_at = now() from (
  select d.comment_id from comment_block_state d
  left join embedding_window_states w
         on w.kind = 'comment_block'
        and w.owner_key = 'comment/' || d.comment_id::text
        and w.block_state = coalesce(d.body_sha256, '')
  left join (
    select split_part(e.id, '#', 1) as owner_key from embeddings e
    where e.kind = 'comment_block'
      and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
    group by 1
  ) e on e.owner_key = 'comment/' || d.comment_id::text
  left join (
    select b.comment_id from comment_blocks b where b.position is not null group by 1
  ) held on held.comment_id = d.comment_id
  where d.windows_owed_at is null
    and (d.body_sha256 is not null or held.comment_id is not null)
    and (w.owner_key is null or e.owner_key is null)
) owed where s.comment_id = owed.comment_id;

update message_block_state s set windows_owed_at = now() from (
  select d.message_id from message_block_state d
  left join embedding_window_states w
         on w.kind = 'message_block'
        and w.owner_key = 'message/' || d.message_id::text
        and w.block_state = coalesce(d.body_sha256, '')
  left join (
    select split_part(e.id, '#', 1) as owner_key from embeddings e
    where e.kind = 'message_block'
      and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
    group by 1
  ) e on e.owner_key = 'message/' || d.message_id::text
  left join (
    select b.message_id from message_blocks b where b.position is not null group by 1
  ) held on held.message_id = d.message_id
  where d.windows_owed_at is null
    and (d.body_sha256 is not null or held.message_id is not null)
    and (w.owner_key is null or e.owner_key is null)
) owed where s.message_id = owed.message_id;

update ask_block_state s set windows_owed_at = now() from (
  select d.ask_id from ask_block_state d
  left join embedding_window_states w
         on w.kind = 'ask_part'
        and w.owner_key = 'ask/' || d.ask_id::text
        and w.block_state = coalesce(d.body_sha256, '')
  left join (
    select split_part(e.id, '#', 1) as owner_key from embeddings e
    where e.kind = 'ask_part'
      and e.kind in ('document_block', 'comment_block', 'message_block', 'ask_part')
    group by 1
  ) e on e.owner_key = 'ask/' || d.ask_id::text
  left join (
    select b.ask_id from ask_blocks b where b.position is not null group by 1
  ) held on held.ask_id = d.ask_id
  where d.windows_owed_at is null
    and (d.body_sha256 is not null or held.ask_id is not null)
    and (w.owner_key is null or e.owner_key is null)
) owed where s.ask_id = owed.ask_id;

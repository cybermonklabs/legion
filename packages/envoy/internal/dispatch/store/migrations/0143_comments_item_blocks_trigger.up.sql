-- replaces: 0143_comments_item_blocks_trigger.up.sql sha256:422bc7150eb727fc1e25411215f3d233e1697e7109f5bc90cc5e23e15bb57cd4
-- replaces: 0143_comments_item_blocks_trigger.up.sql sha256:555ca9f2d21034677764b72187ff9d8422fa0bb9562212327e1bfbbec84c5b63
-- replaces: 0143_comments_item_blocks_trigger.up.sql sha256:34ca17af53d69f0f474fc9bc5d0f3fe2556d15c09a0332207e9eae0b062280ef
create trigger comments_item_blocks_owed after insert or update of body on comments
  for each row execute function item_blocks_owe('comment');

insert into comment_block_state (comment_id, owed_at)
select id, now() from comments
on conflict do nothing;

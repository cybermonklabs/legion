-- 20270102110047_doc_room_state_move_archive.down.sql
--
-- The rollback an operator runs by hand. The release before never reads the move archive, so dropping its columns loses
-- only the archive: a later release that writes it again starts each document's archive at its next move, and a late frame
-- typed before that move is stored as the release before stores it.
set local lock_timeout = '3s';
alter table public.doc_room_state
    drop column move_checkpoint,
    drop column move_checkpoint_head,
    drop column move_generation,
    drop column move_deletes,
    drop column move_correspondence;
delete from public.schema_migrations where version = 20270102110047;

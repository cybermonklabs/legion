-- Run only after every process that calls these functions has stopped. An image rollback needs no schema change.
begin;
set local lock_timeout = '500ms';
alter function public.embedding_windows_dequeue(text, text, text[]) reset enable_seqscan;
drop function public.embedding_queue_windows(text, text);
delete from public.schema_migrations where version = 20261230234300;
commit;

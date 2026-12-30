-- Run only after every process that calls these functions has stopped. An image rollback needs no schema change.
begin;
set local lock_timeout = '500ms';
drop function public.embedding_queue_drop_windows(text, text, text[]);
drop function public.embedding_queue_windows(text, text);
delete from public.schema_migrations where version = 20261230112300;
commit;

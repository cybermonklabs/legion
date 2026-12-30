-- Run only after every server that reads comments.answer_target has stopped.
-- This removes the stored targets of answers; rolling back the image alone keeps them.
set local lock_timeout = '500ms';

alter table comments drop column answer_target;
delete from public.schema_migrations where version = 20261230200017;

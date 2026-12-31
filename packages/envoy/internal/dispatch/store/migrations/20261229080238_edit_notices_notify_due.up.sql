-- 20261229080238_edit_notices_notify_due.up.sql — an edit notice wakes its worker only when its time is set.
--
-- The worker sleeps until the earliest due_at. Each save of a notice names due_at, also where it gives the same time, so
-- every such save still wakes it. An update that sets a notice's key alone changes no time and no longer does.
--
-- A rollback is an image rollback: the release before names due_at in the same saves. This waits at most half a second for
-- the saves of document_edit_notices, holds the next ones back until it commits, and lets every read go on.
set local lock_timeout = '500ms';

create or replace trigger document_edit_notices_notify
  after insert or update of due_at on public.document_edit_notices
  for each row when (new.due_at is not null) execute function public.document_edit_notices_notify();

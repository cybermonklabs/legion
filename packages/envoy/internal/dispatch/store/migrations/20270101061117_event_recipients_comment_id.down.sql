-- 20270101061117_event_recipients_comment_id.down.sql
--
-- The normal way back behind this release is the image alone: the build before reads and writes the
-- schema as it stands, and event_recipients_kept keeps its deletion pass from the rows of comments.
-- This file ends that protection: once it has run, the pass of that build deletes each such row that
-- is a role's or of no person's words, a day and an hour after its event.
--
-- It also deletes the version row of 20270101061119_event_recipients_comment_id_fill, which has no down file
-- of its own. While that row stayed, the next deploy would make the column without the fill, and
-- its pass would delete rows of comments that have no comment_id.
--
-- The index event_recipients_deletable (20270101061121) goes with the column and is owed again at the next
-- deploy. Until then, or until its row in index_build_declarations is deleted, an older build
-- reports the index as overdue, and an alert selects that line.
set local lock_timeout = '500ms';

drop trigger event_recipients_kept on public.event_recipients;
drop trigger event_recipients_comment_id on public.event_recipients;
drop function public.event_recipients_kept();
drop function public.event_recipients_comment_id();
drop function public.event_comment_id(text, jsonb);
alter table public.event_recipients drop column comment_id;
delete from schema_migrations where version in (20270101061117, 20270101061119);

-- Drops three functions that no release from the rollback floor on, no trigger and no other function calls. drop function
-- locks the function alone.
--
-- No .down.sql: no release at or above the rollback floor names these functions.
set local lock_timeout = '500ms';

-- squawk-ignore ban-drop-function
drop function public.comment_watermark_bump(text, uuid);

-- squawk-ignore ban-drop-function
drop function public.dispatch_search_project_share(text[]);

-- squawk-ignore ban-drop-function
drop function public.merge_window_journal_dispatch_changes();

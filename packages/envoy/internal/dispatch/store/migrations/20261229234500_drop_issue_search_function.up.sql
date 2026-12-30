-- A search finds issues by text in search_items. No statement of this release, or of the one before it, calls the
-- function, which ran with its owner's rights.
-- squawk-ignore ban-drop-function
drop function public.dispatch_issue_search_keys(tsquery, text, bigint);

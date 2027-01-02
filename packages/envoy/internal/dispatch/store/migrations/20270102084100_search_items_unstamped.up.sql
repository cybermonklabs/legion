-- 20270102084100_search_items_unstamped.up.sql: a row of search_items is stored without keys, so its stamp goes. Only the two
-- triggers call the function. The way back is an image rollback.
set local lock_timeout = '500ms';
drop trigger zz_row_security_stamp on public.search_items;
drop trigger zz_row_security_stamp_unfilled on public.search_items;
-- squawk-ignore ban-drop-function
drop function public.search_items_row_security_stamp();

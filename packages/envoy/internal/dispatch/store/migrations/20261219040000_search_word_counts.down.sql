-- Run by hand. Dropping a trigger takes ACCESS EXCLUSIVE on search_items, which every search and
-- every worker batch waits behind, so run it under a short lock_timeout and try again until it goes
-- through. A build that reads the counts falls back to counting a project's rows itself only where
-- the project is listed, so roll the image back past this release before running it.
drop trigger if exists search_items_word_counts_insert on search_items;
drop trigger if exists search_items_word_counts_update on search_items;
drop trigger if exists search_items_word_counts_delete on search_items;
drop function if exists search_items_word_counts_after_insert();
drop function if exists search_items_word_counts_after_update();
drop function if exists search_items_word_counts_after_delete();
drop function if exists search_word_counts_add(text[], tsvector[], integer[]);
drop function if exists search_word_counts_hold(boolean, text, text, text, text);
drop table if exists search_word_projects;
drop table if exists search_word_counts;

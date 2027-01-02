-- A write of an issue, a document, a comment, an ask or a message no longer queues its words in
-- search_term_queue.
--
-- The queue fed the refresh of search_term_stats and search_term_totals, which this release
-- removes: a search reads search_word_counts and search_word_projects. No build from v65.6.0
-- (14607803) on reads the two tables for an answer. Such a build that serves beside this release,
-- or after a return to it, still runs its refresh. For a project that it has counted before, the
-- refresh takes what the queue still holds, and from then on leaves the counts as they stand. For a
-- project with no row in search_term_totals yet, it counts the whole project once.
--
-- Each trigger stays and calls a function that does nothing, because a function body takes no lock
-- on the trigger's table. drop trigger takes ACCESS EXCLUSIVE on it, and waits for every write in
-- flight while it holds back every later one. The rows still queued stay. Once the rollback floor is
-- a build without the refresh, one migration drops the triggers, these functions and the three
-- tables together: a table that goes first makes every write of these items fail.
--
-- create or replace keeps each function's owner and grants, and not its security definer and its
-- search_path, so each is given again as 20261229080236_derived_row_trigger_owners set it.
create or replace function asks_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end $$;
create or replace function comments_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end $$;
create or replace function document_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end $$;
create or replace function issues_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end $$;
create or replace function messages_search_term_queue() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return null;
end $$;

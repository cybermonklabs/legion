-- 20261220191941_search_items_issue_pull_requests.up.sql — the queue triggers that keep an issue's
-- search_items row current with the pull requests linked to it, and the refresh reopened so the
-- rows stored before them take their lines.
--
-- Why. An issue's row held its key, its title and its spec (20261201082431). The pull requests
-- that delivered the issue were not in it: their numbers and titles were in the comments that named
-- them, where any did, so a question such as "which pull request added the byte budgets" found a
-- comment, or nothing, and never the issue the pull request was for. store.searchItemSources'
-- issue source now writes, after the line of the key and the title and before the spec, a line
-- `<repo>#<number> <title>` for each pull request attributed to the issue
-- (pull_request_heads.issue_key) or named by its own URL in one of the issue's external links
-- (issue_external_links), and their lexemes after the issue's own in the vector; store's
-- issuePullRequestLines says what the set is and why. An issue with no linked pull request keeps
-- its row byte for byte.
--
-- The triggers. A row of search_items follows its item's write through the queue 20261201082432's
-- triggers fill, and an issue's row now reads two tables those triggers do not watch, so a write of
-- either queues the issues whose lines it changes, one row an issue, inside the writer's
-- transaction, and the worker writes their rows:
--
--   - pull_request_heads: an insert, a delete, and an update that moves repo, number, title or
--     issue_key queue the issue the row named before and the one it names now, and each issue
--     whose external link is the pull request's own URL, before and after, compared without case as
--     the issue source compares a link, one probe of issue_external_links_url_lower each. Every
--     writer of a head names each column in its `do update set` on each write (20261206090020's
--     header), so the update trigger tests that one of the four moved, as that migration's does:
--     a write of the state, the head commit, the times of a read or anything else queues nothing,
--     nor does a head that no issue holds and no link names.
--   - issue_external_links: an insert, a delete, and an update that moves url or issue_key queue
--     the issue the row named before and the one it names now. A patch of an issue's links deletes
--     them all and inserts the new ones in two statements (api's writeExternalLinks), so it queues a
--     row a link, which the worker reads as one issue a batch; a link that names no pull request
--     queues its issue too, whose row the worker then reads as it stands and leaves unwritten.
--
-- Each trigger and each table its function reads is named with its schema: the function runs in
-- the transaction of whatever writes a head or a link, and a data-only restore loads with
-- search_path empty (20261217015906's header). coalesce is an SQL form, not a function.
--
-- The refresh. A row stored before this migration lacks its lines until it is written again, so
-- the update below reopens search_items_refresh on a database whose search table holds a row, as
-- 20261217015906 says a later change to what a row holds does. The refresh reads every item again
-- and rewrites the rows whose lines are new, and only those: every other row reads as it was, and
-- the upsert leaves it unwritten. It runs in paced batches under the search items lock, after the
-- fill and under its lease (api.RunSearchItemsRefresh). The rows it rewrites leave the bm25
-- indexes' statistics stale until the deployment's repack of search_items, which waits for the
-- refresh's record to read done (store/README.md gives the order). Where this migration ships in
-- one release with 20261217015906, the record they share opens once, and one refresh and one repack
-- cover both changes. A database with no search item keeps the record done and never runs a pass.
--
-- What it costs. Each trigger is one insert into search_items_queue a queued issue and at most two
-- index probes; nothing in it waits on a lock of search_items. The pass the refresh makes over
-- production's links is measured on a copy of production's shape in the pull request that adds this
-- migration: its wall time, its batches, how long each holds the search items lock, the WAL it
-- writes, and what searches and queued writes beside it see.
--
-- A roll and a rollback. The release before has no lines in its source, so during a roll its
-- worker, when it takes an issue's queue row, writes that issue's row without them, and so does it
-- after a rollback. Such a row takes its lines again at the issue's next write that a later build's
-- worker takes, or by a refresh reopened by hand (`update search_items_refresh set kind = '',
-- id = '', done = false, completed_at = null`), which rewrites only the rows that changed. The
-- triggers stay after a rollback and queue issues that the release before writes as it always
-- wrote them; it reads their queue rows as any other.
--
-- The locks. `create trigger` takes SHARE ROW EXCLUSIVE on its table: a read is not held, every
-- write of that table waits for the commit, and the migration waits for the writes already in
-- flight. The two tables are taken in the order of their names, the order of the runner's first
-- lock (pgmigrate.FirstLockTables), and the refresh's one row last. A live writer that writes both
-- tables in the other order, as an issue's delete may through its foreign keys, can still meet
-- it, and the lock_timeout below is 20261201082432's answer to that, kept for the same reason: half
-- a second, shorter than deadlock_timeout, makes this migration give up first, with 55P03 and having
-- applied nothing, and the runner tries again within its shared run budget
-- (internal/pgmigrate/doc.go). No statement reads a row of either table, and the probe of
-- search_items stops at its first row.
set local lock_timeout = '500ms';

-- The issues whose lines a write of a head changes: the issue the head named before and the one it
-- names now, and each issue whose external link is the pull request's own URL under either form of
-- the row. OLD is null in an insert and NEW in a delete, and their fields with them.
create function public.pull_request_heads_search_items_queue() returns trigger
language plpgsql as $$
begin
  insert into public.search_items_queue (kind, item_id)
  select 'issue', queued.issue_key
    from (
      select old.issue_key
      union
      select new.issue_key
      union
      select l.issue_key
        from public.issue_external_links l
       where pg_catalog.lower(l.url) = any (array[
               pg_catalog.lower('https://github.com/' || old.repo || '/pull/' || old.number),
               pg_catalog.lower('https://github.com/' || new.repo || '/pull/' || new.number)])
    ) queued (issue_key)
   where queued.issue_key is not null;
  return null;
end $$;

-- The issues whose lines a write of an external link changes: the issue the link named before and
-- the one it names now.
create function public.issue_external_links_search_items_queue() returns trigger
language plpgsql as $$
begin
  insert into public.search_items_queue (kind, item_id)
  select 'issue', queued.issue_key
    from (select old.issue_key union select new.issue_key) queued (issue_key)
   where queued.issue_key is not null;
  return null;
end $$;

create trigger issue_external_links_search_items_queue
  after insert or delete on public.issue_external_links
  for each row execute function public.issue_external_links_search_items_queue();
create trigger issue_external_links_search_items_queue_update
  after update on public.issue_external_links
  for each row when ((old.url, old.issue_key) is distinct from (new.url, new.issue_key))
  execute function public.issue_external_links_search_items_queue();
create trigger pull_request_heads_search_items_queue
  after insert or delete on public.pull_request_heads
  for each row execute function public.pull_request_heads_search_items_queue();
create trigger pull_request_heads_search_items_queue_update
  after update on public.pull_request_heads
  for each row when ((old.repo, old.number, old.title, old.issue_key)
    is distinct from (new.repo, new.number, new.title, new.issue_key))
  execute function public.pull_request_heads_search_items_queue();

update public.search_items_refresh set kind = '', id = '', done = false, completed_at = null
 where exists (select from public.search_items);

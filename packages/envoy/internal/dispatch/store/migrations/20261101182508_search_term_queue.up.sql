-- 20261101182508_search_term_queue.up.sql
-- replaces: 20261101182508_search_term_queue.up.sql sha256:d28661f9d48152e8ce7c1b7f889b7e0c3ac59ad1fee01aa6a44da1badb4756f5
-- replaces: 20261101182508_search_term_queue.up.sql sha256:46b9c032194c58d6f4c3b20bea060fdd4cba35c3d63b4691006e7f42d57a8b64
-- replaces: 20261101182508_search_term_queue.up.sql sha256:a388e2adb8851a09a7565ba49d48b8bfa1e3158400d08fe5148b2efc355433f5
-- replaces: 20261101182508_search_term_queue.up.sql sha256:f3357ae1b3e849d5684106623e4761c9867cf00b8a0d871f593528ea07a4203d
-- The items whose search text has changed since each project's word counts were last written,
-- which the related-terms refresh applies instead of counting every item of every project again
-- (api/related_terms.go). In the 24 hours to 2026-10-30 that refresh used 1,882 s of database
-- time, 20% of Dispatch's total, because ts_stat read every issue, document, comment, ask and
-- message of every project every 10 minutes while a handful of them had changed.
--
-- 20261101182522's triggers write one row here for each insert and each delete of an issue,
-- comment, ask or message, and for each update of a column its trigger names: search, and
-- columns its search vector is built from (0057-0061). The trigger on document_search fires on
-- no delete: it writes one for each insert and each update of search, and the artifact removal
-- route's delete of a document's row there (api/artifact_removal.go) writes no row here. A
-- refresh pass reads the rows its own snapshot sees, applies them to search_term_stats and
-- search_term_totals, and deletes exactly those.
--
-- No foreign key to any table: a key to an item would refuse the row a delete queues, which is
-- the row that takes that deleted item's words back out of the counts.
--
-- The refresh counts a project in full if there are no totals, or if its totals lack a snapshot
-- from this refresh code with a matching timestamp.
--
-- Each row names the changed kind and item: a comment, ask or message by id, an issue by key, and a
-- document by its artifact. The trigger already has the issue or artifact whose project the item
-- takes, so the refresh can find the project after the item has been deleted. The refresh
-- subtracts the old vector. It tests each row's xid, the writer's `pg_current_xact_id()`, with
-- pg_visible_in_snapshot against the snapshot it takes, to tell a change that snapshot sees from
-- one committed later.
--
-- When this migration was written, the pre-deploy census did not exempt CREATE TABLE, so a
-- REFERENCES clause would also have held the referenced table to its then-current size limit.
--
-- The one statement locks only the table it creates, which no other session can reach before the
-- commit, so it takes milliseconds. The table is new and the migration reads no other.
--
-- No operator follow-up: the queue starts empty, and the first pass of the release that shipped it
-- counted every project in full, so nothing was owed for writes made earlier.
create table search_term_queue (
  -- The order the changes were written in, which is the order a pass must read them in: of two
  -- rows for one item, the older one's old_search is the vector the stored counts hold. A writer
  -- holds the item's row lock while it writes, so two changes of one item are written, and become
  -- visible, in this order, whichever transactions wrote them.
  id bigserial primary key,
  -- The transaction that wrote the item, so a pass can tell a change its own snapshot sees from
  -- one committed after it: the pass applies and deletes exactly the rows
  -- pg_visible_in_snapshot(xid, <the snapshot it writes>) is true of, and leaves the rest for the
  -- next pass, so no change is applied twice and none is lost.
  xid xid8 not null default pg_current_xact_id(),
  -- Which kind of item changed, named as api/related_terms.go's searchTermItemsSQL scopes each
  -- kind.
  kind text not null check (kind in ('issue', 'document', 'comment', 'ask', 'message')),
  -- The item, and the owner whose project it takes. The item is
  -- coalesce(item_id::text, issue_key, artifact_id::text): a comment, an ask and a message are
  -- their own id, an issue is its key, a document is its artifact. The owner is the issue or the
  -- artifact whose project the item takes, exactly as searchTermItemsSQL's joins read it, copied
  -- from the row the trigger already has and never read, so a pass still finds the project of an
  -- item that has been deleted. An ask can gain its block's artifact between two of its own
  -- changes, so the owner columns are no part of the item: a pass that grouped its rows by them
  -- would read those two rows as two items and count the ask twice.
  issue_key text,
  artifact_id uuid,
  item_id uuid,
  -- The vector the item held before this change: null for an insert, which held none, and the
  -- empty vector where the item's own search column was null. A pass subtracts it and adds what
  -- the item holds now, so a delete, whose item is gone by the time a pass reads this row, still
  -- takes its words out of the counts.
  old_search tsvector
);

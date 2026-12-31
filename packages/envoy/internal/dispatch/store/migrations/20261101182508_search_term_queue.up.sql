-- replaces: 20261101182508_search_term_queue.up.sql sha256:d28661f9d48152e8ce7c1b7f889b7e0c3ac59ad1fee01aa6a44da1badb4756f5
-- replaces: 20261101182508_search_term_queue.up.sql sha256:46b9c032194c58d6f4c3b20bea060fdd4cba35c3d63b4691006e7f42d57a8b64
-- replaces: 20261101182508_search_term_queue.up.sql sha256:a388e2adb8851a09a7565ba49d48b8bfa1e3158400d08fe5148b2efc355433f5
-- replaces: 20261101182508_search_term_queue.up.sql sha256:f3357ae1b3e849d5684106623e4761c9867cf00b8a0d871f593528ea07a4203d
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

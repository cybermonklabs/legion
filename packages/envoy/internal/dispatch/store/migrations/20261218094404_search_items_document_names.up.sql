-- A document's row of search_items names it by its name alone (store.SearchNameOfDocument): the
-- words of its slug, which a rename leaves as it was, are no part of its name field, so a document
-- renamed since it was made no longer matches the words of its old name by name. A row keeps the
-- name its last write gave it until the worker writes it again, so this queues every document for
-- the worker (store.DrainSearchItemsQueue), which reads the document's current row and writes it.
-- A row whose name this leaves as it was is written as it was, which writes nothing and fires no
-- trigger; a document with no row, one whose latest version holds no markdown, is read as gone and
-- has nothing to delete.
--
-- It reads artifacts, which holds no text of a document (20 MB for 48,000 documents on the seeded
-- measurement corpus), and inserts one row of search_items_queue for each document of kind doc, the
-- documents search_items' document arm reads (store's searchItemSources). Both tables are far below
-- pgmigrate.CensusTableLimit. It takes no lock beyond a reader's on artifacts and the rows it
-- inserts; the worker takes the rows a batch at a time after the boot, as it takes any write's.
-- An image rollback leaves the queued rows for the release before's worker, which writes each row
-- as that release names it; no down migration is needed.
insert into search_items_queue (kind, item_id)
select 'document', a.id::text
  from artifacts a
 where a.kind = 'doc';

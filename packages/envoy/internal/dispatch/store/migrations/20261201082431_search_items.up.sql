-- 20261201082431_search_items.up.sql — one row for every item today's five keyword arms search
-- (api/search.go, buildSearchKeywordLegs and searchDocumentKeywordLegIn), and the one row that
-- records how far the fill of them has got.
--
-- A later release was to rank every kind of item with one bm25 index over one table, and that
-- index had to be built on the filled table: built before the fill it was 4,101 MB on the copy of
-- production, against 470 MB built after it. So the release with this migration shipped the table,
-- the worker that keeps it current (20261201082432's queue, store.DrainSearchItemsQueue) and the
-- fill (store.FillSearchItems), and nothing that read them. The read came later: a search of the
-- present ranks its keyword half by BM25 over search_items (api/search_bm25.go).
--
-- search_items. One row per item, keyed by its kind and the id today's arm answers for it: an
-- issue's key, and the uuid of a document's artifact, a comment, an ask or a message, as text.
-- The rows are the arms' rows but for the document arm's delete test: every issue; every artifact
-- of kind 'doc' in a project whose document_search row holds its latest version with markdown, a
-- document an earlier build's delete marked (artifact_deletions) included, which today's arm leaves
-- out and a search of this table leaves out as it reads (api's searchBM25OwnerFilter); every
-- comment and every ask; and every message on an issue. The columns are the values that change only
-- with the item's text or never - its project, its issue (an issue's own key; none for a project
-- document, or for a comment or an ask on one), its author, its written time (the one
-- searchRowFilters reads for a document, a comment, an ask and a message, and an issue's
-- created_at, since a search reads an issue's updated_at live), and the node refs.VisibleEnd reads
-- for it, a document's by its ref_key - and its text, its vector, and its name. The text comes from
-- the functions that make the kind's search column today (search_text, search_document_text). The
-- vector is the one today's arm of the kind matches, copied as it stands: an issue's, a comment's,
-- an ask's and a message's is the item's own search column, and a document's is its document_search
-- vector, the whole vector of its latest version's markdown, so a document's name and slug are in
-- its text and its name and not in its vector. So a match on this table, but for one on a document
-- an earlier build's delete marked, is a match today's arm makes. An item whose vector would pass
-- Postgres's 1 MB limit holds the bounded vector of its search column: 0087's search_vector builds
-- it, and an issue's is issue_search_vector's (20261105145242), which cuts the issue's spec in the
-- same way. The name is an issue's key and title (store.SearchNameOfIssue), or a document's name
-- and slug, with the name's extension left out of each (store.SearchNameOfDocument), in the words
-- store.SearchNameWords makes of them, and empty for the other three kinds.
--
-- It holds no issue status, no issue updated_at, and no copy of graph_nodes' visibility or
-- made_by: a search of this table is to read those live, so a status change, and a change of who
-- may see an item, write nothing here.
--
-- No foreign key, to any table. A row here is derived from the live tables,
-- which stay the source of truth: an item's delete must not wait for, or be refused by, the row
-- the worker deletes after it. No index but the primary key, which the upsert that the worker and
-- the fill write through (`on conflict (kind, id)`) needs; the fill's keyset walks each source
-- table's own primary key. The indexes a search reads came later: store.BuildSearchIndexes builds
-- them after the migrations (store/search_indexes.go).
--
-- search_items_fill. One row, in the shape of embeddings_project_key_backfill (20261109120100)
-- with completed_at added: the kind the fill is walking and the last id it wrote of that kind,
-- whether it has finished (done), and when it finished (completed_at). The pass is
-- store.FillSearchItems, which the server runs in the background in committed batches under a
-- lease, so that no migration holds the hours a fill of production's items takes and no person
-- runs a command for it. In the release that builds the indexes, a search of the present reads
-- done first and refuses until it is true (api's searchItemsReady).
--
-- A database that holds no searchable item has nothing to fill, so this migration records the
-- fill done itself, and a new database - CI's, testpg's, an issue pod's - reads complete before
-- any server boots. Each `exists` below is one kind's source, as the fill reads it
-- (store/search_items.go, searchItemSources), and stops at the first row it finds. The fill's
-- document source joins artifact_versions; the document `exists` leaves that join out, because the
-- document_search row is written from the version it names, inside that version's write
-- (20261101182454), and artifact_versions, measured at 5.2 GiB, is a table no migration should
-- plan a read of. Today's document keyword arm has no such join either (api/search.go,
-- searchDocumentKeywordLegIn). A database whose only document had lost its version would read not
-- done, and the fill would walk it, find nothing and record itself done: the cost of a wrong
-- answer here is one short pass, where a wrong done would leave items out of the table for good.
--
-- This migration creates two tables and inserts one row. It locks no existing table above ACCESS
-- SHARE and commits in milliseconds. Each `exists` stops at its first match: the issue, comment
-- and ask checks read at most one row, and the document and message checks, whose joins and
-- filter a row must pass, may read many rows before one matches.
-- replaces: 20261201082431_search_items.up.sql sha256:1ad0132f19e8c478866e35670f02d49bff1ab5d281a7a49aa23db2f22b52a14a
-- replaces: 20261201082431_search_items.up.sql sha256:c4f1762058dd10cff605e9cdd833352562471fc94d60eac701a91a2676ef6e6f
create table search_items (
  kind text not null check (kind in ('issue', 'document', 'comment', 'ask', 'message')),
  id text not null,
  -- Null for a comment or an ask on a session's document, which belongs to no project, as
  -- today's arm reads it.
  project_key text,
  issue_key text,
  author jsonb,
  written_at timestamptz not null,
  node_kind text not null,
  node_id text not null,
  name text not null default '',
  text text not null,
  search tsvector not null,
  primary key (kind, id)
);

create table search_items_fill (
  singleton boolean primary key default true check (singleton),
  kind text not null default '',
  id text not null default '',
  done boolean not null default false,
  completed_at timestamptz
);

insert into search_items_fill (done, completed_at)
select not held.searchable, case when not held.searchable then now() end
  from (
    select exists (select 1 from issues)
        or exists (
             select 1
               from artifacts a
               join projects p on p.key = a.project_key
               join document_search d on d.artifact_id = a.id
              where a.kind = 'doc')
        or exists (select 1 from comments)
        or exists (select 1 from asks)
        or exists (select 1 from messages m join issues i on i.key = m.issue_key)
        as searchable
  ) held;

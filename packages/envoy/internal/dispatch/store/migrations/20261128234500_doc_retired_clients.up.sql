-- 20261128234500_doc_retired_clients.up.sql
--
-- The clients of a document history that the decode cap's rebuild (docs.rebuildUpload) replaced,
-- kept outside the document, where no browser writes, so a room of the rebuilt document refuses a
-- browser update that hands the replaced history back (docs.refuseRetiredClients). A person's
-- rebuild (docs.RebuildDocument) records no client here.
--
--   doc_retired_clients
--                      one row per document and Yjs client id, client holding the bits of the
--                      id's uint64 as a bigint. An upload, an edit or the decisions step's own
--                      write whose live state would pass the decode cap rebuilds the document's
--                      history where no room of it may be open (docs.rebuildUpload; at this
--                      release only an upload did) and inserts, in its own transaction, every
--                      client of the history it replaces; a room reads its document's rows at its
--                      load (docs.readRetiredClients). Nothing deletes a row but its document's
--                      delete.
--
-- The table is new: the release before this one neither reads nor writes it, and does no
-- upload's rebuild, so it serves beside this one while the release rolls. A room of that release
-- does not refuse a retired client, as no room did before this one.
-- replaces: 20261128234500_doc_retired_clients.up.sql sha256:a8c6f0ddec469c75871b4e76764d37ed8e7920d62821531f93d29d64c6225816
-- replaces: 20261128234500_doc_retired_clients.up.sql sha256:e473dacd300ac6406015a11750234bb9e9ffac572bb03d7a259a6a9554621adb
--
-- The way back is an image rollback alone. By hand, with no process of this release serving, the
-- block below also takes the schema back: it loses every document's retired clients, so a browser
-- that held a rebuilt document's replaced history can hand it back again, and its last statement
-- makes this release apply this migration again at its next boot with DISPATCH_MIGRATE_STEP off,
-- or its next `envoy-dispatch migrate` with it on.
--
-- drop table doc_retired_clients;
-- delete from schema_migrations where version = 20261128234500;
create table doc_retired_clients (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    client bigint not null,
    primary key (artifact_id, client)
);

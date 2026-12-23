-- 20261101030537_server_processes_schema.up.sql
-- replaces: 20261101030537_server_processes_schema.up.sql sha256:92fe9d1b7c7f1b04f01eecbbfacbee5eee8e291f184c4a69c5c7b0b037beb3e3
-- INFRA-558: what each registered server process (migration 0135, internal/dispatch/processes)
-- reads and writes, so the processes that serve one database can decide together what a client
-- may do while two builds serve it.
--
-- schema_version is the document manifest version the process reads (pmdoc.SchemaVersion, V) and
-- schema_creatable the highest `since` among the elements it may create (pmdoc.SchemaCreatable,
-- R). A document socket is writable only when the page reads what every live process creates and
-- every live process reads what the page creates (docs.Service.authorize). embedder_identity is
-- the identity of the process's embedder (embed.Embedder.Identity), '' when it has none.
-- file_store is whether the process stores uploaded files in a bucket.
--
-- A row at the defaults (0, 0, '', null) is a process of a build before this one, which writes
-- none of the four: the admission counts it as reading schema version 0, which keeps every page
-- read-only while it lives, and a reader of the other two treats it as carrying no identity and
-- as lacking the bucket.
--
-- Three columns with constant defaults, which Postgres records in the catalog, and file_store,
-- nullable with no default: adding them rewrites no row. The ALTER takes ACCESS EXCLUSIVE on
-- server_processes and holds it until the migration's transaction commits with its version
-- record. The release before this one names its columns in every insert and select it makes on
-- the table, so it neither reads nor writes these, which is what a rolling update requires of a
-- migration (`internal/dispatch/store/README.md`).
--
-- Nothing else is read, locked or rewritten.
-- replaces: 20261101030537_server_processes_schema.up.sql sha256:3e46e88a911489957da10e9d3243d86f9711f6ffcce168ff364151e22ca486cb
-- replaces: 20261101030537_server_processes_schema.up.sql sha256:d2cd53a774e87bc788010146c95dc60b84ad31e297aea405cbddf6bc4cd0a580
alter table server_processes
  add column schema_version integer not null default 0,
  add column schema_creatable integer not null default 0,
  add column embedder_identity text not null default '',
  add column file_store boolean;

-- 20261204154738_document_room_editors.up.sql — editor presence across processes:
-- document_room_editors holds one row per document, process and actor editing it there, and
-- server_process_room_editors one row per process that reports its editors in that table.
--
-- server_process_room_editors is key-only, keyed by the process's instance. The statement that
-- admits a process of this build writes its row beside the process's server_processes row
-- (processes.admit), and the process's deregistration and the registry's prune delete both,
-- server_processes first. A process of an earlier build writes none, so a reader counts a live
-- server_processes row with no row here as a process of an earlier build that leaves its editors
-- out: the editor count is null while one is live (docs.Service.EditorCount). The table has no
-- foreign key to server_processes, since adding one would take SHARE ROW EXCLUSIVE on
-- server_processes, which every page reads and every process heartbeats into. No statement here
-- names server_processes, so the migration takes no lock on it.
--
-- The previous build neither reads nor writes these new tables. Rolling back the image
-- leaves them unused and needs no schema rollback.

-- The document's deletion removes its editor rows. The process id belongs to the document
-- service, not the server_processes registry.
create table document_room_editors (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    process uuid not null,
    actor_kind text not null,
    actor_id text not null,
    seen_at timestamptz not null default now(),
    primary key (artifact_id, process, actor_kind, actor_id)
);

create index document_room_editors_artifact_seen_at on document_room_editors (artifact_id, seen_at);

-- A change in membership wakes the document's watches once per touched document.
-- A heartbeat only updates seen_at and does not have a trigger.
create function notify_document_room_editors() returns trigger language plpgsql as $$
begin
    perform pg_notify('dispatch_document_editors', artifact_id::text)
      from (select distinct artifact_id from touched_editors) as touched;
    return null;
end;
$$;

create trigger document_room_editors_insert after insert on document_room_editors
    referencing new table as touched_editors for each statement execute function notify_document_room_editors();
create trigger document_room_editors_delete after delete on document_room_editors
    referencing old table as touched_editors for each statement execute function notify_document_room_editors();

create table server_process_room_editors (instance uuid primary key);

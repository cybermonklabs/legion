-- Each process records one row per actor editing a document it holds. The document's
-- deletion removes its editor rows. The process id belongs to the document service,
-- not the server_processes registry.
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

-- Only this build and later report editors. Earlier builds keep writing the default 0.
alter table server_processes add column room_editors smallint not null default 0;

-- An earlier build joining, rejoining or leaving can change whether any count is known.
create function notify_earlier_build_room_editors() returns trigger language plpgsql as $$
begin
    -- The 15-second window is processes.LiveWindow. A renewal may have waited for the
    -- registry lock after the transaction began, so compare against the clock now.
    if (case tg_op
        when 'INSERT' then new.room_editors = 0
        when 'DELETE' then old.room_editors = 0
        when 'UPDATE' then new.room_editors = 0 and old.heartbeat_at <= clock_timestamp() - interval '15 seconds'
    end) then
        perform pg_notify('dispatch_document_editors', '*');
    end if;
    return null;
end;
$$;

create trigger server_processes_room_editors after insert or update or delete on server_processes
    for each row execute function notify_earlier_build_room_editors();

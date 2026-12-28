-- PostgreSQL timestamps keep microseconds. Preserve the watch's last three digits separately.
alter table session_moves
    add column generation timestamptz,
    add column generation_submicro smallint not null default 0 check (generation_submicro between 0 and 999);
update session_moves set generation = consumed_at where consumed_at is not null;
alter table session_moves add check ((generation is null) = (consumed_at is null));

drop index session_moves_moved;
create index session_moves_moved on session_moves
    (session_id, generation desc, generation_submicro desc, consumed_at desc, sandbox_uid desc)
    where consumed_at is not null;

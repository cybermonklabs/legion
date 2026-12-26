-- Scratch proof for the migration lock job: a new table, which no session of the newest release holds.
create table scratch_lock_proof (id bigint primary key, note text);

-- replaces: 20261207134734_event_write_ids.up.sql sha256:d6fed813b15f4f21b2338b7a6c6f41691f1929e9514d5182451294fc76eedcfa
-- The foreign key holds SHARE ROW EXCLUSIVE on events until commit. Writes to events wait
-- for the lock to be released, and ordinary reads can continue.
-- Rolling back past this migration needs only an image rollback. The table and its version
-- row stay, and the release before neither reads nor writes them.
-- By hand, 20261207134734_event_write_ids.down.sql drops an empty
-- table and its version row, and refuses one that holds a row: the events that carry those UUIDs
-- stay, so an empty table would let a caller copy one of them onto a second event.
-- On an empty table that script drops it and deletes the version row in one transaction, so the
-- next boot applies this file again. The drop takes ACCESS EXCLUSIVE on events for the catalog
-- write that removes the foreign key. Run it only with this release's processes stopped.
-- replaces: 20261207134734_event_write_ids.up.sql sha256:2463475dd22fff75f3823f1c061c87633b1ee012163fb12efacd383f73d6d86c
-- replaces: 20261207134734_event_write_ids.up.sql sha256:3e94ee47652efc3975f65185cba20861bdcf0418d040d31a79cbb62771378d22
-- replaces: 20261207134734_event_write_ids.up.sql sha256:e924227962190efef133206c7040d331287964ff1c423bd23eb410430bfb8ea6
-- replaces: 20261207134734_event_write_ids.up.sql sha256:c30ee3e86ad3fc113e7be5cf0463bc5ddff24b015dd259e28c95da487999afe6
create table event_write_ids (
    write_id uuid primary key,
    event_id bigint not null unique references events(id) on delete cascade,
    issue_key text not null,
    created_at timestamptz not null default now()
);

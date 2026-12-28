-- The text of 51 pull requests and their heads exceeds what a row of an index holds, so the key names each leading part
-- of a batch by its length. The trigger that writes this table names no key in its on conflict, and a batch keeps its
-- members, so no two rows meet on it.
set local lock_timeout = '500ms';
alter table public.merge_bot_staging_prefixes
    -- squawk-ignore ban-drop-constraint
    drop constraint merge_bot_staging_prefixes_pkey,
    -- The table holds a few hundred rows in production, so the build of the key holds up its users for a moment only.
    -- squawk-ignore adding-serial-primary-key-field
    add constraint merge_bot_staging_prefixes_pkey primary key (repo, staging, prefix_length);

-- This fails while a built batch of more than 50 pull requests is stored: its longer parts do not fit the key that comes back.
-- A deleted batch can count until a vacuum of the table has removed it.
set local lock_timeout = '500ms';
alter table public.merge_bot_staging_prefixes
    drop constraint merge_bot_staging_prefixes_pkey,
    add constraint merge_bot_staging_prefixes_pkey primary key (repo, prefix_key, staging);

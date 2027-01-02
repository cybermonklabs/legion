-- 20270102043009_text_editions_keys_always.up.sql — each new row of text_editions has the keys of its text.
--
-- A session whose session_replication_role is replica fires only the triggers that are enabled always. Those that
-- bring a write of the old tables to text_editions are, so that no edition is missing. The stamp of the keys was
-- not, and a row without keys is one that nobody can read.
--
-- The release before is served by the same triggers, so a rollback is an image rollback.
set local lock_timeout = '500ms';

alter table public.text_editions enable always trigger zz_row_security_stamp;
alter table public.text_editions enable always trigger zz_row_security_stamp_unfilled;

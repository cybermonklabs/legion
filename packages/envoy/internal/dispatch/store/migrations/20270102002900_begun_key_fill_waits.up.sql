-- 20270102002900_begun_key_fill_waits.up.sql: a key fill that is under way waits until somebody lets it go on.
--
-- A server of the release before runs such a fill, and it would go on beside the release pass that makes a comment of each
-- message: both write the same rows and share one budget of write-ahead log. So the fill is paused, and each step keeps its
-- place. A fill that has not begun and one that has ended stay as they are.
set local lock_timeout = '500ms';

update key_fill_control set paused = true
where exists (select from key_fills where started_at is not null and done_at is null);

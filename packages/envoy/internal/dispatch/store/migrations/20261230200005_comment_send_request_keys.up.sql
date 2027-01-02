-- 20261230200005_comment_send_request_keys.up.sql
--
-- The request key of a direct post's send, one row per post, as message_send_request_keys
-- (20261206082611) holds a direct message's: the transaction that stores the post writes its key,
-- and no write changes or deletes it after. A table of its own rather than a column of comments,
-- since a key is the post's and a column beside a comment's id would make the release that drops
-- message_send_request_keys drop a column of comments instead of a whole table.
--
-- The foreign key to comments deletes the key with its post. Creating the table takes ACCESS
-- EXCLUSIVE on the new table alone, which no other transaction can see yet, and the foreign key
-- takes SHARE ROW EXCLUSIVE on comments, which holds every write of comments and no read for the
-- moment of the catalog write. Half a second, shorter than deadlock_timeout, makes this migration
-- give up first with 55P03, having applied nothing, and the runner tries it again within its retry
-- budget (pgmigrate.RetryLockTimeouts). The release before this one neither reads nor writes the
-- table. Rolling back past it is an image rollback alone.
set local lock_timeout = '500ms';

create table comment_send_request_keys (
  comment_id uuid primary key references comments (id) on delete cascade,
  send_request_key text not null
);

-- 20261224165958_comments_send_key_form.up.sql
--
-- comments.send_key_form says under which keys the sends of a comment's attempts go, so that each
-- build reads the same key from the row, whichever build wrote it:
--
--   message   the key of a message's send, `<post>:<mode>` (model.MessageIdempotencyKey): each
--             comment that has a message side, each comment a message route writes, and each comment
--             with no issue and no document (a direct post, a reply in a direct conversation, a
--             broadcast copy, a side question of an Ask Rewrite).
--   comment   the key of a mention's send: every other comment written after this migration.
--   null      a comment written before this migration, each of whose attempts goes under the one key
--             of its mention (model.CommentMentionIdempotencyKey).
--
-- The column is added with no default, so every stored row stays null and none is rewritten; the
-- default comes in a statement of its own and holds for later inserts alone. The release before this
-- one names its columns in every insert and writes comments of an issue or of a document, so its
-- rows take the default. The copy and the mirror name `message` on a comment they make from a
-- message, and comments_moved_mark on a reply in a moved thread. No write changes a form that is set.
--
-- comments_send_key_form_check admits the two values and null, and refuses `comment` on a comment
-- with no issue and no document, so a writer of a direct post that names no form fails at its
-- insert. It is added `not valid`: every stored row is null, which it admits.
--
-- Every statement writes the catalog alone, under ACCESS EXCLUSIVE on comments until commit, and
-- every read and write of comments waits behind it. Half a second, shorter than deadlock_timeout,
-- makes this migration give up first with 55P03, having applied nothing, and the runner tries it
-- again within its retry budget (internal/pgmigrate/doc.go). It sorts before every migration that
-- makes a comment from a message, whose functions name the column.
set local lock_timeout = '500ms';

alter table comments add column send_key_form text;
alter table comments alter column send_key_form set default 'comment';

alter table comments add constraint comments_send_key_form_check check (
  send_key_form is null
  or send_key_form = 'message'
  or (send_key_form = 'comment' and num_nonnulls(issue_key, artifact_id) > 0)
) not valid;

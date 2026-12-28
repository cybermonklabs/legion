-- 20261227165959_delivery_intents_comment_relay_first_tried_at.up.sql
--
-- delivery_intents.comment_relay_first_tried_at is when the relay that sends every post as a
-- comment first claimed the intent to send it, stamped in the last claim before its first publish.
-- It is null on an intent that relay has not tried: only the relay of the release before this one,
-- which sends a message's intent as a message frame, can have sent it.
--
-- The relay reads the value its claim found. A first send that the listener answers as a duplicate
-- then repeats a message frame, which the receipt records (delivered_as_message); a duplicate of a
-- later try repeats this relay's own frame. first_tried_at, which both releases stamp, cannot tell
-- the two apart.
--
-- delivery_intents.direct_post_form is the form in which that relay first sent a direct post,
-- 'message' or 'comment' (direct_post_form_settings), written by the same claim. Each repeat of the
-- attempt has that form, whatever the setting says by then: the listener drops the repeat of a send
-- that it took, and a session that was sent the post in both forms could take it as two. It is null
-- on every other intent.
--
-- Both columns are nullable with no default, a catalog-only change under ACCESS EXCLUSIVE on
-- delivery_intents until commit. The release before this one neither reads nor writes them. Half a
-- second, shorter than deadlock_timeout, makes this migration give up first with 55P03, having
-- applied nothing, and the runner tries it again within its retry budget (internal/pgmigrate/doc.go).
set local lock_timeout = '500ms';

alter table delivery_intents
  add column comment_relay_first_tried_at timestamptz,
  add column direct_post_form text;

-- 20261227170016_comments_moved.up.sql
--
-- comments.moved marks a moved post: a message of the release before this one that the copy or the
-- mirror carried to the comment side under its own id, and a reply or an answer in the thread of
-- one. An insert writes it and nothing updates it, but the copy, which sets it on every message it
-- carries, also on a comment the mirror inserted first. The mirror's insert of a comment from a
-- message sets it too. comments_moved_mark, a BEFORE INSERT trigger, sets it on a reply or an answer
-- whose reply_to or answers names a marked comment, so a reply that this release writes in a moved
-- thread, which the mirror carries to the message side, is marked at its own insert, and the
-- mirror's carry reads that one mark. A comment that starts a conversation in this release is not
-- marked. The trigger runs under the mirroring guard as outside it. It gives the comment it marks
-- the message form (comments.send_key_form), since the mark gives the comment a message side, so a
-- reply in a moved thread goes under the message's keys from its first send, whichever build writes
-- it.
--
-- The mark and its trigger are committed before the first mirror migration that can insert a
-- comment from a message, so every comment of a moved post, whichever writer makes it after that,
-- is an insert this trigger sees or an insert that sets the mark itself, and no stored row needs a
-- backfill: before the mirror, no comment is a moved post.
--
-- The column has a constant default, which writes one pg_attribute row with the default as every
-- stored row's value and rewrites no row (20261109120000's header). The release before this one
-- names its columns in every insert, so its rows take the default, false, which is true of each of
-- them, and it serves on this schema. Adding the column takes ACCESS EXCLUSIVE on comments, and
-- `create trigger` SHARE ROW EXCLUSIVE, until commit, and every read and write of comments waits
-- behind them for the moment of the catalog writes. Half a second, shorter than deadlock_timeout,
-- makes this migration give up first with 55P03, having applied nothing, and the runner tries it
-- again within its retry budget (internal/pgmigrate/doc.go). Rolling back past it is an image
-- rollback alone.
set local lock_timeout = '500ms';

alter table comments add column moved boolean not null default false;

create function comments_moved_mark() returns trigger language plpgsql as $$
begin
  if exists (select from public.comments c where c.id in (new.reply_to, new.answers) and c.moved) then
    new.moved := true;
    new.send_key_form := 'message';
  end if;
  return new;
end $$;

create trigger comments_moved_mark before insert on comments
  for each row when (not new.moved and (new.reply_to is not null or new.answers is not null))
  execute function comments_moved_mark();

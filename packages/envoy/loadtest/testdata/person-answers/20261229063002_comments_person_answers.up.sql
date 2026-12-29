-- 20261229063002_comments_person_answers.up.sql: the triggers on comments that keep the replies of
-- person_answers (20261229063000).
--
-- Each trigger's condition lets only a comment of a person with an ask_id call its function, and a
-- call writes at most one row.
--   - An insert keeps the reply. An edit of its body, its deletion mark and its resolution change
--     nothing that the row holds.
--   - An update of what a row is made from, and a delete, take the comment's row away, and the update
--     keeps the reply as it now stands. No route makes such a write.
--   - A truncate needs no trigger: asks references comments, so it empties asks too, and with asks
--     the table, which references asks.
--
-- Locks: SHARE ROW EXCLUSIVE on comments alone, for this short transaction. A statement here reads no
-- row of comments: store.FillPersonAnswers writes the rows of the replies stored before.
create function public.person_answers_reply_written() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.person_answers_keep_replies(array[new.id]);
  return null;
end;
$$;

create function public.person_answers_reply_changed() returns trigger
  language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  delete from public.person_answers kept where kept.ask_id = old.ask_id and kept.reply_id = old.id;
  if tg_op = 'UPDATE' then
    perform public.person_answers_keep_replies(array[new.id]);
  end if;
  return null;
end;
$$;

revoke execute on function public.person_answers_reply_written() from public;
revoke execute on function public.person_answers_reply_changed() from public;

create trigger person_answers_reply_written
  after insert on public.comments
  for each row
  when (new.ask_id is not null and new.author->>'kind' = 'user')
  execute function public.person_answers_reply_written();

create trigger person_answers_reply_updated
  after update of id, ask_id, author, created_at on public.comments
  for each row
  when (((old.ask_id is not null and old.author->>'kind' = 'user')
      or (new.ask_id is not null and new.author->>'kind' = 'user'))
    and (old.id, old.ask_id, old.author, old.created_at)
      is distinct from (new.id, new.ask_id, new.author, new.created_at))
  execute function public.person_answers_reply_changed();

create trigger person_answers_reply_deleted
  after delete on public.comments
  for each row
  when (old.ask_id is not null and old.author->>'kind' = 'user')
  execute function public.person_answers_reply_changed();

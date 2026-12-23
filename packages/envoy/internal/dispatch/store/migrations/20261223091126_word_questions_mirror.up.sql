-- 20261223091126_word_questions_mirror.up.sql
--
-- The mirror of word_questions, a pair of rows of one table: a question whose answer is a moved post,
-- a row whose answers is message:<id>, has a twin row whose answers is comment:<id>, and the other
-- way round for a moved post, every other column as it is but its own serial and its text_key, which
-- is unique, so the twin's is the row's with ':comment' (or ':message') added, and a twin's twin is
-- the row it came from (mirror_word_question, 20261223091100); a delete deletes the twin. The twin's
-- write fires this trigger again under the mirroring guard, which returns at once.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- word_questions, which holds the table's writes, not its reads, for the moment of the catalog
-- write, and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give
-- up first with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- trigger writes only the twin of the row its write made, so that release serves on this schema;
-- rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function word_questions_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op <> 'INSERT' and (old.answers like 'message:%' or old.answers like 'comment:%')
     and (tg_op = 'DELETE' or (old.text_key, old.answers) is distinct from (new.text_key, new.answers)) then
    perform public.mirror_word_question(old.text_key, old.answers);
  end if;
  if tg_op <> 'DELETE' and (new.answers like 'message:%' or new.answers like 'comment:%') then
    perform public.mirror_word_question(new.text_key, new.answers);
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger word_questions_mirror after insert or update or delete on word_questions
  for each row execute function word_questions_mirror();

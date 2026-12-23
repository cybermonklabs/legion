-- 20261223091120_ask_rewrites_mirror.up.sql
--
-- The mirror of ask_rewrites, a pair of columns of one row: a rewrite's side question, a moved
-- post, is named by question_comment beside question_message (20261223091016), each written from
-- the other where the writer set one (mirror_ask_rewrite, 20261223091100). The base sets
-- question_message, and the row then names the comment of the same id too; release 1 sets
-- question_comment, which names its own side question, a post that starts a conversation and has no
-- message side, so question_message follows it only for a moved post. The update of the row's other
-- column fires this trigger again under the mirroring guard, which returns at once.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- ask_rewrites, which holds the table's writes, not its reads, for the moment of the catalog write,
-- and reads no row. Half a second, shorter than deadlock_timeout, makes this migration give up first
-- with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- trigger writes only the column question_comment beside the one its write made, which that release
-- does not read, so it serves on this schema; rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function ask_rewrites_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' or tg_op = 'DELETE' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if (tg_op = 'INSERT' and new.question_message is not null)
     or (tg_op = 'UPDATE' and old.question_message is distinct from new.question_message) then
    perform public.mirror_ask_rewrite(new.ask_id, 'message');
  elsif (tg_op = 'INSERT' and new.question_comment is not null)
     or (tg_op = 'UPDATE' and old.question_comment is distinct from new.question_comment) then
    perform public.mirror_ask_rewrite(new.ask_id, 'comment');
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger ask_rewrites_mirror after insert or update or delete on ask_rewrites
  for each row execute function ask_rewrites_mirror();

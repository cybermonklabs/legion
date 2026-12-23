-- 20261223091103_messages_mirror.up.sql
--
-- The mirror of messages, the message side of the messages-comments pair: each insert, update and
-- delete of a message reaches the comment of the same id in the writer's transaction
-- (mirror_message_to_comment, 20261223091100). The comment takes the message's columns by
-- storetest.MovedPairs' rules: answers its parent, reply_to the head of its thread, its owner
-- session and carried_role from the head, comments.moved set at its insert. A message the copy has
-- not reached yet is carried whole first (mirror_carry_message), with its attempts and every side
-- record, and so is the parent a reply names. The mention of the message's target and the owner a
-- first attempt brings are written beside the comment. A base delete clears the comment's recorded
-- block texts and its queued revisions, as refs.TombstoneItem clears a comment's.
--
-- `create function` takes no lock on any table, and `create trigger` takes SHARE ROW EXCLUSIVE on
-- messages, which holds the table's writes, not its reads, for the moment of the catalog write, and
-- reads no row. Half a second, shorter than deadlock_timeout, makes this migration give up first
-- with 55P03, having applied nothing, and the runner tries it again within its retry budget
-- (internal/pgmigrate/doc.go). The release before this one never sets the mirroring guard, and the
-- trigger writes only the twin of the row its write made, so that release serves on this schema;
-- rolling back past it is its .down.sql.
set local lock_timeout = '500ms';

create function messages_mirror() returns trigger language plpgsql as $$
declare
  v_saved text;
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    return null;
  end if;
  v_saved := public.mirror_enter();
  if tg_op = 'DELETE' then
    perform public.mirror_message_to_comment(old.id);
  else
    perform public.mirror_carry_message(new.id);
    perform public.mirror_message_to_comment(new.id);
  end if;
  perform public.mirror_leave(v_saved);
  return null;
end;
$$;

create trigger messages_mirror after insert or update or delete on messages
  for each row execute function messages_mirror();

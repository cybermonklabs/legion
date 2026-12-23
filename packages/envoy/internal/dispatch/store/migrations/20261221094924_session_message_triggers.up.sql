create trigger messages_before_stamp before insert on public.messages
  for each row execute function public.dispatch_stamp_writer('author');
create trigger messages_broadcast_targets after insert on public.messages
  for each row when (new.broadcast_id is not null) execute function public.dispatch_broadcast_copy_targets();
create trigger messages_key_changed after update on public.messages for each row
  when ((old.project_key, old.owner, old.parties) is distinct from (new.project_key, new.owner, new.parties))
  execute function public.dispatch_message_key_changed();
create trigger broadcasts_before_stamp before insert on public.broadcasts
  for each row execute function public.dispatch_stamp_writer('author');
-- The session-placement triggers are not installed by the overlap image.
-- Previous image writers hold attempts before taking the shared session lock.
-- Install placement re-keying only after those processes are drained and fenced.

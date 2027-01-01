-- 20270101061119_event_recipients_comment_id_fill.up.sql
--
-- Sets comment_id on each stored row of event_recipients that the deletion pass could delete, a
-- role's or one of no person's words, where its event is about a comment. Those rows are of about
-- the last day, because the pass has deleted the older ones. It is a statement of its own, after
-- 20270101061117, so that it does not run under that migration's lock on the table. The trigger of that
-- migration gives each later row its value. Until this statement commits, the pass of an older build can
-- still delete a stored row, as it could before.
--
-- The rows of a person's words to a session keep a null comment_id. No pass deletes them, with an id
-- or without, and no reader needs it yet.
--
-- The value comes from a subquery for each row, and not from a join of events: with a join, the
-- planner can read the whole of events, which holds millions of rows.
--
-- It locks the rows that it changes. A write that meets one of them waits until this statement ends:
-- an insert of the outbox or of the catch-up pass, or the outbox's update of a role's row before and
-- after it tries to send. The down file of 20270101061117 deletes this file's version row.
update public.event_recipients r
set comment_id = (select public.event_comment_id(e.type, e.payload) from public.events e where e.id = r.event_id)
where (r.addressee_kind = 'role' or not r.person_words)
  and (select public.event_comment_id(e.type, e.payload) from public.events e where e.id = r.event_id) is not null;

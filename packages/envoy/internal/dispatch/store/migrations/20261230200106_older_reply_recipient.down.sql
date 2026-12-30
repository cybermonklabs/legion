-- The rollback an operator runs by hand: a person's reply that names nobody, through a process of the
-- build before this release and below a post that is a comment, then reaches no agent.
drop trigger name_recipient_of_older_reply on events;
drop function name_recipient_of_older_reply();
delete from public.schema_migrations where version = 20261230200106;
